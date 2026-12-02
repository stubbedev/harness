package dialog

import (
	"maps"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/ui/keys"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// SingleChoice is an inline single-choice question.
type SingleChoice struct {
	choiceList

	keyEnter key.Binding
}

// NewSingleChoice creates a new inline single-choice component.
func NewSingleChoice(sty *styles.Styles, req question.Question) *SingleChoice {
	d := &SingleChoice{keyEnter: keys.WithDesc(dialogKeys().Question.Confirm, "select")}
	d.choiceList = newChoiceList(sty, req, d.marker)
	return d
}

// marker is the quick-select digit of a choice, lit while it carries
// the cursor.
func (d *SingleChoice) marker(i int, active bool) string {
	label := " "
	if i < 9 {
		label = strconv.Itoa(i + 1)
	}
	if active {
		return d.Styles.Editor.QuestionSelected.Render(label)
	}
	return d.Styles.Editor.QuestionNote.Render(label)
}

// HandleKey processes key events. Returns true when the user has made
// a selection or dismissed the question.
func (d *SingleChoice) HandleKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	if d.noteOpen(d.activeNoteKey) {
		cmd, handled := d.handleNoteKey(msg, d.keyClose, func() {
			d.leaveHover()
			d.closeNote(d.noteKey())
		})
		if handled {
			return false, cmd
		}
	}

	if !d.fillIn.Focused() && d.activeNoteKey == "" {
		if idx := d.numberKeyIndex(msg); idx >= 0 {
			d.leaveHover()
			d.cursorIdx = idx
			return false, nil
		}
	}

	if done, cmd, handled := d.handleFillInSubmit(msg); handled {
		return done, cmd
	}

	switch {
	case key.Matches(msg, d.keyEnter):
		if d.mouseActive {
			d.adoptHover()
			if d.isFillIn() {
				return false, d.fillIn.Focus()
			}
		}
		return true, nil
	case key.Matches(msg, d.keyNote) && !d.fillIn.Focused():
		d.adoptHover()
		return false, d.openNote(d.noteKey())
	}
	if d.handleNavKey(msg) {
		return false, nil
	}
	return false, nil
}

// handleFillInSubmit handles the confirm key while the fill-in is
// focused: a non-empty answer submits, an empty one closes the
// fill-in without answering.
func (d *SingleChoice) handleFillInSubmit(msg tea.KeyPressMsg) (done bool, cmd tea.Cmd, handled bool) {
	if !d.isFillIn() || !d.fillIn.Focused() {
		return false, nil, false
	}
	switch {
	case key.Matches(msg, d.keyClose):
		d.fillIn.Blur()
		return true, nil, true
	case key.Matches(msg, d.keyEnter):
		if strings.TrimSpace(d.fillIn.Value()) != "" {
			return true, nil, true
		}
		return false, nil, true
	}
	return false, d.handleFillInKey(msg), true
}

// Response returns the current answer, reflecting live cursor and
// fill-in state so that tabbing away preserves the selection.
func (d *SingleChoice) Response() question.Answer { return d.respond() }

// GetRequest returns the underlying question request.
func (d *SingleChoice) GetRequest() question.Question { return d.Request }

func (d *SingleChoice) respond() question.Answer {
	resp := question.Answer{QuestionID: d.Request.ID}
	if !d.isFillIn() && len(d.Request.Choices) > 0 {
		resp.SelectedIDs = []string{d.Request.Choices[d.cursorIdx].ID}
	}
	if val := strings.TrimSpace(d.fillIn.Value()); val != "" {
		resp.FillInText = val
	}
	if len(d.notes) > 0 {
		resp.Notes = make(map[string]string, len(d.notes))
		maps.Copy(resp.Notes, d.notes)
	}
	return resp
}

// numKeyBinding returns a display-only binding showing the valid
// number shortcut range for the given choice count.
func numKeyBinding(n int) key.Binding {
	if n <= 0 {
		n = 1
	}
	if n > 9 {
		n = 9
	}
	label := "1-" + strconv.Itoa(n)
	return key.NewBinding(key.WithKeys("1-9"), key.WithHelp(label, "quick select"))
}

// ShortHelp returns key bindings for the status bar.
func (d *SingleChoice) ShortHelp() []key.Binding {
	if d.noteOpen(d.activeNoteKey) {
		return []key.Binding{d.keyClose, keys.WithDesc(dialogKeys().Question.Confirm, "save note")}
	}
	if d.isFillIn() && d.fillIn.Focused() {
		return []key.Binding{d.keyUp, d.keyEnter, d.keyClose}
	}
	return []key.Binding{d.keyUp, d.keyDown, d.keyEnter, numKeyBinding(len(d.Request.Choices)), d.keyNote, d.keyClose}
}

// HandleMouseClick selects the choice that was clicked. It does not
// submit: the user can change their mind before pressing enter.
func (d *SingleChoice) HandleMouseClick(x, y int) (bool, bool) {
	idx := d.hitChoice(x, y)
	switch {
	case idx < 0:
		return false, false
	case idx < len(d.Request.Choices):
		d.cursorIdx = idx
		d.leaveHover()
		d.fillIn.Blur()
		return false, true
	case idx == len(d.Request.Choices):
		d.cursorIdx = idx
		d.leaveHover()
		d.fillIn.Focus()
		return false, true
	}
	return false, false
}

// Draw renders the single-choice question.
func (d *SingleChoice) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	return d.viewport.draw(scr, area, d.body)
}
