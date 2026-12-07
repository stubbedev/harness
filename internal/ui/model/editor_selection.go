package model

import (
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
)

// isAtEditorTopRow returns true if the cursor is on the input's top
// display row, counting wrapped rows of the first line individually.
// There a line move cannot go any higher, so shift+up selects to the
// input's start instead, and only from there leaves the editor.
func (m *UI) isAtEditorTopRow() bool {
	return m.textarea.Line() == 0 && m.textarea.LineInfo().RowOffset == 0
}

// isAtEditorBottomRow returns true if the cursor is on the input's last
// display row, counting wrapped rows of the last line individually.
func (m *UI) isAtEditorBottomRow() bool {
	if m.textarea.Line() != m.textarea.LineCount()-1 {
		return false
	}
	info := m.textarea.LineInfo()
	return info.RowOffset+1 >= info.Height
}

// selectToEditorEdge extends the editor's keyboard selection to the end
// of the input when forward is set, otherwise to its start. The anchor of
// a selection in progress is kept and a fresh one anchors at the cursor.
//
// The textarea can only grow its keyboard selection one character per
// call, so the whole range is handed to it at once instead: the anchor is
// named in coordinates and the head is moved to the edge. Stepping per
// rune re-rendered the editor for every rune of the draft, which made the
// key quadratic on a long prompt.
func (m *UI) selectToEditorEdge(forward bool) {
	// BeginSelection is required even when a selection is already in
	// progress: the textarea only extends a selection it is selecting,
	// and its own keys do not always leave it in that state.
	x, y := m.editorCell(m.editorSelectionAnchor())
	m.textarea.BeginSelection(x, y)
	if forward {
		// A row past the input resolves to its end.
		m.textarea.ExtendSelection(editorSelectionEnd, editorSelectionEnd)
		return
	}
	m.textarea.ExtendSelection(0, -1)
}

// editorSelectionEnd is a row past any input's last one, which the
// textarea resolves to the input's end. It leaves room below for the box's
// scroll offset to be added without overflowing.
const editorSelectionEnd = 1 << 20

// editorSelectionAnchor returns the position the selection is anchored
// at: the end the cursor is not on, since the head always follows the
// cursor. A fresh selection anchors at the cursor.
func (m *UI) editorSelectionAnchor() textarea.Position {
	cursor := textarea.Position{Row: m.textarea.Line(), Col: m.textarea.Column()}
	start, end, ok := m.textarea.Selection()
	if !ok {
		return cursor
	}
	if start == cursor {
		return end
	}
	return start
}

// editorCellMeasured names a position in the textarea's own coordinates
// by bisection: coordinates map to positions in order, the row first,
// then the cell within it. Each step is a PositionAt walk, which is why
// it is only used for drafts this package does not wrap itself.
func (m *UI) editorCellMeasured(pos textarea.Position) (x, y int) {
	// A row holds at least one rune, so the input holds no more rows than
	// runes plus the empty row behind a trailing newline.
	lo, hi := 0, m.textarea.Length()+1
	for lo < hi {
		mid := (lo + hi) / 2
		start := m.textarea.PositionAt(0, mid)
		if start.Row > pos.Row || (start.Row == pos.Row && start.Col > pos.Col) {
			hi = mid
			continue
		}
		lo = mid + 1
	}
	y = max(lo-1, 0)
	lo, hi = 0, 2*max(m.textarea.Width(), 1)
	for lo < hi {
		mid := (lo + hi) / 2
		at := m.textarea.PositionAt(mid, y)
		if at.Row > pos.Row || (at.Row == pos.Row && at.Col >= pos.Col) {
			hi = mid
			continue
		}
		lo = mid + 1
	}
	return lo, y
}

// editorCellMemo is one resolved cell, keyed by the draft it was resolved
// in. Comparing those keys costs a string compare against the draft,
// which is cheaper than the walk that produced the cell, and a held key
// asks for the same cell on every repeat.
type editorCellMemo struct {
	draft string
	width int
	pos   textarea.Position
	x, y  int
	ok    bool
}

// editorCell names a position in the coordinates the textarea's selection
// takes.
func (m *UI) editorCell(pos textarea.Position) (x, y int) {
	draft, width := m.textarea.Value(), m.textarea.Width()
	if memo := m.editorCellMemo; memo.ok && memo.draft == draft && memo.width == width && memo.pos == pos {
		return memo.x, memo.y
	}
	if isASCII(draft) {
		// One pass over the draft; the cell includes the prompt's cells,
		// which sit before the first column of every display row.
		x, y = editorCellFor(strings.Split(draft, "\n"), width, pos)
		x += m.editorGutter()
	} else {
		// A draft the segmenter wraps is measured by the textarea itself:
		// its rules for wide characters and multi-rune graphemes are not
		// reproducible here, and a cell a few columns off would select
		// the wrong text.
		x, y = m.editorCellMeasured(pos)
	}
	m.editorCellMemo = editorCellMemo{draft: draft, width: width, pos: pos, x: x, y: y, ok: true}
	return x, y
}

// Keyboard selection steps one character at a time on these keys. The
// editor's character-selection bindings are built from them.
var (
	editorSelectBackwardKey = tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModShift}
	editorSelectForwardKey  = tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModShift}
)

// bindEditorKeys points the textarea's bindings at harness's keymap.
// Every editor the UI builds goes through it.
func bindEditorKeys(ta *textarea.Model, keyMap KeyMap) {
	// Keep "ctrl+a" for line-start (the textarea default); bind select-all
	// to "ctrl+shift+a" instead (line-start is also available via "home").
	ta.KeyMap.LineStart = keyMap.Editor.LineStart
	ta.KeyMap.SelectAll = keyMap.Editor.SelectAll
	// Line selection flows through the rebindable keymap too; shift+up
	// still leaves the editor from the top row via Chat.UpOneItem.
	ta.KeyMap.SelectLineUp = keyMap.Editor.SelectLineUp
	ta.KeyMap.SelectLineDown = keyMap.Editor.SelectLineDown
	ta.KeyMap.SelectCharacterBackward = key.NewBinding(
		key.WithKeys(editorSelectBackwardKey.String()),
		key.WithHelp("shift+←", "select character backward"),
	)
	ta.KeyMap.SelectCharacterForward = key.NewBinding(
		key.WithKeys(editorSelectForwardKey.String()),
		key.WithHelp("shift+→", "select character forward"),
	)
	// Word deletion flows through the rebindable keymap like every
	// other editor binding.
	ta.KeyMap.DeleteWordBackward = keyMap.Editor.DeleteWordBackward
	// Copying is handled by harness's keymap (Editor.CopySelection) so it
	// can use harness's clipboard backend and user feedback; disable the
	// textarea's built-in copy binding.
	ta.KeyMap.CopySelection = key.NewBinding()
}
