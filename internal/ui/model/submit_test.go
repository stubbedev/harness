package model

import (
	"errors"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/util"
	"github.com/stubbedev/harness/internal/workspace"
)

// TestUninitializedAgentSubmitPointsAtSetup is #174: the refusal a first run
// gets on enter must name what is missing and the key that fixes it, not
// the agent.
func TestUninitializedAgentSubmitPointsAtSetup(t *testing.T) {
	pinTTLs(t)

	m := newBusyUI(&countingWorkspace{ready: false})
	m.keyMap = DefaultKeyMap()
	m.textarea.InsertString("hello")

	cmd := m.applySubmitChecked(submitCheckedMsg{
		draft:      "hello",
		forSession: "s1",
		err:        workspace.ErrAgentNotInitialized,
	})
	require.NotNil(t, cmd, "the refusal is reported")

	info, ok := cmd().(util.InfoMsg)
	require.True(t, ok, "the report is a status message")
	require.NotContains(t, info.Msg, workspace.ErrAgentNotInitialized.Error())
	require.Contains(t, info.Msg, m.setupPrompt())
	require.Contains(t, info.Msg, m.keyMap.Models.Help().Key, "the error names the key that fixes it")
}

// promptReadyFrom runs a send's command tree until it reaches the
// readiness check the send waits on, without executing that check.
func promptReadyFrom(t *testing.T, cmd tea.Cmd) promptReadyMsg {
	t.Helper()
	require.NotNil(t, cmd, "the send schedules a readiness check")
	switch msg := cmd().(type) {
	case promptReadyMsg:
		return msg
	case tea.BatchMsg:
		for _, c := range msg {
			if c == nil {
				continue
			}
			if ready, ok := c().(promptReadyMsg); ok {
				return ready
			}
		}
	}
	t.Fatal("no prompt readiness check in the send")
	return promptReadyMsg{}
}

// TestRejectedSendPutsThePromptBack is #180: the editor gives its text and
// inline attachments up before the send is known to have started, so a
// refusal must hand both back instead of leaving nothing to retry.
func TestRejectedSendPutsThePromptBack(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, false)

	// A prompt carrying an inline paste, the way the editor holds one.
	token := "[Pasted text #1 +2 lines]"
	m.storeInlineAttachment(token, inlineEntry{
		attachment: message.Attachment{FilePath: "notes.txt", Content: []byte("a\nb")},
		strip:      true,
	})
	m.textarea.InsertString(token + " explain this")
	draft := m.textarea.Value()

	_, sendCmd := m.Update(m.submitDraft(draft)())
	ready := promptReadyFrom(t, sendCmd)
	require.Empty(t, m.textarea.Value(), "the editor hands the draft to the send")
	require.Empty(t, m.inlineAttachments, "and the store with it")

	_, cmd := m.Update(promptReadyMsg{
		forSession:  ready.forSession,
		content:     ready.content,
		attachments: ready.attachments,
		draft:       ready.draft,
		err:         errors.New("agent unreachable"),
	})

	require.Equal(t, draft, m.textarea.Value(), "the refused prompt is put back as it was written")
	require.Contains(t, m.inlineAttachments, token, "and its attachment with it")
	require.NotNil(t, cmd, "the refusal is reported")
}

// TestRejectedSendForAnotherSessionKeepsTheDraft is the other side of
// #180: a prompt that raced a session switch must not land in the editor
// of the session the user is now in. It waits in its own session's slot.
func TestRejectedSendForAnotherSessionKeepsTheDraft(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, false)

	m.Update(promptReadyMsg{
		forSession: "s-old",
		content:    "for the old session",
		draft:      editorDraft{text: "for the old session"},
	})

	require.Empty(t, m.textarea.Value(), "another session's prompt does not land here")
	require.Equal(t, "for the old session", m.drafts.take("s-old").text, "it waits for the session it was written for")
}
