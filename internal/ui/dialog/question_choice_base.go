package dialog

import (
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// choiceMarker renders the marker of option i: the quick-select digit
// of a single choice, the radio of a multi choice. active is true for
// the option under the cursor.
type choiceMarker func(i int, active bool) string

// choiceList is the shared base of the single- and multi-choice
// questions: it builds the body, owns the cursor, the fill-in and the
// notes, and leaves selection semantics to the concrete type.
type choiceList struct {
	questionEditor
	Request question.Question

	cursorIdx     int
	focused       bool
	viewport      questionViewport
	mouseActive   bool // the last interaction was the mouse
	hoveredChoice int  // option under the pointer, or -1
	marker        choiceMarker

	keyUp    key.Binding
	keyDown  key.Binding
	keyClose key.Binding
}

// newChoiceList creates a choiceList with a configured fill-in
// textarea, navigation bindings and marker renderer.
func newChoiceList(sty *styles.Styles, req question.Question, marker choiceMarker) choiceList {
	return choiceList{
		questionEditor: newQuestionEditor(sty),
		Request:        req,
		hoveredChoice:  -1,
		marker:         marker,
		keyUp:          dialogKeys().Question.Up,
		keyDown:        dialogKeys().Question.Down,
		keyClose:       CloseKey(),
	}
}

// itemCount is the number of selectable options, including the
// fill-in.
func (c *choiceList) itemCount() int {
	return len(c.Request.Choices) + 1
}

// capturesText reports whether a text field owns the keyboard: the
// fill-in textarea or an open note.
func (c *choiceList) capturesText() bool {
	return c.fillIn.Focused() || c.noteOpen(c.activeNoteKey)
}

// isFillIn reports whether the cursor sits on the fill-in option.
func (c *choiceList) isFillIn() bool {
	return c.cursorIdx == len(c.Request.Choices)
}

// numberKeyIndex returns the zero-based choice index for a number key
// press (1-9), or -1 if the key is not a valid shortcut for the
// current choices.
func (c *choiceList) numberKeyIndex(msg tea.KeyPressMsg) int {
	if len(msg.Text) != 1 {
		return -1
	}
	n, err := strconv.Atoi(msg.Text)
	if err != nil || n < 1 || n > min(len(c.Request.Choices), 9) {
		return -1
	}
	return n - 1
}

// moveUp moves the cursor up, wrapping around.
func (c *choiceList) moveUp() {
	if c.mouseActive {
		c.cursorIdx = max(c.hoveredChoice, 0)
	}
	c.leaveHover()
	c.blurFillIn()
	c.cursorIdx--
	if c.cursorIdx < 0 {
		c.cursorIdx = c.itemCount() - 1
	}
}

// moveDown moves the cursor down, wrapping around.
func (c *choiceList) moveDown() {
	if c.mouseActive {
		c.cursorIdx = c.hoveredChoice
	}
	c.leaveHover()
	c.blurFillIn()
	c.cursorIdx++
	if c.cursorIdx >= c.itemCount() {
		c.cursorIdx = 0
	}
}

// adoptHover moves the cursor onto the hovered option and leaves hover
// mode, for a keyboard action that acts on the cursor rather than on a
// direction.
func (c *choiceList) adoptHover() {
	if c.mouseActive && c.hoveredChoice >= 0 {
		c.cursorIdx = c.hoveredChoice
	}
	c.leaveHover()
}

// leaveHover drops hover mode.
func (c *choiceList) leaveHover() {
	c.mouseActive = false
}

// blurFillIn closes the fill-in and any open note, since both belong
// to the option the cursor is leaving.
func (c *choiceList) blurFillIn() {
	c.fillIn.Blur()
	if c.activeNoteKey != "" {
		c.closeNote(c.noteKey())
	}
}

// noteTurn hands a key to the open note of the option under the
// cursor. It reports false when no note is open.
func (c *choiceList) noteTurn(msg tea.KeyPressMsg) (keyResult, bool) {
	return c.handleNoteTurn(msg, c.keyClose, func() {
		c.leaveHover()
		c.closeNote(c.noteKey())
	})
}

// handleFillInTurn handles a key while the fill-in textarea is
// focused: the close key leaves it without answering and the confirm
// key answers with what was typed. Every other key is typed into the
// textarea, so the report is always consumed.
func (c *choiceList) handleFillInTurn(msg tea.KeyPressMsg, confirm key.Binding) (keyResult, bool) {
	if !c.isFillIn() || !c.fillIn.Focused() {
		return keyResult{}, false
	}
	switch {
	case key.Matches(msg, c.keyClose):
		c.fillIn.Blur()
		return consumed(nil), true
	case key.Matches(msg, confirm):
		if strings.TrimSpace(c.fillIn.Value()) != "" {
			return completed(), true
		}
		return consumed(nil), true
	}
	return consumed(c.handleFillInKey(msg)), true
}

// pickByNumber moves the cursor onto the option a quick-select digit
// names, leaving the concrete type to act on it.
func (c *choiceList) pickByNumber(msg tea.KeyPressMsg) (int, bool) {
	if c.fillIn.Focused() || c.activeNoteKey != "" {
		return -1, false
	}
	idx := c.numberKeyIndex(msg)
	if idx < 0 {
		return -1, false
	}
	c.leaveHover()
	c.cursorIdx = idx
	return idx, true
}

// handleFillInKey processes keys when the fill-in textarea is focused.
func (c *choiceList) handleFillInKey(msg tea.KeyPressMsg) tea.Cmd {
	switch {
	case key.Matches(msg, c.keyUp):
		c.leaveHover()
		c.moveUp()
		if c.isFillIn() {
			return c.fillIn.Focus()
		}
		return nil
	case key.Matches(msg, c.keyDown):
		c.leaveHover()
		c.moveDown()
		if c.isFillIn() {
			return c.fillIn.Focus()
		}
		return nil
	default:
		c.leaveHover()
		var cmd tea.Cmd
		c.fillIn, cmd = c.fillIn.Update(msg)
		return cmd
	}
}

// handleNavKey processes up/down navigation while the fill-in is not
// focused. Returns true when the key was consumed.
func (c *choiceList) handleNavKey(msg tea.KeyPressMsg) bool {
	switch {
	case key.Matches(msg, c.keyUp):
		c.moveUp()
		if c.isFillIn() {
			c.fillIn.Focus()
		}
		return true
	case key.Matches(msg, c.keyDown):
		c.moveDown()
		if c.isFillIn() {
			c.fillIn.Focus()
		}
		return true
	}
	return false
}

// noteKey returns the notes map key of the option under the cursor.
// The fill-in and the question itself share one note.
func (c *choiceList) noteKey() string {
	if c.cursorIdx < len(c.Request.Choices) {
		return c.Request.Choices[c.cursorIdx].ID
	}
	return "_question"
}

// isActive reports whether option i carries the cursor.
func (c *choiceList) isActive(i int) bool {
	return i == c.cursorIdx && !c.mouseActive
}

// body builds every row of the question at width, returning the
// hardware cursor of whichever inline editor is focused.
func (c *choiceList) body(width int) ([]questionRow, *tea.Cursor) {
	l := newQuestionLines(c.Styles, width)
	l.header(c.Request.Text, c.Request.Description, c.focused)

	var cursor *tea.Cursor
	for i, ch := range c.Request.Choices {
		active := c.isActive(i)
		labelStyle := c.Styles.Editor.QuestionUnselected
		if active {
			labelStyle = c.Styles.Editor.QuestionSelected
		}
		l.item(i, c.marker(i, active), labelStyle, ch.Label, ch.Description, active)
		cursor = c.appendNote(l, width, ch.ID, cursor)
		l.blank()
	}

	fillInIdx := len(c.Request.Choices)
	fillInActive := c.isActive(fillInIdx)
	lines, x, y := c.fillInLines(width, fillInActive)
	first := l.editor(lines, fillInIdx, fillInActive)
	if c.fillIn.Focused() {
		cursor = &tea.Cursor{
			X:     questionEditorTextCells + x,
			Y:     first + y,
			Shape: tea.CursorBar,
			Blink: true,
		}
	}
	cursor = c.appendNote(l, width, questionNoteKey, cursor)
	return l.result(), cursor
}

// appendNote adds the note of noteKey under its option, if it has one
// or its editor is open, and reports the editor's cursor row.
func (c *choiceList) appendNote(l *questionLines, width int, noteKey string, cursor *tea.Cursor) *tea.Cursor {
	lines, x, y := c.noteLines(width, noteKey)
	if lines == nil {
		return cursor
	}
	first := l.note(lines)
	if c.noteOpen(noteKey) {
		return &tea.Cursor{
			X:     questionPromptCells + x,
			Y:     first + y,
			Shape: tea.CursorBar,
			Blink: true,
		}
	}
	return cursor
}

// Height returns the number of rows the question occupies at width.
func (c *choiceList) Height(width int) int {
	if width <= 0 {
		return 0
	}
	return questionHeightAt(c.body, width)
}

// HeightChanged reports false: the height is a pure function of width.
func (c *choiceList) HeightChanged() bool { return false }

// SetFocused updates focus state.
func (c *choiceList) SetFocused(focused bool) { c.focused = focused }

// SetHover highlights the option under the pointer. Hover stays live
// while a textarea is focused so the pointer always says what it is
// over.
func (c *choiceList) SetHover(x, y int) {
	c.mouseActive = true
	c.hoveredChoice = c.viewport.hit(x, y)
}

// hitChoice resolves a click to the option it landed on, or -1.
func (c *choiceList) hitChoice(x, y int) int {
	return c.viewport.hit(x, y)
}

// HandleWheel scrolls the body vertically.
func (c *choiceList) HandleWheel(_, deltaY float64) {
	if deltaY == 0 {
		return
	}
	c.viewport.offset += int(deltaY)
}

// Draw renders the question. Returns the cursor position relative to
// area, or nil.
func (c *choiceList) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	return c.viewport.draw(scr, area, c.body)
}
