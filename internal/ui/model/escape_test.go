package model

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/pubsub"
	"github.com/stubbedev/harness/internal/ui/chat"
	"github.com/stubbedev/harness/internal/ui/dialog"
	"github.com/stubbedev/harness/internal/workspace"
)

func pressEsc(m *UI) tea.Cmd {
	_, cmd := m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	return cmd
}

func escHint(t *testing.T, m *UI) string {
	t.Helper()
	b, ok := m.escHintBinding()
	if !ok {
		return ""
	}
	return b.Help().Desc
}

func TestEscapeTwiceStopsEverythingAndRestoresQueue(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, agentBusy: true, queued: []string{"first", "second"}}
	m := newBusyUI(ws)
	warmCaches(m, true)
	m.reconcileQueuedPrompts([]string{"first"})
	m.appendQueuedPrompt("second")
	require.NotNil(t, m.queuedPromptItem)
	var bangCanceled bool
	m.startBangRun("shell-1", "s1", func() { bangCanceled = true })

	require.Equal(t, "press twice to stop", escHint(t, m))
	runCmds(m, pressEsc(m))
	require.Equal(t, 1, m.esc.state)
	require.Zero(t, ws.cancelCalls, "the first press stops nothing")
	require.True(t, m.isAgentBusy())
	require.Equal(t, "press again to stop", escHint(t, m))

	runCmds(m, pressEsc(m))
	require.Equal(t, 1, ws.cancelCalls, "the second press stops the whole session")
	require.False(t, m.isAgentBusy(), "the UI is idle as soon as the stop is pressed")
	require.True(t, bangCanceled, "a running bang command is canceled")
	require.Empty(t, m.bangRuns)
	require.Empty(t, m.promptQueueItems)
	require.Nil(t, m.queuedPromptItem, "the queued placeholder leaves the transcript")
	require.Equal(t, "first\n\nsecond", m.textarea.Value(), "the dropped prompts return to the editor")
	require.Equal(t, "press again to rewind", escHint(t, m))
}

func TestEscapeStopAppendsQueuedPromptsAfterDraft(t *testing.T) {
	pinTTLs(t)

	m := newBusyUI(&countingWorkspace{ready: true, agentBusy: true})
	warmCaches(m, true)
	m.promptQueueItems = []string{"queued"}
	m.textarea.InsertString("draft")

	runCmds(m, pressEsc(m))
	runCmds(m, pressEsc(m))

	require.Equal(t, "draft\n\nqueued", m.textarea.Value(), "nothing typed is lost")
}

func TestEscapeStopsRunningSubagentsWhileIdle(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, false)
	m.runningSubagents = []workspace.RunningSubagentInfo{{}}

	runCmds(m, pressEsc(m))
	runCmds(m, pressEsc(m))

	require.Equal(t, 1, ws.cancelCalls, "background subagents count as something to stop")
}

func TestEscapeThirdPressOpensRewindAfterStop(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, agentBusy: true}
	m := newBusyUI(ws)
	warmCaches(m, true)

	runCmds(m, pressEsc(m))
	runCmds(m, pressEsc(m))
	require.False(t, m.dialog.ContainsDialog(dialog.RewindID))
	runCmds(m, pressEsc(m))

	require.Equal(t, 1, ws.cancelCalls)
	require.True(t, m.dialog.ContainsDialog(dialog.RewindID), "the third press opens the rewind picker")
	require.Zero(t, m.esc.state)
}

func TestIdleEscapeNeedsThreePressesToRewind(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, false)

	require.Empty(t, escHint(t, m), "an idle editor hints nothing before a press")
	runCmds(m, pressEsc(m))
	require.Equal(t, "press twice more to rewind", escHint(t, m))
	runCmds(m, pressEsc(m))
	require.False(t, m.dialog.ContainsDialog(dialog.RewindID), "two idle presses do not rewind")
	require.Zero(t, ws.cancelCalls, "two idle presses have nothing to stop")
	require.False(t, m.stopping)
	require.Equal(t, "press again to rewind", escHint(t, m))
	runCmds(m, pressEsc(m))
	require.True(t, m.dialog.ContainsDialog(dialog.RewindID))
}

func TestEscapeWindowExpiryResetsCount(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, agentBusy: true}
	m := newBusyUI(ws)
	warmCaches(m, true)

	runCmds(m, pressEsc(m))
	stale := m.esc.gen
	runCmds(m, pressEsc(m))
	m.Update(escWindowExpiredMsg{gen: stale})
	require.Equal(t, 2, m.esc.state, "an earlier press's timer never resets a newer one")

	m.Update(escWindowExpiredMsg{gen: m.esc.gen})
	require.Zero(t, m.esc.state)
	runCmds(m, pressEsc(m))
	require.Equal(t, 1, m.esc.state, "a press after the window starts a new count")
	require.False(t, m.dialog.ContainsDialog(dialog.RewindID))
}

// TestEscapeOwnedByTheEditorsOwnState pins the meanings escape keeps in
// the editor: browsing prompt history, a selection to drop. A draft is
// not one of them - escape does nothing to the text - so it never
// swallows the stop, and the key is armed only by a press the editor did
// not take.
func TestEscapeOwnedByTheEditorsOwnState(t *testing.T) {
	pinTTLs(t)

	m := newBusyUI(&countingWorkspace{ready: true})
	warmCaches(m, false)

	m.promptHistory.messages = []message.PromptHistoryEntry{{Text: "older prompt"}}
	m.promptHistory.pos = 1
	consumed, _ := m.handleEscape()
	require.False(t, consumed, "history browsing owns the press")
	require.Zero(t, m.esc.state)
	m.promptHistory.pos = 0

	m.textarea.InsertString("draft")
	m.textarea.SelectAll()
	consumed, _ = m.handleEscape()
	require.False(t, consumed, "a selection to drop owns the press")
	require.Zero(t, m.esc.state)
	m.textarea.ClearSelection()

	consumed, _ = m.handleEscape()
	require.True(t, consumed, "plain draft text gives the press to the countdown")
	require.Equal(t, 1, m.esc.state)

	m.focus = uiFocusMain
	m.esc.clear()
	consumed, _ = m.handleEscape()
	require.False(t, consumed, "escape counts only from the editor, or from the transcript with something to stop")
	_, ok := m.escHintBinding()
	require.False(t, ok, "and is hinted only there")
}

// TestEscapeSelectionClearsInsteadOfArmingWhileBusy is #220: with a run in
// flight the first press still drops the editor's selection, and only a
// press the editor did not take arms the stop.
func TestEscapeSelectionClearsInsteadOfArmingWhileBusy(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, agentBusy: true}
	m := newBusyUI(ws)
	warmCaches(m, true)
	m.textarea.InsertString("draft")
	m.textarea.SelectAll()

	runCmds(m, pressEsc(m))
	require.Zero(t, m.esc.state, "the editor's selection takes the first press")
	require.False(t, m.textarea.HasSelection(), "the selection is dropped")
	require.Equal(t, "draft", m.textarea.Value())
	require.Zero(t, ws.cancelCalls)

	runCmds(m, pressEsc(m))
	runCmds(m, pressEsc(m))
	require.Equal(t, 1, ws.cancelCalls, "the presses after the selection still stop the run")
}

// TestEscapeStopsFromTheTranscript is #182: a run watched from the chat is
// stopped from there, without moving focus to the prompt first, and the
// hint is shown where the key is routed.
func TestEscapeStopsFromTheTranscript(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, agentBusy: true}
	m := newBusyUI(ws)
	warmCaches(m, true)
	m.focus = uiFocusMain

	require.Equal(t, "press twice to stop", escHint(t, m), "the transcript hints the stop it routes")
	runCmds(m, pressEsc(m))
	require.Equal(t, 1, m.esc.state)
	require.Equal(t, "press again to stop", escHint(t, m))
	require.Zero(t, ws.cancelCalls, "the first press stops nothing")

	runCmds(m, pressEsc(m))
	require.Equal(t, 1, ws.cancelCalls, "the second press stops the run")
}

// TestEscapeFromIdleTranscriptLeavesTheGroup: with nothing to stop the
// transcript keeps its own escape meaning - going out one level of a tool
// group - and hints no stop.
func TestEscapeFromIdleTranscriptLeavesTheGroup(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, false)
	m.focus = uiFocusMain

	_, ok := m.escHintBinding()
	require.False(t, ok, "an idle transcript hints no stop")
	consumed, _ := m.handleEscape()
	require.False(t, consumed, "the transcript keeps the press")
	require.Zero(t, m.esc.state)
	require.Zero(t, ws.cancelCalls)
}

// TestEscapeClosesExpansionBeforeArmingStop pins the order the two
// transcript meanings take: with a run in flight, escape closes the
// level the user opened before it starts counting toward the stop, so
// an expanded call can still be closed without stopping the run.
func TestEscapeClosesExpansionBeforeArmingStop(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, agentBusy: true}
	m := newBusyUI(ws)
	warmCaches(m, true)
	m.focus = uiFocusMain
	m.chat.SetMessages("s1", newToolItemForGroup(m, "t1"), newToolItemForGroup(m, "t2"))
	m.chat.Focus()
	m.chat.SelectLast()

	m.chat.EnterSelectedItem()
	group, ok := m.chat.list.SelectedItem().(*chat.ToolGroupMessageItem)
	require.True(t, ok)
	require.True(t, group.ExpandedLevel())
	require.Empty(t, escHint(t, m), "the open level owns the key, so no stop is hinted")

	runCmds(m, pressEsc(m))
	require.False(t, group.ExpandedLevel(), "the first press closes the open run")
	require.Zero(t, m.esc.state, "and arms nothing")
	require.Zero(t, ws.cancelCalls, "the run is not stopped by a press that closed a level")

	require.Equal(t, "press twice to stop", escHint(t, m), "with the level closed the stop is hinted again")
	runCmds(m, pressEsc(m))
	require.Equal(t, 1, m.esc.state, "with nothing left to close the press counts toward the stop")
}

func TestEscapeStopsDespiteDraftWhileBusy(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, agentBusy: true}
	m := newBusyUI(ws)
	warmCaches(m, true)
	m.textarea.InsertString("draft")

	runCmds(m, pressEsc(m))
	runCmds(m, pressEsc(m))

	require.Equal(t, 1, ws.cancelCalls)
	require.Equal(t, "draft", m.textarea.Value())
}

type blockingCancelWorkspace struct {
	*countingWorkspace
	release chan struct{}
}

func (w *blockingCancelWorkspace) AgentCancel(string) error {
	<-w.release
	return nil
}

func goCmds(cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	go func() {
		if batch, ok := cmd().(tea.BatchMsg); ok {
			for _, c := range batch {
				goCmds(c)
			}
		}
	}()
}

func TestStopIsImmediateWhileWorkspaceCancelBlocks(t *testing.T) {
	pinTTLs(t)

	ws := &blockingCancelWorkspace{
		countingWorkspace: &countingWorkspace{ready: true, agentBusy: true},
		release:           make(chan struct{}),
	}
	m := newBusyUI(ws.countingWorkspace)
	m.com.Workspace = ws
	warmCaches(m, true)
	m.promptQueueItems = []string{"queued"}

	pressEsc(m)
	consumed, stopCmd := m.handleEscape()
	require.True(t, consumed)
	require.NotNil(t, stopCmd)
	require.False(t, m.isAgentBusy(), "idle without waiting on the cancel round trip")
	require.True(t, m.stopping)
	require.Equal(t, "queued", m.textarea.Value())
	m.textarea.Reset()
	m.textarea.Focus()
	m.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	require.Contains(t, m.textarea.Value(), "x", "the editor accepts input at once")

	m.busyFetchInFlight = false
	probe := m.dispatchBusyRefresh()
	require.NotNil(t, probe)
	probed := make(chan tea.Msg, 1)
	go func() { probed <- probe() }()
	goCmds(stopCmd)
	select {
	case <-probed:
		t.Fatal("a probe must not read state before the stop lands")
	case <-time.After(50 * time.Millisecond):
	}

	close(ws.release)
	select {
	case msg := <-probed:
		require.IsType(t, busyStateMsg{}, msg)
	case <-time.After(5 * time.Second):
		t.Fatal("the probe must run once the stop lands")
	}
}

func TestLateBusyAfterStopDoesNotReMarkBusy(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, agentBusy: true}
	m := newBusyUI(ws)
	warmCaches(m, true)

	runCmds(m, pressEsc(m))
	runCmds(m, pressEsc(m))
	require.False(t, m.isAgentBusy())

	runCmds(m, m.dispatchBusyRefresh())
	require.False(t, m.isAgentBusy(), "a probe still seeing the run unwind keeps the UI idle")
	require.True(t, m.stopping)

	_, late := m.Update(pubsub.Event[message.Message]{Type: pubsub.CreatedEvent, Payload: message.Message{ID: "late", SessionID: "s1", Role: message.Assistant}})
	runCmds(m, late)
	runCmds(m, m.dispatchBusyRefresh())
	require.False(t, m.isAgentBusy(), "a late event from the stopped run never flips the UI back to busy")

	ws.agentBusy = false
	m.invalidateBusyCaches()
	runCmds(m, m.dispatchBusyRefresh())
	require.False(t, m.stopping, "the stop settles once the backend reports idle")

	ws.agentBusy = true
	m.invalidateBusyCaches()
	runCmds(m, m.dispatchBusyRefresh())
	require.True(t, m.isAgentBusy(), "a run after the stop settled shows as busy again")
}

func TestSendAfterStopClearsStopGuard(t *testing.T) {
	pinTTLs(t)

	m := newBusyUI(&countingWorkspace{ready: true, agentBusy: true})
	warmCaches(m, true)
	runCmds(m, pressEsc(m))
	runCmds(m, pressEsc(m))
	require.True(t, m.stopping)

	require.NotNil(t, m.sendReadyMessage("next"))
	require.False(t, m.stopping)
	require.True(t, m.isAgentBusy())
}
