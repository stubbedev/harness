package tools

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/dustin/go-humanize"

	"github.com/stubbedev/harness/internal/crash"
	"github.com/stubbedev/harness/internal/envvars"
	"github.com/stubbedev/harness/internal/filepathext"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/shell"
	"github.com/stubbedev/harness/internal/term"
)

// The shell tool's synchronous execution runs inside one persistent
// interactive terminal per Harness process: the user's real shell in a
// pseudo-terminal (internal/term), kept alive for the whole session.
// Working directory, environment, virtualenvs and the sudo timestamp
// survive across calls; commands that would hang a pipe-based runner
// (interactive prompts, REPLs, TUIs) just run in the terminal.
//
// Exit codes and the working directory are recovered from a sentinel
// the shell prints after each single-line command. Credential
// prompts (sudo, su, ssh passphrases, docker login, any hidden-line
// reader) are detected in the output stream and in the terminal's
// input discipline, and answered through a masked TUI prompt while the
// tool call is still blocked, so the password goes from the user
// straight to the terminal and never enters the model's context - the
// model sees only the command's result, as if nothing had been asked.
// After the first authentication a sudo credential stays valid on the
// session's tty.

const (
	// ptyStartupWait bounds how long a fresh shell gets to run the setup
	// typed ahead of it, and then to show its first prompt.
	ptyStartupWait = 5 * time.Second
	// ptyStartupQuiet is the silence that ends a shell's startup output
	// when its setup has to be retyped after startup (see
	// setupSessionLocked).
	ptyStartupQuiet = 800 * time.Millisecond
	// ptySettleMs is how long Input waits for output to go quiet
	// before returning the screen.
	ptySettleMs = 600
	// ptyRestartDelay throttles session restarts after a shell exit.
	ptyRestartDelay = time.Second

	// ptyAltSettleMs is how long the runner waits after a program takes
	// the alternate screen before rendering it, so the first frame is a
	// drawn UI rather than a half-painted one.
	ptyAltSettleMs = 250
	// ptyKeyGap paces keystroke chunks: sent as one burst, a lone escape
	// reads as the meta prefix of whatever follows and fast programs
	// drop the tail.
	ptyKeyGap = 25 * time.Millisecond

	// ptySendChunk is the largest single write into the terminal: a
	// block bigger than this goes out in paced pieces. With echo on,
	// the kernel echoes every byte written, and its echo buffer drops
	// what it cannot flush to the output side - a 43 KB burst echoed
	// back ~8 KB short under a slow reader, with the surviving pieces
	// spliced mid-line. A chunk's echo fits the buffer, and the wait
	// in sendLocked keeps it to one chunk in the queue at a time.
	ptySendChunk = 1 << 10
	// ptyEchoDrainWait bounds how long a paced send waits for the
	// terminal's reader to take in a chunk's echo before writing the
	// next chunk anyway: a reader that never catches up must not stall
	// the send for good, and the caller's own wait budget still
	// applies to what was written.
	ptyEchoDrainWait = 2 * time.Second

	// ptyQuietMs is the silence window after which the runner stops
	// waiting blindly and looks at what the foreground job is doing:
	// blocked on the terminal means the command is waiting for input.
	ptyQuietMs = 1500
	// ptyEchoSettleMs is how long output that merely looks like a
	// credential prompt gets for the line discipline to confirm it:
	// hidden-line readers clear echo before printing their prompt, but
	// a slow one may still be mid-switch when its text is on the wire.
	// It is also how long a raw-mode read gets to turn out to be the
	// shell's own line editor - the prompt marker arriving behind text
	// a finished command printed.
	ptyEchoSettleMs = 400
	// ptyBlindQuietMs is the silence a job has to keep before it is
	// reported as waiting for input when the kernel will not say where
	// it sleeps (a setuid program: sudo, su). Such a job could as well
	// be a credential reader sitting in PAM's fail delay, about to
	// reject the answer and ask again; a couple of seconds tells the two
	// apart, where the ordinary quiet window would call it a question.
	ptyBlindQuietMs = 4000
	// ptySettleForPromptMs is the grace given to a just-finished
	// command's prompt to land after the quiet window trips, before the
	// silence is read as anything else.
	ptySettleForPromptMs = 300
	// ptyFenceWait is how long the fence marker gets to come back
	// before a call gives up on clearing the session and runs anyway: a
	// session that does not answer has something in it, which is what
	// the run did unconditionally before the fence existed.
	ptyFenceWait = 2 * time.Second
	// ptyFenceSettle is the grace the prompt following the fence gets to
	// land, so it is drained along with the fence instead of being left
	// behind to satisfy the wait for the command that comes next.
	ptyFenceSettle = 300 * time.Millisecond
	// ptyFenceQuietMs is the quiet window the fence's wait for the
	// prompt's mode tail uses: bracketed-paste enable and friends follow
	// the prompt marker by a write or two, and prompts that send none
	// end the wait on silence instead.
	ptyFenceQuietMs = 20
	// ptyMaxWait bounds how long one call keeps leasing patience
	// forward to a command that is still working - burning CPU, growing
	// memory - so a build that never ends cannot hold a call forever.
	ptyMaxWait = 15 * time.Minute
	// ptyStreamingWaitFactor bounds, as a multiple of the wait budget,
	// how long output alone keeps leasing the wait forward. A compiler
	// or test runner works as it prints, and jobWorking carries it to
	// ptyMaxWait; a dev server printing a heartbeat works no more than
	// an idle one, and after this many budgets it is reported running so
	// the caller gets its session back.
	ptyStreamingWaitFactor = 2
	// ptyStreamingWaitMin is the least the streaming bound can be, so a
	// short-budget call is not cut off behind a slow start.
	ptyStreamingWaitMin = 10 * time.Second
	// ptyInputQueueCapacity is how many unread bytes the terminal's
	// input queue is allowed to hold before typing more is refused. The
	// kernel's queue holds about 4 KiB and a write past it blocks until
	// the program reads - which a program that is not reading never
	// does, and the call would hang with it.
	ptyInputQueueCapacity = 3 << 10
	// ptyEchoFragment is the least of the echoed sentinel command a
	// screen line must carry to count as the start of that echo when the
	// command is not there whole: a narrow terminal wraps the echo at the
	// window edge, so the line can hold only a leading fragment of it.
	// The length keeps ordinary output - which would have to quote a
	// slice of the session's tagged command - from being cut by mistake.
	ptyEchoFragment = 16
	// ptyCredentialDialogWait bounds how long a masked credential dialog
	// may stay open before the prompt is cancelled instead: a dispatch
	// whose dialog nobody is there to answer must still return.
	ptyCredentialDialogWait = 10 * time.Minute

	// ptyStuckEscalateCalls is how many calls in a row reporting the
	// same dead-air verdict - the foreground blocked on input, or a
	// command still holding the terminal with nothing to show - it
	// takes before the result says so plainly. Past this, another bare
	// restatement is the bait in the poll-loop trap: each poll is
	// cheap, looks plausible, and confirms the caller's wrong mental
	// model, so the message has to name the wedge and the way out
	// instead.
	ptyStuckEscalateCalls = 3
	// ptyStuckEscalateAfter is the age of a verdict that escalates its
	// message however few calls reported it - a single long-budget call
	// parked on a wedged foreground deserves the same honesty as a run
	// of short polls.
	ptyStuckEscalateAfter = 2 * time.Minute
)

// errTerminalInputFull reports that the program in the foreground is
// not reading and the terminal's input queue is full.
var errTerminalInputFull = errors.New("the terminal's input queue is full: the program is not reading what was typed")

// sentinel is one session's completion marker: the command that prints
// it, the pattern that parses it, and the loose pattern used to wait
// for it while its digits and path are still streaming in.
type sentinel struct {
	cmd   string
	parse *regexp.Regexp
	loose *regexp.Regexp
	// begin is the fence a call prints before its command, and beginRe
	// the pattern that recognises it once it comes back.
	begin   string
	beginRe *regexp.Regexp
}

func newSentinel(d shellDialect) sentinel {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		// A predictable tag still beats no tag: the point is to be
		// unlike anything a command prints, not to be unguessable.
		binary.BigEndian.PutUint64(b[:], uint64(time.Now().UnixNano()))
	}
	tag := hex.EncodeToString(b[:])
	return sentinel{
		cmd: fmt.Sprintf(d.sentinelCmd, tag),
		// The greedy (.*) takes everything up to the final "__" on the
		// line, so working directories containing underscores parse.
		parse:   regexp.MustCompile(fmt.Sprintf(d.sentinelRe, tag)),
		loose:   regexp.MustCompile(fmt.Sprintf(d.sentinelLoose, tag)),
		begin:   fmt.Sprintf(d.fenceCmd, tag),
		beginRe: regexp.MustCompile(fmt.Sprintf(d.fenceRe, tag)),
	}
}

func (m sentinel) split(drained string) (cut string, exitCode *int, cwd string, found bool) {
	loc := m.parse.FindStringSubmatchIndex(drained)
	if loc == nil {
		return drained, nil, "", false
	}
	if code, err := strconv.Atoi(drained[loc[2]:loc[3]]); err == nil {
		exitCode = &code
	}
	return drained[:loc[0]], exitCode, drained[loc[4]:loc[5]], true
}

var (
	// credPromptRe matches output that looks like a credential prompt:
	// sudo's in any locale (the "[sudo] ... :" shape survives
	// translation), or a generic password/passphrase/passcode/PIN
	// request. It is only a fast-path hint: a match is confirmed
	// against the terminal's input discipline (a hidden-line read,
	// term.SecretRead) before the masked prompt opens, so a program
	// that merely prints one of these words - with echo left on - is
	// not intercepted. Prompts the hint cannot read (other languages,
	// escape sequences interleaved with the text) are still caught by
	// the discipline check on the quiet window.
	//
	// A rejection line ("Sorry, try again.") is deliberately not in
	// here. It is printed before the reader re-prompts, so a dialog
	// opened on it collects an answer the reader is not asking for yet,
	// and the prompt that follows then reads as another question - two
	// dialogs, and a third when the answers run out. The retry is
	// caught where it belongs: by the prompt the reader prints next, or
	// by the hidden-line read it blocks in.
	credPromptRe = regexp.MustCompile(`(?i)(?:\[sudo\][^:\n]{0,60}:|` +
		`\b(?:password|passphrase|passcode|passwort|pass phrase|mot de passe|contraseña|pin)\b[^:\n]{0,64}:)`)
	// credPromptScan finds what credPromptRe does, for the waits that
	// scan a command's whole output for it (see breakGated).
	credPromptScan = breakGated{re: credPromptRe, reach: credPromptReach}
	// ptyPromptRe matches the OSC 133 prompt marker installed by
	// ptySetupCmd. Seeing it after a command means the shell - not some
	// program the command started - has control back.
	ptyPromptRe = regexp.MustCompile("\x1b\\]133;A")
	// ptyPromptMarker is the OSC 133 prompt marker with the terminators
	// some emulators append (BEL, or the ST form), as cleaning splits
	// on it: the whole sequence becomes the line break the prompt
	// implies, rather than leaving the text around it joined together.
	ptyPromptMarker = "\x1b]133;A"
	// ptyPasteEnable is the bracketed-paste enable a line editor sends
	// just before its prompt; cleaning splits on it the same way. The
	// disable is split on with it: a paste-mode toggle mid-output is
	// bookkeeping, not text.
	ptyPasteEnable  = "\x1b[?2004h"
	ptyPasteDisable = "\x1b[?2004l"
	// ptyPasteRe is the fallback prompt heuristic for a shell whose
	// prompt could not be replaced: bracketed-paste-enable, which POSIX
	// shells emit before a prompt. It over-matches (TUIs and REPLs send
	// it too), so it is only used together with the alt-screen guard.
	ptyPasteRe = regexp.MustCompile(`\x1b\[\?2004h`)
	// ptyAltScreenRe matches a program switching to the alternate
	// screen: an editor, pager or TUI has taken over the terminal.
	ptyAltScreenRe = regexp.MustCompile(`\x1b\[\?(?:1049|1047|47)h`)
)

// PTYResult is the outcome of a terminal command.
type PTYResult struct {
	// Output is the cleaned terminal output of the command: ANSI
	// stripped, echoed command and sentinel removed, everything after
	// the sentinel (the next prompt) truncated.
	Output string
	// ExitCode is the command's exit code from the sentinel. Nil when
	// the command was still running when the wait budget expired.
	ExitCode *int
	// Cwd is the session's working directory at command completion.
	Cwd string
	// Running reports whether the command had not completed when the
	// wait budget expired.
	Running bool
	// AltScreen reports that a full-screen program (editor, pager, TUI)
	// owns the terminal, so Output is a rendered screen instead of a
	// stream of new output.
	AltScreen bool
	// Unchanged reports that a poll found the screen exactly as the
	// previous call left it. Output is empty in that case.
	Unchanged bool
	// Interrupted reports that the caller gave up on the command and it
	// was stopped with ctrl-c.
	Interrupted bool
	// WhileBusy reports that this call looked at a session with a
	// command still running in it: the output is the screen as it
	// stands, and the command's own output goes to the call waiting on
	// it rather than here.
	WhileBusy bool
	// Waiting reports that the command had stopped and was blocked
	// reading the terminal when the call returned: it asked a question
	// and needs input or keys before anything else happens. There is no
	// exit code yet.
	Waiting bool
	// WaitStreak counts the calls in a row that have returned this
	// waiting verdict, this one included; WaitSeconds is how long ago
	// the first of them found the wait. Any other outcome clears the
	// streak, so a count still standing is the measure of a wait that
	// has stopped changing - the state an agent keeps polling because
	// nothing told it the polls were the failure.
	WaitStreak  int
	WaitSeconds int
	// RunStreak counts the calls in a row that have reported the
	// command still running with no output and no progress to show,
	// this one included; RunSeconds is how long ago the first of them
	// found it. Output, completion, a question - anything else - clears
	// the streak; a count still standing is a command that holds the
	// terminal and does nothing, which the header has to say plainly
	// before the caller polls it for a fourth identical nothing.
	RunStreak  int
	RunSeconds int
	// InputPending is how many bytes of input typed at the session are
	// still unconsumed. A foreground genuinely blocked in a read takes
	// what it is sent; bytes left standing mean nothing is reading,
	// which is a wedged session wearing a question's clothes.
	InputPending int
	// QueuedCount is how many command lines are waiting for the
	// session's current command to finish, this call's contribution
	// included. It is the queue-depth surface a client needs to tell
	// one queued command from fifty.
	QueuedCount int
	// QueuedDropped is how many queued command lines a reset threw
	// away with the shell they were queued behind. The queue promised
	// those lines would run; the result that ends them has to say so.
	QueuedDropped int
	// Queued reports that the text was not typed: the session's
	// foreground command does not read input, so the line joined a
	// queue and the shell runs it, in the order typed, the next time it
	// is back at its prompt.
	Queued bool
	// ShellExit reports that the session's shell had exited before this
	// call, which therefore ran in a fresh one: the dead shell's final
	// output and exit status, delivered to exactly one call.
	ShellExit *shellExit
}

// stuckRun counts a run of identical verdicts: how many in a row,
// this one included, and when the run began. Whichever verdict it
// tracks - a foreground blocked on input, a command running with
// nothing to show - anything else that happens is evidence the state
// changed, and the caller clears the run.
type stuckRun struct {
	streak int
	since  time.Time
}

func (s *stuckRun) note() (int, time.Duration) {
	now := time.Now()
	if s.streak <= 0 || s.since.IsZero() {
		s.since = now
	}
	s.streak++
	return s.streak, now.Sub(s.since)
}

func (s *stuckRun) clear() {
	s.streak, s.since = 0, time.Time{}
}

// stuckEscalated is the shared rule for when a repeated verdict stops
// being described as the state and starts naming the wedge: the same
// verdict ptyStuckEscalateCalls times in a row, or one older than
// ptyStuckEscalateAfter. It lives beside the constants it reads, so
// the headers and their tests cannot drift from it.
func stuckEscalated(streak, seconds int) bool {
	return streak >= ptyStuckEscalateCalls || seconds >= int(ptyStuckEscalateAfter/time.Second)
}

// waitEscalated reports whether a waiting verdict has stalled long
// enough to stop being described as a plain wait.
func (res PTYResult) waitEscalated() bool {
	return stuckEscalated(res.WaitStreak, res.WaitSeconds)
}

// runEscalated reports whether a running-but-silent verdict has
// stalled long enough to stop being described as merely running: the
// command holds the terminal and has shown nothing, call after call.
func (res PTYResult) runEscalated() bool {
	return stuckEscalated(res.RunStreak, res.RunSeconds)
}

// shellExit is a dead shell's verdict: the output it left undrained
// when it died, and the shell process's own exit status when that is
// known. A shell killed outright (or gone through exit or EOF) has no
// completion sentinel in its output, so the code comes from the
// process, not the sentinel. The next call to the session carries the
// verdict to the model and clears it.
type shellExit struct {
	// Output is the cleaned final output; empty when the call that
	// watched the shell die already reported everything it printed.
	Output string
	// Code is the shell process's exit code; nil when it is unknown.
	Code *int
	// Reason describes a death with no exit code, a signal kill being
	// the case worth naming (an OOM kill looks like this).
	Reason string
}

// ptyTerminal is the slice of term.Session the runner uses; it exists
// so tests can substitute a scripted terminal.
type ptyTerminal interface {
	Send(b []byte) error
	WaitForAny(ctx context.Context, patterns []term.Pattern, timeout time.Duration) int
	WaitForAnyOrQuiet(ctx context.Context, patterns []term.Pattern, quiet, timeout time.Duration) (int, bool)
	WaitForOutput(ctx context.Context, timeout time.Duration) bool
	WaitForQuiet(ctx context.Context, quiet, timeout time.Duration) bool
	Drain() []byte
	Pending() []byte
	PendingLen() int
	Alive() bool
	AltScreen() bool
	Screen() string
	BracketedPaste() bool
	Paste(text string) error
	Size() (rows, cols int)
	IdleFor() time.Duration
	SampleJob() term.JobActivity
	SecretRead() term.SecretReadState
	ForegroundIsShell() bool
	KillForeground() error
	PendingInput() int
	DiscardPendingInput()
	ResetWaitSample()
	RescanFromStart()
	ExitStatus() (code int, known bool)
	Close()
}

// ptyRunner owns the single terminal session for one working directory
// and serializes access: commands run one at a time, like a person
// typing in a terminal.
type ptyRunner struct {
	// mu guards the runner's own state; it is held only for as long as
	// that takes. cmdMu is the one long-held lock: it serialises whole
	// commands, so a second command waits while the first is running -
	// but keystrokes and polls do not, which is what lets a prompt be
	// answered while the command that asked is still going.
	// sendMu keeps two writers from interleaving bytes on the wire.
	mu     sync.Mutex
	cmdMu  sync.Mutex
	sendMu sync.Mutex
	// agentID is the agent whose dispatch owns this terminal, kept
	// separate from key so cleanup can close every session an agent
	// holds (all dispatches, all directories) with an exact match. key
	// is the registry key (owner and directory) and cwd the directory
	// the shell started in.
	agentID   string
	sessionID string
	key       string
	cwd       string
	// lastCwd is the working directory the last completed command's
	// sentinel reported - the session's cwd as of then. Calls that run
	// no command (poll, keys, input) have no sentinel to read, so they
	// report this instead of the directory the shell started in.
	lastCwd string
	// announcedCwd is the directory the model was last told about. It
	// starts as the directory the shell opened in, which the system
	// prompt already states, so a session that never leaves it never
	// spends a line saying so.
	announcedCwd string
	ask          question.Service
	session      ptyTerminal
	// oomSession and oomSeen are the session whose out-of-memory kills
	// were last counted and that count, so each kill is reported once,
	// on the result that follows it (see oomNote).
	oomSession ptyTerminal
	oomSeen    int
	// live mirrors session for the lock-free fast path in terminal(),
	// whose caller must not wait on mu: an open holds mu for as long as
	// a shell takes to start. session stays the guarded source of truth,
	// and a mirror entry whose session has died is discarded by the
	// aliveness check, so a stale one can never be typed into.
	live atomic.Pointer[ptySessionRef]
	// openMu guards the open in flight, and is never held together with
	// mu: the open is published before a caller takes on opening, so
	// another caller can wait for it, or abandon the wait, without
	// touching mu.
	openMu  sync.Mutex
	opening *ptyOpen

	startedAt time.Time
	// lastUsedAt is the idle clock in unix nanoseconds, atomic because
	// the lock-free fast path in terminal() refreshes it.
	lastUsedAt atomic.Int64
	lastEcho   []string
	// promptRe is how this session's shell announces it is back at a
	// prompt: the OSC 133 marker when the prompt could be replaced, the
	// bracketed-paste heuristic when it could not.
	promptRe *regexp.Regexp
	// lastScreen is the last rendered screen handed to the caller, so a
	// poll of an idle TUI can say "unchanged" instead of resending it.
	lastScreen string
	// sentinel is this session's completion marker.
	sentinel sentinel
	shell    string
	// dialect is the session protocol for the shell this session runs:
	// it says how to run a command block held in a file (sendSourced).
	dialect shellDialect
	// running records that the last call left a program in the session
	// - a command still going, a REPL, a full-screen program - so the
	// next text typed goes to that program rather than being run as a
	// command, and a poll waits for it rather than snapshotting it.
	running bool
	// inFlight is set while a call is waiting on the session and owns
	// its output; a call typing meanwhile answers, it does not report.
	inFlight bool
	// pending holds command lines typed while a command that reads no
	// input was running. The tty would hold them until that command
	// exits and then run them unwatched; instead they wait here and the
	// next call at an idle shell delivers them, in order.
	pending []string
	// exitVerdict holds a dead shell's verdict - the output it printed
	// unobserved and its exit status - from the moment a call found the
	// session dead until a result has carried it to the model. Until
	// then the session is not reaped: the verdict is the reason the
	// session is kept at all.
	exitVerdict *shellExit
	// promptTail records whether this shell's prompt is followed by a
	// mode tail (the bracketed-paste enable a line editor sends after
	// the prompt marker), learned from its first prompt. A shell without
	// one ends its prompt at the marker, and nothing is waited for after
	// it.
	promptTail bool
	// settled records that the last command's result was collected
	// through to the prompt after its sentinel, leaving the session at
	// a known point with nothing unread: the next command need not
	// fence it. Anything that happens to the session since clears it.
	settled bool
	// typedSetup opens the shell without its startup hook, so the
	// setup is typed at it (see setupSessionLocked) - the path shells
	// without one take, kept reachable for tests on shells that have.
	typedSetup bool
	// waiting counts the run of consecutive results that found the
	// session's foreground blocked on input. It is what lets a later
	// result say "this wait has stopped changing" instead of repeating
	// the state line the caller has already misread three times.
	waiting stuckRun
	// runningIdle is the same machine for the other dead-air verdict:
	// results that reported a command still holding the terminal with
	// no output and no progress to show.
	runningIdle stuckRun
	// promptFile is the side-channel file the shell's prompt hook
	// writes one line to at every prompt, and sentSeq the ordinal of
	// the prompt the command being waited on was sent at: a later
	// ordinal on the file is that command's completion, by the shell's
	// own account, whatever became of the prompt marker on the wire.
	// An empty promptFile is a shell with no hook; a negative sentSeq
	// is a baseline that could not be read, which disables the
	// reconciliation for the command rather than guessing it.
	promptFile string
	sentSeq    int
	// commandFile is the file command blocks are sourced from (see
	// sendSourced), created on first use.
	commandFile string
}

var (
	ptyRunnersMu  sync.Mutex
	ptyRunners    = map[string]*ptyRunner{}
	ptyReaperOnce sync.Once
)

const (
	// ptyMaxRunners bounds concurrent terminal sessions per process -
	// across every working directory and every slot within one. Opening
	// past the cap evicts the most-idle session, mirroring the pty-mcp
	// max-sessions policy.
	ptyMaxRunners = 16
	// ptyIdleTimeout is how long an idle terminal session is kept alive
	// before its shell is reaped. Any Run/Input/Poll refreshes it. It is
	// also the backstop for a session whose shell has exited: such a
	// session is kept until a call for it has carried its verdict (final
	// output and exit status) to the agent, however far off that call is.
	ptyIdleTimeout = 30 * time.Minute
	// ptyReapInterval is how often the reaper sweeps.
	ptyReapInterval = time.Minute
)

// ptySessionEnv is the environment a terminal session is started with,
// on top of what it inherits. Nothing here is run by a person at a
// desk: a pager would open a full-screen program over output the model
// meant to read, and color is noise for the model even where the
// cleaner strips it. Set per command when one call really wants them
// ("PAGER=less git log"); these only set the session's default.
// The agent markers (HARNESS=1 and friends) are the ones every shell
// Harness spawns carries, so a program that asks whether an agent runs it
// gets the same answer here as in a hook.
var ptySessionEnv = append(shell.HarnessEnvMarkers(),
	"PAGER=cat",
	"GIT_PAGER=cat",
	"MANPAGER=cat",
	"SYSTEMD_PAGER=cat",
	"SYSTEMD_COLORS=0",
	"NO_COLOR=1",
	"CLICOLOR=0",
	"CLICOLOR_FORCE=0",
	"FORCE_COLOR=0",
)

// shellIdle reports whether the shell itself is waiting at its prompt,
// so that text typed now is a command line. It is not idle while the
// last call left a program running - unless that program has since
// finished on its own, which the shell announces with its prompt marker
// in the output nobody has drained yet - and not while a full-screen
// program has the terminal.
func (r *ptyRunner) shellIdle(s ptyTerminal) bool {
	if s.AltScreen() {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.running {
		return true
	}
	if r.promptRe != nil && r.promptRe.Match(s.Pending()) {
		r.running = false
		return true
	}
	return false
}

// touch refreshes the runner's idle clock. The clock is atomic because
// the fast path in terminal() refreshes it without taking r.mu.
func (r *ptyRunner) touch() {
	r.lastUsedAt.Store(time.Now().UnixNano())
}

// lastUsed is the runner's idle clock.
func (r *ptyRunner) lastUsed() time.Time {
	return time.Unix(0, r.lastUsedAt.Load())
}

// setIdleSince moves the idle clock, for the tests that decide when a
// runner counts as idle.
func (r *ptyRunner) setIdleSince(t time.Time) {
	r.lastUsedAt.Store(t.UnixNano())
}

// ptySessionRef wraps a session for the atomic mirror, so the mirror can
// hold a nil interface as a nil pointer.
type ptySessionRef struct {
	s ptyTerminal
}

// ptyOpen is one session open in flight. A caller that needs a session
// waits for the open already under way rather than starting a second
// shell, and reads the same outcome the opener got - including its
// failure, which used to be logged and then silently retried.
type ptyOpen struct {
	done chan struct{}
	err  error
}

// reflectSessionLocked points the lock-free mirror at the guarded
// session, or at nothing when there is none. Callers must hold r.mu and
// call it after every assignment to r.session.
func (r *ptyRunner) reflectSessionLocked() {
	if r.session == nil || !r.session.Alive() {
		r.live.Store(nil)
		return
	}
	r.live.Store(&ptySessionRef{s: r.session})
}

// liveSession is the session the fast path can use without the lock, or
// nil when one has to be opened.
func (r *ptyRunner) liveSession() ptyTerminal {
	ref := r.live.Load()
	if ref == nil || !ref.s.Alive() {
		return nil
	}
	return ref.s
}

// joinOpen returns the open in flight and whether this caller must do it
// itself.
func (r *ptyRunner) joinOpen() (open *ptyOpen, mine bool) {
	r.openMu.Lock()
	defer r.openMu.Unlock()
	if r.opening != nil {
		return r.opening, false
	}
	r.opening = &ptyOpen{done: make(chan struct{})}
	return r.opening, true
}

// finishOpen publishes an open's outcome to everyone waiting on it.
func (r *ptyRunner) finishOpen(open *ptyOpen, err error) {
	open.err = err
	r.openMu.Lock()
	if r.opening == open {
		r.opening = nil
	}
	r.openMu.Unlock()
	close(open.done)
}

// ptyReap closes and removes idle runners. The caller must hold
// ptyRunnersMu; closing happens off the map lock. A session whose shell
// exited is not reaped for idling: its verdict - the output it printed
// on its way out and its exit status - belongs to the agent, and the
// next call for that session delivers it and reopens a fresh shell
// there. The idle timeout below is the only backstop.
func ptyReap() {
	for _, r := range ptyRunners {
		if idle := time.Since(r.lastUsed()); idle >= ptyIdleTimeout {
			delete(ptyRunners, r.key)
			go r.Close()
		}
	}
}

// CloseTerminalSessions closes every terminal session this process holds
// and waits for their shells to be gone. It runs at shutdown: a shell
// left behind keeps its working directory open, which on Windows means
// the directory cannot be removed while the shell lives - the way a
// test's temp dir, or a workspace being torn down, finds out a session
// was still there.
func CloseTerminalSessions() {
	closeTerminalSessions(func(*ptyRunner) bool { return true })
}

// closeOwnerSessions closes every session one agent holds, across all
// of its dispatches and working directories. Matching is exact on the
// agent ID, so agent "fast" never closes "fast2"'s sessions and no
// owner string can be a prefix of another's key.
func closeOwnerSessions(agentID string) {
	closeTerminalSessions(func(r *ptyRunner) bool { return r.agentID == agentID })
}

// CloseTerminalSessionsUnder closes every session whose shell was opened
// in dir or below it. Tests that hand an agent a temporary directory
// call it before that directory is removed.
func CloseTerminalSessionsUnder(dir string) {
	dir = filepath.Clean(dir)
	closeTerminalSessions(func(r *ptyRunner) bool {
		_, ok := filepathext.RelWithin(dir, r.cwd)
		return ok
	})
}

func CloseTerminalSessionsOf(sessionID string) {
	if sessionID == "" {
		return
	}
	closeTerminalSessions(func(r *ptyRunner) bool { return r.sessionID == sessionID })
}

// closeTerminalSessions removes the runners keep selects from the
// registry and closes them, off the registry lock, waiting for each.
func closeTerminalSessions(keep func(*ptyRunner) bool) {
	ptyRunnersMu.Lock()
	var victims []*ptyRunner
	for key, r := range ptyRunners {
		if keep(r) {
			victims = append(victims, r)
			delete(ptyRunners, key)
		}
	}
	ptyRunnersMu.Unlock()
	var wg sync.WaitGroup
	for _, r := range victims {
		wg.Go(r.Close)
	}
	wg.Wait()
}

// ptyReaperStart launches the background sweeper once per process.
func ptyReaperStart() {
	ptyReaperOnce.Do(func() {
		crash.Go("pty.reaper", func() {
			for range time.Tick(ptyReapInterval) {
				ptyRunnersMu.Lock()
				ptyReap()
				ptyRunnersMu.Unlock()
			}
		})
	})
}

// runnerKey names a runner in the registry: each owner - an agent and
// the dispatch (session) it is serving - gets one terminal per session
// name, the way a person keeps several terminal tabs open at once.
func runnerKey(owner, sessionName string) string {
	return owner + "\x00" + sessionName
}

// shellOwner scopes a terminal to one dispatch of an agent: the agent
// ID plus the session the call runs in, which is unique per dispatch
// for subagents (one child session per agent tool call) and stable per
// conversation for the orchestrating agent. Concurrent dispatches of
// the same agent type then drive separate terminals instead of typing
// into each other's running programs. Without a session - direct
// callers, tests - the plain agent ID is kept.
func shellOwner(agentID, sessionID string) string {
	if sessionID == "" {
		return agentID
	}
	return agentID + "\x1f" + sessionID
}

// ptyRunnerFor returns the named-session runner for one dispatch of
// agentID running in sessionID, creating (and warm-starting) it on
// first use. Every session of an owner is an independent terminal; a
// new one opens in cwd - the directory Harness was spawned from, unless
// the call asked otherwise - and runs shell, which a runner that already
// exists keeps from its creation. The ask service collects sudo passwords
// from the user; nil disables prompting. Runners are reused until they
// idle out (ptyIdleTimeout) or are evicted at the cap - which is
// therefore also the bound on concurrent terminals, waves included -
// so shell state survives across calls without leaking one PTY per
// session forever.
func ptyRunnerFor(agentID, sessionID, sessionName, cwd, shell string, ask question.Service) *ptyRunner {
	key := runnerKey(shellOwner(agentID, sessionID), sessionName)

	ptyRunnersMu.Lock()
	defer ptyRunnersMu.Unlock()
	ptyReap()
	if r, ok := ptyRunners[key]; ok {
		r.touch()
		return r
	}
	// Enforce the cap: evict the most-idle runner to make room.
	if len(ptyRunners) >= ptyMaxRunners {
		var victim *ptyRunner
		for _, r := range ptyRunners {
			older := victim == nil || r.lastUsed().Before(victim.lastUsed())
			if older {
				victim = r
			}
		}
		if victim != nil {
			delete(ptyRunners, victim.key)
			go victim.Close()
		}
	}
	r := &ptyRunner{
		agentID: agentID, sessionID: sessionID, key: key, cwd: cwd, shell: shell, ask: ask,
	}
	r.touch()
	ptyRunners[key] = r
	ptyReaperStart()
	// Warm start in the background: interactive shells (nix,
	// starship) can take hundreds of milliseconds to become ready.
	go func() {
		open, mine := r.joinOpen()
		if !mine {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), ptyStartupWait)
		defer cancel()
		r.mu.Lock()
		_, err := r.ensureSessionLocked(ctx)
		r.mu.Unlock()
		r.finishOpen(open, err)
		if err != nil {
			// The call that needs the shell reports this itself; the
			// log is for the case where nothing does.
			slog.Warn("Terminal session failed to warm start", "error", err)
		}
	}()
	return r
}

// terminal returns the runner's session, opening it if needed. The
// state lock is held only for that, never across the wait that follows.
func (r *ptyRunner) terminal(ctx context.Context) (ptyTerminal, error) {
	for {
		if s := r.liveSession(); s != nil {
			r.touch()
			return s, nil
		}
		open, mine := r.joinOpen()
		if !mine {
			// Someone is opening the shell this call needs. Waiting on
			// its channel rather than on r.mu is what lets the caller
			// give up: a shell start can outlast a command's deadline,
			// and answering that command as if it had printed nothing
			// is the one outcome it must not get.
			select {
			case <-open.done:
			case <-ctx.Done():
				return nil, fmt.Errorf("terminal session did not open in time: %w", ctx.Err())
			}
			if open.err != nil {
				return nil, open.err
			}
			continue
		}
		// Opening is this caller's job, and mu is held for as long as it
		// takes. The open is already published, so anyone else waits on
		// the channel above instead of here.
		r.mu.Lock()
		s, err := r.ensureSessionLocked(ctx)
		if err == nil {
			r.touch()
		}
		r.mu.Unlock()
		r.finishOpen(open, err)
		return s, err
	}
}

// setState runs f under the state lock.
func (r *ptyRunner) setState(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
}

// send writes to the terminal with the write lock held, so two callers
// cannot interleave their bytes.
func (r *ptyRunner) send(s ptyTerminal, b []byte) error {
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	return r.sendLocked(s, b)
}

// sendLocked is send with the write lock already held, so a multi-chunk
// send cannot interleave with another call's typing.
func (r *ptyRunner) sendLocked(s ptyTerminal, b []byte) error {
	// A write into a full input queue blocks until the program reads,
	// and a program that is not reading blocks it for good - with this
	// lock held, so every later call on the session would queue behind
	// it. Refuse instead; the caller reports it and the session stays
	// usable. The guard runs per chunk, so a program that stops
	// reading mid-send is refused at the first chunk that would not
	// fit rather than after the whole block.
	for len(b) > 0 {
		if queued := s.PendingInput(); queued > 0 && queued+ptySendChunk > ptyInputQueueCapacity {
			return errTerminalInputFull
		}
		chunk := b
		if len(chunk) > ptySendChunk {
			chunk = chunk[:ptySendChunk]
		}
		mark := s.PendingLen()
		if err := s.Send(chunk); err != nil {
			return fmt.Errorf("terminal session: %w", err)
		}
		b = b[len(chunk):]
		if len(b) > 0 {
			// The next chunk goes out only after the reader has taken
			// this chunk's echo in: the kernel's echo output queue then
			// holds at most one chunk, and no rate a slow reader reads
			// at can lose bytes. Bounded, so a wedged reader delays
			// the send instead of freezing it.
			awaitEchoDrain(s, mark, len(chunk))
		}
	}
	return nil
}

// awaitEchoDrain waits for the session's reader to ingest the echo of
// a chunk just written: every written byte echoes as at least one byte,
// except the odd control character a line discipline swallows, so three
// quarters of the chunk is proof enough. The wait wakes on the output
// the reader produces - the echo itself, if it is keeping up - rather
// than pacing a poll over it. An echo that never comes - a session
// gone quiet or exited - ends the wait.
func awaitEchoDrain(s ptyTerminal, mark, n int) {
	want := mark + n - n/4 + 16
	deadline := time.Now().Add(ptyEchoDrainWait)
	for s.PendingLen() < want {
		if !s.Alive() || time.Now().After(deadline) {
			return
		}
		s.WaitForOutput(context.Background(), time.Until(deadline))
	}
}

// commandInFlight reports whether a command is running here and owns
// the output stream.
func (r *ptyRunner) commandInFlight() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.inFlight
}

// enqueue appends a command line to the queue of commands waiting for
// the shell to come back to its prompt.
func (r *ptyRunner) enqueue(cmd string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending = append(r.pending, cmd)
}

// dequeue pops the oldest queued command, if any. Callers deliver it
// only while holding the command lock, so queued lines and live typing
// stay ordered.
func (r *ptyRunner) dequeue() (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.pending) == 0 {
		return "", false
	}
	cmd := r.pending[0]
	r.pending = r.pending[1:]
	return cmd, true
}

// pushFront returns a command to the head of the queue: a delivery that
// found the shell busy again must not reorder the lines behind it.
func (r *ptyRunner) pushFront(cmd string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending = append([]string{cmd}, r.pending...)
}

// takesInputNow reports whether the session's foreground is in a state
// that reads what is typed at this moment: a full-screen program, a job
// blocked reading the terminal where the kernel can say so (Linux), the
// shell's own process group blocking in a builtin read (a plain read
// keeps the tty echoing, so only the process table tells it from a
// silent command), or - everywhere the termios is observable - a
// foreground that turned echo off, the mark of a line editor, REPL or
// hidden reader owning the input. A command that is merely running - a
// build, a sleep - reads nothing.
func takesInputNow(s ptyTerminal) bool {
	if s.AltScreen() {
		return true
	}
	if act := s.SampleJob(); act.Observed && act.WchanReadable {
		return waitingForInput(s, act)
	}
	if s.ForegroundIsShell() {
		return true
	}
	switch s.SecretRead() {
	case term.SecretReadYes, term.SecretReadRaw:
		// Echo off while a command holds the session: a line editor or
		// reader is taking input.
		return true
	case term.SecretReadNo:
		// Echo on: the tty sits in the shell's ordinary discipline and
		// nothing is reading - text typed now would wait, unwatched.
		return false
	default:
		// The termios is not observable (Windows): nothing can be
		// concluded from the terminal itself, so typing falls through
		// to the pre-queue behavior rather than swallowing input an
		// interactive program may be waiting for.
		return true
	}
}

// startShell launches the session's shell. It is a variable so a test can
// hold an open in flight, or fail it, without a real shell.
var startShell = term.StartShell

// ensureSessionLocked opens (or reopens after a shell exit) the
// terminal session. Callers must hold r.mu.
func (r *ptyRunner) ensureSessionLocked(ctx context.Context) (ptyTerminal, error) {
	if r.session != nil && r.session.Alive() {
		return r.session, nil
	}
	// The previous shell died (exit, crash): record its verdict - the
	// output it printed unobserved and its exit status - before the
	// buffer goes away, give restarts a small delay so a runaway loop
	// cannot spin, and remember that it happened - the caller is about
	// to run in a shell that has none of the state the last one had.
	if r.session != nil {
		r.captureExitLocked()
		r.running = false
		r.lastCwd = ""
		// The replacement shell opens in the session directory again, so
		// that is what the model should be told about next -- and only if
		// something moves away from it.
		r.announcedCwd = r.cwd
		r.clearStuckLocked()
		if time.Since(r.startedAt) < ptyRestartDelay {
			time.Sleep(ptyRestartDelay)
		}
	}
	dialect := dialectFor(r.shell)
	var launch shellLaunch
	native := false
	if !r.typedSetup {
		launch, native = launchFor(r.shell, dialect)
	}
	promptStateEnv, err := r.openPromptState()
	if err != nil {
		return nil, err
	}
	launch.env = append(slices.Clone(launch.env), promptStateEnv)
	s, err := startShell(r.shell, r.cwd, launch.args, append(slices.Clone(ptySessionEnv), launch.env...)...)
	if err != nil {
		return nil, err
	}
	r.session = s
	r.reflectSessionLocked()
	r.startedAt = time.Now()
	r.lastScreen = ""
	r.settled = false
	r.dialect = dialect
	r.sentinel = newSentinel(dialect)
	if native && s.WaitForAny(ctx, []term.Pattern{ptyPromptRe}, ptyStartupWait) == 0 {
		// The shell ran the setup from its own rc file (see launchFor):
		// its first prompt is the marker, and startup is over. The same
		// rc file turned the line editor off, so no mode tail follows.
		r.promptRe = ptyPromptRe
		r.promptTail = false
		s.Drain()
	} else {
		r.promptRe = r.setupSessionLocked(ctx, s, dialect)
	}
	return s, nil
}

// setupSessionLocked sandboxes a fresh shell's history, strips its
// aliases and installs the prompt marker, and returns the pattern that
// recognises the shell's prompt from then on. Callers must hold r.mu.
//
// The setup lines are typed ahead, the moment the shell exists, rather
// than after its startup output has gone quiet: the tty holds them until
// the shell first reads, and the shell runs them in order - so the
// history switch lands before the setup line is accepted and cannot
// record it - and the fence behind them prints only once both have run.
// Its marker coming back is the event that ends startup: a shell is
// ready in the time its rc files take, not after a fixed silence that
// cost every session the better part of two seconds.
//
// This is the path for shells with no startup hook to hand the setup
// (see launchFor), and for one whose hook did not produce the marker.
// A shell whose startup ate the typeahead (an rc file that reads the
// terminal, a line editor that discards input typed before it started)
// never answers the fence; it is set up the slow way instead, once its
// startup output has gone quiet. If the prompt marker never arrives - an
// exotic shell, a prompt framework that reinstalls its own PS1 - the
// bracketed-paste heuristic stands in rather than leaving every command
// waiting for a marker that will never come.
func (r *ptyRunner) setupSessionLocked(ctx context.Context, s ptyTerminal, dialect shellDialect) *regexp.Regexp {
	lines := make([]string, 0, 4)
	if dialect.historyOffCmd != "" {
		lines = append(lines, dialect.historyOffCmd)
	}
	lines = append(lines, dialect.setupLines()...)
	lines = append(lines, r.sentinel.begin)
	setup := func() bool {
		for _, line := range lines {
			if err := s.Send([]byte(line + term.Enter)); err != nil {
				return false
			}
		}
		return s.WaitForAny(ctx, []term.Pattern{r.sentinel.beginRe}, ptyStartupWait) == 0
	}
	ready := setup()
	if !ready && s.Alive() && ctx.Err() == nil {
		slog.Warn("Terminal session ignored typed-ahead setup; retrying after startup output")
		_ = s.WaitForQuiet(ctx, ptyStartupQuiet, ptyStartupWait)
		s.Drain()
		ready = setup()
	}
	promptRe := ptyPasteRe
	if ready && s.WaitForAny(ctx, []term.Pattern{ptyPromptRe}, ptyStartupWait) == 0 {
		promptRe = ptyPromptRe
	} else {
		slog.Warn("Terminal session prompt marker not seen; using fallback prompt detection")
	}
	r.takePromptTail(ctx, s)
	return promptRe
}

// takePromptTail drains a fresh session up to and including its first
// prompt, and learns whether the shell's prompts carry a mode tail. The
// tail - bracketed-paste enable and friends - trails the marker by a
// write or two; it is taken with the prompt so the first command starts
// from a clean buffer. Callers must hold r.mu.
func (r *ptyRunner) takePromptTail(ctx context.Context, s ptyTerminal) {
	m, _ := s.WaitForAnyOrQuiet(ctx, []term.Pattern{ptyPasteRe}, ptyFenceQuietMs*time.Millisecond, ptyFenceSettle)
	r.promptTail = m == 0
	s.Drain()
}

// captureExitLocked records a dead session's verdict before its shell
// is replaced: the output it printed since the last call drained it,
// and the shell process's own exit status once the process has been
// waited on (it lags the session's exit by a moment at most). The old
// session is closed here: its verdict is drained, and nothing else
// closes a session a restart replaced. Callers must hold r.mu.
func (r *ptyRunner) captureExitLocked() {
	old := r.session
	raw := string(old.Drain())
	// The wait result lands within moments of the exit the caller has
	// just observed; a bounded pause keeps the common case from
	// reporting a death it could not explain.
	var code int
	var known bool
	for range 25 {
		if code, known = old.ExitStatus(); known {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	old.Close()

	mark := r.sentinel
	v := &shellExit{Output: r.cleanWith(mark, raw, nil)}
	if known {
		if code >= 0 {
			v.Code = &code
		} else {
			v.Reason = "killed by a signal"
		}
	}
	if have := r.exitVerdict; have != nil {
		// A verdict captured by an earlier call whose restart failed is
		// still undelivered: keep whichever side of the two captures
		// knows more.
		if v.Code != nil {
			have.Code, have.Reason = v.Code, ""
		}
		if have.Output == "" {
			have.Output = v.Output
		}
		return
	}
	r.exitVerdict = v
}

// attachShellExit hands the verdict captured when this call restarted a
// dead shell to the result about to be reported, clearing it: exactly
// one call delivers a shell's verdict. A call that errored out - a
// restart that failed, a caller gone - leaves the verdict pending for
// the next one.
func (r *ptyRunner) attachShellExit(res *PTYResult) {
	r.mu.Lock()
	v := r.exitVerdict
	r.exitVerdict = nil
	r.mu.Unlock()
	if v != nil {
		res.ShellExit = v
	}
}

// fence clears the session down to a known point before a command is
// sent: it prints a marker of its own, waits for it to come back,
// swallows the prompt that follows it, and drains everything up to
// there. Whatever was in the buffer - the tail of the previous call's
// output, the prompt its sentinel left behind - belongs to a call that
// has already reported, so a command sent after the fence can only see
// bytes it caused itself.
//
// A session that does not answer the fence has something running in
// it. Nothing is drained in that case and the command goes out anyway,
// exactly as it did before the fence existed; clean drops the marker if
// it surfaces later.
func (r *ptyRunner) fence(ctx context.Context, s ptyTerminal) {
	var mark sentinel
	var promptRe *regexp.Regexp
	var tail bool
	r.setState(func() { mark, promptRe, tail = r.sentinel, r.promptRe, r.promptTail })
	if mark.beginRe == nil || promptRe == nil {
		return
	}
	if err := r.send(s, []byte(mark.begin+term.Enter)); err != nil {
		return
	}
	if s.WaitForAny(ctx, []term.Pattern{mark.beginRe}, ptyFenceWait) != 0 {
		return
	}
	// Taking the prompt that follows the fence is the point of waiting
	// here: left in the buffer, it is exactly what the next wait would
	// read as the command it is about to send having already finished.
	_ = s.WaitForAny(ctx, []term.Pattern{promptRe}, ptyFenceSettle)
	// A line editor's prompt does not end at its marker: the mode tail -
	// the bracketed-paste enable included - trails it by a write or two.
	// Wait for that too (or a short quiet spell, should it not come) so
	// the paste tracking the next command's delivery depends on has
	// settled before the drain. A shell whose prompts have no tail is
	// done at the marker.
	if tail {
		_, _ = s.WaitForAnyOrQuiet(ctx, []term.Pattern{ptyPasteRe}, ptyFenceQuietMs*time.Millisecond, ptyFenceSettle)
	}
	s.Drain()
}

// settleAfterPrompt consumes what follows a prompt marker - a line editor's
// mode tail, the bracketed-paste enable included - and reports whether the
// session was left at a known point: the tail arrived, or nothing was
// written for the quiet window. A prompt whose tail is still on the way is
// not a settled session, and the next command has to fence rather than take
// those bytes for its own output.
func (r *ptyRunner) settleAfterPrompt(ctx context.Context, s ptyTerminal) bool {
	var tail bool
	r.setState(func() { tail = r.promptTail })
	if !tail {
		// A shell whose prompts have no mode tail is done at the marker.
		return true
	}
	matched, quiet := s.WaitForAnyOrQuiet(ctx, []term.Pattern{ptyPasteRe}, ptyFenceQuietMs*time.Millisecond, ptyFenceSettle)
	return matched >= 0 || quiet
}

// Reset kills the session's shell and opens a fresh one in its place.
// It is the way out of a terminal that cannot be talked down - a
// process ignoring ctrl-c, a shell left in a mode nothing answers in -
// and it deliberately does not wait for the command lock: the call
// stuck on that lock is the thing being rescued. Everything the old
// shell held (cd, exported variables, activated environments, the sudo
// credential) is gone with it.
func (r *ptyRunner) Reset(ctx context.Context) (PTYResult, error) {
	r.mu.Lock()
	old := r.session
	r.session = nil
	r.reflectSessionLocked()
	r.inFlight = false
	r.running = false
	r.lastEcho = nil
	r.lastScreen = ""
	r.lastCwd = ""
	r.announcedCwd = r.cwd
	r.clearStuckLocked()
	// Lines queued behind the old shell's command were meant for that
	// shell's state; a fresh one would run them against nothing. They
	// are dropped, and counted, because the queue promised they would
	// run and the result that breaks that promise has to say so.
	dropped := len(r.pending)
	r.pending = nil
	r.mu.Unlock()

	if old != nil {
		old.Close()
	}
	if _, err := r.terminal(ctx); err != nil {
		return PTYResult{QueuedDropped: dropped}, err
	}
	// The run that was in flight against the old shell unwinds once its
	// session closes and writes its own verdict into the runner on the
	// way out; clear that behind it so the fresh shell does not start
	// out looking busy.
	r.setState(func() {
		r.inFlight = false
		r.running = false
	})
	return PTYResult{QueuedDropped: dropped}, nil
}

// Type is the one way into the terminal: it writes what a person would
// type and waits for the terminal to reach a state worth reporting.
// What the text means is decided by the session's state, not by the
// caller. With the shell at its prompt it is a command line - Enter is
// implied, and the completion sentinel recovers its exit code and
// working directory. With a program running it goes to that program -
// an answer, keystrokes, a block of lines for a REPL - and the call
// waits for whatever that leads to: the program finishing (exit code),
// asking again (waiting), redrawing (screen), or going idle. Typing at a
// command another call is still waiting on answers that call's question
// without queuing behind it or taking its output.
func (r *ptyRunner) Type(ctx context.Context, text string, waitSeconds int) (PTYResult, error) {
	res, err := r.typeSession(ctx, text, waitSeconds)
	if err == nil {
		r.attachShellExit(&res)
	}
	return res, err
}

func (r *ptyRunner) typeSession(ctx context.Context, text string, waitSeconds int) (res PTYResult, err error) {
	s, err := r.terminal(ctx)
	if err != nil {
		return PTYResult{}, err
	}
	if r.commandInFlight() {
		return r.typeWhileBusy(ctx, s, text)
	}

	// One waiter at a time on a session; a call typing while this one
	// waits takes the path above, not this lock.
	r.cmdMu.Lock()
	defer r.cmdMu.Unlock()

	defer r.setState(func() {
		r.inFlight = false
		// Remember whether this session still has something in it, so
		// the next text goes to it and the next poll waits for it.
		r.running = (res.Running || res.AltScreen) && s.Alive()
	})
	if r.shellIdle(s) {
		// Commands queued while a busy command held the session run
		// first, in the order they were typed, and this call's own text
		// runs after them - all in this call. Only when one of them does
		// not finish does the text join the tail of the queue.
		ran, err := r.runQueuedLocked(ctx, s, waitSeconds)
		if err != nil {
			r.enqueue(text)
			return joinResults(ran...), err
		}
		if n := len(ran); n > 0 && (ran[n-1].Running || ran[n-1].AltScreen || ctx.Err() != nil) {
			r.enqueue(text)
			res = joinResults(ran...)
			res.Queued = true
			res.QueuedCount = r.queueDepth()
			return res, nil
		}
		final, err := r.runCommand(ctx, s, text, waitSeconds)
		if err != nil {
			return final, err
		}
		return joinResults(append(ran, final)...), nil
	}
	if !containsKeyBytes(text) && !takesInputNow(s) {
		// The foreground claims to read nothing. Type the line anyway
		// and check shortly: a plain read (echo on) consumes instantly,
		// so a still-pending line after the window is recalled with the
		// tty's kill character and queued for the next prompt instead -
		// where it would otherwise have run unwatched.
		if res, typed := r.typeOrRecall(ctx, s, text, waitSeconds); typed {
			return res, nil
		}
		r.enqueue(text)
		return PTYResult{Queued: true, QueuedCount: r.queueDepth(), Running: s.Alive()}, nil
	}
	return r.driveProgram(ctx, s, text, waitSeconds)
}

// runCommand types a command line at the shell's prompt and waits for
// it, driven by events rather than a fixed timer: the shell's prompt
// returning (the command finished), a credential prompt (answered
// masked along the way), a full-screen takeover, output going quiet
// while the foreground job is blocked reading the terminal (the command
// stopped to ask something), or the wait budget running out.
func (r *ptyRunner) runCommand(ctx context.Context, s ptyTerminal, text string, waitSeconds int) (PTYResult, error) {
	// Start this command from a known point: everything the previous
	// call left behind is drained first, so nothing it printed can end
	// up in this call's output and its prompt cannot be mistaken for
	// this command finishing. A session the last command left settled
	// at its prompt, with nothing arrived since, is at that point
	// already, and the fence's round trip - a whole prompt, precmd hooks
	// and all - is skipped.
	if !r.takeSettled(s) {
		r.fence(ctx, s)
	} else {
		// The session was left at a known point, but bytes can arrive
		// after that point was observed - a prompt tail on a slow write,
		// a hook's own message - and anything in the buffer now belongs
		// to no command of this call. Taking it out before the line is
		// typed is what keeps it from being read as this command's
		// completion, which would report an empty result for a command
		// that had not run yet.
		s.Drain()
	}
	// The prompt this command starts from is the baseline its
	// completion is read back against (see markPromptSeq).
	r.markPromptSeq()

	// Enter is implied: at a prompt, a line nobody presses Enter on
	// does nothing. Input that already ends in a keystroke is typed as
	// it is.
	var echo []string
	if !containsKeyBytes(text) {
		echo = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	} else if !endsKeyed(text) {
		text += "\n"
	}
	r.setState(func() {
		r.lastEcho = echo
		r.inFlight = true
		r.running = false
	})

	var err error
	if echo != nil {
		// The delivery decides what its echo is: a block no single line
		// can carry is sourced from a file, and the one line typed is
		// the path, not the command the model wrote.
		echo, err = r.pasteCommand(s, text)
	} else {
		err = r.typeInput(s, text)
	}
	if err != nil {
		return PTYResult{}, err
	}
	return r.awaitCompletion(ctx, s, echo, waitSeconds)
}

// noteWaiting records one more result that found the session's
// foreground blocked on input, and returns the run of consecutive such
// results with the age of the run. Callers that report any other
// outcome call clearWaiting.
func (r *ptyRunner) noteWaiting() (int, time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.waiting.note()
}

// noteRunningIdle records one more result that reported a command
// still holding the terminal with nothing new to show, and returns the
// run of consecutive such results with the age of the run. Output,
// completion or a question - anything the caller could report instead -
// calls clearRunningIdle.
func (r *ptyRunner) noteRunningIdle() (int, time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.runningIdle.note()
}

// clearWaiting ends a run of waiting verdicts alone: the result that
// calls it reported the foreground doing something other than blocking
// on input, while a command still holding the terminal keeps its own
// count going.
func (r *ptyRunner) clearWaiting() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waiting.clear()
}

// clearStuck ends both stuck-verdict runs at once - something
// happened: a command finished, a screen was rendered, output arrived -
// so the next wait or silence, should there be one, starts counting
// from itself.
func (r *ptyRunner) clearStuck() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.clearStuckLocked()
}

// clearRunningIdle ends a run of running-but-silent verdicts for a
// result that showed the caller something: output, an exit code, a
// question - the command's state changed, so the next silent verdict
// counts from itself.
func (r *ptyRunner) clearRunningIdle() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.runningIdle.clear()
}

// clearStuckLocked ends both stuck-verdict runs at once - the
// shell-replacement paths, which reset every other piece of
// per-session state in the same critical section, and every result
// that carried the model an event. Callers hold the state lock.
func (r *ptyRunner) clearStuckLocked() {
	r.waiting.clear()
	r.runningIdle.clear()
}

// queueDepth is how many command lines are waiting for the session's
// current command to finish.
func (r *ptyRunner) queueDepth() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.pending)
}

// takeSettled reports whether the session is still exactly where the
// last command's result left it (see ptyRunner.settled), and clears the
// mark: whatever the caller does next moves the session on.
func (r *ptyRunner) takeSettled(s ptyTerminal) bool {
	r.mu.Lock()
	settled := r.settled
	r.settled = false
	r.mu.Unlock()
	return settled && s.PendingLen() == 0 && !s.AltScreen()
}

// driveProgram types into the program the session has running and
// waits for what follows, on the same events as a command: the shell's
// prompt marker when the program quit on the keystroke (its exit code
// is recovered), output going quiet when it has redrawn (its screen) or
// stopped to ask (waiting), or the budget running out. Nothing here
// guesses how long a program takes to quit: the shell says when it has.
func (r *ptyRunner) driveProgram(ctx context.Context, s ptyTerminal, text string, waitSeconds int) (PTYResult, error) {
	var echo []string
	if !containsKeyBytes(text) {
		// Echo stripping is for typed lines. Keystroke sequences leave
		// no line to strip, and a guess would eat real output.
		echo = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	}
	r.setState(func() {
		r.lastEcho = echo
		r.inFlight = true
	})
	if err := r.typeInput(s, text); err != nil {
		return PTYResult{}, err
	}
	// The program may quit on this keystroke and hand the shell its
	// prompt back; mark where the count stands so that prompt reads as
	// the finish line it is.
	r.markPromptSeq()
	// The program may have finished on the keystroke before this wait
	// begins; its prompt can already be sitting in the undrained output.
	s.RescanFromStart()
	return r.awaitCompletion(ctx, s, echo, waitSeconds)
}

const (
	// ptyConsumeWindow is how long typeOrRecall gives a foreground to
	// consume a typed line before its input is flushed.
	ptyConsumeWindow = 600 * time.Millisecond
	// ptyConsumePoll paces the consumption check.
	ptyConsumePoll = 40 * time.Millisecond
)

// typeOrRecall types a single command line at a session whose foreground
// looks like it reads nothing, and decides by observation: the tty's
// input queue either drains (a plain read - echo stays on, so no tty
// state gave it away - consumed the line) and the call waits for the
// command like any other, or the line is still pending, is recalled
// with the kill character before anything can run it, and the caller
// queues it instead. Returns (result, true) when the line stayed typed.
func (r *ptyRunner) typeOrRecall(ctx context.Context, s ptyTerminal, text string, waitSeconds int) (PTYResult, bool) {
	if strings.Contains(text, "\n") {
		// Recall only works on the canonical line buffer; multi-line
		// input queues without tempting fate.
		return PTYResult{}, false
	}
	line := strings.TrimSuffix(text, "\n")

	r.setState(func() {
		r.lastEcho = []string{line}
		r.inFlight = true
	})
	if err := r.send(s, []byte(line+"\n")); err != nil {
		r.setState(func() { r.inFlight = false })
		return PTYResult{}, false
	}

	deadline := time.Now().Add(ptyConsumeWindow)
	for s.PendingInput() > 0 && time.Now().Before(deadline) && ctx.Err() == nil {
		time.Sleep(ptyConsumePoll)
	}
	if s.PendingInput() <= 0 {
		// The line went to a reader after all: its exit is the
		// completion this wait is for, so the count is marked from the
		// prompt before the read began.
		r.markPromptSeq()
		res, err := r.awaitCompletion(ctx, s, []string{line}, waitSeconds)
		return res, err == nil
	}

	// Nobody consumed the line: flush it from the tty input queue
	// before the running command can exit and hand it to the shell
	// unwatched. A newline-terminated line cannot be recalled with the
	// kill character - it is a complete queue entry - so the queue is
	// flushed wholesale.
	s.DiscardPendingInput()
	r.setState(func() { r.inFlight = false })
	return PTYResult{}, false
}

// typeWhileBusy types at a command another call is waiting on - the
// answer to its question - and reports the screen as it stands. That
// call owns the output stream, so nothing is drained here. This path is
// always a keystroke or an answer to whatever is running, so it types
// unconditionally: queueing here would strand the very program the
// model is talking to.
func (r *ptyRunner) typeWhileBusy(ctx context.Context, s ptyTerminal, text string) (PTYResult, error) {
	if !containsKeyBytes(text) {
		r.setState(func() { r.lastEcho = strings.Split(strings.TrimSuffix(text, "\n"), "\n") })
	}
	if err := r.typeInput(s, text); err != nil {
		return PTYResult{}, err
	}
	s.WaitForQuiet(ctx, ptySettleMs*time.Millisecond, 5*time.Second)
	return r.collectBusy(ctx, s, true), nil
}

// awaitCompletion is the event loop behind Type (and behind a poll that
// picks up a command left running). It returns as soon as the terminal
// reaches a state worth the caller's attention:
//
//   - the shell's prompt marker: the command finished, and
//     collectResult recovers its exit code and working directory;
//   - a credential prompt, seen either as prompt-shaped text (confirmed
//     against the terminal's input discipline) or as a foreground job
//     blocked in a hidden-line read: answered through the question
//     service, with the user's think time added to the budget;
//   - a full-screen program taking the terminal: its rendered screen;
//   - output quiet for ptyQuietMs while the foreground job is blocked
//     reading the terminal: the command is waiting for input (Waiting);
//   - the wait budget running out: output so far, Running set.
//
// A command that keeps producing output is making progress, not stuck:
// each time the budget expires while output was still arriving recently,
// it is leased forward, up to ptyMaxWait in total. That keeps a streaming
// build inside one call instead of bouncing the agent into re-polling
// it, while a command that has gone genuinely idle still returns on
// schedule.
//
// In stream mode - a poll picking up a command left running - a quiet
// moment with new output pending hands that output back as a chunk
// instead of holding the call for the command's whole life: the next
// poll streams the next chunk, and completion still lands as the exit
// code.
func (r *ptyRunner) awaitCompletion(ctx context.Context, s ptyTerminal, echo []string, waitSeconds int) (PTYResult, error) {
	s.ResetWaitSample()
	pats := []term.Pattern{r.promptRe, credPromptScan, ptyAltScreenRe}
	budget := time.Duration(waitSeconds) * time.Second
	// Output within the lease window counts as progress; the window is
	// capped by the budget so a short-budget call still returns on time
	// behind a fast echo rather than leasing forever.
	lease := min(3*time.Second, budget/2)
	deadline := time.Now().Add(budget)
	hardDeadline := time.Now().Add(ptyMaxWait)
	// Output alone leases the wait forward only this far; see
	// ptyStreamingWaitFactor.
	streamingDeadline := time.Now().Add(max(ptyStreamingWaitFactor*budget, ptyStreamingWaitMin))
	// asked records that a masked credential prompt was already answered
	// in this wait; the next one means the reader refused the answer, and
	// the user is told so. answeredLen is how much undrained output there
	// was when that answer went out, so anything past it is the reader
	// responding rather than the same prompt still standing.
	asked := false
	answeredLen := 0

	for {
		if ctx.Err() != nil {
			// The caller gave up (the user interrupted the turn). Stop
			// the command rather than leaving it running into the next
			// call's output.
			return r.interrupt(s), nil //nolint:nilerr // an interrupt is a result, not a failure
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			break
		}

		matched, quiet := s.WaitForAnyOrQuiet(ctx, pats, ptyQuietMs*time.Millisecond, remaining)
		if quiet {
			// The tail of a finishing command is its prompt; let that
			// land before reading anything into the silence.
			if m := s.WaitForAny(ctx, pats, ptySettleForPromptMs*time.Millisecond); m >= 0 {
				matched = m
			} else if s.AltScreen() {
				// A full-screen program gone quiet is showing its
				// screen, whatever its processes are blocked in; the
				// raw stream is a redraw log and says nothing.
				s.Drain()
				return r.screenResult(s), nil
			} else if r.promptPastSent() {
				// The shell reports a prompt newer than the one this
				// command began at: it finished while nothing was
				// watching the wire. The sentinel still reads its
				// own exit code - nothing else has run since - so
				// collect the completion rather than describing a
				// program that no longer exists.
				return r.collectResult(ctx, s)
			} else if act := s.SampleJob(); waitingForInput(s, act) {
				if r.credentialRead(s) {
					if asked && s.PendingLen() <= answeredLen {
						// A hidden-line read with nothing back from the
						// reader since the last answer: the line is on
						// the wire but the reader has not been
						// scheduled to consume it, so the terminal
						// still looks exactly as it did when it asked.
						// A second dialog here would ask for the same
						// password again and call the first attempt
						// rejected; wait for the reader to say
						// something instead.
						if !s.WaitForOutput(ctx, time.Until(deadline)) {
							break // the silence outlasted the budget
						}
						continue
					}
					// The foreground job is blocked reading the terminal
					// with echo off: a reader asking for a credential,
					// whatever language its prompt was printed in (or
					// whether it printed one at all). Answer it masked
					// rather than reporting it as a question the model
					// could answer in the clear.
					mark, err := r.answerCredentialPrompt(ctx, s, asked)
					if err != nil {
						return PTYResult{}, err
					}
					asked, answeredLen = true, mark
					// User think time is not the command's budget.
					deadline = deadline.Add(2 * time.Minute)
					continue
				}
				if !act.WchanReadable && s.IdleFor() < ptyBlindQuietMs*time.Millisecond {
					// Where the job sleeps cannot be seen - a setuid
					// program, whose wait point the kernel hides from
					// this user. Asleep and silent, it could be a
					// credential reader in PAM's fail delay as easily as
					// a program waiting to be answered; the first will
					// speak again within a few seconds, so hold the
					// verdict until the silence outlasts that.
					if s.WaitForOutput(ctx, min(ptyBlindQuietMs*time.Millisecond-s.IdleFor(), time.Until(deadline))) ||
						time.Now().Before(deadline) {
						continue
					}
					break
				}
				// The foreground job is blocked reading the terminal:
				// the command has asked its question and gone quiet.
				streak, waited := r.noteWaiting()
				r.clearRunningIdle()
				return PTYResult{
					Output:      r.clean(string(s.Drain()), echo),
					Running:     true,
					Waiting:     true,
					WaitStreak:  streak,
					WaitSeconds: int(waited / time.Second),
					// Typed input still standing in the tty queue is the
					// wedge's own signature: a genuine reader would have
					// taken it.
					InputPending: s.PendingInput(),
				}, nil
			} else if !s.WaitForOutput(ctx, time.Until(deadline)) {
				break // the silence outlasted the budget
			} else {
				continue // it spoke again; look for the prompt in that
			}
		}
		if matched < 0 {
			// The budget ran out (or the session exited). A command that
			// is still burning CPU or growing its memory is working, not
			// stuck: lease it another budget's worth of patience, bounded
			// by the hard ceiling, rather than reporting it mid-build. A
			// command that only keeps speaking gets the same lease for a
			// while - a slow but steady script - and is then reported
			// running: past that point it is a server or a watcher, and
			// the caller wants its session back more than its next line.
			if s.Alive() && time.Now().Before(hardDeadline) &&
				(jobWorking(s.SampleJob()) || (s.IdleFor() < lease && time.Now().Before(streamingDeadline))) {
				deadline = time.Now().Add(budget)
				continue
			}
			break
		}
		switch matched {
		case 1: // credential-shaped prompt text
			if s.AltScreen() {
				// A full-screen program's redraw log is not a prompt
				// to answer blind: the word is a label on its screen.
				continue
			}
			if r.credPromptIsEcho(s, echo) {
				// The terminal echoing the command line back, not a
				// program asking anything: the command's own text says
				// "password:", or prints the rejection a reader would.
				// The scan has consumed the match, so a prompt that
				// arrives after the echo is still seen.
				continue
			}
			// Text is only a hint; the input discipline decides. A real
			// credential reader has turned echo off by the time its
			// prompt is on the wire (sudo, su and ssh all do that
			// first), but give a slower one a moment to flip the bit
			// before dismissing the hint.
			if !r.confirmCredentialPrompt(s, ptyEchoSettleMs*time.Millisecond) {
				// Echo is on, or the shell is back at its prompt:
				// ordinary output that happens to look like a prompt.
				// The scan has consumed the match, so waiting on cannot
				// loop here.
				continue
			}
			mark, err := r.answerCredentialPrompt(ctx, s, asked)
			if err != nil {
				return PTYResult{}, err
			}
			asked, answeredLen = true, mark
			// User think time is not the command's budget.
			deadline = deadline.Add(2 * time.Minute)
			continue
		case 2: // a full-screen program took the terminal
			// Give it a moment to paint, then confirm it is still
			// there: a command that flashes the alternate screen and
			// exits (a pager with a short file) is not an app to drive.
			_ = s.WaitForQuiet(ctx, ptyAltSettleMs*time.Millisecond, time.Second)
			if !s.AltScreen() {
				continue
			}
			s.Drain()
			return r.screenResult(s), nil
		case 0: // prompt returned: command finished
			if s.AltScreen() {
				// A full-screen program that enabled bracketed paste
				// under the fallback heuristic; it is running, not done.
				continue
			}
			return r.collectResult(ctx, s)
		}
	}

	if ctx.Err() != nil {
		return r.interrupt(s), nil //nolint:nilerr // an interrupt is a result, not a failure
	}
	if s.AltScreen() {
		s.Drain()
		r.clearStuck()
		return r.screenResult(s), nil
	}
	if r.promptPastSent() {
		// The budget ran out on a command the shell says has already
		// finished: the marker on the wire was missed somewhere, and the
		// result this call owes is the completion, not a verdict about a
		// program that is not there.
		return r.collectResult(ctx, s)
	}
	r.clearWaiting()
	// Nothing arrived with the budget gone. Output would have been
	// progress - something to show for the wait - and is reported as
	// such; silence makes this one more identical no-event verdict in a
	// row, which the streak counts and the header escalates.
	if out := r.clean(string(s.Drain()), echo); out != "" {
		r.clearRunningIdle()
		return PTYResult{Output: out, Running: s.Alive()}, nil
	}
	streak, waited := r.noteRunningIdle()
	return PTYResult{
		Running:    s.Alive(),
		RunStreak:  streak,
		RunSeconds: int(waited / time.Second),
	}, nil
}

// jobWorking reports measurable progress in the foreground job: CPU
// burned or memory grown since the last sample. Output streaming is the
// other progress signal (IdleFor); this one catches the command that
// works in silence - a compiler phase, a memory-heavy sort - and keeps
// its wait alive instead of cutting it off at an arbitrary deadline.
func jobWorking(a term.JobActivity) bool {
	return a.CPUDelta > ptyActiveCPUTicks || a.RSSDeltaKB > ptyActiveRSSKB
}

// waitingForInput reports the "the command stopped and is waiting to be
// answered" state: a foreground job exists, every one of its processes
// is asleep, it consumed no CPU and grew no memory since the last
// sample, and it is parked in a terminal read. Where the kernel shows
// wait points (Linux) that last part is read off the job. Where it does
// not - a setuid program hiding its state, or a platform sampled
// through ps - the terminal's own discipline decides: echo turned off
// is a reader taking a line, and the shell itself in the foreground is
// a builtin read; a sleeping job with echo on is a command that is
// merely idle, and typing at it would only queue in its tty.
func waitingForInput(s ptyTerminal, a term.JobActivity) bool {
	if !a.Observed || !a.Asleep || jobWorking(a) {
		return false
	}
	if a.WchanReadable {
		// The kernel says where the job sleeps but not always on what: a
		// line editor - readline in a nested shell, a REPL - waits in
		// select or poll on the terminal, which is not counted as a
		// terminal read because a server idling in one looks the same.
		// The termios tells them apart: a line editor has taken the
		// terminal out of line mode to read keys itself. Without this,
		// every call to a REPL sat out its whole wait budget.
		return a.InputWait || s.SecretRead() == term.SecretReadRaw
	}
	if s.ForegroundIsShell() {
		return true
	}
	switch s.SecretRead() {
	case term.SecretReadYes, term.SecretReadRaw:
		return true
	default:
		return false
	}
}

// Thresholds for reading a JobActivity sample as progress. A handful of
// CPU ticks is process startup noise, and resident sets wobble by a few
// hundred KB on their own; anything past that is real work.
const (
	ptyActiveCPUTicks = 4
	ptyActiveRSSKB    = 512
)

// echoedLine reports whether a line is the terminal echoing back what
// was sent: the text itself, or a prompt followed by it. The prompt has
// to end in whitespace, so a line of real output that merely ends with
// the same text ("got:hello" after sending "hello") is kept.
func echoedLine(line, echo string) bool {
	if line == echo {
		return true
	}
	prefix, ok := strings.CutSuffix(line, echo)
	return ok && prefix != "" && strings.HasSuffix(prefix, " ")
}

// echoDebris reports whether a line is the terminal echoing back what
// was sent, including the case the simple forms miss: a line editor
// redisplay. zle echoes each character as it arrives and then, once the
// whole line is in, redraws it (syntax highlighting, autosuggestions) by
// rewinding the cursor and reprinting - or, for parts that are already
// on screen, skipping forward. Stripped of escape sequences that leaves
// the command concatenated after itself on one line, whole or in
// fragments: "echo helloecho", "which; echo ...". Such a line matches
// when it starts with a prefix of the command, is short enough to be at
// most two copies of it, and can be consumed entirely as chunks that
// each appear in the command in order.
func echoDebris(line, echo string) bool {
	if echo == "" {
		return false
	}
	if echoedLine(line, echo) {
		return true
	}
	if len(line) > 2*len(echo)+8 {
		return false
	}
	consumed, ok := consumeEchoChunks(line, echo)
	return ok && consumed >= len(echo)
}

// consumeEchoChunks greedily consumes line as consecutive chunks that
// each appear in echo, requiring the first chunk to be a prefix of echo
// and every later chunk a substantive run. It reports how many bytes
// were consumed and whether the whole line was.
func consumeEchoChunks(line, echo string) (int, bool) {
	consumed := 0
	first := true
	for consumed < len(line) {
		best := 0
		for end := len(line); end > consumed; end-- {
			chunk := line[consumed:end]
			if !strings.Contains(echo, chunk) {
				continue
			}
			if first && !strings.HasPrefix(echo, chunk) {
				continue
			}
			best = len(chunk)
			break
		}
		if best == 0 {
			return consumed, false
		}
		if best < minChunkLen && !first {
			// A redraw reprints substantive runs; a one-byte fragment
			// found somewhere in the echo is coincidence, not a chunk.
			// Letting one through matches near-identical lines against
			// the wrong echo entry ("line 011" against "line 010"),
			// which stalls the echo scan and leaks every line after it.
			return consumed, false
		}
		consumed += best
		first = false
	}
	return consumed, true
}

// minChunkLen is how long a non-leading chunk must be to count as a
// redraw fragment.
const minChunkLen = 4

// promptPartialRe matches the residue of zsh's PROMPT_SP partial-line
// marker: the shell prints a highlighted % (or # for root) followed by a
// space fill to the end of the line, then erases it - a scheme to keep
// the next prompt off a half-finished line. Once escape sequences are
// stripped the erase is gone and the marker survives as
// "partial-output%" plus a run of spaces. The fill is nearly the
// terminal width, so a dozen-odd spaces only ever mean the marker; real
// output padded that far past a % or # is unheard of.
var promptPartialRe = regexp.MustCompile(`^(.*?)[%#] {12,}$`)

// renderLines reduces each line of raw terminal output to the text a
// terminal would show on it, dropping escape sequences. A line editor
// does not only append: it echoes a character, backspaces over it and
// redraws ("e\becho hi"), and when it recolors a line it walks the
// cursor back over it, reprints part of it and skips forward over the
// rest ("echo hi" 7x\b "echo" ESC[3C). A backspace and a cursor move
// are motions, not erasures, and text written after them overwrites
// what is there; read as erasures, or stripped as noise, the redraw
// leaves "echo" where the screen said "echo hi" - the debris that used
// to survive as the first line of a command's output. Motions within
// the line (backspace, cursor forward/back/column) and line erasure are
// followed; every other sequence is dropped as ansi.Strip would.
func renderLines(s string) string {
	if !strings.ContainsAny(s, "\b\x1b") {
		return ansi.Strip(s)
	}
	lines := strings.Split(s, "\n")
	p := ansi.NewParser()
	for i, line := range lines {
		if strings.ContainsAny(line, "\b\x1b") {
			lines[i] = renderLine(line, p)
		} else {
			lines[i] = ansi.Strip(line)
		}
	}
	return strings.Join(lines, "\n")
}

// renderLine is renderLines for one line: a row of cells, each holding
// one grapheme, and a cursor moving over it. A wide grapheme takes its
// cell and leaves the ones it covers empty.
func renderLine(line string, p *ansi.Parser) string {
	var cells []string
	cur := 0
	put := func(g string, width int) {
		for len(cells) < cur+width {
			cells = append(cells, " ")
		}
		// Writing over half of a wide grapheme leaves the other half
		// blank, as a terminal shows it.
		for k := cur; k > 0 && cells[k] == ""; k-- {
			cells[k-1] = " "
		}
		for k := cur + width; k < len(cells) && cells[k] == ""; k++ {
			cells[k] = " "
		}
		cells[cur] = g
		for k := 1; k < width; k++ {
			cells[cur+k] = ""
		}
		cur += width
	}
	var state byte
	for len(line) > 0 {
		seq, width, n, next := ansi.DecodeSequence(line, state, p)
		state = next
		line = line[n:]
		switch {
		case width > 0:
			put(seq, width)
		case seq == "\b":
			cur = max(cur-1, 0)
		case seq == "\t":
			put("\t", 1)
		case ansi.HasCsiPrefix(seq):
			arg, _ := p.Param(0, 1)
			switch ansi.Cmd(p.Command()).Final() {
			case 'C':
				cur += max(arg, 1)
			case 'D':
				cur = max(cur-max(arg, 1), 0)
			case 'G':
				cur = max(arg, 1) - 1
			case 'K':
				switch mode, _ := p.Param(0, 0); mode {
				case 0:
					cells = cells[:min(cur, len(cells))]
				case 1:
					for k := 0; k <= cur && k < len(cells); k++ {
						cells[k] = " "
					}
				case 2:
					cells = cells[:0]
				}
			}
		}
	}
	return strings.Join(cells, "")
}

// interrupt stops whatever is running with ctrl-c and reports the
// terminal afterwards. The caller's context is already done at this
// point, so the waits here use a fresh short-lived one.
func (r *ptyRunner) interrupt(s ptyTerminal) PTYResult {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(context.Background()), 5*time.Second)
	defer cancel()

	_ = r.send(s, []byte{0x03})
	s.WaitForQuiet(ctx, ptySettleMs*time.Millisecond, 3*time.Second)
	if s.Alive() && !r.shellIdle(s) {
		// The program ignored ctrl-c. Terminate its process group so it
		// does not run on into the next call's output; the shell is
		// left alone, since it is what the next call needs.
		_ = s.KillForeground()
		s.WaitForQuiet(ctx, ptySettleMs*time.Millisecond, 2*time.Second)
	}
	res := r.collect(ctx, s)
	res.Interrupted = true
	return res
}

// screenResult renders the terminal as a screen: what a person would be
// looking at right now. Used whenever a full-screen program owns the
// terminal, where the raw byte stream is a redraw log, not output.
func (r *ptyRunner) screenResult(s ptyTerminal) PTYResult {
	screen := s.Screen()
	// A rendered screen is evidence of life: the stuck-verdict runs, if
	// any were open, belong to waits that have since ended.
	r.clearStuck()
	res := PTYResult{
		Output:    screen,
		AltScreen: true,
		Running:   s.Alive(),
	}
	r.setState(func() {
		if screen == r.lastScreen {
			res.Unchanged = true
			res.Output = ""
		}
		r.lastScreen = screen
	})
	return res
}

// collectResult writes the sentinel now that the shell is at a prompt,
// waits for it, and parses exit code and cwd out of the drained
// output.
func (r *ptyRunner) collectResult(ctx context.Context, s ptyTerminal) (PTYResult, error) {
	if res, ok := r.collectFromPromptState(ctx, s); ok {
		r.clearStuck()
		return res, nil
	}
	var mark sentinel
	var echo []string
	r.setState(func() { mark, echo = r.sentinel, r.lastEcho })

	if err := r.send(s, []byte(mark.cmd+term.Enter)); err != nil {
		return PTYResult{}, err
	}
	if s.WaitForAny(ctx, []term.Pattern{mark.loose}, 10*time.Second) != 0 {
		// Sentinel never printed: something is still holding the
		// terminal after all. Report it as running - with no exit code
		// and no claim that the command finished - so the caller keeps
		// interacting instead of treating this as a clean result.
		if s.AltScreen() {
			s.Drain()
			return r.screenResult(s), nil
		}
		return PTYResult{Output: r.clean(string(s.Drain()), echo), Running: s.Alive()}, nil
	}
	r.clearStuck()

	// Take the prompt that follows the sentinel along with it, so the
	// session is left at a known point and the next command can start
	// without fencing it (see runCommand).
	var promptRe *regexp.Regexp
	r.setState(func() { promptRe = r.promptRe })
	matched := s.WaitForAny(ctx, []term.Pattern{promptRe}, ptyFenceSettle) == 0
	settled := matched && r.settleAfterPrompt(ctx, s)
	cut, exitCode, cwd, found := mark.split(string(s.Drain()))
	res := PTYResult{Output: r.clean(cut, echo)}
	if found {
		res.ExitCode = exitCode
		res.Cwd = cwd
		r.setState(func() {
			r.lastCwd = res.Cwd
			r.settled = settled
		})
	}
	return res, nil
}

// collectFromPromptState reads a finished command's completion from the
// shell's own prompt account instead of typing the sentinel after it.
// The hook wrote the exit code and directory before the prompt marker
// was printed, so once the marker is on the wire the sentinel's round
// trip - one more command line, one more prompt and every precmd hook
// the user's shell runs at it - only says again what the file already
// holds.
//
// It applies to one typed line whose prompt was the very next one the
// shell showed. Lines typed one after another each end at a prompt of
// their own, and only the sentinel, queued behind the last of them,
// waits for them all. A shell with no hook, a prompt marker that could
// not be installed, or an account that reads torn leaves the sentinel
// to do it.
func (r *ptyRunner) collectFromPromptState(ctx context.Context, s ptyTerminal) (PTYResult, bool) {
	var echo []string
	var promptRe *regexp.Regexp
	var sent int
	r.setState(func() { echo, promptRe, sent = r.lastEcho, r.promptRe, r.sentSeq })
	if promptRe != ptyPromptRe || len(echo) != 1 || sent < 0 {
		return PTYResult{}, false
	}
	st, ok := r.readPromptState()
	if !ok || st.seq != sent+1 {
		return PTYResult{}, false
	}
	// The account is written before the prompt is drawn: when the shell
	// was seen to finish through the file alone, its marker may still
	// be on the way. The wait's own match may already have consumed it
	// from the scan, so the pending bytes are looked at first.
	if !promptRe.Match(s.Pending()) && s.WaitForAny(ctx, []term.Pattern{promptRe}, ptyFenceSettle) != 0 {
		return PTYResult{}, false
	}
	// The point the session is left at is only known when the tail that
	// follows the prompt has been observed: bytes still on the way would
	// otherwise be read as the next command's output.
	settled := r.settleAfterPrompt(ctx, s)
	drained := string(s.Drain())
	cut := drained
	if loc := promptRe.FindStringIndex(drained); loc != nil {
		cut = drained[:loc[0]]
	}
	code := st.code
	res := PTYResult{Output: r.clean(cut, echo), ExitCode: &code, Cwd: st.cwd}
	r.setState(func() {
		r.lastCwd = res.Cwd
		r.settled = settled
	})
	return res, true
}

// knownCwd returns the session's working directory as of its last
// completed command, or the empty string when none has completed here
// yet (the caller falls back to the directory the session was opened
// in).
func (r *ptyRunner) knownCwd() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lastCwd
}

// The side-channel file the shell's prompt hook writes to is named in
// the session's environment; the name lives in internal/envvars with
// the rest, and the hook the dialects install reads it by that name.
// See ptyRunner.openPromptState.
// promptState is the shell's own account of where it stands: the
// ordinal of the prompt it is showing, the exit code of the command
// that ended there, and the directory that command left it in. The
// ordinal orders two prompts; the rest is what a completion nobody
// watched would otherwise have lost.
type promptState struct {
	seq  int
	code int
	cwd  string
}

// openPromptState prepares the side channel for a shell this runner is
// about to open: a fresh file per generation, so a replaced shell
// starts its ordinal count clean and no two Harness processes ever
// share one. It returns the environment entry that names the file to
// the hook. The previous generation's file is deleted. Callers hold
// the state lock.
func (r *ptyRunner) openPromptState() (string, error) {
	removeRunnerFile(&r.promptFile)
	r.sentSeq = 0
	dir, err := ScratchDir(runnerScratchKey(r.key), "prompt-state")
	if err != nil {
		return "", fmt.Errorf("failed to prepare the shell prompt-state directory: %w", err)
	}
	f, err := os.CreateTemp(dir, "state-*")
	if err != nil {
		return "", fmt.Errorf("failed to create the shell prompt-state file in %s: %w", dir, err)
	}
	path := f.Name()
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("failed to close the shell prompt-state file %s: %w", path, err)
	}
	r.promptFile = path
	return envvars.PromptStateFile + "=" + path, nil
}

// readPromptState reads the shell's account. The hook rewrites the
// file at every prompt, so a read can land between the truncate and
// the write: an empty or torn line is no observation, not a zero, and
// the caller goes on without the side channel for that decision.
func (r *ptyRunner) readPromptState() (promptState, bool) {
	if r.promptFile == "" {
		return promptState{}, false
	}
	b, err := os.ReadFile(r.promptFile)
	if err != nil {
		return promptState{}, false
	}
	fields := strings.Split(strings.TrimSpace(string(b)), "\t")
	if len(fields) != 3 {
		return promptState{}, false
	}
	var st promptState
	var seqErr, codeErr error
	st.seq, seqErr = strconv.Atoi(fields[0])
	st.code, codeErr = strconv.Atoi(fields[1])
	st.cwd = fields[2]
	if seqErr != nil || codeErr != nil || st.seq < 1 {
		return promptState{}, false
	}
	return st, true
}

// markPromptSeq records the prompt the session is sitting at as the
// baseline for the command about to run: the hook's next ordinal is
// that command's completion, whenever and however it comes to be
// observed. A file that keeps reading torn disables the baseline for
// this command - a stale ordinal would call a running command
// finished - and the wait falls back to the marker on the wire.
func (r *ptyRunner) markPromptSeq() {
	for range 3 {
		if st, ok := r.readPromptState(); ok {
			r.setState(func() { r.sentSeq = st.seq })
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	r.setState(func() { r.sentSeq = -1 })
}

// promptPastSent reports whether the shell has shown a prompt newer
// than the one the command being waited on was sent at: the command
// has finished, by the shell's own account, whatever became of the
// marker on the wire - drained with a credential answer, replaced by a
// prompt framework that reinstalled its PS1, completed between calls.
// It is the ground truth the verdict machine reconciles against,
// because only the shell knows a prompt from a program that happens to
// be reading.
func (r *ptyRunner) promptPastSent() bool {
	st, ok := r.readPromptState()
	if !ok {
		return false
	}
	r.mu.Lock()
	sent := r.sentSeq
	r.mu.Unlock()
	return sent >= 0 && st.seq > sent
}

// answerCredentialPrompt drains the prompt output, asks the user for
// the secret through a masked TUI prompt, and submits it to the
// terminal. rejected tells the user the reader turned down the answer
// that came before (sudo's "Sorry, try again." and kin).
//
// It returns the amount of undrained output at the moment the answer
// went out: output past that mark is the reader responding, which is
// what tells a real retry from a terminal that has not read the answer
// yet.
func (r *ptyRunner) answerCredentialPrompt(ctx context.Context, s ptyTerminal, rejected bool) (int, error) {
	// Drain through the prompt so the answer is not blended into
	// stale output; the prompt itself is re-shown by the TUI.
	_ = s.Drain()

	if r.ask == nil {
		// No question service (e.g. headless run): send ctrl-c so the
		// reader fails fast instead of hanging the whole wait budget.
		mark := s.PendingLen()
		_ = s.Send([]byte{0x03})
		return mark, nil
	}

	text := "A program in the terminal session is asking for a password"
	if rejected {
		text += " again: the previous attempt was rejected"
	}
	// A dialog nobody answers must not hold the call forever: past the
	// ceiling the prompt is cancelled like a dialog that was dismissed.
	ctx, cancel := context.WithTimeout(ctx, ptyCredentialDialogWait)
	defer cancel()
	answers, err := r.ask.Ask(ctx, question.Request{
		Questions: []question.Question{{
			ID:          "terminal_password",
			Type:        question.TypeFreeText,
			Text:        text + " (sudo, su, ssh or similar).",
			Description: "The password is written directly to the terminal session and is never shown to the model.",
			Secret:      true,
		}},
	})
	mark := s.PendingLen()
	if err != nil {
		// Cancel the prompt so the reader gives up and the shell returns
		// to a prompt.
		_ = s.Send([]byte{0x03})
		return mark, nil
	}
	_ = s.Send([]byte(answers[0].FillInText + term.Enter))
	return mark, nil
}

// credPromptIsEcho reports whether the credential-shaped text on the
// wire is nothing but the terminal echoing the command line back. A
// command whose own text says "password:" - or prints the rejection a
// reader would, "Sorry, try again." - has that text echoed before it
// has run, and a dialog opened on it asks the user for a password
// nothing is waiting for; worse, the answer it collects is refused by
// the reader that asks later, and the user is told their password was
// rejected. Echo the shell has finished printing is dropped by clean;
// an echo still arriving can only be the last line, and is matched
// against the command directly.
func (r *ptyRunner) credPromptIsEcho(s ptyTerminal, echo []string) bool {
	lines := strings.Split(r.clean(string(s.Pending()), echo), "\n")
	for i, line := range lines {
		if !credPromptRe.MatchString(line) {
			continue
		}
		if i == len(lines)-1 && echoStarted(line, echo) {
			continue
		}
		return false
	}
	return true
}

// echoStarted reports whether a line is the beginning of the command
// the terminal is echoing back: as much of it as has arrived, on its
// own or after the prompt the shell printed in front of it (which ends
// in whitespace, as in echoedLine).
func echoStarted(line string, echo []string) bool {
	line = strings.TrimSpace(line)
	if line == "" {
		return false
	}
	for _, sent := range echo {
		sent = strings.TrimSpace(sent)
		if sent == "" {
			continue
		}
		for i := range len(line) {
			if i > 0 && line[i-1] != ' ' {
				continue
			}
			if strings.HasPrefix(sent, line[i:]) {
				return true
			}
		}
	}
	return false
}

// confirmCredentialPrompt decides whether prompt-shaped text on the
// wire is a credential reader waiting, by sampling the terminal's input
// discipline over the window. A hidden-line read settles it at once. A
// terminal whose echo stays on for the whole window is not reading a
// secret, whatever its output looked like; a reader that just printed
// its prompt may not have cleared echo yet, hence the window. A raw
// read with echo off is sudo - or the shell's own line editor, back at
// its prompt after a command that merely printed the word: the prompt
// marker in the undrained output is what tells those apart, and the
// window is what gives that marker time to land.
func (r *ptyRunner) confirmCredentialPrompt(s ptyTerminal, window time.Duration) bool {
	var promptRe *regexp.Regexp
	r.setState(func() { promptRe = r.promptRe })
	shellBack := func() bool { return promptRe != nil && promptRe.Match(s.Pending()) }
	deadline := time.Now().Add(window)
	for {
		switch s.SecretRead() {
		case term.SecretReadYes, term.SecretReadUnknown:
			return true
		case term.SecretReadRaw:
			if shellBack() {
				return false
			}
		default:
		}
		if !time.Now().Before(deadline) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	return s.SecretRead() == term.SecretReadRaw && !shellBack()
}

// credentialRead reports whether the foreground job, found blocked
// reading the terminal after output went quiet, is reading a secret. A
// hidden line (echo off, canonical) is proof by itself: nothing else
// reads that way. A raw read with echo off is how sudo reads, but also
// how every line editor and full-screen program does, so it counts only
// when the last thing printed is shaped like a credential prompt.
func (r *ptyRunner) credentialRead(s ptyTerminal) bool {
	switch s.SecretRead() {
	case term.SecretReadYes:
		return true
	case term.SecretReadRaw:
		return credPromptRe.MatchString(lastLine(r.clean(string(s.Pending()), nil)))
	default:
		return false
	}
}

// lastLine is the last non-blank line of s, or the empty string.
func lastLine(s string) string {
	lines := strings.Split(strings.TrimRight(s, " \t\n"), "\n")
	return lines[len(lines)-1]
}

// keystrokes turns the newlines in typed text into the terminal's Enter:
// the same byte on Unix, a carriage return under ConPTY (see term.Enter).
func keystrokes(text string) string {
	return strings.ReplaceAll(text, "\n", term.Enter)
}

// typeInput writes input to the terminal as the bytes it is. Text
// takes the paste path, so a multi-line block still arrives as one
// paste. Keystroke input goes out one chunk per write, with a gap
// between chunks, all under the write lock so nothing lands in the
// middle of it: sent as a single burst, a lone escape reads as the meta
// prefix of whatever follows (ESC : is Alt-:, not "escape then colon"),
// and programs that poll their input can miss the tail of the burst.
// Each chunk passes the input-queue guard, so a program that has
// stopped reading refuses the input instead of blocking the session.
func (r *ptyRunner) typeInput(s ptyTerminal, input string) error {
	if !containsKeyBytes(input) {
		return r.paste(s, input)
	}
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	for i, chunk := range keyChunks(input) {
		if i > 0 {
			time.Sleep(ptyKeyGap)
		}
		if err := r.sendLocked(s, []byte(keystrokes(chunk))); err != nil {
			return err
		}
	}
	return nil
}

// paste delivers text the way a terminal would. Several lines written
// straight into a shell or a REPL are read as several typed lines: the
// first one runs on its own, the rest arrive against auto-indent and
// history expansion. When the program has asked for bracketed paste,
// wrap the text in the paste markers so it is taken as one block, and
// submit it with a separate return - a paste that ends in a newline is
// a newline, not "run this".
func (r *ptyRunner) paste(s ptyTerminal, text string) error {
	body, submit := strings.CutSuffix(text, "\n")
	if !strings.Contains(body, "\n") || !s.BracketedPaste() {
		return r.send(s, []byte(keystrokes(text)))
	}
	r.sendMu.Lock()
	defer r.sendMu.Unlock()
	if err := s.Paste(keystrokes(body)); err != nil {
		return fmt.Errorf("terminal session: %w", err)
	}
	if submit {
		if err := s.Send([]byte("\r")); err != nil {
			return fmt.Errorf("terminal session: %w", err)
		}
	}
	return nil
}

// ptyWrapMargin is subtracted from the terminal's column count when
// deciding whether a single-line command is long enough to soft-wrap.
// The shell's own prompt occupies some of that width before the
// command text starts, so the true wrap point sits earlier than the
// raw column count suggests; erring low and taking the paste path for
// a line that would not actually have wrapped costs nothing.
const ptyWrapMargin = 20

// ptySizer is the one method needsPasteMarkers needs from a terminal
// session; every ptyTerminal satisfies it, and the narrower interface
// keeps the function easy to test without a full fake session.
type ptySizer interface {
	Size() (rows, cols int)
}

// needsPasteMarkers reports whether command must not go in as one
// plain typed line, and so is run from a file instead (sendSourced):
// either it spans several lines, or a single line is long enough that
// the terminal will soft-wrap its echo across rows.
func needsPasteMarkers(s ptySizer, body string) bool {
	if strings.Contains(body, "\n") {
		return true
	}
	_, cols := s.Size()
	return cols > 0 && len(body) >= max(1, cols-ptyWrapMargin)
}

// pasteCommand delivers a command the shell's prompt cannot take as
// one plain line. A short single line is typed: its one-line echo the
// cleaner already strips. Anything else - a multiline block, or one
// line long enough to soft-wrap - is written to the session's scratch
// directory and sourced from there (see sendSourced). Typed delivery of
// a block has failed every way it can be paced: a line editor echoes,
// redraws and bracketed-pastes each line into debris, a soft-wrapped
// echo has no newline for the cleaner to key off, and even a plain
// echo has lost bytes of a large block under a slow reader. The file
// reaches the shell byte for byte at any size. What comes back is the
// echo the cleaner should strip for this delivery.
func (r *ptyRunner) pasteCommand(s ptyTerminal, command string) ([]string, error) {
	body := strings.TrimSuffix(command, "\n")
	echo := strings.Split(body, "\n")
	if !needsPasteMarkers(s, body) {
		return echo, r.send(s, []byte(keystrokes(body)+term.Enter))
	}
	return r.sendSourced(s, body)
}

// runnerScratchKey names the scratch subdirectory for one runner: a
// hash of the registry key, which is unique per runner but carries
// separators and control characters no filename should hold.
func runnerScratchKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

// sendSourced runs a command no plain line can carry: the block goes
// to the session's scratch directory byte for byte, and the one line
// typed is the dialect's way of running it from there. Typed keystrokes
// come back as an echo the result depends on not losing bytes of, and
// terminals have lost bytes of a large block's echo no matter how the
// writes were paced - the file keeps the block out of the terminal
// entirely, and the heredoc's body passes through untouched by history
// expansion, soft-wrap reflowing or line-editor redraws. Sourcing runs
// the block in the session's shell, so cd, environment and functions
// set inside it persist exactly as if it had been typed.
func (r *ptyRunner) sendSourced(s ptyTerminal, body string) ([]string, error) {
	d := r.sourcing()
	path, err := r.ensureCommandFile(d)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(body+"\n"), 0o600); err != nil {
		return nil, fmt.Errorf("failed to write command file %s: %w", path, err)
	}
	line := fmt.Sprintf(d.sourceCmd, path)
	echo := []string{line}
	r.setState(func() { r.lastEcho = echo })
	return echo, r.send(s, []byte(keystrokes(line)+term.Enter))
}

// ensureCommandFile returns the file this runner sources command blocks
// from, creating it on first use. The name is unique to the runner, so
// two runners - in this process or another Harness process, under the
// same registry key or none - never write each other's commands.
func (r *ptyRunner) ensureCommandFile(d shellDialect) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.commandFile != "" {
		return r.commandFile, nil
	}
	dir, err := ScratchDir(runnerScratchKey(r.key), "commands")
	if err != nil {
		return "", err
	}
	f, err := os.CreateTemp(dir, d.scriptPattern)
	if err != nil {
		return "", fmt.Errorf("failed to create command file in %s: %w", dir, err)
	}
	path := f.Name()
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("failed to create command file %s: %w", path, err)
	}
	if strings.ContainsAny(path, "'\"") {
		_ = os.Remove(path)
		return "", fmt.Errorf("command file path %q cannot be quoted for the shell", path)
	}
	r.commandFile = path
	return path, nil
}

// sourcing is the dialect that says how to run a command block held in
// a file. A runner that has opened no session has no dialect of its
// own; the shells the tests open by hand are POSIX, and POSIX is
// dialectFor's default for a shell it does not recognise either.
func (r *ptyRunner) sourcing() shellDialect {
	if r.dialect.sourceCmd != "" {
		return r.dialect
	}
	return posixDialect
}

// Poll reads the terminal without typing anything. An idle session
// returns what is on it right away. A program an earlier call left
// running is different: its completion has no waiter, so instead of an
// instant snapshot the agent would have to keep re-taking, the poll
// waits for it like a fresh command - its exit code once it finishes,
// its question once it stops to ask, its screen once it has redrawn -
// so one poll is one event rather than a busy-loop of them.
func (r *ptyRunner) Poll(ctx context.Context) (PTYResult, error) {
	return r.PollFor(ctx, DefaultPollWaitSeconds)
}

// PollFor is Poll with the caller's wait budget: how long a program
// that neither finishes nor asks anything is held before it is reported
// as still running.
func (r *ptyRunner) PollFor(ctx context.Context, waitSeconds int) (PTYResult, error) {
	res, err := r.pollSession(ctx, waitSeconds)
	if err == nil {
		r.attachShellExit(&res)
	}
	return res, err
}

func (r *ptyRunner) pollSession(ctx context.Context, waitSeconds int) (PTYResult, error) {
	s, err := r.terminal(ctx)
	if err != nil {
		return PTYResult{}, err
	}
	if r.beginRunningWait() {
		res, err := r.awaitRunning(ctx, s, waitSeconds)
		if err != nil || res.Running || res.AltScreen || ctx.Err() != nil {
			return res, err
		}
		// The program finished. The lines queued behind it run now, in
		// this call, rather than one per call from here on.
		r.cmdMu.Lock()
		ran, qerr := r.runQueuedLocked(ctx, s, waitSeconds)
		r.cmdMu.Unlock()
		if qerr != nil {
			return res, qerr
		}
		if len(ran) > 0 {
			res = joinResults(append([]PTYResult{res}, ran...)...)
			r.setState(func() { r.running = (res.Running || res.AltScreen) && s.Alive() })
		}
		return res, nil
	}
	if r.commandInFlight() {
		return r.collect(ctx, s), nil
	}
	// An idle shell holding queued commands: a poll is as good a moment
	// as any to run them.
	r.cmdMu.Lock()
	ran, err := r.runQueuedLocked(ctx, s, waitSeconds)
	r.cmdMu.Unlock()
	if err != nil {
		return PTYResult{}, err
	}
	if len(ran) > 0 {
		res := joinResults(ran...)
		r.setState(func() { r.running = (res.Running || res.AltScreen) && s.Alive() })
		return res, nil
	}
	return r.collect(ctx, s), nil
}

// awaitRunning waits on the program an earlier call left running, as
// that call would have.
func (r *ptyRunner) awaitRunning(ctx context.Context, s ptyTerminal, waitSeconds int) (PTYResult, error) {
	defer r.endRunningWait()
	// The program may have finished while nobody watched: its prompt
	// can already be sitting in the undrained output.
	s.RescanFromStart()
	var echo []string
	r.setState(func() { echo = r.lastEcho })
	res, err := r.awaitCompletion(ctx, s, echo, waitSeconds)
	r.setState(func() { r.running = (res.Running || res.AltScreen) && s.Alive() })
	return res, err
}

// runQueuedLocked runs the command lines queued behind a busy command,
// oldest first, for as long as each finishes and leaves the shell at
// its prompt, and returns their results with each output placed under
// the line that ran it. It stops after one that did not finish; the
// rest stay queued. A line whose run failed goes back to the head of the
// queue. The caller holds cmdMu.
func (r *ptyRunner) runQueuedLocked(ctx context.Context, s ptyTerminal, waitSeconds int) ([]PTYResult, error) {
	var ran []PTYResult
	for ctx.Err() == nil {
		cmd, ok := r.dequeue()
		if !ok {
			break
		}
		if !r.shellIdle(s) {
			// A Type raced in ahead: the queued line runs after that
			// one, not before it.
			r.pushFront(cmd)
			break
		}
		res, err := r.runCommand(ctx, s, cmd, waitSeconds)
		// runCommand marks the runner as owning the session and leaves
		// clearing it to its caller; each queued run ends here.
		r.setState(func() { r.inFlight = false })
		if err != nil {
			r.pushFront(cmd)
			return ran, err
		}
		res.Output = "$ " + cmd + "\n" + res.Output
		ran = append(ran, res)
		if res.Running || res.AltScreen {
			break
		}
	}
	return ran, nil
}

// joinResults folds the results of the commands one call ran into the
// last of them, with the earlier outputs ahead of it, each closed by its
// exit code.
func joinResults(results ...PTYResult) PTYResult {
	if len(results) == 0 {
		return PTYResult{}
	}
	last := results[len(results)-1]
	var b strings.Builder
	for _, res := range results[:len(results)-1] {
		b.WriteString(strings.TrimRight(res.Output, "\n"))
		if res.ExitCode != nil {
			fmt.Fprintf(&b, "\n[exit %d]", *res.ExitCode)
		}
		b.WriteString("\n\n")
	}
	b.WriteString(last.Output)
	last.Output = b.String()
	return last
}

// DefaultPollWaitSeconds is the budget a poll gives a program it picks
// up: long enough for a build to land, short enough that a command that
// never finishes still comes back to the caller.
const DefaultPollWaitSeconds = 60

// beginRunningWait claims the wait for a program left running. The
// cheap state check comes first: a poll arriving while a call is in
// flight must not queue behind the command lock - it reports the screen
// right away instead. Only with something running and unwatched is the
// lock taken (re-checked under it, since a Type may have started
// meanwhile), so the wait is the only one on the session.
func (r *ptyRunner) beginRunningWait() bool {
	r.mu.Lock()
	ok := r.running && !r.inFlight
	r.mu.Unlock()
	if !ok {
		return false
	}
	r.cmdMu.Lock()
	r.mu.Lock()
	ok = r.running && !r.inFlight
	r.mu.Unlock()
	if !ok {
		r.cmdMu.Unlock()
		return false
	}
	return true
}

// endRunningWait releases the command lock taken by a successful
// beginRunningWait.
func (r *ptyRunner) endRunningWait() {
	r.cmdMu.Unlock()
}

// Size reports the session's terminal size.
func (r *ptyRunner) Size() (rows, cols int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session == nil {
		return term.DefaultSize()
	}
	return r.session.Size()
}

// observe reports the terminal as it stands: a rendered screen while a
// full-screen program owns it, the new output otherwise.
func (r *ptyRunner) collect(ctx context.Context, s ptyTerminal) PTYResult {
	return r.collectBusy(ctx, s, r.commandInFlight())
}

// collectBusy is collect with the busy decision already made. A caller
// that sent something to a running command decides at send time, not
// after its settle wait: the command may well finish in between, and
// draining then would take the tail of its output away from the call
// that is about to report it.
func (r *ptyRunner) collectBusy(_ context.Context, s ptyTerminal, busy bool) PTYResult {
	r.clearStuck()
	// The call waiting on that command owns the output stream, so show
	// the screen instead - a read, not a consume.
	if busy {
		res := r.screenResult(s)
		res.AltScreen = s.AltScreen()
		res.WhileBusy = true
		return res
	}

	if s.AltScreen() {
		s.Drain()
		return r.screenResult(s)
	}
	advanced := r.promptPastSent()
	var echo []string
	var still bool
	raw := string(s.Drain())
	r.setState(func() {
		r.lastScreen = ""
		echo = r.lastEcho
		// Draining a session whose command was not in flight observes
		// whatever became of it. A prompt - announced on the wire or
		// reported by the shell's own account - means the shell, not
		// some program, has the terminal back, so the program left
		// running has finished and been seen: there is nothing left for
		// a poll to wait for. Without one it may still be running.
		if r.running && (advanced || r.promptRe.MatchString(raw)) {
			r.running = false
		}
		still = r.running
	})
	return PTYResult{Output: r.clean(raw, echo), Running: still && s.Alive()}
}

// clean normalizes terminal output for the model: CRLF and lone CR to
// LF, ANSI escape sequences stripped, backspaces resolved, echoed
// command lines and prompt residue removed, blank edges trimmed.
//
// Prompt markers are turned into line breaks first. A prompt is printed
// the moment a command finishes, so without this, output that did not
// end in a newline (printf %s, a progress line) glues onto the prompt
// and onto the echo of whatever is typed next - and since what is typed
// next is the exit sentinel, the line then matches the sentinel and the
// output is dropped along with it. Both markers have to be split on:
// the OSC 133 marker this session installs as its prompt, and the
// bracketed-paste enable that shells with a line editor send just
// before it. A shell that has neither - dash, or bash built without
// readline - otherwise loses every unterminated line it prints.
func (r *ptyRunner) clean(raw string, echo []string) string {
	var mark sentinel
	r.setState(func() { mark = r.sentinel })
	return r.cleanWith(mark, raw, echo)
}

// cleanWith is clean with the session's sentinel already in hand, for
// callers that hold the state lock or that clean bytes captured before
// the call began (a dead shell's verdict: its sentinel is the one this
// session had, even though a fresh one is about to replace it).
//
// The passes are fused: one walk normalizes newlines and prompt
// markers, one walks the lines rendering, filtering and echo-stripping
// each in turn straight into the output, and the blank-edge trim moves
// slice bounds instead of copying. The sequential full-buffer
// ReplaceAll passes, the whole-string split and the final join this
// used to spend - five to seven copies of the output per shell call -
// are gone.
func (r *ptyRunner) cleanWith(mark sentinel, raw string, echo []string) string {
	var norm strings.Builder
	norm.Grow(len(raw))
	normalizePTY(&norm, raw)

	var out strings.Builder
	p := ansi.NewParser()
	// fragOff tracks how much of the sentinel's echoed command
	// consecutive lines have already reconstructed: whole, behind a
	// prompt, or - on a terminal narrower than the command - wrapped at
	// the window edge into fragments that only together rebuild it. A
	// line that does not continue the run resets it. A fragment carries
	// enough of the session's tagged command that real output cannot
	// match by accident.
	fragOff := 0
	// scanning is the echo strip: it blanks the leading lines that echo
	// what was last sent and stops at the first line that is neither -
	// real output. A line can be echoed twice (the tty driver, and a
	// shell regaining the terminal mid-keystroke), so a match may stay
	// on the current echo line rather than always advancing.
	echoIdx := 0
	scanning := len(echo) > 0
	for line := range strings.SplitSeq(norm.String(), "\n") {
		var rendered string
		if strings.ContainsAny(line, "\b\x1b") {
			rendered = renderLine(line, p)
		} else {
			rendered = ansi.Strip(line)
		}
		trimmed := strings.TrimSpace(rendered)
		if trimmed != "" && fragOff < len(mark.cmd) &&
			strings.HasPrefix(mark.cmd[fragOff:], trimmed) &&
			(fragOff > 0 || len(trimmed) >= ptyEchoFragment) {
			fragOff += len(trimmed)
			continue
		}
		fragOff = 0
		if strings.Contains(trimmed, mark.cmd) || mark.parse.MatchString(trimmed) || mark.loose.MatchString(trimmed) {
			continue
		}
		// A fence the session was too busy to answer runs late, once
		// whatever held it up is done; it is bookkeeping either way and
		// never the caller's output.
		if mark.begin != "" && (strings.Contains(trimmed, mark.begin) || mark.beginRe.MatchString(trimmed)) {
			continue
		}
		if m := promptPartialRe.FindStringSubmatch(rendered); m != nil {
			rendered = m[1]
		}
		if scanning {
			if lt := strings.TrimSpace(rendered); lt != "" {
				matched := false
				for idx := echoIdx; idx < len(echo) && idx <= echoIdx+1; idx++ {
					if want := strings.TrimSpace(echo[idx]); want != "" && echoDebris(lt, want) {
						echoIdx = idx
						matched = true
						break
					}
				}
				if matched {
					out.WriteByte('\n')
					continue
				}
				scanning = false
			}
		}
		out.WriteString(rendered)
		out.WriteByte('\n')
	}
	return trimBlankEdges(out.String())
}

// normalizePTY rewrites the raw terminal stream into newline-separated
// text in one pass: CRLF and lone CR become LF, and the prompt markers
// the session installs - the OSC 133 marker, and the bracketed-paste
// enable a line editor sends just before it - become the line breaks
// the prompt implies. A prompt is printed the moment a command
// finishes, so without this, output that did not end in a newline
// (printf %s, a progress line) glues onto the prompt and onto the echo
// of whatever is typed next - and since what is typed next is the exit
// sentinel, the line then matches the sentinel and the output is
// dropped along with it. Both markers have to be split on: a shell
// with neither - dash, or bash built without readline - otherwise
// loses every unterminated line it prints.
func normalizePTY(b *strings.Builder, raw string) {
	for len(raw) > 0 {
		i := strings.IndexAny(raw, "\r\x1b")
		if i < 0 {
			b.WriteString(raw)
			return
		}
		b.WriteString(raw[:i])
		raw = raw[i:]
		switch {
		case raw[0] == '\r':
			b.WriteByte('\n')
			if len(raw) > 1 && raw[1] == '\n' {
				raw = raw[2:]
			} else {
				raw = raw[1:]
			}
		case strings.HasPrefix(raw, ptyPromptMarker):
			b.WriteByte('\n')
			raw = raw[len(ptyPromptMarker):]
			// The marker's terminator - BEL, or the ST form some
			// emulators send - goes with it.
			if len(raw) > 0 && raw[0] == '\x07' {
				raw = raw[1:]
			} else if strings.HasPrefix(raw, "\x1b\\") {
				raw = raw[2:]
			}
		case strings.HasPrefix(raw, ptyPasteEnable):
			b.WriteByte('\n')
			raw = raw[len(ptyPasteEnable):]
		case strings.HasPrefix(raw, ptyPasteDisable):
			b.WriteByte('\n')
			raw = raw[len(ptyPasteDisable):]
		default:
			// Some other escape sequence: leave it for the renderer.
			b.WriteByte(raw[0])
			raw = raw[1:]
		}
	}
}

// trimBlankEdges cuts s down to its first through last line with
// content. Every cleaned line arrives newline-terminated, so the cut
// ends at the bounds of the content: nothing is copied, and a result
// of all bookkeeping is the empty string. A blank line is one holding
// nothing but whitespace, which is what a dropped echo or prompt
// residue leaves behind.
func trimBlankEdges(s string) string {
	start, end := 0, len(s)
	if end > start && s[end-1] == '\n' {
		end--
	}
	for start < end {
		line := s[start:end]
		if nl := strings.IndexByte(line, '\n'); nl >= 0 {
			line = line[:nl]
		}
		if strings.TrimSpace(line) != "" {
			break
		}
		start += len(line) + 1
	}
	for end > start {
		line := s[start:end]
		if ls := strings.LastIndexByte(line, '\n'); ls >= 0 {
			line = line[ls+1:]
		}
		if strings.TrimSpace(line) != "" {
			break
		}
		end -= len(line) + 1
	}
	return s[start:end]
}

// Close terminates the runner's terminal session.
func (r *ptyRunner) Close() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.session != nil {
		r.session.Close()
		r.session = nil
		r.reflectSessionLocked()
	}
	removeRunnerFile(&r.commandFile)
	removeRunnerFile(&r.promptFile)
}

// removeRunnerFile deletes the scratch file *path names, if any, and
// clears *path so the runner no longer refers to it.
func removeRunnerFile(path *string) {
	if *path == "" {
		return
	}
	if err := os.Remove(*path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("Failed to remove runner scratch file", "path", *path, "error", err)
	}
	*path = ""
}

// cwdIfMoved returns cwd when it differs from the directory the model was
// last told about, and the empty string when it has not moved. The session
// is persistent, so its working directory is conversation state the model
// already holds: repeating it on every call restates what it knows and
// buries the one case that matters, a command that left the shell
// somewhere new.
//
// The baseline is the directory the session opened in -- the same one the
// system prompt names -- so the tag first appears on the call that actually
// moves away from it.
func (r *ptyRunner) cwdIfMoved(cwd string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.announcedCwd == "" {
		r.announcedCwd = r.cwd
	}
	if cwd == "" || cwd == r.announcedCwd {
		return ""
	}
	r.announcedCwd = cwd
	return cwd
}

// oomCounter is the part of a terminal session that can say how many of
// its processes the kernel killed for running out of memory (see
// term.Session.OOMKills). Sessions that cannot count do not implement
// it.
type oomCounter interface {
	OOMKills() (int, bool)
	MemoryLimit() (int64, bool)
}

// oomNote reports the out-of-memory kills in the session since the last
// result: the one fact about a killed command its output does not carry.
// The shell prints only that something was killed; why is in the
// session's cgroup. Empty when there were none, or nothing to count
// them with.
func (r *ptyRunner) oomNote() string {
	r.mu.Lock()
	s := r.session
	r.mu.Unlock()
	counter, ok := s.(oomCounter)
	if !ok {
		return ""
	}
	n, ok := counter.OOMKills()
	if !ok {
		return ""
	}
	r.mu.Lock()
	if r.oomSession != s {
		// A new session counts from its own start.
		r.oomSession, r.oomSeen = s, 0
	}
	killed := n - r.oomSeen
	r.oomSeen = n
	r.mu.Unlock()
	if killed <= 0 {
		return ""
	}
	what := "a process"
	if killed > 1 {
		what = fmt.Sprintf("%d processes", killed)
	}
	if limit, ok := counter.MemoryLimit(); ok {
		return fmt.Sprintf("[out of memory: the kernel killed %s at the session's %s memory limit]", what, humanize.IBytes(uint64(limit)))
	}
	return fmt.Sprintf("[out of memory: the kernel killed %s]", what)
}

// credPromptReach bounds how far before its colon a credPromptRe match
// can start: the longest keyword, up to 64 characters of up to four bytes
// each, and the colon, with room to spare.
const credPromptReach = 300

// breakGated finds the matches of a pattern whose every match ends at a
// colon and holds no other colon or newline - credPromptRe's shape.
//
// The regexp alone is the slow part of reading a large output: a
// case-insensitive alternation behind \b has no literal to skip ahead
// on, so it walks every byte, 40 ms for 600 KB of build log, more than
// the rest of the read path put together. Only a colon can end a match,
// and a match starts after the colon or newline before it, so the
// regexp runs over just that stretch for each colon - every byte at most
// once, and none at all in output with no colons. The break byte the
// stretch starts at is kept as context, so \b sees what precedes the
// match as the full scan would. A stretch cut short at reach starts
// further back than any match can, so no match is lost and none is
// invented at its edge.
type breakGated struct {
	re    *regexp.Regexp
	reach int
}

// FindIndex returns the leftmost match, as re.FindIndex(b) does. Matches
// cannot span a colon, so the first colon whose stretch matches holds
// the leftmost one.
func (g breakGated) FindIndex(b []byte) []int {
	from := 0
	for {
		i := bytes.IndexByte(b[from:], ':')
		if i < 0 {
			return nil
		}
		colon := from + i
		start := max(colon-g.reach, 0)
		if nl := bytes.LastIndexByte(b[start:colon], '\n'); nl >= 0 {
			start += nl
		}
		start = max(start, from-1, 0)
		if loc := g.re.FindIndex(b[start : colon+1]); loc != nil {
			return []int{start + loc[0], start + loc[1]}
		}
		from = colon + 1
	}
}
