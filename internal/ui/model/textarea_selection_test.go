package model

import (
	"strings"
	"testing"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/ui/dialog"
)

func newSelectionTestUI() *UI {
	u := newTestUI()
	u.dialog = dialog.NewOverlay()
	u.updateLayoutAndSize()
	return u
}

func TestTextareaSelectionKeys(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()

	for _, r := range "hello" {
		u.textarea.InsertRune(r)
	}
	u.textarea.CursorStart()

	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModShift})
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModShift})

	require.True(t, u.textarea.HasSelection())
	require.Equal(t, "he", u.textarea.SelectedText())
}

func TestTextareaCutSelection(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()
	u.keyMap = DefaultKeyMap()

	for _, r := range "hello" {
		u.textarea.InsertRune(r)
	}
	u.textarea.CursorStart()

	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModShift})
	_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModShift})
	require.True(t, u.textarea.HasSelection())

	_, _ = u.Update(tea.KeyPressMsg{Code: 'x', Mod: tea.ModCtrl | tea.ModShift})

	require.False(t, u.textarea.HasSelection())
	require.Equal(t, "llo", u.textarea.Value())
}

// TestShiftUpSelectsUntilTopEdge pins the editor's shift+up contract:
// while display rows remain above the cursor the key extends the
// selection in place, on the top row it grows the selection to the start
// of the input, and only from there, where the selection cannot grow,
// does it hand focus to the region above.
func TestShiftUpSelectsUntilTopEdge(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()
	u.keyMap = DefaultKeyMap()
	u.textarea.InsertString("hello\nworld")

	_, _ = u.Update(shiftUp())
	require.Equal(t, uiFocusEditor, u.focus, "shift+up with rows above must keep editing")
	require.True(t, u.textarea.HasSelection())
	require.Contains(t, u.textarea.SelectedText(), "world")

	// The cursor is now on the top row; the key selects to the start.
	_, _ = u.Update(shiftUp())
	require.Equal(t, uiFocusEditor, u.focus, "shift+up short of the start must keep editing")
	require.Equal(t, "hello\nworld", u.textarea.SelectedText())

	// At the start the selection cannot grow; the same key leaves.
	_, _ = u.Update(shiftUp())
	require.Equal(t, uiFocusMain, u.focus, "shift+up at the start must leave the editor")
}

// TestShiftUpSelectsSingleLineBackward pins that a single-line input,
// whose cursor is always on the top row, can be selected bottom to top:
// shift+up selects back to the start before it leaves the editor.
func TestShiftUpSelectsSingleLineBackward(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()
	u.keyMap = DefaultKeyMap()
	u.textarea.InsertString("hello")

	_, _ = u.Update(shiftUp())
	require.Equal(t, uiFocusEditor, u.focus)
	require.Equal(t, "hello", u.textarea.SelectedText())

	_, _ = u.Update(shiftUp())
	require.Equal(t, uiFocusMain, u.focus)
}

// TestShiftUpFromEmptyInputLeavesEditor pins that an empty input, which
// has nothing to select, keeps the direct gesture out of the editor.
func TestShiftUpFromEmptyInputLeavesEditor(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()
	u.keyMap = DefaultKeyMap()

	_, _ = u.Update(shiftUp())
	require.Equal(t, uiFocusMain, u.focus)
}

// TestShiftDownSelectsToEnd pins that shift+down on the bottom row grows
// the selection through the last rune of the input.
func TestShiftDownSelectsToEnd(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()
	u.keyMap = DefaultKeyMap()
	u.textarea.InsertString("hello\nworld")
	u.textarea.MoveToBegin()

	_, _ = u.Update(shiftDown())
	_, _ = u.Update(shiftDown())
	require.Equal(t, uiFocusEditor, u.focus)
	require.Equal(t, "hello\nworld", u.textarea.SelectedText())
}

func TestTextareaMouseSelection(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()

	for _, r := range "hello world" {
		u.textarea.InsertRune(r)
	}
	u.textarea.CursorStart()

	// Click at the textarea's own first row, at the cell after the
	// default prompt ("┃ " is 2 cells wide); the origin comes from the
	// same helper the mouse path uses, so the test cannot drift from
	// the real geometry.
	origin := u.editorContentOrigin()
	startX := origin.X + 2
	y := origin.Y

	_, _ = u.Update(tea.MouseClickMsg(tea.Mouse{X: startX, Y: y, Button: uv.MouseLeft}))
	require.True(t, u.textareaMouseSelecting)

	// Drag a few cells to the right.
	_, _ = u.Update(tea.MouseMotionMsg(tea.Mouse{X: startX + 5, Y: y, Button: uv.MouseLeft}))

	// Release to end the gesture.
	_, _ = u.Update(tea.MouseReleaseMsg(tea.Mouse{X: startX + 5, Y: y, Button: uv.MouseLeft}))
	require.False(t, u.textareaMouseSelecting)

	require.True(t, u.textarea.HasSelection())
	require.Equal(t, "hello", u.textarea.SelectedText())
}

func TestTextareaMouseClickSnapsOutOfRefToken(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		clickAt int
		want    int
	}{
		{name: "inside the token", clickAt: 7, want: 4},
		{name: "on the closing bracket", clickAt: 13, want: 4},
		{name: "on the opening bracket", clickAt: 4, want: 4},
		{name: "after the token", clickAt: 14, want: 14},
		{name: "before the token", clickAt: 2, want: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			u := newSelectionTestUI()
			u.textarea.InsertString("pre [Image #1] post")

			origin := u.editorContentOrigin()
			click := tea.Mouse{X: origin.X + 2 + tt.clickAt, Y: origin.Y, Button: uv.MouseLeft}
			_, _ = u.Update(tea.MouseClickMsg(click))
			_, _ = u.Update(tea.MouseReleaseMsg(click))

			require.False(t, u.textarea.HasSelection())
			require.Equal(t, tt.want, u.textarea.Column())
		})
	}
}

func TestTextareaMouseClickOutsideDoesNotSelect(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()

	for _, r := range "hello" {
		u.textarea.InsertRune(r)
	}

	// Click in the chat area, far from the editor.
	_, _ = u.Update(tea.MouseClickMsg(tea.Mouse{
		X:      u.layout.main.Min.X + 1,
		Y:      u.layout.main.Min.Y + 1,
		Button: uv.MouseLeft,
	}))

	require.False(t, u.textareaMouseSelecting)
	require.False(t, u.textarea.HasSelection())
}

// TestEditorCellMemoFollowsTheDraft pins what the memo may serve: the
// same cell for the same position while only the cursor moved, and
// nothing once the draft's text changed. The memo is poisoned before
// each second call, so a cell it serves is told apart from one it
// resolved anew.
func TestEditorCellMemoFollowsTheDraft(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()
	u.textarea.InsertString("one two\nthree four")

	pos := textarea.Position{Row: 1, Col: 3}
	u.editorCell(pos)
	require.True(t, u.editorCellMemo.ok, "the first call memos its cell")

	// poison makes a memo hit visible: a hit serves these, a miss
	// resolves the cell again.
	poison := func() { u.editorCellMemo.x, u.editorCellMemo.y = -1, -1 }

	u.textarea.MoveToBegin()
	poison()
	x, y := u.editorCell(pos)
	require.Equal(t, -1, x, "moving the cursor keeps the memo")
	require.Equal(t, -1, y, "moving the cursor keeps the memo")

	poison()
	u.textarea.Reset()
	u.textarea.InsertString("one two\nthree four five")
	x, y = u.editorCell(pos)
	wantX, wantY := editorCellFor(strings.Split(u.textarea.Value(), "\n"), u.textarea.Width(), pos)
	wantX += u.editorGutter()
	require.Equal(t, wantX, x, "a changed draft must resolve the cell again")
	require.Equal(t, wantY, y, "a changed draft must resolve the cell again")
	require.True(t, u.editorCellMemo.ok)
}

// TestSelectToEditorEdgeSelectsTheWholeDraft pins what the key does: one
// press selects the draft to its start, whatever the draft's length.
func TestSelectToEditorEdgeSelectsTheWholeDraft(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()
	draft := strings.Repeat("a line of prompt text\n", 2_000)
	u.textarea.InsertString(draft)

	// A selection anchored at the end with the cursor left at the start,
	// so shift+up from there grows it to the start.
	u.textarea.BeginSelection(editorSelectionEnd, editorSelectionEnd)
	u.textarea.ExtendSelection(0, -1)
	require.True(t, u.textarea.HasSelection())

	u.selectToEditorEdge(false)
	require.Equal(t, draft, u.textarea.SelectedText())
}

// TestSelectToEditorEdgeDoesNotStepPerRune pins the shape of the work,
// not a clock reading: the old implementation stepped the textarea once
// per rune, and each step re-rendered the whole draft, so its cost grew
// with the square of the draft. Allocations still grow with the draft
// here (the textarea maps a cell by walking its rows, which only it can
// do), but linearly, so a tenfold draft must cost far less than the
// hundredfold a per-rune loop costs.
func TestSelectToEditorEdgeDoesNotStepPerRune(t *testing.T) {
	// Not parallel: AllocsPerRun measures the whole process.
	allocs := func(lines int) float64 {
		u := newSelectionTestUI()
		u.textarea.InsertString(strings.Repeat("a line of prompt text\n", lines))
		return testing.AllocsPerRun(3, func() {
			u.textarea.BeginSelection(editorSelectionEnd, editorSelectionEnd)
			u.textarea.ExtendSelection(0, -1)
			u.selectToEditorEdge(false)
		})
	}

	small, large := allocs(200), allocs(2_000)
	require.Less(t, large, 20*small,
		"%.0f allocations on a 2000-line draft against %.0f on 200: the cost must not grow per rune", large, small)
	require.Less(t, large, 2_000_000.0,
		"one press on a 2000-line draft is %.0f allocations, which a per-rune loop could not stay under", large)
}

// TestSelectToEditorEdgeFromCursor pins that the edge keys select from
// the cursor rather than from the input: the anchor stays where the
// cursor was and only the head moves to the edge.
func TestSelectToEditorEdgeFromCursor(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()
	u.keyMap = DefaultKeyMap()
	u.textarea.InsertString("one two\nthree four")

	// Backward from a cursor part way along the top row.
	u.textarea.MoveToBegin()
	u.textarea.SetCursorColumn(7)
	_, _ = u.Update(shiftUp())
	require.Equal(t, "one two", u.textarea.SelectedText())

	// Forward from a cursor part way along the bottom row.
	u.textarea.ClearSelection()
	u.textarea.MoveToEnd()
	u.textarea.SetCursorColumn(6)
	_, _ = u.Update(shiftDown())
	require.Equal(t, "four", u.textarea.SelectedText())
}

// TestSelectToEditorEdgeKeepsAnchor pins that an edge key grows a
// selection from where it started rather than from the cursor: an anchor
// part way into the draft is reached and kept.
func TestSelectToEditorEdgeKeepsAnchor(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()
	u.keyMap = DefaultKeyMap()
	u.textarea.InsertString("one two\nthree four\nfive six")

	// Anchor inside the last line and carry the head up to the top row.
	u.textarea.MoveToEnd()
	u.textarea.SetCursorColumn(3)
	for range 2 {
		_, _ = u.Update(shiftUp())
	}
	require.Equal(t, " two\nthree four\nfiv", u.textarea.SelectedText())

	// The key on the top row grows the selection from its anchor rather
	// than from the cursor, so the first line comes back into it.
	_, _ = u.Update(shiftUp())
	require.Equal(t, "one two\nthree four\nfiv", u.textarea.SelectedText())
}

// TestEditorSelectionStepMatchesBinding pins that the editor's character
// selection is bound to the step keys, so the keys the model names and
// the keys the textarea binds cannot drift apart.
func TestEditorSelectionStepMatchesBinding(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()
	require.True(t, key.Matches(editorSelectBackwardKey, u.textarea.KeyMap.SelectCharacterBackward))
	require.True(t, key.Matches(editorSelectForwardKey, u.textarea.KeyMap.SelectCharacterForward))
}

func TestTextareaDragReleasedOutsideEndsTheSelection(t *testing.T) {
	t.Parallel()

	u := newSelectionTestUI()
	u.textarea.InsertString("hello world")

	origin := u.editorContentOrigin()
	start := tea.Mouse{X: origin.X + 2, Y: origin.Y, Button: uv.MouseLeft}
	_, _ = u.Update(tea.MouseClickMsg(start))
	outside := tea.Mouse{X: origin.X + 2 + 7, Y: u.layout.main.Min.Y + 1, Button: uv.MouseLeft}
	_, _ = u.Update(tea.MouseReleaseMsg(outside))

	require.False(t, u.textareaMouseSelecting)
	require.True(t, u.textarea.HasSelection())
}
