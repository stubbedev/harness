package dialog

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/ui/keys"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// ConfirmComponent is the review step of a multi-question batch: it
// lists every answer, flags the ones still missing, and submits or
// goes back to the questions.
type ConfirmComponent struct {
	Styles      *styles.Styles
	Title       string
	Description string

	QuestionLabels   []string
	QuestionRequests []question.Question
	Answers          []*question.Answer

	confirmYes bool
	focused    bool
	viewport   questionViewport
	hovered    int

	keyLeftRight key.Binding
	keyYes       key.Binding
	keyNo        key.Binding
	keyEnter     key.Binding
	keyClose     key.Binding
	keyUp        key.Binding
	keyDown      key.Binding

	// OnConfirm is called when the user submits.
	OnConfirm func()
	// OnReject is called when the user goes back to the questions.
	OnReject func()
}

// submitOption is one of the review step's two actions, in the order
// they render. Its marker comes from the display vocabulary, so the
// glyph is a property of the terminal rather than the action.
type submitOption struct {
	label  string
	submit bool
}

var submitOptions = []submitOption{
	{label: "Submit", submit: true},
	{label: "Back"},
}

// NewConfirmComponent creates a review step for a batch.
func NewConfirmComponent(sty *styles.Styles, title, description string, labels []string, requests []question.Question, answers []*question.Answer) *ConfirmComponent {
	q := dialogKeys().Question
	if title == "" || title == "Confirm" {
		title = "Ready to go?"
	}
	return &ConfirmComponent{
		Styles:           sty,
		Title:            title,
		Description:      description,
		QuestionLabels:   labels,
		QuestionRequests: requests,
		Answers:          answers,
		confirmYes:       true,
		hovered:          -1,
		keyLeftRight:     keys.Merge("switch", q.Left, q.Right),
		keyYes:           keys.WithDesc(q.Yes, "submit"),
		keyNo:            keys.WithDesc(q.No, "back"),
		keyEnter:         q.Confirm,
		keyClose:         keys.WithDesc(CloseKey(), "back"),
		keyUp:            keys.WithDesc(q.Up, "scroll"),
		keyDown:          keys.WithDesc(q.Down, "scroll"),
	}
}

// HandleKey processes input on the review step. It returns true when
// the user submitted; tab and shift+tab are the form's, not ours.
func (c *ConfirmComponent) HandleKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	switch {
	case key.Matches(msg, c.keyUp):
		c.viewport.offset--
		return false, nil
	case key.Matches(msg, c.keyDown):
		c.viewport.offset++
		return false, nil
	case key.Matches(msg, c.keyLeftRight):
		c.confirmYes = !c.confirmYes
		return false, nil
	case key.Matches(msg, c.keyYes):
		// y answers the review the way enter on Submit does, so y and
		// n mean the same here as on a yes/no question.
		c.confirmYes = true
		c.commit()
		return true, nil
	case key.Matches(msg, c.keyNo):
		c.confirmYes = false
		c.reject()
		return false, nil
	case key.Matches(msg, c.keyClose):
		// esc goes back to the questions, which is what its hint says.
		c.reject()
		return false, nil
	case key.Matches(msg, c.keyEnter):
		if c.confirmYes {
			c.commit()
			return true, nil
		}
		c.reject()
		return false, nil
	}
	return false, nil
}

// commit submits the batch.
func (c *ConfirmComponent) commit() {
	if c.OnConfirm != nil {
		c.OnConfirm()
	}
}

// reject asks the form to go back to the first unanswered question.
func (c *ConfirmComponent) reject() {
	if c.OnReject != nil {
		c.OnReject()
	}
}

// Response returns an empty answer: the review step submits the batch
// rather than answering a question of its own.
func (c *ConfirmComponent) Response() question.Answer {
	return question.Answer{}
}

// ShortHelp returns key bindings for the status bar.
func (c *ConfirmComponent) ShortHelp() []key.Binding {
	return []key.Binding{c.keyUp, c.keyLeftRight, c.keyEnter, c.keyYes, c.keyNo, c.keyClose}
}

// unansweredCount returns how many questions have no meaningful
// answer.
func (c *ConfirmComponent) unansweredCount() int {
	n := 0
	for _, ans := range c.Answers {
		if !answerPresent(ans) {
			n++
		}
	}
	return n
}

// answerPresent reports whether an answer holds anything the user
// chose or typed.
func answerPresent(ans *question.Answer) bool {
	return ans != nil && (len(ans.SelectedIDs) > 0 || ans.FillInText != "" || ans.Yes != nil)
}

// Height returns the number of rows the review occupies at width.
func (c *ConfirmComponent) Height(width int) int {
	if width <= 0 {
		return 0
	}
	return questionHeightAt(c.body, width)
}

// body builds the review rows.
func (c *ConfirmComponent) body(width int) ([]questionRow, *tea.Cursor) {
	l := newQuestionLines(c.Styles, width)
	l.header(c.Title, c.Description, c.focused)

	labelWidth := 0
	for _, label := range c.QuestionLabels {
		labelWidth = max(labelWidth, lipgloss.Width(label))
	}
	// The answer column starts after the widest label, within a share
	// of the body that leaves the answers room to be read.
	answerWidth := l.contentWidth(questionTextColumn)
	labelWidth = min(labelWidth, answerWidth*2/5)
	answerColumn := questionTextColumn + labelWidth + 2

	for i, label := range c.QuestionLabels {
		label = ansi.Truncate(label, labelWidth, c.Styles.Display.Marks().Truncation)
		answer, answered := c.answerSummary(i)
		answerStyle := c.Styles.Editor.QuestionUnselected
		if !answered {
			answerStyle = c.Styles.Editor.QuestionWarn
		}
		gutter := strings.Repeat(" ", questionTextColumn)
		pad := strings.Repeat(" ", labelWidth-lipgloss.Width(label))
		l.add(gutter+c.Styles.Editor.QuestionBody.Render(label)+pad+"  "+
			answerStyle.Render(ansi.Truncate(answer, max(l.width-answerColumn, 1), c.Styles.Display.Marks().Truncation)), -1)
	}
	l.blank()

	if missed := c.unansweredCount(); missed > 0 {
		word := "question"
		if missed > 1 {
			word = "questions"
		}
		l.add(strings.Repeat(" ", questionTextColumn)+
			c.Styles.Editor.QuestionWarn.Render(fmt.Sprintf("%d %s unanswered", missed, word)), -1)
		l.blank()
	}

	marks := c.Styles.Display.Marks()
	for i, opt := range submitOptions {
		selected := opt.submit == c.confirmYes
		labelStyle := c.Styles.Editor.QuestionUnselected
		mark := marks.ArrowRight
		if opt.submit {
			mark = marks.Success
		}
		marker := c.Styles.Editor.QuestionNote.Render(mark)
		switch {
		case selected:
			labelStyle = c.Styles.Editor.QuestionSelected
			marker = c.Styles.Editor.QuestionSelected.Render(mark)
		case i == c.hovered:
			labelStyle = labelStyle.Bold(true)
		}
		l.item(i, marker, labelStyle, opt.label, "", selected)
	}
	return l.result(), nil
}

// HandleWheel scrolls the review.
func (c *ConfirmComponent) HandleWheel(_, deltaY float64) {
	if deltaY != 0 {
		c.viewport.offset += int(deltaY)
	}
}

// HeightChanged reports false: the height is a pure function of width.
func (c *ConfirmComponent) HeightChanged() bool { return false }

// SetFocused updates focus state.
func (c *ConfirmComponent) SetFocused(focused bool) { c.focused = focused }

// SetHover marks the action under the pointer.
func (c *ConfirmComponent) SetHover(x, y int) { c.hovered = c.viewport.hit(x, y) }

// HandleMouseClick runs the action that was clicked.
func (c *ConfirmComponent) HandleMouseClick(x, y int) (bool, bool) {
	idx := c.viewport.hit(x, y)
	if idx < 0 || idx >= len(submitOptions) {
		return false, false
	}
	if submitOptions[idx].submit {
		c.commit()
		return true, true
	}
	c.reject()
	return false, true
}

// Draw renders the review step.
func (c *ConfirmComponent) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	return c.viewport.draw(scr, area, c.body)
}

// UpdateAnswers replaces the answer slice. Called by the form when
// tabbing away from a question so the summary stays current.
func (c *ConfirmComponent) UpdateAnswers(answers []*question.Answer) {
	c.Answers = answers
}

// answerSummary returns the answer to question idx and whether it was
// answered at all.
func (c *ConfirmComponent) answerSummary(idx int) (string, bool) {
	if idx >= len(c.Answers) || !answerPresent(c.Answers[idx]) {
		return "not answered", false
	}
	resp := c.Answers[idx]
	var parts []string
	if len(resp.SelectedIDs) > 0 {
		labels := make([]string, 0, len(resp.SelectedIDs))
		for _, id := range resp.SelectedIDs {
			labels = append(labels, c.choiceLabel(idx, id))
		}
		parts = append(parts, strings.Join(labels, ", "))
	}
	if resp.FillInText != "" {
		parts = append(parts, firstLine(resp.FillInText))
	}
	if len(parts) == 0 && resp.Yes != nil {
		if *resp.Yes {
			return "Yes", true
		}
		return "No", true
	}
	return strings.Join(parts, "; "), true
}

// choiceLabel resolves a choice ID to its display label.
func (c *ConfirmComponent) choiceLabel(qIdx int, choiceID string) string {
	if qIdx < len(c.QuestionRequests) {
		for _, ch := range c.QuestionRequests[qIdx].Choices {
			if ch.ID == choiceID {
				return ch.Label
			}
		}
	}
	return choiceID
}

// firstLine returns the first non-empty line of text, for a summary
// that has one row to say what was typed.
func firstLine(text string) string {
	for ln := range strings.SplitSeq(text, "\n") {
		if ln = strings.TrimSpace(ln); ln != "" {
			return ln
		}
	}
	return ""
}
