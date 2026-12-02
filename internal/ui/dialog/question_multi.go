package dialog

import (
	"maps"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/ui/keys"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// MultiChoice is an inline multi-choice question.
type MultiChoice struct {
	choiceList

	selected  map[int]bool
	keyToggle key.Binding
	keyDone   key.Binding
}

// NewMultiChoice creates a new inline multi-choice component.
func NewMultiChoice(sty *styles.Styles, req question.Question) *MultiChoice {
	d := &MultiChoice{
		selected:  make(map[int]bool),
		keyToggle: dialogKeys().Question.Toggle,
		keyDone:   keys.WithDesc(dialogKeys().Question.Confirm, "done"),
	}
	d.choiceList = newChoiceList(sty, req, d.marker)
	return d
}

// marker is the radio of a choice, checked once it is selected.
func (d *MultiChoice) marker(i int, active bool) string {
	if d.selected[i] {
		return d.Styles.Editor.QuestionCheckOn.Render()
	}
	return d.Styles.Editor.QuestionCheckOff.Render()
}

// HandleKey processes key events. Returns true when the user has
// submitted the answer.
func (d *MultiChoice) HandleKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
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
			d.toggle(idx)
			return false, nil
		}
	}

	if done, cmd, handled := d.handleFillInDone(msg); handled {
		return done, cmd
	}

	switch {
	case key.Matches(msg, d.keyDone):
		if d.isFillIn() && !d.fillIn.Focused() {
			return false, d.fillIn.Focus()
		}
		return true, nil
	case key.Matches(msg, d.keyToggle):
		d.adoptHover()
		if d.isFillIn() {
			if !d.fillIn.Focused() {
				return false, d.fillIn.Focus()
			}
			var cmd tea.Cmd
			d.fillIn, cmd = d.fillIn.Update(msg)
			return false, cmd
		}
		d.toggle(d.cursorIdx)
	case key.Matches(msg, d.keyNote) && !d.fillIn.Focused():
		d.adoptHover()
		return false, d.openNote(d.noteKey())
	}
	if d.handleNavKey(msg) {
		return false, nil
	}
	return false, nil
}

// toggle flips the selected state of option i.
func (d *MultiChoice) toggle(i int) {
	if d.selected[i] {
		delete(d.selected, i)
		return
	}
	d.selected[i] = true
}

// handleFillInDone handles the done key while the fill-in is focused:
// a non-empty answer submits, an empty one closes the fill-in.
func (d *MultiChoice) handleFillInDone(msg tea.KeyPressMsg) (done bool, cmd tea.Cmd, handled bool) {
	if !d.isFillIn() || !d.fillIn.Focused() {
		return false, nil, false
	}
	switch {
	case key.Matches(msg, d.keyClose):
		d.fillIn.Blur()
		return false, nil, true
	case key.Matches(msg, d.keyDone):
		return strings.TrimSpace(d.fillIn.Value()) != "", nil, true
	}
	return false, d.handleFillInKey(msg), true
}

// Response returns the current answer, reflecting live toggle state so
// that tabbing away preserves the selections.
func (d *MultiChoice) Response() question.Answer { return d.respond() }

// GetRequest returns the underlying question request.
func (d *MultiChoice) GetRequest() question.Question { return d.Request }

func (d *MultiChoice) respond() question.Answer {
	resp := question.Answer{QuestionID: d.Request.ID}
	for i := range d.Request.Choices {
		if d.selected[i] {
			resp.SelectedIDs = append(resp.SelectedIDs, d.Request.Choices[i].ID)
		}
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

// ShortHelp returns key bindings for the status bar.
func (d *MultiChoice) ShortHelp() []key.Binding {
	if d.noteOpen(d.activeNoteKey) {
		return []key.Binding{d.keyClose, keys.WithDesc(dialogKeys().Question.Confirm, "save note")}
	}
	if d.isFillIn() && d.fillIn.Focused() {
		return []key.Binding{d.keyUp, d.keyDone, d.keyClose}
	}
	return []key.Binding{d.keyUp, d.keyDown, d.keyToggle, numKeyBinding(len(d.Request.Choices)), d.keyNote, d.keyDone, d.keyClose}
}

// HandleMouseClick toggles the choice that was clicked, or focuses the
// fill-in. Multi-choice always needs an explicit submit.
func (d *MultiChoice) HandleMouseClick(x, y int) (bool, bool) {
	idx := d.hitChoice(x, y)
	switch {
	case idx < 0:
		return false, false
	case idx < len(d.Request.Choices):
		d.cursorIdx = idx
		d.leaveHover()
		d.fillIn.Blur()
		d.toggle(idx)
		return false, true
	case idx == len(d.Request.Choices):
		d.cursorIdx = idx
		d.leaveHover()
		d.fillIn.Focus()
		return false, true
	}
	return false, false
}

// Draw renders the multi-choice question.
func (d *MultiChoice) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	return d.viewport.draw(scr, area, d.body)
}
