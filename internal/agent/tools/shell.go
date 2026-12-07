package tools

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"html/template"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/stubbedev/harness/internal/filepathext"

	"github.com/stubbedev/harness/internal/toolname"

	"github.com/charmbracelet/x/ansi"

	"charm.land/fantasy"
	"github.com/stubbedev/harness/internal/filetracker"
	"github.com/stubbedev/harness/internal/fsext"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/stringext"
	"github.com/stubbedev/harness/internal/term"
)

type ShellParams struct {
	// Nothing here is required: a poll is an empty call. A schema that
	// demanded a command would reject the very call this tool's own
	// description asks for.
	Command             string `json:"command,omitempty" description:"The literal keystrokes for the terminal: a command line at the prompt (Enter implied), or bytes for the program that is running. Keys with no character of their own go in as their terminal bytes via JSON escapes: \\n or \\r for Enter, \\t tab, \\u0003 ctrl-c, \\u001b escape, \\u001b[A up, \\u001b[3~ delete. Leave empty to wait for the running command's next event."`
	Session             string `json:"session,omitempty" description:"Terminal to use; omit to have one assigned. Name one to pin a long-lived program to it."`
	Reset               bool   `json:"reset,omitempty" description:"Kill a wedged session and start a fresh one, losing everything the old shell held"`
	WorkingDir          string `json:"working_dir,omitempty" description:"Directory for a new session to open in; defaults to the workspace working directory. Has no effect on an existing session - use cd inside it."`
	AutoBackgroundAfter int    `json:"auto_background_after,omitempty" description:"Seconds to hold a command that has gone completely idle before returning it as still running (default 60, ceiling 15 minutes)"`
	RunInBackground     bool   `json:"run_in_background,omitempty" description:"Run the command as a background job detached from every terminal session, returning its job id and log path at once. Its result arrives through the wait tool, so nothing needs polling."`
}

type ShellResponseMetadata struct {
	StartTime        int64        `json:"start_time"`
	EndTime          int64        `json:"end_time"`
	Output           string       `json:"output"`
	Description      string       `json:"description"`
	WorkingDirectory string       `json:"working_directory"`
	Session          string       `json:"session,omitempty"`
	ExitCode         *int         `json:"exit_code,omitempty"`
	Outcome          ShellOutcome `json:"outcome"`
	ShellExitCode    *int         `json:"shell_exit_code,omitempty"`
	// Background marks a call that started a job instead of typing into
	// a terminal; JobID names the job a later wait collects.
	Background bool   `json:"background,omitempty"`
	JobID      string `json:"job_id,omitempty"`
}

// BackgroundJob is what the shell tool reports about a job it started:
// the id a later wait names, and the log that keeps everything the
// command printed.
type BackgroundJob struct {
	ID      string
	LogPath string
}

// BackgroundJobStarter starts a shell command as a background job that
// outlives the call asking for it. The coordinator is the only
// implementation; a nil starter means the tool cannot offer the option.
type BackgroundJobStarter interface {
	StartBackgroundJob(ctx context.Context, sessionID, command, workingDir string) (BackgroundJob, error)
}

// shellStreamWindow is how much of a running command's output is kept
// for the transcript's live tail. The result the call returns is the
// source of truth once it settles; this window only feeds the view while
// the command runs, so it is bounded rather than growing with everything
// ever printed.
const shellStreamWindow = 32 << 10

// shellStreamPollInterval is how often a running command's undrained
// output is sampled for the live view. The terminal buffer is read, never
// consumed, so a sample never takes output away from the call that owns
// the command; a sample the call drains first simply drops from the
// stream, and the final result still carries every byte.
const shellStreamPollInterval = 100 * time.Millisecond

// shellStream is one running call's retained output tail.
type shellStream struct {
	output  string
	version uint64
}

var (
	shellStreamsMu sync.Mutex
	shellStreams   = map[string]*shellStream{}
)

// shellStreamBegin registers a running call's live stream. A call with no
// id cannot be matched to a transcript row, so it gets no stream.
func shellStreamBegin(callID string) {
	if callID == "" {
		return
	}
	shellStreamsMu.Lock()
	shellStreams[callID] = &shellStream{}
	shellStreamsMu.Unlock()
}

// shellStreamSet replaces a running call's retained tail. Replacing rather
// than appending keeps the transcript's view derived from one bounded
// snapshot, so a partial line or a redrawn cursor cannot be stitched twice.
func shellStreamSet(callID, output string) {
	if callID == "" {
		return
	}
	output = shellStreamTail(output)
	shellStreamsMu.Lock()
	if s := shellStreams[callID]; s != nil && s.output != output {
		s.output = output
		s.version++
	}
	shellStreamsMu.Unlock()
}

// shellStreamEnd drops a call's live stream: the settled result is what the
// row must render from then on.
func shellStreamEnd(callID string) {
	shellStreamsMu.Lock()
	delete(shellStreams, callID)
	shellStreamsMu.Unlock()
}

// ShellStreamOutput returns the retained tail of a running shell call's
// output and a version that grows whenever it changes. ok is false when the
// call has no live stream, so the row renders exactly as it did before.
func ShellStreamOutput(callID string) (output string, version uint64, ok bool) {
	shellStreamsMu.Lock()
	defer shellStreamsMu.Unlock()
	s, ok := shellStreams[callID]
	if !ok {
		return "", 0, false
	}
	return s.output, s.version, true
}

// shellStreamTail keeps only the last shellStreamWindow bytes, starting at
// a line boundary so the retained text is made of whole lines.
func shellStreamTail(output string) string {
	if len(output) <= shellStreamWindow {
		return output
	}
	output = output[len(output)-shellStreamWindow:]
	if i := strings.IndexByte(output, '\n'); i >= 0 {
		output = output[i+1:]
	}
	return output
}

type ShellOutcome string

const (
	ShellOutcomeInterrupted ShellOutcome = "interrupted"
	ShellOutcomeQueued      ShellOutcome = "queued"
	ShellOutcomeBusy        ShellOutcome = "busy"
	ShellOutcomeWaiting     ShellOutcome = "waiting"
	ShellOutcomeFullscreen  ShellOutcome = "fullscreen"
	ShellOutcomeRunning     ShellOutcome = "running"
	ShellOutcomeExited      ShellOutcome = "exited"
	ShellOutcomeReset       ShellOutcome = "reset"
	ShellOutcomeShellExited ShellOutcome = "shell_exited"
	ShellOutcomeIdle        ShellOutcome = "idle"
)

const (
	// ShellToolName is the terminal-session tool's name: it runs the
	// user's own shell, whatever that is, not bash specifically.
	ShellToolName = toolname.Shell

	DefaultAutoBackgroundAfter = 60 // Seconds an idle command is held before it is reported as still running
	MaxOutputLength            = 30000
	ShellNoOutput              = "no output"
	DefaultShellSession        = "main"
)

//go:embed shell.md.tpl
var shellDescriptionTmpl []byte

var shellDescriptionTpl = template.Must(
	template.New("shellDescription").
		Parse(string(shellDescriptionTmpl)),
)

type shellDescriptionData struct {
	MaxOutputLength int
	DefaultRows     int
	DefaultCols     int
	Shell           string
	// WorkingDir is where every session starts. The model is told this
	// because a harness that does not say where it runs invites a `cd`
	// onto the front of every command, which is tokens spent restating
	// what the tool already guarantees.
	WorkingDir string
}

func shellDescription(shell, workingDir string) string {
	descRows, descCols := term.DefaultSize()
	var out bytes.Buffer
	if err := shellDescriptionTpl.Execute(&out, shellDescriptionData{
		MaxOutputLength: MaxOutputLength,
		DefaultRows:     descRows,
		DefaultCols:     descCols,
		// Naming the shell is most of what the model needs from this
		// description: it already knows how to write for bash, zsh or
		// PowerShell, but not which one it has. The tool is only built
		// when one was identified, so there is always an answer here.
		Shell: filepath.Base(shell),
		// A path the model can reason about: the same spelling the
		// prompt's <env> block uses.
		WorkingDir: filepath.ToSlash(workingDir),
	}); err != nil {
		// this should never happen.
		panic("failed to execute shell description template: " + err.Error())
	}
	return out.String()
}

// sessionName validates and normalizes the session parameter. The
// default session is DefaultShellSession; a name that would not make a
// sane registry key or UI label is an error to name, not to guess at.
func sessionName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return DefaultShellSession, nil
	}
	if len(s) > 32 || !sessionNameRe.MatchString(s) {
		return "", fmt.Errorf("session must match %s (letters, digits, dot, dash, underscore)", sessionNamePattern)
	}
	return s, nil
}

const (
	sessionNamePattern = `[A-Za-z0-9][A-Za-z0-9._-]{0,31}`
)

var sessionNameRe = regexp.MustCompile(`^` + sessionNamePattern + `$`)

// conflictingShellInputs reports, as a message for the model, when one
// call asks for two different things at once: a command to type and a
// session to kill. There is no order in which honouring both is what
// the caller meant. It returns the empty string when the call is
// unambiguous.
func conflictingShellInputs(p ShellParams) string {
	// A background job is a call of its own: it runs a command detached
	// from every terminal, answers at once, and never waits on anything.
	if p.RunInBackground {
		switch {
		case p.Reset:
			return "set reset and run_in_background in one call; send one per call, reset first"
		case p.Command == "":
			return "run_in_background needs a command: the job runs it detached from every terminal and returns its job id at once"
		case p.Session != "":
			return "run_in_background takes no session: the job runs detached from every terminal, so no session is involved"
		case p.AutoBackgroundAfter != 0:
			return "run_in_background returns at once, so auto_background_after has nothing to wait for: drop it"
		}
		return ""
	}
	var asked []string
	if p.Command != "" {
		asked = append(asked, "command")
	}
	if p.Reset {
		asked = append(asked, "reset")
	}
	if len(asked) < 2 {
		return ""
	}
	return fmt.Sprintf("set %s in one call; send one per call, %s first",
		strings.Join(asked, " and "), asked[0])
}

// bareSleepRe matches a command that is nothing but a sleep: it burns
// the call's wall-clock while waiting for nothing.
var bareSleepRe = regexp.MustCompile(`^\s*sleep(\s+\d+(\.\d+)?[a-z]*)?\s*$`)

// sleepNotice is what the model gets instead of the wasted call.
const sleepNotice = "a bare sleep just burns wall-clock: an empty call waits for the terminal's next event on its own (output, a finished command, a question, a full-screen program), and waiting on a condition belongs in the command that checks it - a watch or a poll loop - not in sleep"

// bareSleepCommand reports, as a message for the model, when the call
// is nothing but a sleep. Everything the sleep might be standing in for
// is already a feature of the session or belongs to a checking command;
// there is no call in which honouring it is the right move.
func bareSleepCommand(p ShellParams) string {
	if !bareSleepRe.MatchString(p.Command) {
		return ""
	}
	return sleepNotice
}

// shellLabel is what the call is called in the UI and in the message
// metadata: the first line of what was typed, or a name for the calls
// that type nothing - a poll, a reset. The model is not asked to
// describe a call; the command line describes itself.
func shellLabel(p ShellParams) string {
	switch {
	case p.Reset:
		return "reset terminal session"
	case p.Command != "":
		return firstLine(p.Command)
	default:
		return "poll terminal session"
	}
}

// firstLine is a one-line stand-in for a command with no description:
// its first line, shortened to something that fits a label.
func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return stringext.Truncate(line, 60, "…")
}

// NewShellTool builds the shell tool, or returns nil when no shell
// could be identified to run. A terminal nobody can name is not a
// terminal the model should be told it has: the description would have
// to lie about which shell it is writing for, and the session would open
// against a guess or not at all. ShellAvailable answers the same
// question without building anything.
func NewShellTool(workingDir, owner string, questions question.Service, tracker filetracker.Service, background BackgroundJobStarter) fantasy.AgentTool {
	shellPath, ok := term.Shell()
	if !ok {
		return nil
	}
	// Commands run in a persistent terminal session (see pty.go): a real
	// PTY whose shell state and sudo credential survive across calls,
	// warm-started on first use.
	// Sessions are scoped to the owner - the agent's ID plus the dispatch
	// (session) the call runs in - so every agent, and every concurrent
	// dispatch of the same agent, drives its own shell: none of them can
	// type into, reset or pollute another's.
	return fantasy.NewParallelAgentTool(
		ShellToolName,
		shellDescription(shellPath, workingDir),
		func(ctx context.Context, params ShellParams, call fantasy.ToolCall) (fantasy.ToolResponse, error) {
			// Determine working directory
			// A relative working_dir is relative to the workspace, not to
			// whatever directory the process happens to run in.
			execWorkingDir := workingDir
			if params.WorkingDir != "" {
				execWorkingDir = filepathext.SmartJoin(workingDir, params.WorkingDir)
			}

			// Everything synchronous goes through the persistent terminal
			// session, used the way a person uses one: whatever is in
			// command is typed at it - a command line when the shell is
			// at its prompt, text and keys for the program when one is
			// running - and an empty call waits for the next thing to
			// happen. The session decides which of those it is.
			if conflict := conflictingShellInputs(params); conflict != "" {
				return fantasy.NewTextErrorResponse(conflict), nil
			}
			if params.Command != "" {
				if notice := bareSleepCommand(params); notice != "" {
					return fantasy.NewTextErrorResponse(notice), nil
				}
			}
			name, err := sessionName(params.Session)
			if err != nil {
				return fantasy.NewTextErrorResponse(err.Error()), nil
			}

			startTime := time.Now()
			if params.RunInBackground {
				return runBackgroundShell(ctx, background, params, execWorkingDir, startTime), nil
			}
			waitSeconds := clampWaitSeconds(params.AutoBackgroundAfter)

			// Files the command names are stat-checked around the call: one
			// it rewrites is one the session just wrote itself, so the edit
			// tool can trust a following match against them without a
			// re-read in between.
			var trackedPaths []string
			var trackedStamps map[string]fileStamp
			if params.Command != "" {
				trackedPaths = shellCommandFiles(params.Command, execWorkingDir)
				trackedStamps = stampPaths(trackedPaths)
			}

			var result PTYResult
			session := ptyRunnerFor(owner, GetSessionFromContext(ctx), name, execWorkingDir, shellPath, questions)
			switch {
			case params.Reset:
				result, err = session.Reset(ctx)
			case params.Command != "":
				stopStream := streamShellOutput(ctx, session, call.ID, params.Command)
				result, err = session.Type(ctx, params.Command, waitSeconds)
				stopStream()
			default:
				result, err = session.PollFor(ctx, waitSeconds)
			}
			if err != nil {
				return fantasy.ToolResponse{}, fmt.Errorf("terminal session: %w", err)
			}
			certifyShellMutations(ctx, tracker, GetSessionFromContext(ctx), trackedStamps, trackedPaths)

			stdout := TruncateOutput(result.Output)

			// The dying shell's last words are usually a payload of
			// their own, but when they are the output this call is
			// already reporting, reuse that truncation instead of
			// measuring the same bytes a second time.
			var exitOutput string
			if result.ShellExit != nil {
				exitOutput = truncateAfter(result.ShellExit.Output, result.Output, stdout)
			}

			outcome := shellOutcome(params, result)
			rows, cols := session.Size()
			header := shellHeader(outcome, params, result, rows, cols)

			// The best knowledge of where the session is: the last
			// command's sentinel, else the last completed command on
			// this session, else the directory it was opened in.
			cwd := cmp.Or(result.Cwd, session.knownCwd(), execWorkingDir)

			metadata := ShellResponseMetadata{
				StartTime:        startTime.UnixMilli(),
				EndTime:          time.Now().UnixMilli(),
				Output:           stdout,
				Description:      shellLabel(params),
				WorkingDirectory: cwd,
				Session:          name,
				ExitCode:         result.ExitCode,
				Outcome:          outcome,
			}
			if result.ShellExit != nil {
				metadata.ShellExitCode = result.ShellExit.Code
			}

			var sb strings.Builder
			// This says the shell state the model was counting on is
			// not the shell state it got, which it cannot work out from
			// the output alone. Everything else it can. The verdict -
			// what the dead shell printed on its way out and how it
			// died - rides the same call, so a program that exited
			// unwatched still gets its outcome to the model.
			if result.ShellExit != nil {
				sb.WriteString(shellExitNote(result.ShellExit, exitOutput))
				sb.WriteString("\n")
			}
			if note := session.oomNote(); note != "" {
				sb.WriteString(note)
				sb.WriteString("\n")
			}
			if header != "" {
				sb.WriteString(header)
				sb.WriteString("\n")
			}
			if stdout != "" {
				sb.WriteString(stdout)
			} else if header == "" && result.ShellExit == nil {
				sb.WriteString(ShellNoOutput)
			}
			// Only when the shell actually moved: see ptyRunner.cwdIfMoved.
			if moved := session.cwdIfMoved(cwd); moved != "" {
				fmt.Fprintf(&sb, "\n\n<cwd>%s</cwd>", normalizeWorkingDir(moved))
			}
			return fantasy.WithResponseMetadata(fantasy.NewTextResponse(sb.String()), metadata), nil
		},
	)
}

// streamShellOutput mirrors a running command's undrained output into the
// live stream registry, so the transcript can show it as it arrives. The
// sample is read through the terminal's Pending and cleaned the same way a
// result is, which keeps the command's echo and the shell's sentinel out of
// the view. stop ends the stream; the call's own result is authoritative
// from then on.
func streamShellOutput(ctx context.Context, run *ptyRunner, callID, command string) (stop func()) {
	if callID == "" {
		return func() {}
	}
	terminal, err := run.terminal(ctx)
	if err != nil {
		return func() {}
	}
	echo := strings.Split(strings.TrimSuffix(command, "\n"), "\n")
	shellStreamBegin(callID)
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		ticker := time.NewTicker(shellStreamPollInterval)
		defer ticker.Stop()
		lastLen := -1
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				// A full-screen program's raw stream is a redraw log,
				// not output; the settled result shows its screen.
				if terminal.AltScreen() {
					continue
				}
				pending := terminal.Pending()
				// Cleaning is linear in the undrained buffer, so a
				// tick that found nothing new has nothing to do.
				if len(pending) == lastLen {
					continue
				}
				lastLen = len(pending)
				shellStreamSet(callID, run.clean(string(pending), echo))
			}
		}
	})
	return func() {
		close(done)
		wg.Wait()
		shellStreamEnd(callID)
	}
}

// runBackgroundShell starts a job and answers the call at once: the job
// outlives the call, so the response names where to find it rather than
// carrying its output.
func runBackgroundShell(ctx context.Context, starter BackgroundJobStarter, params ShellParams, workingDir string, startTime time.Time) fantasy.ToolResponse {
	if starter == nil {
		return fantasy.NewTextErrorResponse("background jobs are unavailable: this agent has no job registry")
	}
	job, err := starter.StartBackgroundJob(ctx, GetSessionFromContext(ctx), params.Command, workingDir)
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error())
	}
	metadata := ShellResponseMetadata{
		StartTime:        startTime.UnixMilli(),
		EndTime:          time.Now().UnixMilli(),
		Description:      shellLabel(params),
		WorkingDirectory: workingDir,
		Outcome:          ShellOutcomeRunning,
		Background:       true,
		JobID:            job.ID,
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "[background job %s started; it keeps running on its own]", job.ID)
	sb.WriteString("\nIts output and exit code arrive through the wait tool, with no polling.")
	fmt.Fprintf(&sb, "\nFull log: %s", job.LogPath)
	return fantasy.WithResponseMetadata(fantasy.NewTextResponse(sb.String()), metadata)
}

func shellOutcome(params ShellParams, res PTYResult) ShellOutcome {
	switch {
	case params.Reset:
		return ShellOutcomeReset
	case res.Interrupted:
		return ShellOutcomeInterrupted
	case res.Queued:
		return ShellOutcomeQueued
	case res.WhileBusy:
		return ShellOutcomeBusy
	case res.Waiting:
		return ShellOutcomeWaiting
	case res.AltScreen:
		return ShellOutcomeFullscreen
	case res.Running:
		return ShellOutcomeRunning
	case res.ExitCode != nil:
		return ShellOutcomeExited
	case res.ShellExit != nil:
		return ShellOutcomeShellExited
	default:
		return ShellOutcomeIdle
	}
}

// shellHeader names the state the call ended in and nothing else. What
// to do about each state belongs to the model, which knows how
// terminals work; repeating it on every call would spend context on
// advice it did not ask for.
func shellHeader(outcome ShellOutcome, params ShellParams, res PTYResult, rows, cols int) string {
	switch outcome {
	case ShellOutcomeInterrupted:
		return "[interrupted]"
	case ShellOutcomeQueued:
		return queuedHeader(res)
	case ShellOutcomeBusy:
		return "[another command holds the session; its screen follows]"
	case ShellOutcomeWaiting:
		return waitingHeader(res)
	case ShellOutcomeFullscreen:
		if res.Unchanged {
			return "[full-screen program; screen unchanged]"
		}
		return fmt.Sprintf("[full-screen program; %dx%d screen follows]", cols, rows)
	case ShellOutcomeRunning:
		switch {
		case res.Output != "":
			return "[still running; an empty call waits for it]"
		case res.ShellExit == nil:
			return runningHeader(res)
		}
	case ShellOutcomeExited:
		if *res.ExitCode != 0 {
			return fmt.Sprintf("[exit %d]", *res.ExitCode)
		}
	case ShellOutcomeReset:
		return resetHeader(res)
	case ShellOutcomeIdle:
		if res.Output == "" && params.Command == "" {
			return "[no new output]"
		}
	case ShellOutcomeShellExited:
	}
	return ""
}

// queuedHeader is the header for a call whose text was queued rather
// than typed. The depth rides along once there is more than the one
// line, so a caller can tell a queue that will drain from one that
// never will.
func queuedHeader(res PTYResult) string {
	if res.QueuedCount > 1 {
		return fmt.Sprintf("[queued behind %d commands; the shell runs them when the current command exits]", res.QueuedCount)
	}
	return "[queued; the shell runs it when the current command exits]"
}

// waitingHeader is the header for a call that found the session's
// foreground blocked on input. An ordinary wait names the state and
// nothing else. A wait that has stopped changing - the same verdict
// call after call, or typed input nothing consumes - says so and names
// the way out: an agent reading the same line again has no other
// signal that polling is the failure, and the loop of identical polls
// it breaks has cost hundreds of calls in the wild.
func waitingHeader(res PTYResult) string {
	if res.InputPending > 0 {
		return fmt.Sprintf("[waiting for input, but %d bytes of typed input are still unread: nothing is consuming input; send \\u0003 (ctrl-c) to break out, or reset: true for a fresh shell]", res.InputPending)
	}
	if res.waitEscalated() {
		return fmt.Sprintf("[waiting for input; no change across %d calls and %ds: the program may be wedged; send \\u0003 (ctrl-c) to interrupt it, or reset: true for a fresh shell]", res.WaitStreak, res.WaitSeconds)
	}
	return "[waiting for input]"
}

// runningHeader is the header for a call whose wait budget ran out on
// a command still holding the terminal. Output to show is progress and
// names itself; silence is the state. A silence that has stopped
// changing - the same nothing, call after call - is the running
// verdict's share of the poll-loop trap waitingHeader escalates out
// of, and gets the same treatment: name the wedge and the way out,
// because the caller reading the same line again has nothing else to
// go on.
func runningHeader(res PTYResult) string {
	if res.runEscalated() {
		return fmt.Sprintf("[still running with no output across %d calls and %ds: it may be wedged; send \\u0003 (ctrl-c) to interrupt it, or reset: true for a fresh shell]", res.RunStreak, res.RunSeconds)
	}
	return "[still running, idle]"
}

// resetHeader is the header for a call that reset its session. It
// names what else went with the shell when there was something: the
// queue had promised those lines would run, and the model that queued
// them is owed the count.
func resetHeader(res PTYResult) string {
	if res.QueuedDropped > 0 {
		return fmt.Sprintf("[session reset; %d queued command%s dropped with it]", res.QueuedDropped, plural(res.QueuedDropped))
	}
	return "[session reset]"
}

func plural(n int) string {
	if n == 1 {
		return ""
	}
	return "s"
}

// shellExitNote is what the model is told when its call landed on a
// session whose shell had exited: the state that shell held is gone,
// and what the shell printed on its way out is attached when the call
// that watched it die did not already report it. output is that final
// output already truncated (empty when the shell printed none): the
// caller decides whether it needs measuring, so a payload the call
// reports twice is measured once.
func shellExitNote(v *shellExit, output string) string {
	var b strings.Builder
	b.WriteString("[shell had exited")
	switch {
	case v.Code != nil:
		fmt.Fprintf(&b, " (exit code %d)", *v.Code)
	case v.Reason != "":
		fmt.Fprintf(&b, " (%s)", v.Reason)
	}
	b.WriteString("; a fresh one replaced it and kept none of its state]")
	if output != "" {
		b.WriteString("\nIts final output:\n")
		b.WriteString(output)
	}
	return b.String()
}

// measureWidth is the one full measurement TruncateOutput makes of a
// payload: a grapheme scan of the whole string. It is a variable so a
// test can pin that a call measures once, rather than deriving the
// width it already has a second time.
var measureWidth = ansi.StringWidth

func TruncateOutput(content string) string {
	// Measured once: the width is what decides truncation and what
	// offsets the tail, and scanning a 5 MB payload again for it is the
	// most expensive thing this function used to do.
	width := measureWidth(content)
	if width <= MaxOutputLength {
		return content
	}

	// Keep a short head and a long tail. What went wrong is almost
	// always at the end - the failing test, the compiler error, the
	// stack trace - while the head is usually preamble, so splitting the
	// budget evenly spends half of it on lines nobody needs.
	headLength := MaxOutputLength / 8
	start := ansi.Truncate(content, headLength, "")
	end := ansi.TruncateLeft(content, width-(MaxOutputLength-headLength), "")

	truncatedLinesCount := max(strings.Count(content, "\n")-strings.Count(start, "\n")-strings.Count(end, "\n"), 0)
	return fmt.Sprintf("%s\n\n... [%d lines truncated] ...\n\n%s", start, truncatedLinesCount, end)
}

// truncateAfter truncates content, reusing done when content is the
// very payload done was truncated from. One call can report the same
// bytes twice - as its output and as a dying shell's last words - and
// the second must not measure it again.
func truncateAfter(content, same, done string) string {
	if content != "" && content == same {
		return done
	}
	return TruncateOutput(content)
}

func normalizeWorkingDir(path string) string {
	if runtime.GOOS == "windows" {
		path = strings.ReplaceAll(path, fsext.WindowsWorkingDirDrive(), "")
	}
	return filepath.ToSlash(path)
}

// ShellAvailable reports whether a shell could be identified to run a
// terminal session in. Callers assembling a tool set use it to leave
// the shell tool out rather than advertising one that cannot open.
// PrewarmShell opens the default terminal session the shell tool will
// use for owner's calls in sessionID, if it is not open already, without
// waiting for it: the shell's startup then overlaps whatever comes before
// the first command instead of delaying it. It is a no-op when no shell
// can be identified.
func PrewarmShell(workingDir, owner, sessionID string, questions question.Service) {
	shellPath, ok := term.Shell()
	if !ok {
		return
	}
	name, _ := sessionName("")
	ptyRunnerFor(owner, sessionID, name, workingDir, shellPath, questions)
}

func ShellAvailable() bool {
	_, ok := term.Shell()
	return ok
}

// clampWaitSeconds turns the call's auto_background_after into a wait
// budget the runner can honor: the default when unset or nonsense, and
// never past the runner's hard ceiling, since a budget beyond it would
// only promise a wait the runner will not keep.
func clampWaitSeconds(requested int) int {
	if requested <= 0 {
		return DefaultAutoBackgroundAfter
	}
	return min(requested, int(ptyMaxWait/time.Second))
}
