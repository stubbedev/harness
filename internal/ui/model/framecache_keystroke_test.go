package model

import (
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
)

// keystrokeUI returns a frame-cached chat UI holding a realistic transcript,
// focused so a key press reaches the editor, with the frame already drawn.
func keystrokeUI(t *testing.T, turns int) *UI {
	t.Helper()
	u := newFrameTestUI(t)
	u.chat.SetMessages("", benchTranscript(u, turns)...)
	u.chat.scrollbarMode = config.ScrollbarNever
	u.chat.ScrollToBottom()
	u.focus = uiFocusEditor
	u.updateLayoutAndSize()
	u.View()
	return u
}

// keystroke renders the frame a key press produces and requires it to paint
// the same screen a full repaint of the same state would. It also requires the
// memoized transcript to be reused: with the frame cache dropping every
// non-scroll update, the base cache is the only thing keeping a keystroke off
// the transcript, so a row that went stale would show up here.
func keystroke(t *testing.T, u *UI, msg tea.Msg, what string) string {
	t.Helper()
	u.Update(msg)
	frameHits, baseHits := u.frames.hits, u.base.hits
	u.chat.drawCache = nil // a chat redraw would set it
	got := u.View()
	// A frame that was served - from the whole-frame cache (a dialog, a
	// scroll) or the base cache (a plain keystroke) - must not have redrawn
	// the transcript. The first frame after a layout settles legitimately
	// rebuilds, so only a reused frame carries the guarantee.
	if u.frames.hits > frameHits || u.base.hits > baseHits {
		require.Nil(t, u.chat.drawCache, "keystroke %q reused a frame but redrew the transcript", what)
	}
	require.Equal(t, oracleFrame(u), got.Content, "keystroke %q painted a different screen than a full repaint", what)
	return got.Content
}

// TestKeystrokeRepaint_MatchesFullRepaint drives real keystrokes through
// Update and View over a realistic transcript and requires each frame to match
// a full repaint byte for byte, in the states a keystroke can be drawn in:
// following the bottom, scrolled into the transcript, with the tasks strip
// visible, and with a dialog open over the transcript.
func TestKeystrokeRepaint_MatchesFullRepaint(t *testing.T) {
	t.Parallel()

	t.Run("following bottom", func(t *testing.T) {
		t.Parallel()
		u := keystrokeUI(t, 8)
		for _, msg := range []tea.Msg{
			tea.KeyPressMsg{Code: 'h', Text: "h"},
			tea.KeyPressMsg{Code: 'i', Text: "i"},
			tea.KeyPressMsg{Code: tea.KeyBackspace},
			tea.KeyPressMsg{Code: tea.KeyLeft},
			tea.KeyPressMsg{Code: ' ', Text: " "},
		} {
			keystroke(t, u, msg, "bottom")
		}
		require.Positive(t, u.base.hits, "keystrokes must reuse the memoized transcript")
	})

	t.Run("scrolled into transcript", func(t *testing.T) {
		t.Parallel()
		u := keystrokeUI(t, 8)
		u.chat.ScrollToTop()
		u.chat.ScrollBy(12)
		u.View()
		for _, msg := range []tea.Msg{
			tea.KeyPressMsg{Code: 'x', Text: "x"},
			tea.KeyPressMsg{Code: 'y', Text: "y"},
			tea.KeyPressMsg{Code: tea.KeyRight},
		} {
			keystroke(t, u, msg, "scrolled")
		}
		require.Positive(t, u.base.hits, "keystrokes must reuse the memoized transcript")
	})

	t.Run("tasks strip visible", func(t *testing.T) {
		t.Parallel()
		u := keystrokeUI(t, 8)
		u.jobTasks = []jobTask{
			{id: "job-1", command: "sleep 100", elapsed: 90 * time.Second},
			{id: "job-2", command: "go test ./...", elapsed: 12 * time.Second},
		}
		u.updateLayoutAndSize()
		require.Positive(t, u.layout.tasks.Dy(), "the tasks strip must occupy rows")
		u.View()
		for _, msg := range []tea.Msg{
			tea.KeyPressMsg{Code: 'a', Text: "a"},
			tea.KeyPressMsg{Code: 'b', Text: "b"},
		} {
			keystroke(t, u, msg, "tasks")
		}
		require.Positive(t, u.base.hits, "keystrokes must reuse the memoized transcript")
	})

	t.Run("dialog open", func(t *testing.T) {
		t.Parallel()
		u := keystrokeUI(t, 8)
		u.chat.ScrollBy(6)
		u.dialog.OpenDialog(newBoxDialog(8))
		// Opening a dialog can move the status hint row, so settle the
		// layout before the first measured keystroke.
		u.updateLayoutAndSize()
		u.View()
		for _, msg := range []tea.Msg{
			tea.KeyPressMsg{Code: tea.KeyDown},
			tea.KeyPressMsg{Code: tea.KeyDown},
			tea.KeyPressMsg{Code: 'z', Text: "z"},
			tea.KeyPressMsg{Code: tea.KeyUp},
		} {
			keystroke(t, u, msg, "dialog")
		}
		require.Positive(t, u.frames.hits, "dialog keystrokes must be served from the frame cache")
	})
}

// TestKeystrokeRepaint_NoStaleRowsAfterTranscriptChange pins that the memoized
// transcript is keyed by the item versions: a transcript that changed between
// keystrokes must not be served from the previous rows. The new frame must
// both differ from the old one and still match a full repaint.
func TestKeystrokeRepaint_NoStaleRowsAfterTranscriptChange(t *testing.T) {
	t.Parallel()
	u := keystrokeUI(t, 4)
	before := keystroke(t, u, tea.KeyPressMsg{Code: 'a', Text: "a"}, "before change")

	// A transcript replacement is a non-scroll update that bumps every item's
	// version, so the base key moves and the rows are rebuilt.
	u.chat.SetMessages("", frameTestItems("fresh")...)
	u.chat.ScrollToBottom()
	u.View()

	after := keystroke(t, u, tea.KeyPressMsg{Code: 'b', Text: "b"}, "after change")
	require.NotEqual(t, before, after, "the frame must show the replaced transcript")
	require.Contains(t, after, "fresh 199", "the replaced transcript's rows must be on screen")
}

// TestKeystrokeRepaint_NoStaleRowsAfterScrollChange pins that the memoized
// transcript is keyed by the scroll position: scrolling between keystrokes
// shows the newly scrolled rows rather than reusing the old ones.
func TestKeystrokeRepaint_NoStaleRowsAfterScrollChange(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	items := frameTestItems("row")
	u.chat.SetMessages("", items...)
	u.chat.scrollbarMode = config.ScrollbarNever
	u.focus = uiFocusEditor
	u.chat.ScrollToTop()
	u.updateLayoutAndSize()
	u.View()
	top := keystroke(t, u, tea.KeyPressMsg{Code: 'a', Text: "a"}, "at top")

	u.chat.ScrollToBottom()
	u.View()
	bottom := keystroke(t, u, tea.KeyPressMsg{Code: 'b', Text: "b"}, "at bottom")
	require.NotEqual(t, top, bottom, "scrolling between keystrokes must move the transcript")
}
