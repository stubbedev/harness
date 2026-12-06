package dialog

import (
	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/keys"
	"github.com/stubbedev/harness/internal/ui/list"
)

const twoPhasePickerMaxHeight = 24

type pickerPhase uint8

const (
	pickerPhaseList pickerPhase = iota
	pickerPhaseDetail
)

type twoPhaseOwner interface {
	confirmSelection() Action
	enterListPhase()
}

type twoPhasePicker struct {
	pickerState

	com   *common.Common
	list  *list.FilterableList
	input textinput.Model
	phase pickerPhase

	keyMap struct {
		Select   key.Binding
		Back     key.Binding
		Next     key.Binding
		Previous key.Binding
		Close    key.Binding
	}
}

func newTwoPhasePicker(com *common.Common, placeholder string, selectKey, backKey, closeKey key.Binding) twoPhasePicker {
	km := dialogKeys()
	p := twoPhasePicker{com: com, phase: pickerPhaseList}
	p.keyMap.Select = selectKey
	p.keyMap.Back = backKey
	p.keyMap.Next = keys.WithDesc(km.Next, "next")
	p.keyMap.Previous = keys.WithDesc(km.Previous, "previous")
	p.keyMap.Close = closeKey

	p.list = list.NewFilterableList()
	p.list.Focus()

	p.input = textinput.New()
	p.input.SetVirtualCursor(false)
	p.input.Prompt = "❯ "
	p.input.Placeholder = placeholder
	p.input.SetStyles(com.Styles.TextInput)
	p.input.Focus()
	return p
}

func (p *twoPhasePicker) handleMsg(msg tea.Msg, owner twoPhaseOwner) Action {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, p.keyMap.Close):
			if p.phase == pickerPhaseDetail {
				owner.enterListPhase()
				return nil
			}
			return ActionClose{}
		case p.backLeavesDetail(msg):
			owner.enterListPhase()
			return nil
		case key.Matches(msg, p.keyMap.Previous):
			selectPrevWrap(p.list)
		case key.Matches(msg, p.keyMap.Next):
			selectNextWrap(p.list)
		case key.Matches(msg, p.keyMap.Select):
			return owner.confirmSelection()
		default:
			cmd, _ := filterInput(&p.input, msg, applyListFilter(p.list))
			return ActionCmd{cmd}
		}
	case common.CoalescedWheelMsg, tea.MouseMotionMsg, tea.MouseClickMsg:
		return p.handleMouse(msg, p.list, owner.confirmSelection)
	}
	return nil
}

// backLeavesDetail reports whether msg steps out of the detail phase.
// The filter input is focused there, so only a press that types nothing,
// and finds nothing typed, may navigate: a backspace that deletes a
// filter stays an edit, and a printable key stays a filter character
// even where the binding has been rebound to one.
func (p *twoPhasePicker) backLeavesDetail(msg tea.KeyPressMsg) bool {
	return p.phase == pickerPhaseDetail &&
		msg.Text == "" &&
		p.input.Value() == "" &&
		key.Matches(msg, p.keyMap.Back)
}

func (p *twoPhasePicker) draw(scr uv.Screen, area uv.Rectangle, title, header string) *tea.Cursor {
	return drawPicker(scr, area, p.com.Styles, &p.input, p.list, pickerLayout{
		title:     title,
		header:    header,
		maxHeight: twoPhasePickerMaxHeight,
	}, &p.pickerState)
}

// ShortHelp implements [help.KeyMap]. In the detail phase esc steps back
// to the list, so the hint names that meaning once, not the close hint
// beside it: one key, one label.
func (p *twoPhasePicker) ShortHelp() []key.Binding {
	bindings := []key.Binding{p.keyMap.Next, p.keyMap.Previous, p.keyMap.Select}
	if p.phase == pickerPhaseDetail {
		return append(bindings, p.keyMap.Back)
	}
	return append(bindings, p.keyMap.Close)
}

func (p *twoPhasePicker) FullHelp() [][]key.Binding {
	return [][]key.Binding{p.ShortHelp()}
}
