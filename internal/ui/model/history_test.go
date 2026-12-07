package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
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

// TestHistorySearchPicksPrompt pins the editor's history search: the
// key opens it, typing filters, enter fills the editor with the chosen
// prompt — its shell mode included — and the search closes.
func TestHistorySearchPicksPrompt(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.focus = uiFocusEditor
	u.promptHistory.messages = []message.PromptHistoryEntry{
		{Text: "deploy the service"},
		{Text: "fix the tests"},
		{Text: "echo done", Shell: true},
	}

	u.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	require.True(t, u.historySearch.Active(), "ctrl+r opens the history search")

	for _, r := range "echo" {
		u.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	require.False(t, u.historySearch.Active())
	require.Equal(t, "echo done", u.textarea.Value())
	require.True(t, u.bangMode, "a shell prompt keeps its mode")
}

// TestHistorySearchEscapeKeepsDraft pins escape: it closes the search
// and leaves the draft the editor held untouched.
func TestHistorySearchEscapeKeepsDraft(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.focus = uiFocusEditor
	u.promptHistory.messages = []message.PromptHistoryEntry{{Text: "fix the tests"}}
	u.textarea.SetValue("a draft")

	u.Update(tea.KeyPressMsg{Code: 'r', Mod: tea.ModCtrl})
	require.True(t, u.historySearch.Active())
	u.Update(tea.KeyPressMsg{Code: 't', Text: "t"})

	u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.historySearch.Active(), "escape closes the search")
	require.Equal(t, "a draft", u.textarea.Value(), "and leaves the draft alone")
}

// TestEditingWhileBrowsingHistorySavesTheDraft pins what the per-key
// history sync is for, now that it runs only while the history is
// being browsed: a key that changes the text becomes the draft and
// stops the browsing, so escape has nothing left to restore.
func TestEditingWhileBrowsingHistorySavesTheDraft(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()
	u.keyMap = DefaultKeyMap()
	u.promptHistory.messages = []message.PromptHistoryEntry{{Text: "echo one"}}
	u.textarea.InsertString("a draft")

	require.True(t, u.historyPrev(), "history up enters the history")
	require.Equal(t, 1, u.promptHistory.pos)

	_, _ = u.Update(tea.KeyPressMsg{Code: 'x', Text: "x"})
	require.Equal(t, 0, u.promptHistory.pos, "editing stops the browsing")
	require.Equal(t, u.textarea.Value(), u.promptHistory.draft.Text,
		"the edited text becomes the draft escape returns to")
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
