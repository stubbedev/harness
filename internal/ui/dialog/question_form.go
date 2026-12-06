package dialog

import (
	"fmt"
	"image"
	"slices"
	"strings"
	"unicode/utf8"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// questionResponder is what a question step provides to the form: it
// renders, reports an answer and handles its own keys.
type questionResponder interface {
	InlineEditor
	Response() question.Answer
	SetHover(x, y int)
	HandleMouseClick(x, y int) (done bool, handled bool)
	// capturesText reports whether a text field owns the keyboard, so
	// the form must not read printable keys as its own shortcuts.
	capturesText() bool
	// handleKey is HandleKey with the consumption of the key reported
	// separately: a step that takes the close key to leave a note or
	// a textarea says so, and the form cancels the batch only when no
	// step took it.
	handleKey(msg tea.KeyPressMsg) keyResult
}

// keyResult is how a question step reports a key press. consumed says
// the step acted on it, so the form must not treat it as one of its
// own shortcuts; done says the step's answer is complete.
type keyResult struct {
	consumed bool
	done     bool
	cmd      tea.Cmd
}

// consumed reports the step took the key without completing it.
func consumed(cmd tea.Cmd) keyResult { return keyResult{consumed: true, cmd: cmd} }

// completed reports the step took the key and its answer is done.
func completed() keyResult { return keyResult{consumed: true, done: true} }

// unconsumed reports the step left the key alone.
func unconsumed() keyResult { return keyResult{} }

// inline adapts the result to the InlineEditor contract, which only
// carries whether the answer is done.
func (r keyResult) inline() (bool, tea.Cmd) { return r.done, r.cmd }

// QuestionForm presents one or more questions. A batch gets a step
// line naming the questions and a review step at the end; each
// question keeps its own keybindings.
type QuestionForm struct {
	Styles       *styles.Styles
	BatchID      string
	questions    []questionResponder // includes the review step as its last item
	labels       []string            // includes "Review" for batches
	requestIDs   []string
	answers      []*question.Answer // nil until answered; only covers real questions
	activeIdx    int
	focused      bool
	hasConfirm   bool              // whether a review step exists
	numQuestions int               // real question count (excludes the review step)
	confirmComp  *ConfirmComponent // nil when there is no review step

	keyPrevTab key.Binding
	keyNextTab key.Binding
	keyClose   key.Binding

	// stepHits maps step-line columns to question indices, built
	// during Draw so a click on a step switches to it.
	stepHits []stepHit

	// stepRect is where Draw put the step line, for hover and clicks.
	stepRect image.Rectangle

	// hoverX, hoverY is the pointer position, in screen coordinates.
	hoverX, hoverY int

	// outcome is how the user resolved the batch, nil while the form
	// is still open.
	outcome *QuestionOutcome
}

// stepHit is the column range a question's name occupies on the step
// line.
type stepHit struct {
	idx  int
	minX int
	maxX int
}

// QuestionOutcome is how the user resolved a question batch: answered
// with Responses, or Cancelled.
type QuestionOutcome struct {
	Responses []question.Answer
	Cancelled bool
}

// Outcome returns how the user resolved the batch, and false while the
// form is still open. The UI reads it once the form reports done and
// delivers it to the workspace off the Update goroutine.
func (f *QuestionForm) Outcome() (QuestionOutcome, bool) {
	if f.outcome == nil {
		return QuestionOutcome{}, false
	}
	return *f.outcome, true
}

// NewQuestionForm creates a form from a batch request. Each question
// is wrapped in its component type (YesNo, SingleChoice, MultiChoice,
// FreeText); a batch gets a review step appended.
func NewQuestionForm(sty *styles.Styles, batch question.Request) *QuestionForm {
	comps := make([]questionResponder, len(batch.Questions))
	labels := make([]string, len(batch.Questions))
	ids := make([]string, len(batch.Questions))
	for i, req := range batch.Questions {
		switch req.Type {
		case question.TypeYesNo:
			comps[i] = NewYesNo(sty, req)
		case question.TypeSingleChoice:
			comps[i] = NewSingleChoice(sty, req)
		case question.TypeMultiChoice:
			comps[i] = NewMultiChoice(sty, req)
		case question.TypeFreeText:
			comps[i] = NewFreeText(sty, req)
		}
		labels[i] = questionLabel(req)
		ids[i] = req.ID
	}

	numQuestions := len(comps)
	answers := make([]*question.Answer, numQuestions)

	hasConfirm := numQuestions > 1
	var confirmComp *ConfirmComponent
	allLabels := labels
	if hasConfirm {
		confirmComp = NewConfirmComponent(sty, batch.ConfirmTitle, batch.ConfirmDescription, labels, batch.Questions, answers)
		allLabels = make([]string, len(labels)+1)
		copy(allLabels, labels)
		allLabels[len(labels)] = "Review"
	}

	f := &QuestionForm{
		Styles:       sty,
		BatchID:      batch.ID,
		questions:    comps,
		labels:       allLabels,
		requestIDs:   ids,
		answers:      answers,
		hasConfirm:   hasConfirm,
		numQuestions: numQuestions,
		confirmComp:  confirmComp,
		keyPrevTab:   dialogKeys().Question.PrevTab,
		keyNextTab:   dialogKeys().Question.NextTab,
		keyClose:     CloseKey(),
		hoverY:       -1,
	}

	if confirmComp != nil {
		confirmComp.OnConfirm = f.submit
		confirmComp.OnReject = func() {
			if idx := f.firstUnanswered(); idx >= 0 {
				f.switchTab(idx)
			} else if numQuestions > 0 {
				f.switchTab(numQuestions - 1)
			}
		}
	}

	if len(comps) > 0 {
		comps[0].SetFocused(true)
	}
	return f
}

// questionLabel is the short name a question goes by on the step line:
// its own label when it has one, else its first few words.
func questionLabel(req question.Question) string {
	if req.Label != "" {
		return req.Label
	}
	words := strings.Fields(strings.ReplaceAll(req.Text, "\n", " "))
	if len(words) > 3 {
		words = words[:3]
	}
	return strings.Join(words, " ")
}

// isConfirmStep reports whether the review step is active.
func (f *QuestionForm) isConfirmStep() bool {
	return f.hasConfirm && f.activeIdx == f.numQuestions
}

// isAnswered reports whether a question has a meaningful answer.
func (f *QuestionForm) isAnswered(idx int) bool {
	if idx >= len(f.answers) {
		return false
	}
	return answerPresent(f.answers[idx])
}

// firstUnanswered returns the index of the first unanswered question,
// or -1 when all are answered.
func (f *QuestionForm) firstUnanswered() int {
	for i := range f.numQuestions {
		if !f.isAnswered(i) {
			return i
		}
	}
	return -1
}

// answeredCount returns how many questions have an answer.
func (f *QuestionForm) answeredCount() int {
	n := 0
	for i := range f.numQuestions {
		if f.isAnswered(i) {
			n++
		}
	}
	return n
}

// capturesText reports whether the active step routes printable keys
// into a text field.
func (f *QuestionForm) capturesText() bool {
	if f.isConfirmStep() || f.activeIdx >= f.numQuestions {
		return false
	}
	return f.questions[f.activeIdx].capturesText()
}

// tabKey resolves msg to a step switch. While the active step owns the
// keyboard for text, only the tab keys that are not a printable
// character count: "[" and "]" are what the user is typing, not a
// shortcut.
func (f *QuestionForm) tabKey(msg tea.KeyPressMsg) (prev, next bool) {
	if f.capturesText() && msg.Text != "" {
		return false, false
	}
	return key.Matches(msg, f.keyPrevTab), key.Matches(msg, f.keyNextTab)
}

// HandleKey routes keys to the active question. Returns true when the
// batch is submitted or dismissed.
func (f *QuestionForm) HandleKey(msg tea.KeyPressMsg) (bool, tea.Cmd) {
	switch prev, next := f.tabKey(msg); {
	case prev:
		f.switchTab(f.activeIdx - 1)
		return false, nil
	case next:
		f.switchTab(f.activeIdx + 1)
		return false, nil
	}

	if f.isConfirmStep() {
		return f.confirmComp.HandleKey(msg)
	}
	if f.activeIdx >= f.numQuestions {
		return false, nil
	}

	// The step gets the key first: only when it leaves the close key
	// alone does it dismiss the whole batch.
	res := f.questions[f.activeIdx].handleKey(msg)
	if !res.consumed {
		if key.Matches(msg, f.keyClose) {
			f.cancel()
			return true, nil
		}
		return false, res.cmd
	}
	if !res.done {
		return false, res.cmd
	}
	f.storeAnswer(f.activeIdx)
	if f.activeIdx < len(f.labels)-1 {
		f.switchTab(f.activeIdx + 1)
	} else if !f.hasConfirm {
		f.submit()
		return true, res.cmd
	}
	return false, res.cmd
}

// storeAnswer snapshots the active question's answer.
func (f *QuestionForm) storeAnswer(idx int) {
	if idx < 0 || idx >= f.numQuestions {
		return
	}
	resp := f.questions[idx].Response()
	f.answers[idx] = &resp
	f.syncConfirmAnswers()
}

// HandleWheel scrolls the active question.
func (f *QuestionForm) HandleWheel(deltaX, deltaY float64) {
	if f.isConfirmStep() {
		if f.confirmComp != nil {
			f.confirmComp.HandleWheel(deltaX, deltaY)
		}
		return
	}
	if f.activeIdx >= f.numQuestions {
		return
	}
	if we, ok := f.questions[f.activeIdx].(common.WheelScrollable); ok {
		we.HandleWheel(deltaX, deltaY)
	}
}

// switchTab moves focus to the given step, wrapping around, and
// snapshots the answer of the question it leaves.
func (f *QuestionForm) switchTab(idx int) {
	total := len(f.labels)
	if total == 0 {
		return
	}
	if !f.isConfirmStep() && f.activeIdx < f.numQuestions {
		f.storeAnswer(f.activeIdx)
		f.questions[f.activeIdx].SetFocused(false)
	} else if f.isConfirmStep() {
		f.confirmComp.SetFocused(false)
	}

	if idx < 0 {
		idx = total - 1
	} else if idx >= total {
		idx = 0
	}
	f.activeIdx = idx

	if f.isConfirmStep() {
		f.syncConfirmAnswers()
		f.confirmComp.SetFocused(f.focused)
	} else if f.activeIdx < f.numQuestions {
		f.questions[f.activeIdx].SetFocused(f.focused)
	}
}

// syncConfirmAnswers pushes the latest answers to the review step so
// its summary stays current.
func (f *QuestionForm) syncConfirmAnswers() {
	if f.confirmComp != nil {
		f.confirmComp.UpdateAnswers(f.answers)
	}
}

// submit records the stored responses as the outcome.
func (f *QuestionForm) submit() {
	responses := make([]question.Answer, f.numQuestions)
	for i, ans := range f.answers {
		if ans != nil {
			responses[i] = *ans
		} else {
			responses[i] = question.Answer{QuestionID: f.requestIDs[i]}
		}
	}
	f.outcome = &QuestionOutcome{Responses: responses}
}

// cancel records that the user dismissed the batch without answering.
func (f *QuestionForm) cancel() {
	f.outcome = &QuestionOutcome{Cancelled: true}
}

// ShortHelp returns key bindings for the status bar.
func (f *QuestionForm) ShortHelp() []key.Binding {
	if f.isConfirmStep() {
		return f.confirmComp.ShortHelp()
	}
	var bindings []key.Binding
	if len(f.labels) > 1 {
		bindings = append(bindings, f.tabBindings()...)
	}
	if f.activeIdx < f.numQuestions {
		bindings = append(bindings, f.questions[f.activeIdx].ShortHelp()...)
	}
	return bindings
}

// tabBindings are the step-switch hints. While text is being typed,
// only the keys that still switch steps are advertised.
func (f *QuestionForm) tabBindings() []key.Binding {
	if !f.capturesText() {
		return []key.Binding{f.keyPrevTab, f.keyNextTab}
	}
	return []key.Binding{textSafeBinding(f.keyPrevTab), textSafeBinding(f.keyNextTab)}
}

// textSafeBinding returns b without its printable single-rune keys,
// which a focused text field takes as input. The help names the first
// key the copy still fires on.
func textSafeBinding(b key.Binding) key.Binding {
	remaining := slices.DeleteFunc(slices.Clone(b.Keys()), func(k string) bool {
		return utf8.RuneCountInString(k) == 1
	})
	if len(remaining) == len(b.Keys()) || len(remaining) == 0 {
		return b
	}
	return key.NewBinding(
		key.WithKeys(remaining...),
		key.WithHelp(remaining[0], b.Help().Desc),
	)
}

// stepRows is the height of the step line and the blank under it.
func (f *QuestionForm) stepRows() int {
	if len(f.labels) <= 1 {
		return 0
	}
	return 2
}

// Height returns the total height using the tallest step, so moving
// between steps does not resize the editor.
func (f *QuestionForm) Height(width int) int {
	h := f.stepRows()
	inner := min(width, questionMaxWidth)
	tallest := 0
	for _, q := range f.questions {
		tallest = max(tallest, q.Height(inner))
	}
	if f.confirmComp != nil {
		tallest = max(tallest, f.confirmComp.Height(inner))
	}
	return h + tallest
}

// CollapsedHeight returns the height of the collapsed summary line
// shown when the editor area is not focused.
func (f *QuestionForm) CollapsedHeight() int { return 1 }

// DrawCollapsed renders a one-line summary of the form when the user
// has tabbed away to the chat.
func (f *QuestionForm) DrawCollapsed(scr uv.Screen, area uv.Rectangle) {
	icon := f.Styles.Editor.PromptQuestionIconBlurred.Render("?")
	text := f.getQuestionText(f.activeIdx)
	if f.isConfirmStep() {
		text = "Review"
	}
	count := fmt.Sprintf("%d/%d answered", f.answeredCount(), f.numQuestions)
	line := icon + " " + f.Styles.Editor.QuestionTitle.Render(text) + " " + f.Styles.Editor.QuestionNote.Render(count)

	uv.NewStyledString(line).Draw(scr, image.Rect(area.Min.X, area.Min.Y, area.Max.X, area.Min.Y+1))
}

// questionStepMarkerCells is the width of the state glyph and its
// trailing space in front of every step name.
const questionStepMarkerCells = 2

// The step line's state glyphs. They carry the state the colour alone
// used to, and every step reserves the same cells for one, so the
// names do not shift as answers come in.
const (
	questionStepAnswered = styles.CheckIcon
	questionStepCurrent  = "▸"
	questionStepOpen     = " "
)

// stepMarker returns the glyph that says what state a step is in and
// the style its name is drawn with.
func (f *QuestionForm) stepMarker(idx int) (string, lipgloss.Style) {
	switch {
	case idx == f.activeIdx:
		return questionStepCurrent, f.Styles.Editor.QuestionTitle
	case f.isAnswered(idx):
		return questionStepAnswered, f.Styles.Editor.QuestionUnselected
	}
	return questionStepOpen, f.Styles.Editor.QuestionNote
}

// getQuestionText returns the question text for the given step.
func (f *QuestionForm) getQuestionText(idx int) string {
	if idx < len(f.questions) {
		if hr, ok := f.questions[idx].(interface{ GetRequest() question.Question }); ok {
			return hr.GetRequest().Text
		}
	}
	if idx < len(f.labels) {
		return f.labels[idx]
	}
	return ""
}

// Draw renders the step line, then the active step's body.
func (f *QuestionForm) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	contentY := area.Min.Y
	f.stepRect = image.Rectangle{}
	if f.stepRows() > 0 {
		f.stepRect = image.Rect(area.Min.X, area.Min.Y, area.Max.X, area.Min.Y+1)
		f.drawSteps(scr, area)
		contentY += f.stepRows()
	}

	contentArea := image.Rect(area.Min.X, contentY, area.Max.X, area.Max.Y)
	if f.isConfirmStep() {
		return f.confirmComp.Draw(scr, contentArea)
	}
	if f.activeIdx < f.numQuestions {
		cur := f.questions[f.activeIdx].Draw(scr, contentArea)
		if cur != nil {
			cur.Y += contentY - area.Min.Y
		}
		return cur
	}
	return nil
}

// drawSteps renders the questions' names on one line, each behind a
// state glyph: the current one is lit and pointed at, the answered
// ones carry a check, the open ones a blank slot. When the names do
// not fit, the active one is shown with its position instead.
func (f *QuestionForm) drawSteps(scr uv.Screen, area uv.Rectangle) {
	f.stepHits = nil
	width := min(area.Dx(), questionMaxWidth)
	const gap = "   "

	labels := f.labels
	natural := 0
	for i, label := range labels {
		if i > 0 {
			natural += ansi.StringWidth(gap)
		}
		natural += questionStepMarkerCells + ansi.StringWidth(label)
	}

	compact := natural > width
	if compact {
		counter := fmt.Sprintf("· %d/%d", f.activeIdx+1, len(labels))
		budget := width - ansi.StringWidth(counter) - 1 - questionStepMarkerCells
		labels = []string{ansi.Truncate(f.labels[f.activeIdx], max(budget, 1), "…") + " " + counter}
	}

	var line strings.Builder
	x := 0
	for i, label := range labels {
		idx := i
		if compact {
			idx = f.activeIdx
		}
		if i > 0 {
			line.WriteString(gap)
			x += ansi.StringWidth(gap)
		}
		marker, style := f.stepMarker(idx)
		stepWidth := questionStepMarkerCells + ansi.StringWidth(label)
		if f.hoverY == area.Min.Y && f.hoverX >= area.Min.X+x && f.hoverX < area.Min.X+x+stepWidth && idx != f.activeIdx {
			style = style.Underline(true)
		}
		line.WriteString(style.Render(marker + " " + label))
		f.stepHits = append(f.stepHits, stepHit{idx: idx, minX: area.Min.X + x, maxX: area.Min.X + x + stepWidth})
		x += stepWidth
	}

	uv.NewStyledString(line.String()).Draw(scr, image.Rect(area.Min.X, area.Min.Y, area.Min.X+width, area.Min.Y+1))
}

// HeightChanged reports whether any step's height changed.
func (f *QuestionForm) HeightChanged() bool {
	for _, q := range f.questions {
		if q.HeightChanged() {
			return true
		}
	}
	return f.confirmComp != nil && f.confirmComp.HeightChanged()
}

// SetFocused updates focus state for the active step.
func (f *QuestionForm) SetFocused(focused bool) {
	f.focused = focused
	if f.isConfirmStep() {
		f.confirmComp.SetFocused(focused)
	} else if f.activeIdx < f.numQuestions {
		f.questions[f.activeIdx].SetFocused(focused)
	}
}

// SetHover stores the hover position for the step line and the active
// question.
func (f *QuestionForm) SetHover(x, y int) {
	f.hoverX, f.hoverY = x, y
	if f.isConfirmStep() {
		f.confirmComp.SetHover(x, y)
	} else if f.activeIdx < len(f.questions) {
		f.questions[f.activeIdx].SetHover(x, y)
	}
}

// HandlePaste forwards paste events to the active question.
func (f *QuestionForm) HandlePaste(msg tea.PasteMsg) tea.Cmd {
	if f.isConfirmStep() || f.activeIdx >= f.numQuestions {
		return nil
	}
	if p, ok := f.questions[f.activeIdx].(PasteableEditor); ok {
		return p.HandlePaste(msg)
	}
	return nil
}

// HandleMouseClick switches to a clicked step, or hands the click to
// the active question.
func (f *QuestionForm) HandleMouseClick(x, y int) (bool, bool) {
	if f.stepRows() > 0 && y == f.stepRect.Min.Y {
		for _, hit := range f.stepHits {
			if x >= hit.minX && x < hit.maxX {
				if hit.idx != f.activeIdx {
					f.switchTab(hit.idx)
				}
				return false, true
			}
		}
		return false, false
	}

	if f.isConfirmStep() && f.confirmComp != nil {
		return f.confirmComp.HandleMouseClick(x, y)
	}
	if f.activeIdx >= len(f.questions) {
		return false, false
	}
	done, handled := f.questions[f.activeIdx].HandleMouseClick(x, y)
	if !handled {
		return false, false
	}
	f.storeAnswer(f.activeIdx)
	if !done {
		return false, true
	}
	if f.activeIdx < len(f.labels)-1 {
		f.switchTab(f.activeIdx + 1)
		return false, true
	}
	if !f.hasConfirm {
		f.submit()
		return true, true
	}
	return false, true
}
