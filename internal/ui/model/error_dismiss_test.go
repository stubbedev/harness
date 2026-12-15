package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/ui/util"
)

// newErrorLaneUI is a chat UI with a failed turn's error pinned in the
// status bar.
func newErrorLaneUI(t *testing.T) (*UI, *runRecordingWorkspace) {
	t.Helper()
	m, ws := newRecordingUI(t)
	warmCaches(m, false)
	reportFailure(t, m)
	return m, ws
}

// reportFailure reports a failed turn through Update and checks it pinned.
func reportFailure(t *testing.T, m *UI) {
	t.Helper()
	m.Update(util.InfoMsg{Type: util.InfoTypeError, Msg: "LLM stream received no data for 1m0s"})
	require.True(t, m.status.HasError(), "the failure is pinned")
}

// TestDismissKeyDropsPinnedError pins #268: the dismiss key the help
// advertises clears the sticky error when pressed through Update.
func TestDismissKeyDropsPinnedError(t *testing.T) {
	pinTTLs(t)
	m, _ := newErrorLaneUI(t)

	_, cmd := m.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl})
	runCmds(m, cmd)

	require.False(t, m.status.HasError(), "the dismiss key must drop the error")
}

// TestDismissKeyFallsThroughWithNoError pins the other half of #268's
// dismiss key: with no error showing, the key keeps its other meaning.
func TestDismissKeyFallsThroughWithNoError(t *testing.T) {
	pinTTLs(t)
	m, _ := newErrorLaneUI(t)
	m.keyMap.ApplyKeybinds(map[string][]string{"dismiss_error": {"x"}})

	typeText(m, "x")
	require.False(t, m.status.HasError(), "the rebound key dismisses the error")
	require.Empty(t, m.textarea.Value(), "a key that dismissed an error is not typed")

	typeText(m, "x")
	require.Equal(t, "x", m.textarea.Value(), "with nothing to dismiss the key is typed")
}

// TestNewPromptClearsPinnedError pins #268: once the user sends the next
// prompt the last turn's error is stale, so the lane is empty while the
// new turn runs, and a failure of that turn pins its own error again.
func TestNewPromptClearsPinnedError(t *testing.T) {
	pinTTLs(t)
	m, ws := newErrorLaneUI(t)
	ws.agentBusy = true

	m.textarea.SetValue("continue")
	pressKey(t, m, tea.KeyEnter)

	require.Len(t, ws.runs, 1, "the prompt starts a new turn")
	require.True(t, m.isAgentBusy(), "the new turn is running")
	require.False(t, m.status.HasError(), "the new turn must not show the last turn's error")

	reportFailure(t, m)
}

// TestQueuedPromptClearsPinnedError pins the queued half of #268: a
// prompt sent behind a running turn acts on the error just the same.
func TestQueuedPromptClearsPinnedError(t *testing.T) {
	pinTTLs(t)
	m, ws := newErrorLaneUI(t)
	ws.agentBusy = true
	warmCaches(m, true)

	m.textarea.SetValue("continue")
	pressKey(t, m, tea.KeyEnter)

	require.Len(t, ws.runs, 1, "the prompt is handed to the agent")
	require.True(t, m.isAgentBusy(), "the prompt waits behind the running turn")
	require.False(t, m.status.HasError(), "a queued prompt must clear the last turn's error")
}
