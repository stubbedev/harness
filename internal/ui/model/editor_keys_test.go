package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/session"
)

// TestMouseMotionEdgeScrollStaysInsideTranscript pins that edge
// auto-scroll is judged in the transcript's own space. The comparison
// used the absolute screen row against the chat's height, so moving the
// pointer over the editor or the status bar scrolled the transcript and
// the upward edge - the transcript's own top row, not row zero of the
// screen - was unreachable.
func TestMouseMotionEdgeScrollStaysInsideTranscript(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	require.Greater(t, u.layout.main.Dy(), 2, "the fixture needs a transcript with an interior row")

	x := u.layout.main.Min.X + 1

	t.Run("over the editor no longer scrolls", func(t *testing.T) {
		// Start away from the bottom, so a spurious downward scroll
		// would move the viewport.
		u.chat.ScrollToTop()
		before := u.chat.Offset()
		u.Update(mouseMotion(x, u.layout.editor.Min.Y))
		require.Equal(t, before, u.chat.Offset(),
			"a pointer below the transcript must not scroll it")
	})

	t.Run("the transcript's top row scrolls up", func(t *testing.T) {
		u.chat.ScrollToBottom()
		before := u.chat.Offset()
		u.Update(mouseMotion(x, u.layout.main.Min.Y))
		require.Less(t, u.chat.Offset(), before,
			"the transcript's own top edge scrolls up")
	})

	t.Run("the transcript's bottom row scrolls down", func(t *testing.T) {
		u.chat.ScrollToTop()
		before := u.chat.Offset()
		u.Update(mouseMotion(x, u.layout.main.Max.Y-1))
		require.Greater(t, u.chat.Offset(), before,
			"the transcript's own bottom edge still auto-scrolls down")
	})
}

// TestCtrlDAndCtrlEndStayWithTheEditor pins that the chat-only bindings
// on ctrl+d and ctrl+end do not fire while the prompt has focus: forward
// delete and end-of-input are the editor's keys there.
func TestCtrlDAndCtrlEndStayWithTheEditor(t *testing.T) {
	t.Parallel()

	newEditorUI := func(t *testing.T) *UI {
		u := newFrameTestUI(t)
		u.session = &session.Session{ID: "session", Title: "Editor keys"}
		u.Update(tea.KeyPressMsg{Code: tea.KeyTab})
		require.Equal(t, uiFocusEditor, u.focus, "the prompt takes focus")
		return u
	}

	t.Run("ctrl+d deletes forward", func(t *testing.T) {
		u := newEditorUI(t)
		u.textarea.SetValue("hello")
		u.textarea.SetCursorColumn(0)

		u.Update(tea.KeyPressMsg{Code: 'd', Mod: tea.ModCtrl})

		require.False(t, u.detailsOpen(), "ctrl+d must not open the details panel")
		require.Equal(t, "ello", u.textarea.Value(), "ctrl+d deletes forward")
	})

	t.Run("ctrl+end moves the cursor to the end of the input", func(t *testing.T) {
		u := newEditorUI(t)
		u.textarea.SetValue("one\ntwo")
		u.textarea.SetCursorColumn(0)
		u.textarea.CursorStart()
		u.chat.ScrollToTop()
		before := u.chat.Offset()

		u.Update(tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModCtrl})

		require.Equal(t, 1, u.textarea.Line(), "the cursor moved to the last line")
		require.Equal(t, 3, u.textarea.Column(), "the cursor moved to the end of it")
		require.Equal(t, before, u.chat.Offset(), "ctrl+end no longer jumps the transcript")
	})
}
