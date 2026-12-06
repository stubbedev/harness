package dialog

import (
	"cmp"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"golang.org/x/text/cases"
	"golang.org/x/text/language"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stubbedev/harness/internal/commands"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/styles"
	"github.com/stubbedev/harness/internal/ui/util"
)

// ArgumentsID is the identifier for the arguments dialog.
const ArgumentsID ID = "arguments"

// Dialog sizing for arguments.
const (
	maxInputWidth        = 120
	minInputWidth        = 30
	maxViewportHeight    = 20
	argumentsFieldHeight = 3 // label + input + spacing per field
	argumentsLabelRows   = 1 // the label line above a field's input
)

// Arguments represents a dialog for collecting command arguments.
type Arguments struct {
	com       *common.Common
	title     string
	arguments []commands.Argument
	inputs    []textinput.Model
	focused   int

	description string
	// action receives the arguments once the form is submitted; raw is
	// what was typed after the command's name, kept for $ARGUMENTS.
	action ArgAction
	raw    string

	keyMap struct {
		Confirm,
		Next,
		Previous,
		ScrollUp,
		ScrollDown,
		Close key.Binding
	}

	viewport viewport.Model
}

var _ Dialog = (*Arguments)(nil)

// NewArguments creates the form asking for action's arguments, laid out
// from its ArgSpec, with the fields args already holds filled in.
func NewArguments(com *common.Common, action ArgAction, args commands.Args) *Arguments {
	spec := action.ArgSpec()
	arguments := spec.Fields
	a := &Arguments{
		com:         com,
		title:       cmp.Or(spec.Title, "Arguments"),
		description: spec.Description,
		arguments:   arguments,
		action:      action,
		raw:         args.Raw,
	}

	km := dialogKeys()
	a.keyMap.Confirm = km.Arguments.Confirm
	a.keyMap.Next = km.Arguments.Next
	a.keyMap.Previous = km.Arguments.Previous
	a.keyMap.Close = km.Close

	// Create input fields for each argument.
	a.inputs = make([]textinput.Model, len(arguments))
	for i, arg := range arguments {
		input := textinput.New()
		input.SetVirtualCursor(false)
		input.SetStyles(com.Styles.TextInput)
		input.Prompt = "❯ "
		// Use description as placeholder if available, otherwise title
		if arg.Description != "" {
			input.Placeholder = arg.Description
		} else {
			input.Placeholder = arg.Title
		}
		input.SetValue(args.Value(arg.ID))

		if i == 0 {
			input.Focus()
		} else {
			input.Blur()
		}

		a.inputs[i] = input
	}

	return a
}

// ID implements Dialog.
func (a *Arguments) ID() ID {
	return ArgumentsID
}

// focusInput changes focus to a new input by index with wrap-around.
func (a *Arguments) focusInput(newIndex int) {
	a.inputs[a.focused].Blur()

	// Wrap around: Go's modulo can return negative, so add len first.
	n := len(a.inputs)
	a.focused = ((newIndex % n) + n) % n

	a.inputs[a.focused].Focus()

	// Ensure the newly focused field is visible in the viewport
	a.ensureFieldVisible(a.focused)
}

// isFieldVisible checks if a field at the given index is visible in the viewport.
func (a *Arguments) isFieldVisible(fieldIndex int) bool {
	fieldStart := fieldIndex * argumentsFieldHeight
	fieldEnd := fieldStart + argumentsFieldHeight - 1
	viewportTop := a.viewport.YOffset()
	viewportBottom := viewportTop + a.viewport.Height() - 1

	return fieldStart >= viewportTop && fieldEnd <= viewportBottom
}

// ensureFieldVisible scrolls the viewport to make the field visible.
func (a *Arguments) ensureFieldVisible(fieldIndex int) {
	if a.isFieldVisible(fieldIndex) {
		return
	}

	fieldStart := fieldIndex * argumentsFieldHeight
	fieldEnd := fieldStart + argumentsFieldHeight - 1
	viewportTop := a.viewport.YOffset()
	viewportHeight := a.viewport.Height()

	// If field is above viewport, scroll up to show it at top
	if fieldStart < viewportTop {
		a.viewport.SetYOffset(fieldStart)
		return
	}

	// If field is below viewport, scroll down to show it at bottom
	if fieldEnd > viewportTop+viewportHeight-1 {
		a.viewport.SetYOffset(fieldEnd - viewportHeight + 1)
	}
}

// findVisibleFieldByOffset returns the field index closest to the given viewport offset.
func (a *Arguments) findVisibleFieldByOffset(fromTop bool) int {
	offset := a.viewport.YOffset()
	if !fromTop {
		offset += a.viewport.Height() - 1
	}

	fieldIndex := offset / argumentsFieldHeight
	if fieldIndex >= len(a.inputs) {
		return len(a.inputs) - 1
	}
	return fieldIndex
}

// HandleMsg implements Dialog.
func (a *Arguments) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, a.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, a.keyMap.Confirm):
			// If we're on the last input or there's only one input, submit.
			if a.focused == len(a.inputs)-1 || len(a.inputs) == 1 {
				values := make(map[string]string)
				var warning tea.Cmd
				for i, arg := range a.arguments {
					values[arg.ID] = a.inputs[i].Value()
					if arg.Required && strings.TrimSpace(a.inputs[i].Value()) == "" {
						warning = util.ReportWarn("Required argument '" + arg.Title + "' is missing.")
						break
					}
				}
				if warning != nil {
					return ActionCmd{Cmd: warning}
				}

				return ActionRun{Action: a.action.WithArgs(commands.Args{Raw: a.raw, Values: values})}
			}
			a.focusInput(a.focused + 1)
		case key.Matches(msg, a.keyMap.Next):
			a.focusInput(a.focused + 1)
		case key.Matches(msg, a.keyMap.Previous):
			a.focusInput(a.focused - 1)
		default:
			var cmd tea.Cmd
			a.inputs[a.focused], cmd = a.inputs[a.focused].Update(msg)
			return ActionCmd{Cmd: cmd}
		}
	case common.CoalescedWheelMsg:
		a.viewport, _ = a.viewport.Update(tea.MouseWheelMsg(msg.Mouse))
		// If focused field scrolled out of view, focus the visible field
		if !a.isFieldVisible(a.focused) {
			a.focusInput(a.findVisibleFieldByOffset(msg.DeltaY > 0))
		}
	case tea.PasteMsg:
		var cmd tea.Cmd
		a.inputs[a.focused], cmd = a.inputs[a.focused].Update(msg)
		return ActionCmd{Cmd: cmd}
	}
	return nil
}

// Cursor positions the focused field's cursor from the frame last drawn:
// the field's row is the body row the RenderContext laid it on, plus the
// rows above it inside the viewport. Reading it from the frame keeps the
// cursor on the field in both placements, instead of assuming the
// floating box's chrome.
func (a *Arguments) cursorAt(s *styles.Styles, rc *RenderContext, bodyPart int) *tea.Cursor {
	cur := a.inputs[a.focused].Cursor()
	if cur == nil {
		return nil
	}
	bodyStyle := s.Dialog.Arguments.Content
	frame := rc.ViewStyle
	cur.Y = rc.PartTop(bodyPart) +
		bodyStyle.GetMarginTop() + bodyStyle.GetBorderTopSize() + bodyStyle.GetPaddingTop() +
		a.focused*argumentsFieldHeight + argumentsLabelRows - a.viewport.YOffset()
	cur.X += frame.GetMarginLeft() + frame.GetBorderLeftSize() + frame.GetPaddingLeft() +
		bodyStyle.GetMarginLeft() + bodyStyle.GetBorderLeftSize() + bodyStyle.GetPaddingLeft()
	return cur
}

// Draw implements Dialog.
func (a *Arguments) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	s := a.com.Styles
	frame := ActiveFrame(s)
	bodyStyle := s.Dialog.Arguments.Content

	// Build fields with label and input, sized to the dialog's content
	// area so the frame never has to re-wrap them.
	possibleWidth := DialogWidth(s, area) - frame.GetHorizontalFrameSize() - bodyStyle.GetHorizontalFrameSize()
	caser := cases.Title(language.English)

	var fields []string
	for i, arg := range a.arguments {
		isFocused := i == a.focused

		// Try to pretty up the title for the label.
		title := strings.ReplaceAll(arg.Title, "_", " ")
		title = strings.ReplaceAll(title, "-", " ")
		titleParts := strings.Fields(title)
		for i, part := range titleParts {
			titleParts[i] = caser.String(strings.ToLower(part))
		}
		labelText := strings.Join(titleParts, " ")

		markRequiredStyle := s.Dialog.Arguments.InputRequiredMarkBlurred

		labelStyle := s.Dialog.Arguments.InputLabelBlurred
		if isFocused {
			labelStyle = s.Dialog.Arguments.InputLabelFocused
			markRequiredStyle = s.Dialog.Arguments.InputRequiredMarkFocused
		}
		if arg.Required {
			labelText += markRequiredStyle.String()
		}
		label := labelStyle.Render(labelText)

		labelWidth := lipgloss.Width(labelText)
		placeholderWidth := lipgloss.Width(a.inputs[i].Placeholder)

		inputWidth := max(placeholderWidth, labelWidth, minInputWidth)
		inputWidth = min(inputWidth, min(possibleWidth, maxInputWidth))
		a.inputs[i].SetWidth(inputWidth)

		inputLine := a.inputs[i].View()

		field := lipgloss.JoinVertical(lipgloss.Left, label, inputLine, "")
		fields = append(fields, field)
	}

	renderedFields := lipgloss.JoinVertical(lipgloss.Left, fields...)

	// Hug the fields, capped to the dialog's own width.
	width := min(
		lipgloss.Width(renderedFields)+frame.GetHorizontalFrameSize()+bodyStyle.GetHorizontalFrameSize(),
		DialogWidth(s, area),
	)
	innerWidth := DialogInnerWidth(s, width)

	// The description takes a capped number of lines; the viewport gets
	// whatever height is left of the drawable area.
	var description string
	if a.description != "" {
		description = s.Dialog.Arguments.Description.
			Width(max(0, innerWidth-bodyStyle.GetHorizontalFrameSize())).
			Render(a.description)
	}
	chrome := dialogTitleHeight(s) + frame.GetVerticalFrameSize() +
		bodyStyle.GetVerticalFrameSize() + lipgloss.Height(description)
	heightCap := DialogHeightCeiling(s, area, maxViewportHeight+chrome) - chrome

	a.viewport.SetWidth(max(0, innerWidth-bodyStyle.GetHorizontalFrameSize()))
	a.viewport.SetHeight(max(0, min(lipgloss.Height(renderedFields), maxViewportHeight, heightCap)))
	a.viewport.SetContent(renderedFields)
	body := joinScrollbar(s, a.viewport.View(), a.viewport.Height(),
		a.viewport.TotalLineCount(), a.viewport.Height(), a.viewport.YOffset())

	rc := NewRenderContext(s, width)
	rc.Title = cmp.Or(a.title, "Arguments")
	rc.AddPart(description)
	bodyPart := len(rc.Parts)
	rc.AddPart(bodyStyle.Render(body))

	view := rc.Render()
	cur := a.cursorAt(s, rc, bodyPart)
	DrawCenterCursor(scr, area, view, cur)
	return cur
}

// ShortHelp implements help.KeyMap.
func (a *Arguments) ShortHelp() []key.Binding {
	return []key.Binding{
		a.keyMap.Confirm,
		a.keyMap.Next,
		a.keyMap.Close,
	}
}

// FullHelp implements help.KeyMap.
func (a *Arguments) FullHelp() [][]key.Binding {
	return [][]key.Binding{
		{a.keyMap.Confirm, a.keyMap.Next, a.keyMap.Previous},
		{a.keyMap.Close},
	}
}
