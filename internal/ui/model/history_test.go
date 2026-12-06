package model

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/workspace"
)

type historyWorkspace struct {
	workspace.Workspace
}

// TestEscapeClearsTheSelectionBeforeLeavingHistory is #220's editor end:
// escape drops the textarea's selection first, so the stop sequence above
// it never swallows the press that was meant for the editor.
func TestEscapeClearsTheSelectionBeforeLeavingHistory(t *testing.T) {
	pinTTLs(t)

	m := newBusyUI(&countingWorkspace{ready: true})
	warmCaches(m, false)
	m.textarea.InsertString("selected prompt")
	m.textarea.SelectAll()

	pressEsc(m)
	require.False(t, m.textarea.HasSelection(), "escape drops the selection")
	require.Equal(t, "selected prompt", m.textarea.Value(), "and leaves the text alone")
}

func (historyWorkspace) Config() *config.Config {
	return &config.Config{}
}

func (historyWorkspace) PermissionSkipRequests() bool {
	return false
}

func TestHistoryBangCommandStripsPrefixWhileAlreadyInBangMode(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.com.Workspace = historyWorkspace{}
	u.promptHistory.messages = []message.PromptHistoryEntry{{Text: "echo one", Shell: true}, {Text: "echo two", Shell: true}}
	u.promptHistory.pos = 0

	require.True(t, u.historyPrev())
	require.True(t, u.bangMode)
	require.Equal(t, "echo one", u.textarea.Value())

	require.True(t, u.historyPrev())
	require.True(t, u.bangMode)
	require.Equal(t, "echo two", u.textarea.Value())
}
