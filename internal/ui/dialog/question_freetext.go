package dialog

import (
	"strings"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/ui/keys"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// FreeText is an open-ended text input for questions that need a
// narrative answer rather than a selection.
type FreeText struct {
	Styles  *styles.Styles
	Request question.Question
	focused bool

	editor   textarea.Model
	viewport questionViewport
	keyEnter key.Binding
	keyNew   key.Binding

	// secret holds the raw answer for a Secret question; only its
	// masked length is ever rendered.
	secret string

	lastResponse question.Answer
}

// freeTextEditorHeight is the number of rows the answer textarea
// occupies. Longer answers scroll.
const freeTextEditorHeight = 3

// NewFreeText creates a new free-text question component.
func NewFreeText(sty *styles.Styles, req question.Question) *FreeText {
	ta := newQuestionTextarea(sty, "Type your answer...", 1000)
	ta.DynamicHeight = true
	ta.MinHeight = 1
	ta.MaxHeight = freeTextEditorHeight
	ta.SetHeight(1)

	return &FreeText{
		Styles:       sty,
		Request:      req,
		editor:       ta,
		keyEnter:     keys.WithDesc(dialogKeys().Question.Confirm, "submit"),
		keyNew:       dialogKeys().Question.Newline,
		lastResponse: question.Answer{QuestionID: req.ID},
	}
}

// handleKey processes a key press. The answer editor takes every
// printable key, but leaves the close key to the form: a free-text
// question has no textarea or note to close before the batch goes.
func (d *FreeText) handleKey(msg tea.KeyPressMsg) keyResult {
	switch {
	case key.Matches(msg, d.keyEnter):
		val := strings.TrimSpace(d.editor.Value())
		if d.Request.Secret {
			val = d.secret
		}
		if val == "" {
			return consumed(nil)
		}
		d.lastResponse = question.Answer{QuestionID: d.Request.ID, FillInText: val}
		return completed()
	case key.Matches(msg, d.keyNew):
		if !d.Request.Secret {
			d.editor.InsertRune('\n')
		}
		return consumed(nil)
	case key.Matches(msg, CloseKey()):
		return unconsumed()
	default:
		if d.Request.Secret {
			d.handleSecretKey(msg)
			return consumed(nil)
		}
		var cmd tea.Cmd
		d.editor, cmd = d.editor.Update(msg)
		return consumed(cmd)
	}
}

// HandleKey implements InlineEditor.
func (d *FreeText) HandleKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	return d.handleKey(msg).inline()
}

// handleSecretKey accumulates a masked single-line answer: printable
// runes append, backspace deletes. Everything else is ignored.
func (d *FreeText) handleSecretKey(msg tea.KeyPressMsg) {
	switch msg.Code {
	case tea.KeyBackspace:
		if len(d.secret) > 0 {
			_, size := utf8.DecodeLastRuneInString(d.secret)
			d.secret = d.secret[:len(d.secret)-size]
		}
		return
	case tea.KeyDelete, tea.KeyLeft, tea.KeyRight, tea.KeyUp, tea.KeyDown,
		tea.KeyHome, tea.KeyEnd, tea.KeyPgUp, tea.KeyPgDown:
		return
	}
	if msg.Text != "" {
		d.appendSecret(msg.Text)
	}
}

// appendSecret appends typed or pasted text to the masked answer. The
// answer is one line, so line breaks carry nothing to show and are
// dropped rather than counted into the mask.
func (d *FreeText) appendSecret(text string) {
	d.secret += strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' {
			return -1
		}
		return r
	}, text)
}

// capturesText reports true: the answer editor takes every printable
// key, masked or not.
func (d *FreeText) capturesText() bool { return true }

// Response returns the current answer, including unsaved editor
// content, so that tabbing away preserves typed text.
func (d *FreeText) Response() question.Answer {
	if d.Request.Secret {
		if d.secret == "" {
			return d.lastResponse
		}
		return question.Answer{QuestionID: d.Request.ID, FillInText: d.secret}
	}
	if val := strings.TrimSpace(d.editor.Value()); val != "" {
		return question.Answer{QuestionID: d.Request.ID, FillInText: val}
	}
	return d.lastResponse
}

// GetRequest returns the underlying question request.
func (d *FreeText) GetRequest() question.Question { return d.Request }

// ShortHelp returns key bindings for the status bar.
func (d *FreeText) ShortHelp() []key.Binding {
	return []key.Binding{d.keyEnter, d.keyNew, CloseKey()}
}

// Height returns the number of rows the question occupies at width.
func (d *FreeText) Height(width int) int {
	if width <= 0 {
		return 0
	}
	return questionHeightAt(d.body, width)
}

// body builds the question's rows and the answer editor's cursor.
func (d *FreeText) body(width int) ([]questionRow, *tea.Cursor) {
	l := newQuestionLines(d.Styles, width)
	l.header(d.Request.Text, d.Request.Description, d.focused)

	textWidth := max(width-questionEditorTextCells, 1)
	var lines []string
	cursor := &tea.Cursor{Shape: tea.CursorBar, Blink: true}
	if d.Request.Secret {
		// Secret rows draw bar + prompt + asterisks, with the cursor
		// at the end of the mask.
		mask := strings.Repeat("*", utf8.RuneCountInString(d.secret))
		lines = []string{mask}
		cursor.X = questionEditorTextCells + utf8.RuneCountInString(d.secret)
	} else {
		d.editor.SetWidth(textWidth)
		lines = strings.Split(d.editor.View(), "\n")
		cur := d.editor.Cursor()
		if cur == nil {
			cur = &tea.Cursor{}
		}
		cursor.X = questionEditorTextCells + cur.X
		cursor.Y = cur.Y
	}
	first := l.editor(lines, -1, d.focused)
	cursor.Y += first
	return l.result(), cursor
}

// HeightChanged reports false: the height is a pure function of width.
func (d *FreeText) HeightChanged() bool { return false }

// SetFocused updates focus state.
func (d *FreeText) SetFocused(focused bool) {
	d.focused = focused
	if focused {
		d.editor.Focus()
	} else {
		d.editor.Blur()
	}
}

// SetHover is a no-op: a free-text answer has nothing to hover.
func (d *FreeText) SetHover(x, y int) {}

// HandleMouseClick is a no-op: clicking the answer area does not move
// the answer.
func (d *FreeText) HandleMouseClick(x, y int) (bool, bool) { return false, false }

// HandleWheel scrolls the answer.
func (d *FreeText) HandleWheel(_, deltaY float64) {
	if deltaY != 0 {
		d.viewport.offset += int(deltaY)
	}
}

// HandlePaste forwards paste events to the answer textarea, or to the
// masked answer of a secret question so the text is not dropped into
// an editor that is never read.
func (d *FreeText) HandlePaste(msg tea.PasteMsg) tea.Cmd {
	if d.Request.Secret {
		d.appendSecret(msg.Content)
		return nil
	}
	var cmd tea.Cmd
	d.editor, cmd = d.editor.Update(msg)
	return cmd
}

// Draw renders the free-text question.
func (d *FreeText) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	return d.viewport.draw(scr, area, d.body)
}
