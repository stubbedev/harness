package dialog

import (
	"maps"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/ui/keys"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// YesNo is an inline yes/no confirmation. For open-ended responses use
// FreeText. A note can be attached with the note key.
type YesNo struct {
	questionEditor
	Request    question.Question
	selectedNo bool
	focused    bool
	viewport   questionViewport
	hovered    int // option under the pointer, or -1

	keyLeftRight key.Binding
	keyEnter     key.Binding
	keyYes       key.Binding
	keyNo        key.Binding
}

// yesNoOption is one of the two buttons, in the order they render.
type yesNoOption struct {
	key   string
	label string
	yes   bool
}

var yesNoOptions = []yesNoOption{
	{key: "y", label: "Yes", yes: true},
	{key: "n", label: "No"},
}

// NewYesNo creates a new inline yes/no question component.
func NewYesNo(sty *styles.Styles, req question.Question) *YesNo {
	q := dialogKeys().Question
	return &YesNo{
		questionEditor: newQuestionEditor(sty),
		Request:        req,
		selectedNo:     false, // Default to Yes, as the review step defaults to Submit.
		hovered:        -1,
		keyLeftRight:   keys.Merge("switch", q.Left, q.Right),
		keyEnter:       q.Confirm,
		keyYes:         q.Yes,
		keyNo:          q.No,
	}
}

// handleKey processes a key press.
func (d *YesNo) handleKey(msg tea.KeyPressMsg) keyResult {
	if r, ok := d.handleNoteTurn(msg, CloseKey(), func() { d.closeNote(questionNoteKey) }); ok {
		return r
	}

	switch {
	case key.Matches(msg, d.keyLeftRight):
		d.selectedNo = !d.selectedNo
		return consumed(nil)
	case key.Matches(msg, d.keyEnter):
		return completed()
	case key.Matches(msg, d.keyYes):
		d.selectedNo = false
		return completed()
	case key.Matches(msg, d.keyNo):
		d.selectedNo = true
		return completed()
	case key.Matches(msg, d.keyNote):
		return consumed(d.openNote(questionNoteKey))
	}
	return unconsumed()
}

// HandleKey implements InlineEditor.
func (d *YesNo) HandleKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	return d.handleKey(msg).inline()
}

// capturesText reports whether a text field owns the keyboard: the
// note editor, when it is open.
func (d *YesNo) capturesText() bool { return d.noteOpen(d.activeNoteKey) }

// Response returns the current answer, reflecting the live selection
// so that tabbing away preserves it.
func (d *YesNo) Response() question.Answer { return d.respond(!d.selectedNo) }

// GetRequest returns the underlying question request.
func (d *YesNo) GetRequest() question.Question { return d.Request }

// ShortHelp returns key bindings for the status bar help display.
func (d *YesNo) ShortHelp() []key.Binding {
	if d.noteOpen(d.activeNoteKey) {
		return []key.Binding{CloseKey(), keys.WithDesc(dialogKeys().Question.Confirm, "save note")}
	}
	return []key.Binding{d.keyLeftRight, d.keyEnter, d.keyYes, d.keyNo, d.keyNote, CloseKey()}
}

func (d *YesNo) respond(yes bool) question.Answer {
	resp := question.Answer{
		QuestionID: d.Request.ID,
		Yes:        &yes,
	}
	if len(d.notes) > 0 {
		resp.Notes = make(map[string]string, len(d.notes))
		maps.Copy(resp.Notes, d.notes)
	}
	return resp
}

// Height returns the number of rows the question occupies at width.
func (d *YesNo) Height(width int) int {
	if width <= 0 {
		return 0
	}
	return questionHeightAt(d.body, width)
}

// body builds the question's rows and the note editor's cursor.
func (d *YesNo) body(width int) ([]questionRow, *tea.Cursor) {
	l := newQuestionLines(d.Styles, width)
	l.header(d.Request.Text, d.Request.Description, d.focused)

	for i, opt := range yesNoOptions {
		selected := opt.yes != d.selectedNo
		labelStyle := d.Styles.Editor.QuestionUnselected
		switch {
		case selected:
			labelStyle = d.Styles.Editor.QuestionSelected
		case i == d.hovered:
			labelStyle = labelStyle.Bold(true)
		}
		marker := d.Styles.Editor.QuestionNote.Render(opt.key)
		if selected {
			marker = d.Styles.Editor.QuestionSelected.Render(opt.key)
		}
		l.item(i, marker, labelStyle, opt.label, "", selected)
	}

	var cursor *tea.Cursor
	if lines, x, y := d.noteLines(width, questionNoteKey); lines != nil {
		first := l.note(lines)
		if d.noteOpen(questionNoteKey) {
			cursor = &tea.Cursor{X: len(questionEditorPrompt) + x, Y: first + y, Shape: tea.CursorBar, Blink: true}
		}
	}
	return l.result(), cursor
}

// HeightChanged reports false: the height is a pure function of width.
func (d *YesNo) HeightChanged() bool { return false }

// SetFocused updates focus state.
func (d *YesNo) SetFocused(focused bool) { d.focused = focused }

// SetHover marks the option under the pointer.
func (d *YesNo) SetHover(x, y int) { d.hovered = d.viewport.hit(x, y) }

// HandleMouseClick answers with the option that was clicked.
func (d *YesNo) HandleMouseClick(x, y int) (bool, bool) {
	idx := d.viewport.hit(x, y)
	if idx < 0 || idx >= len(yesNoOptions) {
		return false, false
	}
	d.selectedNo = !yesNoOptions[idx].yes
	return true, true
}

// Draw renders the yes/no question.
func (d *YesNo) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	return d.viewport.draw(scr, area, d.body)
}
