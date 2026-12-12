package tools

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/envvars"
	"github.com/stubbedev/harness/internal/pubsub"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/term"
)

// newTestRunner opens a runner over a real /bin/sh session in a temp
// directory: fast, deterministic, no rc files.
func newTestRunner(t *testing.T) *ptyRunner {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh on this platform")
	}
	return newRunnerWithShell(t, "/bin/sh")
}

// newBracketedPasteRunner opens a runner over a shell that asks for bracketed
// paste. Whether a shell asks is the shell's business, not ours -- /bin/sh is
// dash on Debian and bash 3.2 on macOS, and a bash built without readline asks
// for nothing either -- so try the shells this machine has and skip when none
// of them turns the mode on.
func newBracketedPasteRunner(t *testing.T) *ptyRunner {
	t.Helper()
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh on this platform")
	}
	candidates := []string{"/bin/bash"}
	if p, err := exec.LookPath("bash"); err == nil {
		candidates = append(candidates, p)
	}
	candidates = append(candidates, "/bin/sh")

	for _, shell := range candidates {
		if _, err := os.Stat(shell); err != nil {
			continue
		}
		// The shell's own startup hook turns its line editor off, and
		// with it bracketed paste; typed setup keeps the editor, as it is
		// for the shells that have no hook.
		r := newTypedRunnerWithShell(t, shell)
		if r.session.BracketedPaste() {
			return r
		}
		// Nil out the session so the runner's cleanup does not close it twice.
		r.session.Close()
		r.session = nil
	}
	t.Skip("no shell on this machine asks for bracketed paste")
	return nil
}

// newRunnerWithShell opens a runner over the given shell in a temp directory.
func newRunnerWithShell(t *testing.T, shell string) *ptyRunner {
	t.Helper()
	return openRunner(t, shell, &ptyRunner{cwd: t.TempDir()})
}

// newTypedRunnerWithShell is newRunnerWithShell with the setup typed at
// the shell rather than handed to its startup hook.
func newTypedRunnerWithShell(t *testing.T, shell string) *ptyRunner {
	t.Helper()
	return openRunner(t, shell, &ptyRunner{cwd: t.TempDir(), typedSetup: true})
}

func openRunner(t *testing.T, shell string, r *ptyRunner) *ptyRunner {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("pty sessions are unsupported on windows")
	}
	path, err := exec.LookPath(shell)
	require.NoError(t, err)
	r.shell = path
	t.Cleanup(func() {
		if r.session != nil {
			r.session.Close()
		}
	})
	// Open synchronously so tests observe the session directly. Go through
	// terminal() rather than ensureSessionLocked: the latter needs r.mu,
	// which the warm-start goroutine in ptyRunnerFor also takes.
	_, err = r.terminal(t.Context())
	require.NoError(t, err)
	return r
}

func requireSessionShell(t *testing.T, r *ptyRunner, shell string) {
	t.Helper()
	res, err := r.Type(t.Context(), `printf '%s:%s:%s' "${0##*/}" "${ZSH_VERSION:+zsh}" "${BASH_VERSION:+bash}"`, 10)
	require.NoError(t, err)
	got := strings.Split(res.Output, ":")
	require.Len(t, got, 3, "unexpected identity output %q", res.Output)
	name := filepath.Base(shell)
	require.Equal(t, name, got[0], "the session runs %s, not the shell that launched the test", shell)
	require.Equal(t, name == "zsh", got[1] == "zsh", "$ZSH_VERSION in a %s session: %q", name, res.Output)
	if name == "bash" {
		require.Equal(t, "bash", got[2], "$BASH_VERSION in a bash session")
	}
}

func TestPtyRunner_RunEcho(t *testing.T) {
	r := newTestRunner(t)

	res, err := r.Type(t.Context(), "echo hello", 10)
	require.NoError(t, err)
	require.NotNil(t, res.ExitCode)
	require.Equal(t, 0, *res.ExitCode)
	require.Equal(t, "hello", res.Output)
	require.False(t, res.Running)
	require.NotEmpty(t, res.Cwd)
}

func TestPtyRunner_RunNonzeroExit(t *testing.T) {
	r := newTestRunner(t)

	res, err := r.Type(t.Context(), "false", 10)
	require.NoError(t, err)
	require.NotNil(t, res.ExitCode)
	require.Equal(t, 1, *res.ExitCode)
}

func TestPtyRunner_StatePersistsAcrossCalls(t *testing.T) {
	r := newTestRunner(t)

	_, err := r.Type(t.Context(), "export PTY_TEST_VAR=persisted", 10)
	require.NoError(t, err)

	res, err := r.Type(t.Context(), "printf %s \"$PTY_TEST_VAR\"", 10)
	require.NoError(t, err)
	require.Equal(t, "persisted", res.Output)
}

func TestPtyRunner_CwdTracks(t *testing.T) {
	r := newTestRunner(t)

	sub := filepath.Join(r.cwd, "sub")
	require.NoError(t, os.MkdirAll(sub, 0o755))

	res, err := r.Type(t.Context(), "cd sub", 10)
	require.NoError(t, err)
	// The shell reports the directory it is actually in, which is the
	// resolved one: on macOS the temp directory lives under /var, a
	// symlink to /private/var, so comparing the two spellings literally
	// fails there while testing nothing about tracking the cd.
	require.Equal(t, resolved(t, sub), resolved(t, res.Cwd))
}

// resolved is a path with every symlink along it followed, so two
// spellings of the same directory compare equal.
func resolved(t *testing.T, path string) string {
	t.Helper()
	real, err := filepath.EvalSymlinks(path)
	require.NoError(t, err)
	return real
}

func TestPtyRunner_StillRunning(t *testing.T) {
	r := newTestRunner(t)

	res, err := r.Type(t.Context(), "sleep 5", 1)
	require.NoError(t, err)
	require.True(t, res.Running)
	require.Nil(t, res.ExitCode)

	// Interrupt the sleeper so the session is clean for teardown.
	_, err = r.Type(t.Context(), "\x03", 10)
	require.NoError(t, err)
}

// A command line typed while a silent command holds the session is
// queued, not typed into the running program's tty - where it would sit
// until the command exited and then run unwatched. The next poll that
// finds the shell at its prompt delivers it.
//
// Queueing needs to know that the foreground reads nothing: the job's
// wait point on Linux, the tty's echo state everywhere else the termios
// is observable. Windows can observe neither, so it keeps the pre-queue
// typing and the test skips there.
func TestPtyRunner_CommandBehindSilentCommandQueues(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("queueing needs the foreground's input state, unobservable over ConPTY")
	}
	r := newTestRunner(t)

	started, err := r.Type(t.Context(), "sleep 3", 1)
	require.NoError(t, err)
	require.True(t, started.Running)

	queued, err := r.Type(t.Context(), "echo queued-ran", 5)
	require.NoError(t, err)
	require.True(t, queued.Queued, "a command line behind a silent command queues instead of typing in")

	// Poll until the queue is delivered: an early poll sees the sleep
	// out, one that finds the shell idle runs the queued command.
	delivered := false
	for range 50 {
		res, err := r.Poll(t.Context())
		require.NoError(t, err)
		if strings.Contains(res.Output, "queued-ran") {
			delivered = true
			break
		}
		if !res.Running && !res.Queued {
			time.Sleep(200 * time.Millisecond)
		}
	}
	require.True(t, delivered, "the queued command was never delivered")

	// And the session is clean: the delivered command really ran at the
	// shell, with its exit code recovered.
	res, err := r.Type(t.Context(), "echo after", 10)
	require.NoError(t, err)
	require.Contains(t, res.Output, "after")
}

// A poll over a command left running holds until the command reaches an
// event worth reporting - here its exit - rather than handing back a
// chunk at the first pause and leaving the caller to poll again.
func TestPtyRunner_PollWaitsThroughPausesToTheExitCode(t *testing.T) {
	r := newTestRunner(t)

	started, err := r.Type(t.Context(), "sleep 2; echo chunk; sleep 2; echo done", 1)
	require.NoError(t, err)
	require.True(t, started.Running)

	final, err := r.Poll(t.Context())
	require.NoError(t, err)
	require.NotNil(t, final.ExitCode, "one poll carries the command to its exit code")
	require.Equal(t, 0, *final.ExitCode)
	require.Contains(t, final.Output, "chunk")
	require.Contains(t, final.Output, "done")
}

// Output alone does not lease a wait forever: a program that prints a
// heartbeat but does no work is reported running once the streaming
// bound passes, so a server left in the foreground gives the session
// back instead of holding the call to the hard ceiling.
func TestPtyRunner_HeartbeatWithoutWorkIsReportedRunning(t *testing.T) {
	r := newTestRunner(t)

	start := time.Now()
	res, err := r.Type(t.Context(), "while true; do echo beat; sleep 0.5; done", 1)
	require.NoError(t, err)
	require.True(t, res.Running)
	require.Nil(t, res.ExitCode)
	require.Less(t, time.Since(start), ptyStreamingWaitMin+15*time.Second, "the streaming bound, not the hard ceiling, ended the wait")
	require.Contains(t, res.Output, "beat")

	_, err = r.Type(t.Context(), "\x03", 10)
	require.NoError(t, err)
}

// Every line queued behind a busy command runs in the call that finds
// the shell idle, each under the line that ran it, so the caller does
// not spend one call per queued line.
func TestPtyRunner_QueuedLinesAllRunInOneCall(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("queueing needs the foreground's input state, unobservable over ConPTY")
	}
	r := newTestRunner(t)

	started, err := r.Type(t.Context(), "sleep 5", 1)
	require.NoError(t, err)
	require.True(t, started.Running)
	for _, line := range []string{"echo first-queued", "echo second-queued"} {
		queued, err := r.Type(t.Context(), line, 5)
		require.NoError(t, err)
		require.True(t, queued.Queued, line)
	}

	// The poll waits the sleep out and then runs both queued lines.
	res, err := r.Poll(t.Context())
	require.NoError(t, err)
	require.False(t, res.Running)
	require.Contains(t, res.Output, "$ echo first-queued\nfirst-queued")
	require.Contains(t, res.Output, "$ echo second-queued\nsecond-queued")
	require.Less(t, strings.Index(res.Output, "first-queued"), strings.Index(res.Output, "second-queued"))

	// Nothing is left behind: the next line runs on its own.
	after, err := r.Type(t.Context(), "echo after", 10)
	require.NoError(t, err)
	require.Contains(t, after.Output, "after")
	require.NotContains(t, after.Output, "queued")
}

func TestJoinResults(t *testing.T) {
	zero, one := 0, 1
	joined := joinResults(
		PTYResult{Output: "$ a\nfrom a\n", ExitCode: &zero},
		PTYResult{Output: "$ b\nfrom b", ExitCode: &one, Running: false},
		PTYResult{Output: "final", Running: true},
	)
	require.Equal(t, "$ a\nfrom a\n[exit 0]\n\n$ b\nfrom b\n[exit 1]\n\nfinal", joined.Output)
	require.True(t, joined.Running)
	require.Nil(t, joined.ExitCode)
	require.Equal(t, PTYResult{}, joinResults())
}

func TestClampWaitSeconds(t *testing.T) {
	require.Equal(t, DefaultAutoBackgroundAfter, clampWaitSeconds(0))
	require.Equal(t, DefaultAutoBackgroundAfter, clampWaitSeconds(-5))
	require.Equal(t, 30, clampWaitSeconds(30))
	require.Equal(t, int(ptyMaxWait/time.Second), clampWaitSeconds(1<<20))
}

// A command that stops to ask something is detected from the process
// state, not waited out to the budget: the call returns as waiting for
// input within a couple of seconds even with a minute of budget left.
//
// That detection reads the foreground job's state out of procfs, so it
// exists on Linux and nowhere else (see term.SampleJob). Everywhere
// else the call has nothing to detect with and falls back to its wait
// budget, reporting the command as still running - which is the
// behaviour asserted below, with a budget short enough to be worth
// waiting for.
func TestPtyRunner_RunReturnsWhenInputNeeded(t *testing.T) {
	r := newTestRunner(t)

	if runtime.GOOS != "linux" {
		res, err := r.Type(t.Context(), "read answer; echo \"got:$answer\"", 2)
		require.NoError(t, err)
		require.True(t, res.Running)
		require.Nil(t, res.ExitCode)

		done, err := r.Type(t.Context(), "hello\n", 10)
		require.NoError(t, err)
		require.Contains(t, done.Output, "got:hello")
		return
	}

	start := time.Now()
	res, err := r.Type(t.Context(), "read answer; echo \"got:$answer\"", 60)
	require.NoError(t, err)
	require.Less(t, time.Since(start), 20*time.Second, "the call should return on the quiet window, not the budget")
	require.True(t, res.Running)
	require.True(t, res.Waiting)
	require.Nil(t, res.ExitCode)

	done, err := r.Type(t.Context(), "hello\n", 10)
	require.NoError(t, err)
	require.Contains(t, done.Output, "got:hello")
}

// A command left running by a timed-out call becomes an orphan: polling
// waits for it to finish and reports its exit code and output, rather
// than returning an instant snapshot the caller has to keep re-taking.
func TestPtyRunner_PollWaitsForOrphanedCommand(t *testing.T) {
	r := newTestRunner(t)

	res, err := r.Type(t.Context(), "sleep 3; echo late", 1)
	require.NoError(t, err)
	require.True(t, res.Running)

	poll, err := r.Poll(t.Context())
	require.NoError(t, err)
	require.NotNil(t, poll.ExitCode, "the poll waited for the orphan to finish")
	require.Equal(t, 0, *poll.ExitCode)
	require.Contains(t, poll.Output, "late")
	require.False(t, poll.Running)
}

// A command that keeps producing output past its wait budget is making
// progress: the wait is leased forward and the call returns its real
// completion, not a still-running snapshot the agent would poll for.
func TestPtyRunner_StreamingCommandLeasesPastBudget(t *testing.T) {
	r := newTestRunner(t)

	res, err := r.Type(t.Context(), "for i in 1 2 3 4 5 6; do echo tick $i; sleep 0.4; done", 2)
	require.NoError(t, err)
	require.NotNil(t, res.ExitCode, "the lease should have carried the call to completion")
	require.Equal(t, 0, *res.ExitCode)
	require.False(t, res.Running)
	require.Contains(t, res.Output, "tick 6")
}

func TestPtyRunner_InputAnswersPrompt(t *testing.T) {
	r := newTestRunner(t)

	// A program reading stdin hangs a pipe-based runner; in the
	// terminal it just waits until Input feeds it.
	_, err := r.Type(t.Context(), "read answer; echo \"got:$answer\"", 1)
	require.NoError(t, err) // returns as still running

	res, err := r.Type(t.Context(), "hello\n", 10)
	require.NoError(t, err)
	require.Contains(t, res.Output, "got:hello")

	// Verify the session is back at a prompt.
	done, err := r.Type(t.Context(), "true", 10)
	require.NoError(t, err)
	require.NotNil(t, done.ExitCode)
}

// fakeAsk scripts the masked credential prompts: each Ask pops the next
// scripted answer (ErrCancelled once they run out) and records the
// request for assertions.
type fakeAsk struct {
	mu       sync.Mutex
	answers  []string
	requests []question.Request
}

func (f *fakeAsk) Ask(_ context.Context, req question.Request) ([]question.Answer, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, req)
	if len(f.answers) == 0 {
		return nil, question.ErrCancelled
	}
	answer := f.answers[0]
	f.answers = f.answers[1:]
	return []question.Answer{{QuestionID: req.Questions[0].ID, FillInText: answer}}, nil
}

func (f *fakeAsk) asks() []question.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]question.Request{}, f.requests...)
}

func (f *fakeAsk) Subscribe(context.Context) <-chan pubsub.Event[question.Request] { return nil }

func (f *fakeAsk) SubscribeNotifications(context.Context) <-chan pubsub.Event[question.Notification] {
	return nil
}

func (f *fakeAsk) Answer([]question.Answer) bool { return false }

func (f *fakeAsk) Cancel() bool { return false }

// newAskRunner opens a runner whose credential prompts are answered from
// a script.
func newAskRunner(t *testing.T, answers ...string) (*ptyRunner, *fakeAsk) {
	t.Helper()
	r := newTestRunner(t)
	ask := &fakeAsk{answers: answers}
	r.setState(func() { r.ask = ask })
	return r, ask
}

// detachPromptState disconnects the runner's prompt-state side channel
// before a wait is driven against a fake terminal: the fake stands in
// for the session only for the wait, and the real shell's account is
// one prompt ahead of the fake's world, which the reconciliation would
// read as a completion that never happened on it.
func detachPromptState(r *ptyRunner) {
	r.mu.Lock()
	r.promptFile = ""
	r.sentSeq = 0
	r.mu.Unlock()
}

// A localized sudo prompt - the shape the old English-only regex missed
// - opens the masked dialog: the text is prompt-shaped and the reader
// has switched the terminal to a hidden line. The answer goes to the
// terminal and neither the prompt nor the password reaches the output.
func TestPtyRunner_LocalizedSudoPromptOpensMaskedDialog(t *testing.T) {
	r, ask := newAskRunner(t, "hunter2")

	res, err := r.Type(t.Context(),
		`/bin/sh -c 'stty -echo; printf "[sudo] Passwort für stubbe: "; read pw; stty echo; printf ok'`, 30)
	require.NoError(t, err)
	require.Len(t, ask.asks(), 1)
	require.True(t, ask.asks()[0].Questions[0].Secret)
	require.NotNil(t, res.ExitCode)
	require.Equal(t, 0, *res.ExitCode)
	require.Equal(t, "ok", res.Output)
	require.NotContains(t, res.Output, "hunter2")
}

// sudo since 1.9 reads the password itself, keystroke by keystroke: echo
// off and canonical mode off together, which is also how every line
// editor reads. The prompt text is what settles it, so this opens the
// masked dialog like the canonical readers do.
func TestPtyRunner_RawModeSudoPromptOpensMaskedDialog(t *testing.T) {
	r, ask := newAskRunner(t, "hunter2")

	res, err := r.Type(t.Context(),
		`/bin/sh -c 'stty -echo -icanon; printf "[sudo] password for stubbe: "; read pw; stty echo icanon; printf ok'`, 30)
	require.NoError(t, err)
	require.Len(t, ask.asks(), 1)
	require.True(t, ask.asks()[0].Questions[0].Secret)
	require.NotNil(t, res.ExitCode)
	require.Equal(t, 0, *res.ExitCode)
	require.Equal(t, "ok", res.Output)
	require.NotContains(t, res.Output, "hunter2")
}

// A command that merely prints the word and exits must not open the
// dialog, even under a shell whose line editor leaves the idle terminal
// in the same raw, no-echo state sudo reads in: the shell's prompt
// marker says the command is over and nothing is asking.
func TestPtyRunner_PrintedPasswordUnderLineEditorIsNotMasked(t *testing.T) {
	r := newBracketedPasteRunner(t)
	ask := &fakeAsk{}
	r.setState(func() { r.ask = ask })

	res, err := r.Type(t.Context(), `printf 'db password: hunter2\n'`, 30)
	require.NoError(t, err)
	require.Empty(t, ask.asks())
	require.NotNil(t, res.ExitCode)
	require.Equal(t, 0, *res.ExitCode)
	require.Equal(t, "db password: hunter2", res.Output)
}

// A setuid job hides its wait point from this user, so once it goes
// quiet nothing says whether it is reading the terminal or sitting in
// PAM's fail delay after a rejected password. The runner holds the
// "waiting for input" verdict past that delay rather than handing the
// model a question that is about to answer itself.
func TestPtyRunner_BlindQuietJobIsNotWaitingRightAway(t *testing.T) {
	r, _ := newAskRunner(t)
	_, err := r.Type(t.Context(), "true", 10)
	require.NoError(t, err)

	blind := &blindSleeperTerm{since: time.Now()}
	detachPromptState(r)
	start := time.Now()
	res, err := r.awaitCompletion(t.Context(), blind, nil, 2)
	require.NoError(t, err)
	require.True(t, res.Running)
	require.False(t, res.Waiting, "a silent job with no visible wait point is not a question yet")
	require.GreaterOrEqual(t, time.Since(start), 1500*time.Millisecond, "the wait ran the budget out rather than deciding early")
}

// blindSleeperTerm is a terminal whose foreground job is asleep with
// echo on and an unreadable wait point - a setuid program between two
// password prompts - and never prints anything.
type blindSleeperTerm struct {
	stuckReaderTerm
	since time.Time
}

func (b *blindSleeperTerm) IdleFor() time.Duration { return time.Since(b.since) }

func (b *blindSleeperTerm) WaitForOutput(ctx context.Context, timeout time.Duration) bool {
	select {
	case <-ctx.Done():
	case <-time.After(timeout):
	}
	return false
}

func (b *blindSleeperTerm) SampleJob() term.JobActivity {
	return term.JobActivity{Observed: true, Asleep: true}
}

func (b *blindSleeperTerm) SecretRead() term.SecretReadState { return term.SecretReadNo }

func (b *blindSleeperTerm) ForegroundIsShell() bool { return false }

func (b *blindSleeperTerm) KillForeground() error { return nil }

// A generic Password: prompt - su, docker login and friends - opens the
// masked dialog even when nothing in the output says "password" in a
// language the text hint knows: the foreground job is blocked in a
// hidden-line read, which is the credential-reader state regardless of
// what its prompt says.
func TestPtyRunner_HiddenLineReadWithoutKnownPromptOpensMaskedDialog(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the quiet-window job inspection behind this test is Linux-only (see term.SampleJob)")
	}
	r, ask := newAskRunner(t, "hunter2")

	res, err := r.Type(t.Context(),
		`/bin/sh -c 'stty -echo; printf "Passord: "; read pw; stty echo; printf ok'`, 30)
	require.NoError(t, err)
	require.Len(t, ask.asks(), 1)
	require.NotNil(t, res.ExitCode)
	require.Equal(t, 0, *res.ExitCode)
	require.Equal(t, "ok", res.Output)
}

// A program that merely prints the word "password" while asking an
// ordinary question is not intercepted: its echo stays on, so the model
// gets the waiting-for-input result and answers with input.
func TestPtyRunner_PlainQuestionIsNotMasked(t *testing.T) {
	r, ask := newAskRunner(t)

	res, err := r.Type(t.Context(),
		`/bin/sh -c 'printf "Choose a password policy name: "; read name; printf "got:%s" "$name"'`, 30)
	require.NoError(t, err)
	require.Empty(t, ask.asks())
	require.Nil(t, res.ExitCode)
	if runtime.GOOS == "linux" {
		require.True(t, res.Waiting, "an ordinary question waits for input from the model")
	}

	// The explicit carriage return is the documented way to answer a
	// waiting program: it types as a keystroke. A newline instead makes
	// the text a multi-line paste, which queues when the foreground
	// claims to read nothing - true wherever the tty says so and procfs
	// does not (macOS) - and a program waiting for that very answer
	// would then never be answered.
	done, err := r.Type(t.Context(), "alpha\r", 10)
	require.NoError(t, err)
	require.Contains(t, done.Output, "got:alpha")
}

// A wrong password re-opens the masked dialog - the reader clears echo
// again for the retry - and the user is told the previous attempt was
// rejected. Neither attempt leaks into the output: echo was off.
func TestPtyRunner_WrongPasswordReopensMaskedDialog(t *testing.T) {
	r, ask := newAskRunner(t, "wrong-one", "open-sesame")

	// The command line spells out both prompts and the rejection, so
	// the tty echo of it carries text the prompt hint matches before
	// anything has asked for anything: the two dialogs here are the two
	// real reads, not the echo of the command that does them.
	res, err := r.Type(t.Context(),
		`/bin/sh -c 'stty -echo; printf "Password: "; read a; `+
			`printf "\nSorry, try again.\n"; printf "Password: "; read b; stty echo; `+
			`[ "$b" = open-sesame ] && printf ok || printf bad'`, 30)
	require.NoError(t, err)
	asks := ask.asks()
	require.Len(t, asks, 2)
	require.Contains(t, asks[1].Questions[0].Text, "previous attempt was rejected")
	require.NotNil(t, res.ExitCode)
	require.Equal(t, 0, *res.ExitCode)
	require.Equal(t, "ok", res.Output)
	require.NotContains(t, res.Output, "wrong-one")
	require.NotContains(t, res.Output, "open-sesame")
}

// An answer that the reader has not consumed yet does not re-open the
// dialog. The terminal looks exactly as it did when it asked - the job
// is still parked in a hidden-line read, still with echo off - until the
// reader is scheduled, which on a loaded machine can outlast the quiet
// window. Asking again there would ask the user for the same password a
// second time and call the first attempt rejected, and cancelling that
// second dialog kills the command.
func TestPtyRunner_UnconsumedAnswerDoesNotReopenDialog(t *testing.T) {
	r, ask := newAskRunner(t, "open-sesame")
	// Give the runner its sentinel; the fake terminal below stands in
	// for the session only for the wait.
	_, err := r.Type(t.Context(), "true", 10)
	require.NoError(t, err)

	stuck := &stuckReaderTerm{}
	detachPromptState(r)
	res, err := r.awaitCompletion(t.Context(), stuck, nil, 2)
	require.NoError(t, err)
	require.True(t, res.Running)

	require.Len(t, ask.asks(), 1, "the unanswered read is the same prompt, not a retry")
	require.Equal(t, [][]byte{[]byte("open-sesame\n")}, stuck.writes(),
		"the answer went out once and nothing cancelled the reader")
}

// stuckReaderTerm is a terminal whose foreground job sits in a
// hidden-line read and never says anything: output is quiet from the
// start, and what is written to it is never read back. Ctrl-c is the
// one thing it reacts to - the reader it stands for would die - so a
// runner that cancels its way out of the wait ends the test instead of
// spinning in it.
type stuckReaderTerm struct {
	mu     sync.Mutex
	sent   [][]byte
	killed bool
}

func (s *stuckReaderTerm) Send(b []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(b) == 1 && b[0] == 0x03 {
		s.killed = true
		return nil
	}
	s.sent = append(s.sent, append([]byte(nil), b...))
	return nil
}

func (s *stuckReaderTerm) writes() [][]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([][]byte{}, s.sent...)
}

func (s *stuckReaderTerm) reading() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return !s.killed
}

func (s *stuckReaderTerm) WaitForAny(context.Context, []term.Pattern, time.Duration) int {
	return -1
}

func (s *stuckReaderTerm) WaitForAnyOrQuiet(context.Context, []term.Pattern, time.Duration, time.Duration) (int, bool) {
	return -1, true
}

func (s *stuckReaderTerm) WaitForOutput(context.Context, time.Duration) bool { return false }

func (s *stuckReaderTerm) WaitForQuiet(context.Context, time.Duration, time.Duration) bool {
	return true
}

func (s *stuckReaderTerm) Drain() []byte          { return nil }
func (s *stuckReaderTerm) Pending() []byte        { return nil }
func (s *stuckReaderTerm) PendingLen() int        { return 0 }
func (s *stuckReaderTerm) Alive() bool            { return true }
func (s *stuckReaderTerm) AltScreen() bool        { return false }
func (s *stuckReaderTerm) Screen() string         { return "" }
func (s *stuckReaderTerm) BracketedPaste() bool   { return false }
func (s *stuckReaderTerm) Paste(string) error     { return nil }
func (s *stuckReaderTerm) Size() (int, int)       { return term.DefaultSize() }
func (s *stuckReaderTerm) IdleFor() time.Duration { return time.Minute }

func (s *stuckReaderTerm) SampleJob() term.JobActivity {
	return term.JobActivity{
		Observed:      s.reading(),
		Asleep:        true,
		InputWait:     true,
		WchanReadable: true,
	}
}

func (s *stuckReaderTerm) SecretRead() term.SecretReadState {
	if !s.reading() {
		return term.SecretReadNo
	}
	return term.SecretReadYes
}

func (s *stuckReaderTerm) ForegroundIsShell() bool { return false }
func (s *stuckReaderTerm) KillForeground() error   { return nil }

func (s *stuckReaderTerm) PendingInput() int { return 0 }

func (s *stuckReaderTerm) DiscardPendingInput() {}

func (s *stuckReaderTerm) ResetWaitSample()        {}
func (s *stuckReaderTerm) RescanFromStart()        {}
func (s *stuckReaderTerm) ExitStatus() (int, bool) { return 0, false }
func (s *stuckReaderTerm) Close()                  {}

func TestPtyRunner_MultilineCommand(t *testing.T) {
	r := newTestRunner(t)

	res, err := r.Type(t.Context(), "for i in 1 2 3\ndo echo $i\ndone", 10)
	require.NoError(t, err)
	// Multiline commands work like any other: the prompt marker comes
	// back when the whole thing has run.
	require.Contains(t, res.Output, "1")
	require.Contains(t, res.Output, "3")
}

func TestPtyRunner_LongOutputKeepsTail(t *testing.T) {
	r := newTestRunner(t)

	res, err := r.Type(t.Context(), "seq 1 500", 15)
	require.NoError(t, err)
	require.NotNil(t, res.ExitCode)
	require.Contains(t, res.Output, "499")
	require.Contains(t, res.Output, "500")
}

func TestPtyRunner_EchoStripped(t *testing.T) {
	r := newTestRunner(t)

	res, err := r.Type(t.Context(), "echo distinctivestring", 10)
	require.NoError(t, err)
	// The echoed command line is stripped; only the output remains.
	require.Equal(t, "distinctivestring", res.Output)
	require.Equal(t, 1, len(regexp.MustCompile("distinctivestring").FindAllString(res.Output, -1)))
}

func TestEchoDebris(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		line string
		echo string
		want bool
	}{
		{"exact", "echo hi", "echo hi", true},
		{"prompt prefix", "sh-5.3$ echo hi", "echo hi", true},
		// zle echoes the line, then the syntax-highlighting redisplay
		// reprints it on the same line.
		{"redraw, whole copy", "echo helloecho hello", "echo hello", true},
		{"redraw, partial copy", "echo helloecho", "echo hello", true},
		{"redraw, skipped runs", `which zsh; echo "SHELL=$SHELL"; ps -o comm= -p $PPIDwhich; echo "SHELL=$SHELL"; ps -o -p $PPID`, `which zsh; echo "SHELL=$SHELL"; ps -o comm= -p $PPID`, true},
		// Real output that merely echoes fragments of the command is kept.
		{"output shorter than command", "echo", "echo hello", false},
		{"output ending with sent text", "got:hello", "hello", false},
		{"output starting mid-command", "hello", "echo hello", false},
		{"repeated junk", "nananananananana", "banana", false},
		// Near-identical output must not consume the previous echo entry
		// off by one: the divergent byte is too short a run to be a
		// redraw fragment, and a false match here stalls the echo scan
		// and leaks the rest of a large heredoc's echo.
		{"next line against stale echo", "line 011: payload", "line 010: payload", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, echoDebris(tc.line, tc.echo))
		})
	}
}

// The echo of a command line arrives a piece at a time, and a piece of
// it that says "password:" is not a program asking for one - so the
// half-arrived echo has to be recognised as the command it is, prompt
// and all, well before the whole line is on the wire.
func TestEchoStarted(t *testing.T) {
	t.Parallel()

	const cmd = `/bin/sh -c 'stty -echo; printf "Password: "; read a'`

	cases := []struct {
		name string
		line string
		want bool
	}{
		{"whole command", cmd, true},
		{"half arrived", `/bin/sh -c 'stty -echo; printf "Passw`, true},
		{"behind the prompt", "sh-5.3$ " + cmd, true},
		{"behind the prompt, half arrived", `sh-5.3$ /bin/sh -c 'stty -echo; printf "Password: `, true},
		// What a program prints is output, however much of the
		// command's own vocabulary it repeats.
		{"the prompt the command prints", "Password: ", false},
		{"output quoting the command", `read a' failed`, false},
		{"empty", "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, echoStarted(tc.line, []string{cmd}))
		})
	}
}

// zshPromptSp is what zsh prints before every prompt when the
// partial-line marker (PROMPT_SP) is on: a highlighted %, a space fill
// to the last column, then carriage returns that erase it again. Stripped
// of escapes it frames real output with "%" plus whitespace, at the
// start (the prompt before the command, undrained) and the end (the
// prompt after it).
func zshPromptSp(fill int) string {
	return "\x1b[1m\x1b[7m%\x1b[27m\x1b[1m\x1b[0m" + strings.Repeat(" ", fill) +
		"\r \r\r\x1b[0m\x1b[27m\x1b[24m\x1b[J\x1b]133;A\a\x1b[K\x1b[?1h\x1b=\x1b[?2004h"
}

// TestPtyCleanZshStream runs clean() over raw zsh byte streams captured
// from a real session: zle echoes a character, backspaces over it and
// redisplays the command with per-character color codes and
// cursor-forward skips, and prompts wrap output in PROMPT_SP markers.
// The cleaned output must be the command's output alone.
func TestPtyCleanZshStream(t *testing.T) {
	t.Parallel()

	r := &ptyRunner{sentinel: newSentinel(posixDialect)}

	cases := []struct {
		name string
		raw  string
		echo []string
		want string
	}{
		{
			name: "echo",
			raw: zshPromptSp(215) +
				"e\becho hello\x1b[10D\x1b[36me\x1b[36mc\x1b[36mh\x1b[36mo\x1b[39m\x1b[6C" +
				"\x1b[?1l\x1b>\x1b[?2004l\r\r\nhello\r\n" + zshPromptSp(215) +
				r.sentinel.cmd + "\r\n",
			echo: []string{"echo hello"},
			want: "hello",
		},
		{
			// zle recoloring the command word with backspaces rather than
			// a cursor-back sequence, then skipping over the rest.
			name: "backspace redraw",
			raw: "e\becho hi\b\b\b\b\b\b\b\x1b[36me\x1b[36mc\x1b[36mh\x1b[36mo\x1b[39m\x1b[3C" +
				"\x1b[?1l\x1b>\x1b[?2004l\r\r\nhi\r\n" + zshPromptSp(215) +
				r.sentinel.cmd + "\r\n",
			echo: []string{"echo hi"},
			want: "hi",
		},
		{
			name: "partial line",
			raw: "p\bprintf %s partial-output\x1b[24D\x1b[36mp\x1b[36mr\x1b[36mi\x1b[36mn\x1b[36mt\x1b[36mf\x1b[39m \x1b[33m%\x1b[33ms\x1b[39m\x1b[15C" +
				"\x1b[?1l\x1b>\x1b[?2004l\r\r\npartial-output" + zshPromptSp(215) +
				r.sentinel.cmd + "\r\n",
			echo: []string{"printf %s partial-output"},
			want: "partial-output",
		},
		{
			name: "long command",
			raw: "l\bls /home/x/internal/shell/\x1b[26D\x1b[36ml\x1b[36ms\x1b[39m \x1b[4m/\x1b[4mh\x1b[4mo\x1b[4mm\x1b[4me\x1b[24m\x1b[?1l\x1b>\x1b[?2004l\r\r\n" +
				"background.go    shell.go\r\nstream.go         run.go\r\n" + zshPromptSp(215) +
				r.sentinel.cmd + "\r\n",
			echo: []string{"ls /home/x/internal/shell/"},
			want: "background.go    shell.go\nstream.go         run.go",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, r.clean(tc.raw, tc.echo))
		})
	}
}

// TestPtyRunner_ZshUserShell runs commands through a real zsh with the
// user's rc files loaded: zle line editing, zsh-syntax-highlighting
// redisplay and the PROMPT_SP partial-line marker all echo far more than
// the command. The cleaned output must still be the command's output
// alone - no doubled command, no "%" framing, no filler whitespace.
func TestPtyRunner_ZshUserShell(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh not installed")
	}
	r := newRunnerWithShell(t, "zsh")
	requireSessionShell(t, r, "zsh")

	res, err := r.Type(t.Context(), "echo hello-zsh", 15)
	require.NoError(t, err)
	require.NotNil(t, res.ExitCode)
	require.Equal(t, 0, *res.ExitCode)
	require.Equal(t, "hello-zsh", res.Output)

	res, err = r.Type(t.Context(), "printf %s partial-zsh", 15)
	require.NoError(t, err)
	require.Equal(t, "partial-zsh", res.Output)
}

// Command blocks are sourced from a file per runner: two runners under
// the same registry key - every runner a test opens has the empty one,
// and two test binaries share the scratch root - must not source each
// other's commands, and closing a runner takes its file away.
func TestPtyRunner_CommandFilePerRunner(t *testing.T) {
	t.Setenv(envvars.ScratchDir, scratchRootForTest(t))
	a, b := &ptyRunner{}, &ptyRunner{}

	pathA, err := a.ensureCommandFile(posixDialect)
	require.NoError(t, err)
	pathB, err := b.ensureCommandFile(posixDialect)
	require.NoError(t, err)
	require.NotEqual(t, pathA, pathB, "runners under one key share a command file")
	require.Equal(t, ".sh", filepath.Ext(pathA))

	again, err := a.ensureCommandFile(posixDialect)
	require.NoError(t, err)
	require.Equal(t, pathA, again, "a runner keeps its command file across commands")

	a.Close()
	require.NoFileExists(t, pathA)
	require.FileExists(t, pathB)
}

// Each shell generation gets its own prompt-state file: opening the
// next one deletes the last, and closing the runner deletes the current
// one, so a long-lived process does not accumulate a file per shell.
func TestPtyRunner_PromptStateFileRemoved(t *testing.T) {
	t.Setenv(envvars.ScratchDir, scratchRootForTest(t))
	r := &ptyRunner{}

	_, err := r.openPromptState()
	require.NoError(t, err)
	first := r.promptFile
	require.FileExists(t, first)

	_, err = r.openPromptState()
	require.NoError(t, err)
	second := r.promptFile
	require.NotEqual(t, first, second, "each shell generation gets a fresh file")
	require.NoFileExists(t, first)
	require.FileExists(t, second)

	r.Close()
	require.NoFileExists(t, second)
	require.Empty(t, r.promptFile)
}

// A shell opened without its prompt-state file would run with every
// reconciliation silently answering no, so a file that cannot be
// created fails the open and says where.
func TestPtyRunner_PromptStateFileFailureIsReported(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	t.Setenv(envvars.ScratchDir, blocker)
	r := &ptyRunner{}

	env, err := r.openPromptState()
	require.ErrorContains(t, err, "prompt-state")
	require.ErrorContains(t, err, blocker)
	require.Empty(t, env)
	require.Empty(t, r.promptFile)
}

// A multiline command written straight into a line editor is mangled:
// zle echoes each line as it arrives, then redisplays it, toggling
// bracketed paste around every prompt - raw echo debris (blank lines,
// bells, doubled fragments) that survives cleaning. Commands a plain
// line cannot carry are run from a file instead, so the line editor
// never sees them. The issue's case: a heredoc whose body is many
// lines of code.
func TestPtyRunner_ZshUserShellHeredoc(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh not installed")
	}
	t.Setenv("ZDOTDIR", t.TempDir())
	r := newRunnerWithShell(t, "zsh")
	requireSessionShell(t, r, "zsh")

	cmd := "cat > file.txt <<'EOF'\npackage main\n\nfunc main() {}\nEOF\ncat file.txt"
	res, err := r.Type(t.Context(), cmd, 15)
	require.NoError(t, err)
	require.NotNil(t, res.ExitCode)
	require.Equal(t, 0, *res.ExitCode)
	// The file's content must round-trip intact: that is the paste-
	// delivery contract. How much zle echo debris survives cleaning
	// varies with the zsh version, so pin the body, not the exact
	// output.
	require.Contains(t, res.Output, "package main\n\nfunc main() {}",
		"a heredoc's body goes into the file, not the output")
}

// Input is the literal keystrokes: nothing is parsed out of a command.
// A heredoc whose body names keys in angle brackets - the exact shape
// the old key parser rewrote into control bytes, corrupting both the
// file and the heredoc - reaches the file with every word intact.
func TestPtyRunner_HeredocWithAngleBracketText(t *testing.T) {
	r := newTestRunner(t)

	body := "press <enter> to run, <ctrl+c> to stop, <tab> completes"
	cmd := "cat > notes.txt <<'EOF'\n" + body + "\nEOF\ncat notes.txt"
	res, err := r.Type(t.Context(), cmd, 15)
	require.NoError(t, err)
	require.NotNil(t, res.ExitCode)
	require.Equal(t, 0, *res.ExitCode)
	require.Contains(t, res.Output, body,
		"angle-bracket text is content, not keystrokes")
}

// runHeredocRoundTrip writes a heredoc of the given line count through
// the runner and checks the contract end to end: the command succeeds,
// and the byte count the shell reports for the file is the byte count
// of the body - the whole heredoc reached the filesystem byte for byte,
// and nothing of the block leaked into the output around the count.
func runHeredocRoundTrip(t *testing.T, r *ptyRunner, lines int) {
	t.Helper()

	var body strings.Builder
	for i := range lines {
		fmt.Fprintf(&body, "line %03d: %s\n", i, strings.Repeat("payload ", 12))
	}
	cmd := "cat > heredoc.txt <<'EOF'\n" + body.String() + "EOF\nwc -c < heredoc.txt"
	res, err := r.Type(t.Context(), cmd, 30)
	require.NoError(t, err)
	require.NotNil(t, res.ExitCode)
	require.Equal(t, 0, *res.ExitCode, "output: %q", res.Output)
	size := strings.TrimSpace(res.Output)
	written, err := strconv.Atoi(size)
	require.NoError(t, err, "wc output: %q", size)
	require.Equal(t, body.Len(), written,
		"the whole heredoc must reach the file byte for byte")
}

// A heredoc far past what a terminal takes as keystrokes must still run
// whole: a block this size goes to the session's scratch directory and
// the shell sources it, so delivery does not depend on any terminal's
// appetite for typed bytes, and every byte has to come out the far end
// - in the file, and nothing but the file's byte count in the output.
func TestPtyRunner_BigHeredoc(t *testing.T) {
	r := newTestRunner(t)

	runHeredocRoundTrip(t, r, 400)
}

// A heredoc in the mid range - far past what fits a screen, far under
// what used to reach the scratch directory - is the size zone terminals
// mangled: every byte of it went in as keystrokes and came back as an
// echo the result had to strip, and echoes have lost bytes under a slow
// reader no matter how the send was paced. The file has no such
// appetite: it round-trips byte for byte, and the output is nothing
// but the byte count.
func TestPtyRunner_MidsizeHeredoc(t *testing.T) {
	r := newTestRunner(t)

	runHeredocRoundTrip(t, r, 60)
}

// The bracketed-paste line editor is where midsize blocks mangled for
// certain: the whole block went to the editor as one paste, and its
// echo of the block - the entire body, redelivered into the output
// around the byte count - is what the result used to depend on
// draining whole. Blocks are run from a file now, so a shell that asks
// for bracketed paste never sees the block at all.
func TestPtyRunner_MidsizeHeredocOnBracketedPasteShell(t *testing.T) {
	r := newBracketedPasteRunner(t)

	runHeredocRoundTrip(t, r, 60)
}

func tabIndentedHeredocCommand() (string, []string) {
	var cmd strings.Builder
	var bodies []string
	for i := range 3 {
		var body strings.Builder
		fmt.Fprintf(&body, "package p%d\n\ntype T struct {\n\tName\tstring\n\tf\tint\t// f%d\n}\n\nfunc F%d() {\n", i, i, i)
		for j := range 40 {
			fmt.Fprintf(&body, "\tif x := %d; x > %d {\n\t\treturn\n\t}\n", j, i)
		}
		body.WriteString("}\n")
		bodies = append(bodies, body.String())
		fmt.Fprintf(&cmd, "cat > f%d.go <<'EOF'\n%sEOF\nsleep 0.2\n", i, body.String())
	}
	cmd.WriteString("cat f0.go f1.go f2.go | wc -c\necho done")
	return cmd.String(), bodies
}

func requireTabIndentedHeredocs(t *testing.T, r *ptyRunner) {
	t.Helper()
	cmd, bodies := tabIndentedHeredocCommand()
	require.Greater(t, len(cmd), 4<<10)
	res, err := r.Type(t.Context(), cmd, 30)
	require.NoError(t, err)
	require.NotNil(t, res.ExitCode, "output: %q", res.Output)
	require.Equal(t, 0, *res.ExitCode, "output: %q", res.Output)
	total := 0
	for i, body := range bodies {
		got, err := os.ReadFile(filepath.Join(r.cwd, fmt.Sprintf("f%d.go", i)))
		require.NoError(t, err)
		require.Equal(t, body, string(got))
		total += len(body)
	}
	require.Contains(t, res.Output, strconv.Itoa(total))
	require.Contains(t, res.Output, "done")
}

func TestPtyRunner_TabIndentedHeredocsRunFromFile(t *testing.T) {
	requireTabIndentedHeredocs(t, newTestRunner(t))
}

func TestPtyRunner_ZshTabIndentedHeredocsRunFromFile(t *testing.T) {
	if _, err := exec.LookPath("zsh"); err != nil {
		t.Skip("zsh not installed")
	}
	r := newRunnerWithShell(t, "zsh")
	requireSessionShell(t, r, "zsh")
	requireTabIndentedHeredocs(t, r)
}

func TestRenderLines(t *testing.T) {
	t.Parallel()

	cases := map[string]string{
		"e\becho hello": "echo hello",
		// A backspace moves the cursor; it does not erase what it passes.
		"x\b":   "x",
		"üü\bn": "ün",
		// zle recoloring a line: back over it, reprint the command word,
		// skip forward over the rest.
		"e\becho hi\b\b\b\b\b\b\b\x1b[36me\x1b[36mc\x1b[36mh\x1b[36mo\x1b[39m\x1b[3C": "echo hi",
		"echo hello\x1b[10D\x1b[36mecho\x1b[39m\x1b[6C":                               "echo hello",
		"abc\x1b[2D\x1b[K":   "a",
		"abc\x1b[2G\x1b[1K!": " !c",
		"a\x1b[3Cb":          "a   b",
		"漢字\b\bx":            "漢x ",
		"no escapes":         "no escapes",
		"\x1b]133;A\a$ ls":   "$ ls",
		"one\ntwo\b\bo":      "one\ntoo",
	}
	for raw, want := range cases {
		require.Equal(t, want, renderLines(raw), "%q", raw)
	}
}

func TestPtyCredPromptPattern(t *testing.T) {
	t.Parallel()

	match := []string{
		"[sudo] password for stubbe: ",
		"[sudo] Passwort für stubbe: ",
		"[sudo] Mot de passe de stubbe : ",
		"sudo password for root: ",
		"Password: ",
		"Current password: ",
		"Enter passphrase for key '/home/u/.ssh/id_ed25519': ",
		"PIN: ",
	}
	for _, s := range match {
		require.True(t, credPromptRe.MatchString(s), "should match %q", s)
	}
	noMatch := []string{
		"the password is hunter2", // a value, not a prompt
		"passwordless login enabled",
		"pinning: true",
		// A rejection is not a question: the reader prints it before it
		// re-prompts, and the prompt it prints next is what opens the
		// dialog (see TestPtyRunner_WrongPasswordReopensMaskedDialog).
		"Sorry, try again.",
	}
	for _, s := range noMatch {
		require.False(t, credPromptRe.MatchString(s), "should not match %q", s)
	}
	// Ordinary output that merely looks prompt-shaped matches the hint;
	// the echo-bit confirmation is what keeps it from being intercepted
	// (see TestPtyRunner_PlainQuestionIsNotMasked).
	require.True(t, credPromptRe.MatchString("some password for fun: "))
}

func TestPtySentinelParsing(t *testing.T) {
	t.Parallel()

	s := newSentinel(posixDialect)
	tag, _, _ := strings.Cut(strings.TrimPrefix(s.cmd, "printf '__exit_"), ":")
	require.Len(t, tag, 16)

	require.True(t, s.loose.MatchString("__exit_"+tag+":0@"))
	require.True(t, s.parse.MatchString("__exit_"+tag+":12@/tmp/x__"))
	m := s.parse.FindStringSubmatch("__exit_" + tag + ":-1@/home__")
	require.Equal(t, "-1", m[1])
	require.Equal(t, "/home", m[2])

	// The echoed sentinel command must not match (format specifiers).
	require.False(t, s.parse.MatchString(s.cmd))
	require.False(t, s.loose.MatchString(s.cmd))

	// A marker printed by something else - another session, a log line -
	// is not this session's answer.
	other := newSentinel(posixDialect)
	require.False(t, s.parse.MatchString("__exit_deadbeefdeadbeef:0@/tmp__"))
	require.False(t, s.parse.MatchString(other.cmd))
	require.NotEqual(t, s.cmd, other.cmd)
}

func TestPtyRunnerIdleReapAndCap(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh on this platform")
	}

	ptyRunnersMu.Lock()
	saved := ptyRunners
	ptyRunners = map[string]*ptyRunner{}
	ptyRunnersMu.Unlock()
	t.Cleanup(func() {
		ptyRunnersMu.Lock()
		for _, r := range ptyRunners {
			r.Close()
		}
		ptyRunners = saved
		ptyRunnersMu.Unlock()
	})

	// Fill to the cap: one runner per session name.
	for i := range ptyMaxRunners {
		name := fmt.Sprintf("s%d", i)
		r := ptyRunnerFor("test", "", name, t.TempDir(), "/bin/sh", nil)
		if _, err := r.terminal(t.Context()); err != nil {
			t.Fatalf("open %d: %v", i, err)
		}
	}
	ptyRunnersMu.Lock()
	require.Len(t, ptyRunners, ptyMaxRunners)
	ptyRunnersMu.Unlock()

	// One more evicts the most idle.
	time.Sleep(10 * time.Millisecond)
	r := ptyRunnerFor("test", "", "fresh", t.TempDir(), "/bin/sh", nil)
	_, err := r.terminal(t.Context())
	require.NoError(t, err)
	ptyRunnersMu.Lock()
	require.Len(t, ptyRunners, ptyMaxRunners)
	ptyRunnersMu.Unlock()

	// An idle-beyond-timeout runner is reaped on the next sweep.
	ptyRunnersMu.Lock()
	var victim *ptyRunner
	for _, cand := range ptyRunners {
		if cand != r {
			victim = cand
			break
		}
	}
	require.NotNil(t, victim)
	victim.setIdleSince(time.Now().Add(-ptyIdleTimeout - time.Minute))
	ptyRunnersMu.Unlock()

	ptyRunnersMu.Lock()
	ptyReap()
	ptyRunnersMu.Unlock()

	ptyRunnersMu.Lock()
	defer ptyRunnersMu.Unlock()
	require.Len(t, ptyRunners, ptyMaxRunners-1)
	_, stillThere := ptyRunners[r.key]
	require.True(t, stillThere, "the just-used runner must survive the reap")
}

// Output a call leaves behind belongs to that call. A backgrounded job
// that prints after its call returned, or a prompt the previous command
// left in the buffer, must not surface in the next command's result:
// before each command the session is fenced down to a known point.
func TestPtyRunner_EarlierOutputStaysOutOfTheNextCall(t *testing.T) {
	r := newTestRunner(t)

	_, err := r.Type(t.Context(), "(sleep 1; echo LATE) &", 10)
	require.NoError(t, err)

	// Let the backgrounded job print into the session while no call is
	// waiting on it.
	time.Sleep(1500 * time.Millisecond)

	res, err := r.Type(t.Context(), "echo second", 10)
	require.NoError(t, err)
	require.NotNil(t, res.ExitCode)
	require.Equal(t, 0, *res.ExitCode)
	require.Equal(t, "second", res.Output, "a command reports its own output and nothing else")
}

// Each owner (agent) gets its own set of sessions: the same directory
// under two owners yields two independent runners, and re-resolving
// one owner's primary returns the same runner again.
func TestPtyRunner_OwnersGetSeparateSessions(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh on this platform")
	}

	ptyRunnersMu.Lock()
	saved := ptyRunners
	ptyRunners = map[string]*ptyRunner{}
	ptyRunnersMu.Unlock()
	t.Cleanup(func() {
		ptyRunnersMu.Lock()
		for _, r := range ptyRunners {
			r.Close()
		}
		ptyRunners = saved
		ptyRunnersMu.Unlock()
	})

	a := ptyRunnerFor("agent-a", "", "main", t.TempDir(), "/bin/sh", nil)
	b := ptyRunnerFor("agent-b", "", "main", a.cwd, "/bin/sh", nil)
	require.NotSame(t, a, b, "two owners in one directory must not share a session")
	require.Same(t, a, ptyRunnerFor("agent-a", "", "main", a.cwd, "/bin/sh", nil), "one owner resolves back to its own runner")
}

// Concurrent dispatches of one agent type share no terminal: the
// session ID from the tool context (unique per agent-tool dispatch)
// keys the runner, so a sibling's command cannot be typed into another
// dispatch's running program. Cleanup still closes every session the
// agent holds, and no agent's ID can close another's (exact match, not
// prefix: "fast" must not close "fast2").
func TestPtyRunner_DispatchesGetSeparateSessions(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh on this platform")
	}

	ptyRunnersMu.Lock()
	saved := ptyRunners
	ptyRunners = map[string]*ptyRunner{}
	ptyRunnersMu.Unlock()
	t.Cleanup(func() {
		ptyRunnersMu.Lock()
		for _, r := range ptyRunners {
			r.Close()
		}
		ptyRunners = saved
		ptyRunnersMu.Unlock()
	})

	cwd := t.TempDir()
	d1 := ptyRunnerFor("fast", "msg1$$call1", "main", cwd, "/bin/sh", nil)
	d2 := ptyRunnerFor("fast", "msg2$$call2", "main", cwd, "/bin/sh", nil)
	require.NotSame(t, d1, d2, "two dispatches of one agent must not share a terminal")
	require.Same(t, d1, ptyRunnerFor("fast", "msg1$$call1", "main", cwd, "/bin/sh", nil), "one dispatch resolves back to its own runner")

	ptyRunnersMu.Lock()
	require.Len(t, ptyRunners, 2)
	d2key := d2.key
	ptyRunnersMu.Unlock()

	// A same-prefixed sibling agent is untouched by fast's cleanup.
	other := ptyRunnerFor("fast2", "", "main", cwd, "/bin/sh", nil)
	closeOwnerSessions("fast")
	ptyRunnersMu.Lock()
	_, d2Gone := ptyRunners[d2key]
	_, otherAlive := ptyRunners[other.key]
	require.False(t, d2Gone, "fast's dispatch sessions must be closed with the agent")
	require.True(t, otherAlive, "fast2 must keep its sessions when fast closes its own")
	for _, r := range ptyRunners {
		r.Close()
	}
	ptyRunnersMu.Unlock()
}

func TestCloseTerminalSessionsOfClosesEveryDirectoryOfOneDispatch(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh on this platform")
	}

	ptyRunnersMu.Lock()
	saved := ptyRunners
	ptyRunners = map[string]*ptyRunner{}
	ptyRunnersMu.Unlock()
	t.Cleanup(func() {
		ptyRunnersMu.Lock()
		for _, r := range ptyRunners {
			r.Close()
		}
		ptyRunners = saved
		ptyRunnersMu.Unlock()
	})

	worktree := t.TempDir()
	source := t.TempDir()
	inWorktree := ptyRunnerFor("fast", "child-1", "main", worktree, "/bin/sh", nil)
	inSource := ptyRunnerFor("fast", "child-1", "source", source, "/bin/sh", nil)
	sibling := ptyRunnerFor("fast", "child-2", "main", source, "/bin/sh", nil)

	CloseTerminalSessionsUnder(worktree)
	ptyRunnersMu.Lock()
	_, sourceAlive := ptyRunners[inSource.key]
	ptyRunnersMu.Unlock()
	require.True(t, sourceAlive, "a directory sweep misses a terminal the child opened elsewhere")

	CloseTerminalSessionsOf("child-1")
	CloseTerminalSessionsOf("")
	ptyRunnersMu.Lock()
	defer ptyRunnersMu.Unlock()
	_, worktreeAlive := ptyRunners[inWorktree.key]
	_, sourceAlive = ptyRunners[inSource.key]
	_, siblingAlive := ptyRunners[sibling.key]
	require.False(t, worktreeAlive)
	require.False(t, sourceAlive, "every terminal of the finished dispatch must close, wherever it was opened")
	require.True(t, siblingAlive, "another dispatch keeps its terminals")
}

// Reset is the way out of a session that cannot be talked down: the
// shell is killed and a fresh one takes its place, so everything the
// old one held is gone and commands work again.
func TestPtyRunner_ResetStartsAFreshShell(t *testing.T) {
	r := newTestRunner(t)
	_, err := r.Type(t.Context(), "export PTY_RESET_VAR=before", 10)
	require.NoError(t, err)

	_, err = r.Reset(t.Context())
	require.NoError(t, err)

	res, err := r.Type(t.Context(), "printf %s \"$PTY_RESET_VAR\"", 10)
	require.NoError(t, err)
	require.Equal(t, "", res.Output, "the new shell has none of the old one's state")

	alive, err := r.Type(t.Context(), "echo alive", 10)
	require.NoError(t, err)
	require.Equal(t, "alive", alive.Output)
	require.NotNil(t, alive.ExitCode)
	require.Equal(t, 0, *alive.ExitCode)
}

// A command left running does not survive a reset: killing the shell is
// the point, and the session comes back usable rather than busy.
func TestPtyRunner_ResetClearsARunningCommand(t *testing.T) {
	r := newTestRunner(t)

	res, err := r.Type(t.Context(), "sleep 30", 1)
	require.NoError(t, err)
	require.True(t, res.Running)

	reset, err := r.Reset(t.Context())
	require.NoError(t, err)
	require.Zero(t, reset.QueuedDropped, "nothing was queued")
	require.True(t, r.shellIdle(r.session), "a reset session is free")

	done, err := r.Type(t.Context(), "echo back", 10)
	require.NoError(t, err)
	require.Equal(t, "back", done.Output)
}

// A shell without a line editor - dash, or bash built without readline -
// sends no bracketed-paste marker before its prompt, so the only thing
// separating a command's output from the prompt behind it is the prompt
// marker itself. Output that did not end in a newline must survive
// that: before the marker was split on, it glued onto the echoed exit
// sentinel, matched the sentinel, and was dropped with it.
func TestPtyRunner_CleanKeepsUnterminatedOutputWithoutBracketedPaste(t *testing.T) {
	r := &ptyRunner{cwd: t.TempDir()}
	r.sentinel = newSentinel(posixDialect)
	r.promptRe = ptyPromptRe

	cmd := `printf %s "$PTY_TEST_VAR"`
	// What a paste-less shell puts on the wire: the echoed command, the
	// output with no trailing newline, the prompt marker, then the echo
	// of the sentinel and its answer.
	// collectResult cuts the sentinel answer off before cleaning, so
	// what arrives here ends with the echo of the sentinel command.
	raw := cmd + "\r\npersisted" + "\x1b]133;A\x07" + r.sentinel.cmd + "\r\n"

	require.Equal(t, "persisted", r.clean(raw, []string{cmd}))
}

func TestPtyRunner_CleanDropsPromptAndSentinelLines(t *testing.T) {
	r := &ptyRunner{cwd: t.TempDir()}
	r.sentinel = newSentinel(posixDialect)
	r.promptRe = ptyPromptRe

	cmd := "echo hello"
	raw := cmd + "\r\nhello\r\n\x1b]133;A\x07" + r.sentinel.cmd + "\r\n" +
		"\x1b]133;A\x07" + r.sentinel.begin + "\r\n"

	require.Equal(t, "hello", r.clean(raw, []string{cmd}),
		"prompt markers, the exit sentinel and the fence are bookkeeping, not output")
}

// TestPtyRunner_CwdIfMoved pins the rule the shell response relies on: the
// working directory is announced when it changes and stays silent when it
// does not, so a persistent session does not restate its own state on every
// call.
func TestPtyRunner_CwdIfMoved(t *testing.T) {
	t.Parallel()

	r := &ptyRunner{cwd: "/repo"}

	require.Empty(t, r.cwdIfMoved("/repo"), "the directory the session opened in is already known")
	require.Empty(t, r.cwdIfMoved(""), "a call with no sentinel announces nothing")
	require.Equal(t, "/repo/sub", r.cwdIfMoved("/repo/sub"), "a move is announced")
	require.Empty(t, r.cwdIfMoved("/repo/sub"), "staying put is not announced again")
	require.Equal(t, "/repo", r.cwdIfMoved("/repo"), "moving back is a move too")
}

// A shell that dies unwatched - here by running exit as the last thing
// it does - leaves no completion sentinel, so its verdict (the output
// it printed with nobody waiting, and the shell process's own exit
// status) is captured when the next call finds the session dead,
// delivered exactly once, and the session comes back fresh.
func TestPtyRunner_ExitVerdictDeliveredOnNextCall(t *testing.T) {
	r := newTestRunner(t)

	started, err := r.Type(t.Context(), "export PTY_VERDICT_VAR=here; sleep 2; echo DYING-LATE; exit 5", 1)
	require.NoError(t, err)
	require.True(t, started.Running)

	// The shell dies while nobody is watching.
	time.Sleep(3100 * time.Millisecond)

	verdict, err := r.Poll(t.Context())
	require.NoError(t, err)
	require.NotNil(t, verdict.ShellExit, "the poll delivers the dead shell's verdict")
	require.NotNil(t, verdict.ShellExit.Code)
	require.Equal(t, 5, *verdict.ShellExit.Code)
	require.Contains(t, verdict.ShellExit.Output, "DYING-LATE")

	// Delivered once, and the fresh shell has none of the old state.
	after, err := r.Type(t.Context(), "echo alive", 10)
	require.NoError(t, err)
	require.Nil(t, after.ShellExit)
	require.Equal(t, "alive", after.Output)

	state, err := r.Type(t.Context(), `printf %s "$PTY_VERDICT_VAR"`, 10)
	require.NoError(t, err)
	require.Equal(t, "", state.Output, "the fresh shell keeps none of the dead one's state")
}

// A shell killed by a signal has no exit code; the verdict says how it
// died instead.
func TestPtyRunner_SignalledShellReportsHowItDied(t *testing.T) {
	r := newTestRunner(t)

	_, err := r.Type(t.Context(), "kill -9 $$", 10)
	require.NoError(t, err)

	res, err := r.Type(t.Context(), "echo back", 10)
	require.NoError(t, err)
	require.NotNil(t, res.ShellExit)
	require.Nil(t, res.ShellExit.Code, "a signalled shell has no exit code")
	require.NotEmpty(t, res.ShellExit.Reason)
	require.Equal(t, "back", res.Output)
}

// Deliver-then-reap: a session whose shell has exited is swept only
// after a call for it has carried the verdict to the agent, however far
// past any wall-clock grace that call sits; the idle timeout is the
// only backstop.
func TestPtyRunner_ExitedSessionKeptUntilVerdictDelivered(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh on this platform")
	}

	ptyRunnersMu.Lock()
	saved := ptyRunners
	ptyRunners = map[string]*ptyRunner{}
	ptyRunnersMu.Unlock()
	t.Cleanup(func() {
		ptyRunnersMu.Lock()
		for _, r := range ptyRunners {
			r.Close()
		}
		ptyRunners = saved
		ptyRunnersMu.Unlock()
	})

	r := ptyRunnerFor("test", "", "doomed", t.TempDir(), "/bin/sh", nil)
	if _, err := r.terminal(t.Context()); err != nil {
		t.Fatalf("open: %v", err)
	}
	_, err := r.Type(t.Context(), "exit 3", 10)
	require.NoError(t, err)

	// Far past the old wall-clock exit grace (but short of the idle
	// backstop), the sweep keeps the session: its verdict is
	// undelivered.
	ptyRunnersMu.Lock()
	r.setIdleSince(time.Now().Add(-(ptyIdleTimeout - time.Minute)))
	ptyReap()
	_, kept := ptyRunners[r.key]
	ptyRunnersMu.Unlock()
	require.True(t, kept, "an exited session is kept until its verdict is delivered")

	res, err := r.Type(t.Context(), "echo delivered", 10)
	require.NoError(t, err)
	require.NotNil(t, res.ShellExit)
	require.NotNil(t, res.ShellExit.Code)
	require.Equal(t, 3, *res.ShellExit.Code)

	// Delivered: the session lives by the idle rule alone, and the
	// delivering call refreshed its clock.
	ptyRunnersMu.Lock()
	ptyReap()
	_, kept = ptyRunners[r.key]
	ptyRunnersMu.Unlock()
	require.True(t, kept, "a delivered session lives by the idle rule alone")
}

// Sessions start with pagers replaced by cat and color off: output
// here is read by the model, not paged for a person.
func TestPtyRunner_SessionStartsWithPagersAndColorOff(t *testing.T) {
	r := newTestRunner(t)

	res, err := r.Type(t.Context(), `printf %s "$PAGER:$GIT_PAGER:$NO_COLOR:$CLICOLOR"`, 10)
	require.NoError(t, err)
	require.Equal(t, "cat:cat:1:0", res.Output)
}

// The waiting streak is a pure state machine over the runner's state
// lock, so its contract is pinned without a terminal at all, on every
// platform: noteWaiting counts consecutive verdicts from the first,
// any evidence of life clears it, and so does a replaced shell. The
// terminal-level escalation test that drives it lives in
// pty_wait_linux_test.go - the wedge verdict it needs is kernel-backed
// only there.
func TestWaitingStreakStateMachine(t *testing.T) {
	t.Parallel()
	r := &ptyRunner{}

	streak, waited := r.noteWaiting()
	require.Equal(t, 1, streak)
	require.Less(t, waited, time.Second)
	streak, _ = r.noteWaiting()
	require.Equal(t, 2, streak)

	r.clearStuck()
	streak, waited = r.noteWaiting()
	require.Equal(t, 1, streak, "a wait after evidence of life counts from itself")
	require.Less(t, waited, time.Second)

	r.mu.Lock()
	r.clearStuckLocked()
	r.mu.Unlock()
	r.mu.Lock()
	require.Zero(t, r.waiting.streak)
	require.Zero(t, r.runningIdle.streak, "a reset ends the running streak with the session it belongs to")
	r.mu.Unlock()
}

// PrewarmShell opens the session the shell tool's first call will use,
// in the background, and a later prewarm reuses it.
func TestPrewarmShellOpensDefaultSession(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh on this platform")
	}
	t.Setenv("SHELL", "/bin/sh")

	ptyRunnersMu.Lock()
	saved := ptyRunners
	ptyRunners = map[string]*ptyRunner{}
	ptyRunnersMu.Unlock()
	t.Cleanup(func() {
		ptyRunnersMu.Lock()
		for _, r := range ptyRunners {
			r.Close()
		}
		ptyRunners = saved
		ptyRunnersMu.Unlock()
	})

	cwd := t.TempDir()
	PrewarmShell(cwd, "coder", "session-1", nil)
	name, err := sessionName("")
	require.NoError(t, err)
	key := runnerKey(shellOwner("coder", "session-1"), name)
	ptyRunnersMu.Lock()
	r := ptyRunners[key]
	ptyRunnersMu.Unlock()
	require.NotNil(t, r, "prewarm did not create the default session's runner")
	require.Eventually(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.session != nil && r.session.Alive()
	}, 10*time.Second, 10*time.Millisecond, "the prewarmed shell never opened")

	PrewarmShell(cwd, "coder", "session-1", nil)
	require.Same(t, r, ptyRunnerFor("coder", "session-1", name, cwd, "/bin/sh", nil), "a second prewarm opened another runner")
}
