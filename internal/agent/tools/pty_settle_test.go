package tools

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/term"
)

// scriptedTerminal is a ptyTerminal whose waits answer from a script, so a
// decision that depends on what the wire does can be driven without a shell.
// Every method not scripted answers "nothing happened".
type scriptedTerminal struct {
	waits  []scriptedWait
	drain  []byte
	events *[]string
}

func (s *scriptedTerminal) record(event string) {
	if s.events != nil {
		*s.events = append(*s.events, event)
	}
}

// scriptedWait is one answer from WaitForAnyOrQuiet: which pattern matched,
// and whether the timeout instead ran out on a quiet session.
type scriptedWait struct {
	matched int
	quiet   bool
}

func (s *scriptedTerminal) WaitForAnyOrQuiet(_ context.Context, _ []term.Pattern, _, _ time.Duration) (int, bool) {
	if len(s.waits) == 0 {
		return -1, false
	}
	next := s.waits[0]
	s.waits = s.waits[1:]
	return next.matched, next.quiet
}

func (s *scriptedTerminal) Send([]byte) error { s.record("send"); return nil }

func (s *scriptedTerminal) WaitForAny(context.Context, []term.Pattern, time.Duration) int { return -1 }

func (s *scriptedTerminal) WaitForOutput(context.Context, time.Duration) bool { return false }

func (s *scriptedTerminal) WaitForQuiet(context.Context, time.Duration, time.Duration) bool {
	return true
}

func (s *scriptedTerminal) Drain() []byte {
	s.record("drain")
	out := s.drain
	s.drain = nil
	return out
}

func (s *scriptedTerminal) Pending() []byte         { return nil }
func (s *scriptedTerminal) PendingLen() int         { return 0 }
func (s *scriptedTerminal) Alive() bool             { return true }
func (s *scriptedTerminal) AltScreen() bool         { return false }
func (s *scriptedTerminal) Screen() string          { return "" }
func (s *scriptedTerminal) BracketedPaste() bool    { return false }
func (s *scriptedTerminal) Paste(string) error      { return nil }
func (s *scriptedTerminal) Size() (int, int)        { return 24, 80 }
func (s *scriptedTerminal) IdleFor() time.Duration  { return 0 }
func (s *scriptedTerminal) ForegroundIsShell() bool { return true }
func (s *scriptedTerminal) KillForeground() error   { return nil }

func (s *scriptedTerminal) SampleJob() term.JobActivity { return term.JobActivity{} }

func (s *scriptedTerminal) SecretRead() term.SecretReadState { return term.SecretReadUnknown }

func (s *scriptedTerminal) PendingInput() int    { return 0 }
func (s *scriptedTerminal) DiscardPendingInput() {}
func (s *scriptedTerminal) ResetWaitSample()     {}
func (s *scriptedTerminal) RescanFromStart()     {}
func (s *scriptedTerminal) Close()               {}

func (s *scriptedTerminal) ExitStatus() (int, bool) { return 0, false }

// TestRunCommandClearsTheSettledBufferBeforeTyping pins the order the settled
// fast path has to take: a session left at a known point still takes whatever
// arrived since out of the buffer, because bytes there belong to no command of
// this call and reading one as this command's completion reports an empty
// result for a line that has not run yet.
func TestRunCommandClearsTheSettledBufferBeforeTyping(t *testing.T) {
	t.Parallel()
	r := tailRunner(false)
	r.settled = true

	var events []string
	s := &scriptedTerminal{
		events: &events,
		waits:  []scriptedWait{{matched: -1, quiet: true}},
	}

	_, _ = r.runCommand(t.Context(), s, "echo hi", 1)

	require.NotEmpty(t, events)
	require.Equal(t, "drain", events[0], "the buffer is cleared before the line is typed")
	require.Contains(t, events, "send", "the command is still typed")
}

// tailRunner is a runner whose prompts are known to carry a mode tail, the
// shape every line editor with bracketed paste has.
func tailRunner(tail bool) *ptyRunner {
	r := &ptyRunner{key: "scripted"}
	r.promptRe = ptyPromptRe
	r.promptTail = tail
	return r
}

// TestSettleAfterPromptNeedsEvidence pins what "the session is at a known
// point" means: a prompt whose mode tail has not been seen - neither the tail
// itself nor a quiet spell where it should have been - is not that point, and
// a completion collected there must not tell the next command it can start
// without fencing.
func TestSettleAfterPromptNeedsEvidence(t *testing.T) {
	t.Parallel()

	require.True(t, tailRunner(false).settleAfterPrompt(t.Context(), &scriptedTerminal{}),
		"a shell whose prompts carry no tail is done at the marker")

	tail := &scriptedTerminal{waits: []scriptedWait{{matched: 0}}}
	require.True(t, tailRunner(true).settleAfterPrompt(t.Context(), tail),
		"the tail arriving is the known point")

	quiet := &scriptedTerminal{waits: []scriptedWait{{matched: -1, quiet: true}}}
	require.True(t, tailRunner(true).settleAfterPrompt(t.Context(), quiet),
		"a quiet spell where the tail belonged is the known point")

	late := &scriptedTerminal{waits: []scriptedWait{{matched: -1, quiet: false}}}
	require.False(t, tailRunner(true).settleAfterPrompt(t.Context(), late),
		"a tail still on the way means the session is not settled")
}
