package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"charm.land/fantasy"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/filetracker"
)

// TestShellStreamKeepsABoundedTail pins the live stream's contract: it
// retains only the tail, keeps whole lines, and reports a version that only
// moves when the retained output changes.
func TestShellStreamKeepsABoundedTail(t *testing.T) {
	t.Parallel()

	const callID = "stream-tail"
	shellStreamBegin(callID)
	t.Cleanup(func() { shellStreamEnd(callID) })

	shellStreamSet(callID, strings.Repeat("x", shellStreamWindow)+"\nlast line\n")
	output, version, ok := ShellStreamOutput(callID)
	require.True(t, ok)
	require.LessOrEqual(t, len(output), shellStreamWindow)
	require.Contains(t, output, "last line")
	require.NotContains(t, output, strings.Repeat("x", shellStreamWindow), "the head must be dropped")

	shellStreamSet(callID, output)
	_, unchanged, _ := ShellStreamOutput(callID)
	require.Equal(t, version, unchanged, "an unchanged snapshot must not move the version")

	shellStreamEnd(callID)
	_, _, ok = ShellStreamOutput(callID)
	require.False(t, ok, "a settled call has no live stream")
}

func TestShellTool_DefaultAutoBackgroundThreshold(t *testing.T) {
	requireTerminalSession(t)
	workingDir := t.TempDir()
	tool := newShellToolForTest(t, workingDir)
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	resp := runShellTool(t, tool, ctx, ShellParams{
		Command: "echo done",
	})

	require.False(t, resp.IsError)
	var meta ShellResponseMetadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	require.Contains(t, meta.Output, "done")
}

// A bare sleep burns the call's wall-clock while waiting for nothing:
// the call is refused with the way out (poll empty; wait on conditions
// inside the command that checks them), and a sleep inside a compound
// command still runs.
func TestShellTool_BareSleepIsRefused(t *testing.T) {
	requireTerminalSession(t)
	workingDir := t.TempDir()
	tool := newShellToolForTest(t, workingDir)
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	resp := runShellTool(t, tool, ctx, ShellParams{
		Command: "sleep 5",
	})
	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "an empty call waits")

	resp = runShellTool(t, tool, ctx, ShellParams{
		Command: "sleep 0.1 && echo done",
	})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "done")
}

// A single agent juggles named sessions: a long-lived program holds one
// terminal while another keeps serving commands, and the program's exit
// frees its session for new commands.
func TestShellTool_NamedSessionsJuggle(t *testing.T) {
	requireTerminalSession(t)
	workingDir := t.TempDir()
	tool := newShellToolForTest(t, workingDir)
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// A long-lived reader occupies the "srv" terminal.
	resp := runShellTool(t, tool, ctx, ShellParams{
		Session: "srv",
		Command: "cat",
	})
	require.False(t, resp.IsError)

	// Meanwhile the main terminal keeps serving commands.
	resp = runShellTool(t, tool, ctx, ShellParams{
		Command: "echo main-side",
	})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "main-side")

	// The server terminal feeds its program and shows what it prints.
	resp = runShellTool(t, tool, ctx, ShellParams{
		Session: "srv",
		Command: "hello\r",
	})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "hello")

	// End the program; its session is free for new commands again.
	resp = runShellTool(t, tool, ctx, ShellParams{
		Session: "srv",
		Command: "\x04",
	})
	require.False(t, resp.IsError)
	resp = runShellTool(t, tool, ctx, ShellParams{
		Session: "srv",
		Command: "echo srv-alive",
	})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "srv-alive",
		"the session must be back at its shell once the program exits")

	var meta ShellResponseMetadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	require.Equal(t, "srv", meta.Session)
}

// A new session opens in the directory Harness was spawned from unless
// the call asks otherwise, and sessions keep independent state.
func TestShellTool_NewSessionsSpawnDirAndIsolation(t *testing.T) {
	requireTerminalSession(t)
	workingDir := t.TempDir()
	sub := filepath.Join(workingDir, "sub")
	require.NoError(t, os.MkdirAll(sub, 0o755))
	tool := newShellToolForTest(t, workingDir)
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	resp := runShellTool(t, tool, ctx, ShellParams{Session: "scratch", Command: "pwd"})
	require.False(t, resp.IsError)
	spawn, err := filepath.EvalSymlinks(workingDir)
	require.NoError(t, err)
	require.Contains(t, resp.Content, spawn, "a new session opens in the spawn directory")

	resp = runShellTool(t, tool, ctx, ShellParams{Session: "elsewhere", Command: "pwd", WorkingDir: sub})
	require.False(t, resp.IsError)
	require.Contains(t, resp.Content, "sub", "working_dir places a new session")

	// State is per session: an export in one is invisible in another.
	resp = runShellTool(t, tool, ctx, ShellParams{Session: "scratch", Command: "export JUGGLE=a"})
	require.False(t, resp.IsError)
	resp = runShellTool(t, tool, ctx, ShellParams{Session: "elsewhere", Command: "printf %s \"$JUGGLE\""})
	require.False(t, resp.IsError)
	require.NotContains(t, resp.Content, "a", "sessions must not share shell state")
}

func TestShellTool_CustomAutoBackgroundThreshold(t *testing.T) {
	requireTerminalSession(t)
	workingDir := t.TempDir()
	tool := newShellToolForTest(t, workingDir)
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	// auto_background_after is the wait budget: when it expires the
	// command stays alive in the persistent terminal session instead
	// of being moved to a background shell.
	resp := runShellTool(t, tool, ctx, ShellParams{
		Command:             "sleep 1.5 && echo done",
		AutoBackgroundAfter: 1,
	})

	require.False(t, resp.IsError)
	var meta ShellResponseMetadata
	require.NoError(t, json.Unmarshal([]byte(resp.Metadata), &meta))
	require.NotContains(t, resp.Content, "moved to background")

	// A follow-up call in the same session observes later commands
	// finishing normally. If it arrives while the first command still
	// holds the session, it queues instead, and polls deliver it - until
	// it does, on a deadline: under the load of a full suite run the
	// queued command can outlast any fixed number of calls.
	resp = runShellTool(t, tool, ctx, ShellParams{
		Command: "echo after",
	})
	require.False(t, resp.IsError)
	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(resp.Content, "after") && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		resp = runShellTool(t, tool, ctx, ShellParams{})
		require.False(t, resp.IsError)
	}
	require.Contains(t, resp.Content, "after", "the queued command never reported its output")
}

// newShellToolForTest builds a shell tool owned by the test, and closes
// the sessions it opened when the test ends: a shell that outlives the
// test holds the temp directory open, which Windows refuses to remove.
func newShellToolForTest(t *testing.T, workingDir string) fantasy.AgentTool {
	t.Helper()
	t.Cleanup(func() { closeOwnerSessions(t.Name()) })
	return NewShellTool(workingDir, t.Name(), nil, nil, nil)
}

// A file a shell command rewrote is one the session wrote itself: the
// certification accepts the new state without a fresh view, so the
// edit that follows the command does not bounce off a stale refusal.
func TestShellCertifiesMutatedFileForEdit(t *testing.T) {
	requireTerminalSession(t)
	dir := t.TempDir()
	path := writeViewFixture(t, dir, "file", "alpha\nbeta\n")
	tracker := filetracker.NewService(nil)
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "s")
	require.False(t, runViewTool(t, NewViewTool(nil, tracker, nil, dir), ctx, ViewParams{FilePath: path}).IsError)

	t.Cleanup(func() { closeOwnerSessions(t.Name()) })
	shell := NewShellTool(dir, t.Name(), nil, tracker, nil)
	require.False(t, runShellTool(t, shell, ctx, ShellParams{Command: "printf 'gamma\\n' >> " + path}).IsError)

	edit := NewEditTool(nil, &mockHistoryService{}, tracker, nil, dir)
	resp := runFileTool(t, edit, ctx, EditParams{FilePath: path, Edits: []EditOperation{{OldString: "alpha", NewString: "ALPHA"}}})
	require.False(t, resp.IsError, resp.Content)
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "ALPHA\nbeta\ngamma\n", string(data))
}

func TestShellCommandFilesFindsPathsAndSkipsNoise(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	file := filepath.Join(dir, "f.txt")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o644))
	other := filepath.Join(dir, "g.txt")
	require.NoError(t, os.WriteFile(other, []byte("x"), 0o644))
	nested := filepath.Join(dir, "sub")
	require.NoError(t, os.Mkdir(nested, 0o755))

	got := shellCommandFiles("sed -i 's/a/b/' f.txt && cat header > "+other+" | sort; echo done", dir)
	require.ElementsMatch(t, []string{file, other}, got)
	require.Empty(t, shellCommandFiles("echo nothing here", dir))
	require.NotContains(t, shellCommandFiles("ls "+nested, dir), nested)
}

// requireTerminalSession skips tests that execute commands through the
// persistent terminal session, which needs a PTY and cannot start on
// Windows.
func requireTerminalSession(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("terminal sessions are unsupported on Windows")
	}
}

func runShellTool(t *testing.T, tool fantasy.AgentTool, ctx context.Context, params ShellParams) fantasy.ToolResponse {
	t.Helper()

	input, err := json.Marshal(params)
	require.NoError(t, err)

	call := fantasy.ToolCall{
		ID:    "test-call",
		Name:  ShellToolName,
		Input: string(input),
	}

	resp, err := tool.Run(ctx, call)
	require.NoError(t, err)
	return resp
}

func TestTruncateOutputValidUTF8(t *testing.T) {
	t.Parallel()
	// CJK characters are 2 cells wide; this string is far wider than
	// MaxOutputLength so TruncateOutput must truncate it.
	content := strings.Repeat("你好世界", MaxOutputLength)

	out := TruncateOutput(content)
	require.True(t, utf8.ValidString(out), "truncated output must stay valid UTF-8")
	require.Contains(t, out, "lines truncated")
}

func TestTruncateOutputShortContent(t *testing.T) {
	t.Parallel()
	content := "short output"
	require.Equal(t, content, TruncateOutput(content))
}

func TestTruncateOutputEmoji(t *testing.T) {
	t.Parallel()
	// Emoji with ZWJ sequences should not be split.
	content := strings.Repeat("👨‍👩‍👧‍👦", MaxOutputLength)

	out := TruncateOutput(content)
	require.True(t, utf8.ValidString(out), "truncated output must stay valid UTF-8")
	require.Contains(t, out, "lines truncated")
}

// truncateOutputReference is TruncateOutput as it was before the payload
// was measured once: it derived the width a second time for the tail
// cut. The fast path has to stay byte-identical to it.
func truncateOutputReference(content string) string {
	if ansi.StringWidth(content) <= MaxOutputLength {
		return content
	}

	headLength := MaxOutputLength / 8
	start := ansi.Truncate(content, headLength, "")
	end := ansi.TruncateLeft(content, ansi.StringWidth(content)-(MaxOutputLength-headLength), "")

	truncatedLinesCount := max(strings.Count(content, "\n")-strings.Count(start, "\n")-strings.Count(end, "\n"), 0)
	return fmt.Sprintf("%s\n\n... [%d lines truncated] ...\n\n%s", start, truncatedLinesCount, end)
}

// Truncating is downstream of everything the model is told about a
// command, so it has to stay byte-identical for every shape of payload,
// not just the ASCII one: coloured output, wide characters, ZWJ emoji
// and payloads sitting on the boundary all keep their head, their tail,
// their marker and their line count.
func TestTruncateOutputIdenticalToReference(t *testing.T) {
	t.Parallel()

	wide := MaxOutputLength / 8
	cases := map[string]string{
		"empty":         "",
		"short":         "ok",
		"exact budget":  strings.Repeat("a", MaxOutputLength),
		"one cell over": strings.Repeat("a", MaxOutputLength+1),
		"plain lines":   strings.Repeat("x\n", MaxOutputLength/2),
		"ansi coloured": strings.Repeat("\x1b[31mred\x1b[0m line\n", MaxOutputLength/15),
		"cjk":           strings.Repeat("你好世界宽字符\n", MaxOutputLength/20),
		"emoji zwj":     strings.Repeat("👨‍👩‍👧‍👦 family\n", MaxOutputLength/30),
		"mixed":         "\x1b[1mstart\x1b[0m\n" + strings.Repeat("日本語テキスト🎉\n", MaxOutputLength/10) + "\x1b[32mdone\x1b[0m\n",
		"newlines only": strings.Repeat("\n", MaxOutputLength/2),
		"one wide char": strings.Repeat("字", MaxOutputLength/2+1),
		"head boundary": strings.Repeat("字", wide) + strings.Repeat("\n", 3) + strings.Repeat("字", wide*4),
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, truncateOutputReference(content), TruncateOutput(content))
		})
	}
}

// countWidthMeasurements installs the measurement seam for one test and
// returns the count of full-payload scans made through it. The test that
// uses it must not be parallel: it swaps package state.
func countWidthMeasurements(t *testing.T) *int {
	t.Helper()

	calls := new(int)
	measureWidth = func(s string) int {
		*calls++
		return ansi.StringWidth(s)
	}
	t.Cleanup(func() { measureWidth = ansi.StringWidth })
	return calls
}

// A payload is measured once, for the guard and for the tail offset
// both. The seam counts TruncateOutput's own measurements; ansi.Truncate
// still measures internally for its own guard, which the seam cannot
// see.
func TestTruncateOutputMeasuresPayloadOnce(t *testing.T) {
	calls := countWidthMeasurements(t)

	require.Equal(t, "ok", TruncateOutput("ok"))
	require.Equal(t, 1, *calls, "the guard is one measurement")

	out := TruncateOutput(strings.Repeat("line of output\n", MaxOutputLength/3))
	require.Contains(t, out, "lines truncated")
	require.Equal(t, 2, *calls, "truncating adds no second measurement")
}

// The cut lands between wide characters: a byte- or rune-level slice
// would split one and widen the payload it was meant to bound.
func TestTruncateOutputBoundaryWithWideCharacters(t *testing.T) {
	t.Parallel()

	content := strings.Repeat("字", MaxOutputLength/2) + "a"
	require.Equal(t, MaxOutputLength+1, ansi.StringWidth(content), "one cell over the budget")

	out := TruncateOutput(content)
	require.True(t, utf8.ValidString(out))

	head, tail, ok := strings.Cut(out, "\n\n... [0 lines truncated] ...\n\n")
	require.True(t, ok, "a single-line payload truncates no lines")

	headLength := MaxOutputLength / 8
	tailLength := MaxOutputLength - headLength
	require.Equal(t, headLength, ansi.StringWidth(head), "the head keeps its whole budget")
	// The tail cut starts inside a character two cells wide, so the tail
	// keeps that whole character: its budget, one cell over at most.
	require.GreaterOrEqual(t, ansi.StringWidth(tail), tailLength)
	require.LessOrEqual(t, ansi.StringWidth(tail), tailLength+2)
	require.True(t, strings.HasPrefix(content, head))
	require.True(t, strings.HasSuffix(content, tail))
}

// A dying shell's last words can be the very output the call is already
// reporting, and then the payload is truncated once, not twice.
func TestDyingShellOutputTruncatedOnce(t *testing.T) {
	calls := countWidthMeasurements(t)

	payload := strings.Repeat("dying output\n", MaxOutputLength/4)
	reported := TruncateOutput(payload)
	require.Equal(t, 1, *calls)

	require.Equal(t, reported, truncateAfter(payload, payload, reported))
	require.Equal(t, 1, *calls, "the payload the call already reports is not measured again")

	other := payload + "late"
	truncateAfter(other, payload, reported)
	require.Equal(t, 2, *calls, "a payload of its own is measured once")
}

// The schema has to admit the calls the tool's own description asks
// for: a poll carries nothing at all, and keystrokes carry no command.
// A required parameter here rejects those calls before the tool ever
// sees them.
func TestShellTool_SchemaRequiresNothing(t *testing.T) {
	t.Parallel()

	tool := newShellToolForTest(t, t.TempDir())
	require.Empty(t, tool.Info().Required,
		"every bash parameter is optional; a poll is an empty call")

	for _, name := range []string{"command", "reset"} {
		require.Contains(t, tool.Info().Parameters, name)
	}
}

func TestConflictingShellInputs(t *testing.T) {
	t.Parallel()

	require.Empty(t, conflictingShellInputs(ShellParams{Command: "ls"}))
	require.Empty(t, conflictingShellInputs(ShellParams{}), "a poll asks for nothing and is fine")

	conflict := conflictingShellInputs(ShellParams{Command: "ls", Reset: true})
	require.Contains(t, conflict, "command")
	require.Contains(t, conflict, "reset")

	// A background job is a whole call of its own: with a command it is
	// unambiguous, and with a reset, a terminal, no command or a wait
	// budget it is refused before anything starts.
	require.Empty(t, conflictingShellInputs(ShellParams{Command: "ls", RunInBackground: true}))

	conflict = conflictingShellInputs(ShellParams{Command: "ls", Reset: true, RunInBackground: true})
	require.Contains(t, conflict, "run_in_background")
	require.Contains(t, conflict, "reset")

	conflict = conflictingShellInputs(ShellParams{Command: "ls", Session: "main", RunInBackground: true})
	require.Contains(t, conflict, "takes no session")

	conflict = conflictingShellInputs(ShellParams{RunInBackground: true})
	require.Contains(t, conflict, "needs a command")

	conflict = conflictingShellInputs(ShellParams{Command: "ls", RunInBackground: true, AutoBackgroundAfter: 5})
	require.Contains(t, conflict, "auto_background_after")
}

func TestShellTool_RejectsCombinedCall(t *testing.T) {
	requireTerminalSession(t)
	t.Parallel()

	tool := newShellToolForTest(t, t.TempDir())
	ctx := context.WithValue(context.Background(), SessionIDContextKey, "test-session")

	resp := runShellTool(t, tool, ctx, ShellParams{
		Command: "echo hi",
		Reset:   true,
	})

	require.True(t, resp.IsError)
	require.Contains(t, resp.Content, "send one per call")
}

func TestShellLabel(t *testing.T) {
	t.Parallel()

	require.Equal(t, "poll terminal session", shellLabel(ShellParams{}))
	require.Equal(t, "reset terminal session", shellLabel(ShellParams{Reset: true}))
	require.Equal(t, "git status", shellLabel(ShellParams{Command: "git status\ngit log"}),
		"a command with no description labels itself with its first line")
	require.LessOrEqual(t, utf8.RuneCountInString(shellLabel(ShellParams{Command: strings.Repeat("x", 200)})), 60,
		"a runaway command line is shortened to something that fits a label")
}

func TestShellExitNote(t *testing.T) {
	t.Parallel()

	code := 5
	require.Equal(t,
		"[shell had exited (exit code 5); a fresh one replaced it and kept none of its state]",
		shellExitNote(&shellExit{Code: &code}, ""))
	require.Equal(t,
		"[shell had exited (killed by a signal); a fresh one replaced it and kept none of its state]",
		shellExitNote(&shellExit{Reason: "killed by a signal"}, ""))
	require.Equal(t,
		"[shell had exited; a fresh one replaced it and kept none of its state]",
		shellExitNote(&shellExit{}, ""))

	note := shellExitNote(&shellExit{Code: &code, Output: "DYING-LATE"}, TruncateOutput("DYING-LATE"))
	require.Contains(t, note, "Its final output:")
	require.Contains(t, note, "DYING-LATE")
}

// The waiting header is the wedge loop-breaker: an ordinary wait says
// no more than the state, and a wait that has stopped changing - the
// same verdict call after call, or typed input nothing consumes -
// names the wedge and the way out.
func TestWaitingHeader(t *testing.T) {
	t.Parallel()

	require.Equal(t, "[waiting for input]", waitingHeader(PTYResult{Waiting: true}),
		"a first wait is reported as the state alone")
	require.Equal(t, "[waiting for input]",
		waitingHeader(PTYResult{Waiting: true, WaitStreak: ptyStuckEscalateCalls - 1}),
		"a question a caller is thinking about is not a wedge")

	stuck := waitingHeader(PTYResult{Waiting: true, WaitStreak: ptyStuckEscalateCalls})
	require.Contains(t, stuck, "wedged")
	require.Contains(t, stuck, "ctrl-c")
	require.Contains(t, stuck, "reset: true")

	long := waitingHeader(PTYResult{Waiting: true, WaitStreak: 1, WaitSeconds: 121})
	require.Contains(t, long, "wedged", "a long wait escalates on age alone")

	unconsumed := waitingHeader(PTYResult{Waiting: true, InputPending: 11})
	require.Contains(t, unconsumed, "11 bytes")
	require.Contains(t, unconsumed, "unread")
}

// The escalation rule is defined once, on the result it reads: age
// alone escalates past the threshold, and neither counter short of it
// does. If the threshold moves, this is the boundary that moves with
// it - the header tests above only pin the wording. Both stuck
// verdicts share the rule, so both share the boundary.
func TestStuckEscalated(t *testing.T) {
	t.Parallel()

	require.False(t, PTYResult{WaitStreak: ptyStuckEscalateCalls - 1}.waitEscalated())
	require.True(t, PTYResult{WaitStreak: ptyStuckEscalateCalls}.waitEscalated())
	require.False(t, PTYResult{WaitSeconds: int(ptyStuckEscalateAfter/time.Second) - 1}.waitEscalated())
	require.True(t, PTYResult{WaitSeconds: int(ptyStuckEscalateAfter / time.Second)}.waitEscalated())

	require.False(t, PTYResult{RunStreak: ptyStuckEscalateCalls - 1}.runEscalated())
	require.True(t, PTYResult{RunStreak: ptyStuckEscalateCalls}.runEscalated())
	require.False(t, PTYResult{RunSeconds: int(ptyStuckEscalateAfter/time.Second) - 1}.runEscalated())
	require.True(t, PTYResult{RunSeconds: int(ptyStuckEscalateAfter / time.Second)}.runEscalated())
}

// The running header escalates exactly as the waiting one does: an
// ordinary idle command is the state, and a command that has shown
// nothing call after call names the wedge and the way out.
func TestRunningHeader(t *testing.T) {
	t.Parallel()

	require.Equal(t, "[still running, idle]", runningHeader(PTYResult{Running: true}),
		"a first silent budget is reported as the state alone")
	require.Equal(t, "[still running, idle]",
		runningHeader(PTYResult{Running: true, RunStreak: ptyStuckEscalateCalls - 1}),
		"a build that has not spoken this call is not a wedge")

	stuck := runningHeader(PTYResult{Running: true, RunStreak: ptyStuckEscalateCalls})
	require.Contains(t, stuck, "wedged")
	require.Contains(t, stuck, "ctrl-c")
	require.Contains(t, stuck, "reset: true")

	long := runningHeader(PTYResult{Running: true, RunStreak: 1, RunSeconds: 121})
	require.Contains(t, long, "wedged", "a long silence escalates on age alone")
}

// The reset header counts the queue it threw away: the queue had
// promised those lines would run, and the call that breaks a promise
// says so.
func TestResetHeader(t *testing.T) {
	t.Parallel()

	require.Equal(t, "[session reset]", resetHeader(PTYResult{}))
	require.Equal(t, "[session reset; 1 queued command dropped with it]",
		resetHeader(PTYResult{QueuedDropped: 1}))
	require.Equal(t, "[session reset; 2 queued commands dropped with it]",
		resetHeader(PTYResult{QueuedDropped: 2}))
}

// The queued header reports the depth of the queue once there is more
// than the one line, so a caller can tell a queue that will drain from
// one that never will.
func TestQueuedHeader(t *testing.T) {
	t.Parallel()

	require.Equal(t, "[queued; the shell runs it when the current command exits]",
		queuedHeader(PTYResult{Queued: true, QueuedCount: 1}))
	require.Contains(t, queuedHeader(PTYResult{Queued: true, QueuedCount: 3}), "3 commands")
}

func TestShellOutcome(t *testing.T) {
	t.Parallel()

	zero, one, nine := 0, 1, 9
	for _, tc := range []struct {
		name   string
		params ShellParams
		res    PTYResult
		want   ShellOutcome
	}{
		{"reset", ShellParams{Reset: true}, PTYResult{QueuedDropped: 2}, ShellOutcomeReset},
		{"interrupted", ShellParams{}, PTYResult{Interrupted: true, Running: true, AltScreen: true}, ShellOutcomeInterrupted},
		{"queued", ShellParams{Command: "ls"}, PTYResult{Queued: true, Running: true}, ShellOutcomeQueued},
		{"busy", ShellParams{}, PTYResult{WhileBusy: true, AltScreen: true, Running: true}, ShellOutcomeBusy},
		{"busy while waiting", ShellParams{}, PTYResult{WhileBusy: true, Waiting: true, Running: true}, ShellOutcomeBusy},
		{"waiting", ShellParams{}, PTYResult{Waiting: true, Running: true}, ShellOutcomeWaiting},
		{"waiting on full screen", ShellParams{}, PTYResult{Waiting: true, AltScreen: true, Running: true}, ShellOutcomeWaiting},
		{"fullscreen", ShellParams{}, PTYResult{AltScreen: true, Running: true}, ShellOutcomeFullscreen},
		{"running", ShellParams{}, PTYResult{Running: true}, ShellOutcomeRunning},
		{"running in fresh shell", ShellParams{}, PTYResult{Running: true, ShellExit: &shellExit{Code: &nine}}, ShellOutcomeRunning},
		{"exited zero", ShellParams{Command: "true"}, PTYResult{ExitCode: &zero}, ShellOutcomeExited},
		{"exited nonzero", ShellParams{Command: "false"}, PTYResult{ExitCode: &one, ShellExit: &shellExit{Code: &nine}}, ShellOutcomeExited},
		{"shell exited", ShellParams{}, PTYResult{ShellExit: &shellExit{Code: &nine}}, ShellOutcomeShellExited},
		{"idle", ShellParams{}, PTYResult{}, ShellOutcomeIdle},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, shellOutcome(tc.params, tc.res))
		})
	}
}

func TestShellHeader(t *testing.T) {
	t.Parallel()

	zero, one, nine := 0, 1, 9
	for _, tc := range []struct {
		name   string
		params ShellParams
		res    PTYResult
		want   string
	}{
		{"reset", ShellParams{Reset: true}, PTYResult{}, "[session reset]"},
		{"interrupted", ShellParams{}, PTYResult{Interrupted: true, Running: true}, "[interrupted]"},
		{"queued", ShellParams{Command: "ls"}, PTYResult{Queued: true, QueuedCount: 1, Running: true}, "[queued; the shell runs it when the current command exits]"},
		{"busy while waiting", ShellParams{}, PTYResult{WhileBusy: true, Waiting: true, Running: true}, "[another command holds the session; its screen follows]"},
		{"waiting", ShellParams{}, PTYResult{Waiting: true, Running: true}, "[waiting for input]"},
		{"fullscreen", ShellParams{}, PTYResult{AltScreen: true, Running: true, Output: "screen"}, "[full-screen program; 80x24 screen follows]"},
		{"fullscreen unchanged", ShellParams{}, PTYResult{AltScreen: true, Running: true, Unchanged: true}, "[full-screen program; screen unchanged]"},
		{"running with output", ShellParams{}, PTYResult{Running: true, Output: "x"}, "[still running; an empty call waits for it]"},
		{"running idle", ShellParams{}, PTYResult{Running: true}, "[still running, idle]"},
		{"running in fresh shell", ShellParams{}, PTYResult{Running: true, ShellExit: &shellExit{Code: &nine}}, ""},
		{"exited zero", ShellParams{Command: "true"}, PTYResult{ExitCode: &zero}, ""},
		{"exited nonzero", ShellParams{Command: "false"}, PTYResult{ExitCode: &one}, "[exit 1]"},
		{"shell exited", ShellParams{}, PTYResult{ShellExit: &shellExit{Code: &nine}}, ""},
		{"idle poll", ShellParams{}, PTYResult{}, "[no new output]"},
		{"idle command", ShellParams{Command: "x"}, PTYResult{}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tc.want, shellHeader(shellOutcome(tc.params, tc.res), tc.params, tc.res, 24, 80))
		})
	}
}
