package dialog

import (
	"image"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// renderComponent draws d into a buffer of width x height and returns
// one stripped line per row.
func renderComponent(t *testing.T, d ftDrawer, width, height int) []string {
	t.Helper()
	scr := uv.NewScreenBuffer(width, height)
	d.Draw(scr, image.Rect(0, 0, width, height))
	rows := make([]string, height)
	for y := range height {
		var row []byte
		for x := range width {
			c := scr.CellAt(x, y)
			if c == nil || c.IsZero() {
				row = append(row, ' ')
				continue
			}
			row = append(row, c.String()...)
		}
		rows[y] = strings.TrimRight(ansi.Strip(string(row)), " ")
	}
	return rows
}

// columnOf returns the display column at which needle starts in row,
// or -1.
func columnOf(row, needle string) int {
	before, _, ok := strings.Cut(row, needle)
	if !ok {
		return -1
	}
	return ansi.StringWidth(before)
}

// rowOf returns the first row holding needle, or -1.
func rowOf(rows []string, needle string) int {
	for i, row := range rows {
		if strings.Contains(row, needle) {
			return i
		}
	}
	return -1
}

// columnIn finds needle and returns the display column it starts at,
// failing when it is not on screen.
func columnIn(t *testing.T, rows []string, needle string) int {
	t.Helper()
	idx := rowOf(rows, needle)
	require.GreaterOrEqual(t, idx, 0, "%q is not on screen", needle)
	return columnOf(rows[idx], needle)
}

func newQuestionStyles() *styles.Styles {
	s := styles.CharmtonePantera()
	return &s
}

// Every question type renders its title, its option labels and their
// descriptions in one column, so a form does not shift shape when the
// user moves between questions.
func TestQuestionAlignment(t *testing.T) {
	t.Parallel()

	s := newQuestionStyles()
	const width, height = 80, 20

	choice := question.Question{
		ID:          "q1",
		Type:        question.TypeSingleChoice,
		Text:        "Which database?",
		Choices:     []question.Choice{{ID: "a", Label: "PostgreSQL", Description: "What the stack uses."}},
		Description: "",
	}
	yesno := question.Question{ID: "q2", Type: question.TypeYesNo, Text: "Deploy?"}
	free := question.Question{ID: "q3", Type: question.TypeFreeText, Text: "Anything else?"}

	t.Run("choice", func(t *testing.T) {
		t.Parallel()
		rows := renderComponent(t, NewSingleChoice(s, choice), width, height)
		titleCol := columnIn(t, rows, "Which database?")
		labelCol := columnIn(t, rows, "PostgreSQL")
		require.Equal(t, titleCol, labelCol, "an option label shares the title's column")
		require.Equal(t, labelCol, columnIn(t, rows, "What the stack uses."),
			"a description shares the label's column")
	})

	t.Run("multi choice", func(t *testing.T) {
		t.Parallel()
		mc := choice
		mc.Type = question.TypeMultiChoice
		rows := renderComponent(t, NewMultiChoice(s, mc), width, height)
		require.Equal(t, columnIn(t, rows, "Which database?"), columnIn(t, rows, "PostgreSQL"))
	})

	t.Run("yes no", func(t *testing.T) {
		t.Parallel()
		rows := renderComponent(t, NewYesNo(s, yesno), width, height)
		require.Equal(t, columnIn(t, rows, "Yes"), columnIn(t, rows, "No"),
			"both answers share a column")
	})

	t.Run("free text", func(t *testing.T) {
		t.Parallel()
		rows := renderComponent(t, NewFreeText(s, free), width, height)
		require.Equal(t, questionEditorTextCells, columnIn(t, rows, "Type your answer..."))
	})
}

// Rows are measured in cells, not bytes: a multi-byte glyph in the prompt,
// the title or a label must not move the text column or the row's width.
func TestQuestionRowsMeasuredInCells(t *testing.T) {
	t.Parallel()

	s := newQuestionStyles()
	choice := question.Question{
		ID:      "q1",
		Type:    question.TypeSingleChoice,
		Text:    "Which データベース?",
		Choices: []question.Choice{{ID: "a", Label: "PostgreSQL ✓", Description: "Relational, mature, «déjà vu»."}},
	}
	const width, height = 40, 12

	rows := renderComponent(t, NewSingleChoice(s, choice), width, height)
	require.Equal(t, columnIn(t, rows, "Which"), columnIn(t, rows, "PostgreSQL"),
		"a multi-byte title and label share a column")
	require.Equal(t, columnIn(t, rows, "PostgreSQL"), columnIn(t, rows, "Relational"),
		"a multi-byte description shares their column")
	require.Equal(t, questionEditorTextCells, columnIn(t, rows, questionFillInPlaceholder),
		"the fill-in starts after the multi-byte prompt's cells")
	for _, row := range rows {
		require.LessOrEqual(t, ansi.StringWidth(row), width, "row %q overflows", row)
	}
}

// A batch names its questions on one line, so the user can see how many
// there are and which is current.
func TestQuestionFormStepLine(t *testing.T) {
	t.Parallel()

	s := newQuestionStyles()
	f := NewQuestionForm(s, question.Request{
		ID: "batch",
		Questions: []question.Question{
			{ID: "q1", Type: question.TypeSingleChoice, Label: "Database", Text: "Which database?", Choices: []question.Choice{{ID: "a", Label: "PostgreSQL"}}},
			{ID: "q2", Type: question.TypeYesNo, Label: "Deploy", Text: "Deploy?"},
		},
	})
	f.SetFocused(true)

	rows := renderComponent(t, f, 80, 20)
	require.Contains(t, rows[0], "Database")
	require.Contains(t, rows[0], "Deploy")
	require.Contains(t, rows[0], "Review")
	require.Contains(t, rows[2], "Which database?")

	f.HandleKey(tea.KeyPressMsg{Code: ']', Text: "]"})

	rows = renderComponent(t, f, 80, 20)
	require.Contains(t, rows[2], "Deploy?")
}

// Escape dismisses the whole batch. It used to be swallowed by the
// first question, which submitted whatever was selected instead.
func TestQuestionFormEscapeCancels(t *testing.T) {
	t.Parallel()

	s := newQuestionStyles()
	f := NewQuestionForm(s, question.Request{
		ID: "batch",
		Questions: []question.Question{
			{ID: "q1", Type: question.TypeSingleChoice, Text: "Which database?", Choices: []question.Choice{{ID: "a", Label: "PostgreSQL"}}},
			{ID: "q2", Type: question.TypeYesNo, Text: "Deploy?"},
		},
	})
	f.SetFocused(true)

	done, _ := f.HandleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.True(t, done)

	outcome, ok := f.Outcome()
	require.True(t, ok)
	require.True(t, outcome.Cancelled)
}

// Escape belongs to the open note, not to the batch: the note closes,
// the answers stay, and only a second escape dismisses the form. It
// used to throw the whole batch away while the user was editing a
// note.
func TestQuestionFormEscapeClosesNoteFirst(t *testing.T) {
	t.Parallel()

	s := newQuestionStyles()
	f := NewQuestionForm(s, question.Request{
		ID: "batch",
		Questions: []question.Question{
			{ID: "q1", Type: question.TypeSingleChoice, Label: "Database", Text: "Which database?", Choices: []question.Choice{{ID: "a", Label: "PostgreSQL"}}},
			{ID: "q2", Type: question.TypeYesNo, Label: "Deploy", Text: "Deploy?"},
		},
	})
	f.SetFocused(true)

	// Answer the first question and come back to open a note on it.
	f.HandleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	f.HandleKey(tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModCtrl})

	q := f.questions[0].(*SingleChoice)
	f.HandleKey(noteKeyMsg())
	require.True(t, q.noteOpen(q.activeNoteKey))

	done, _ := f.HandleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, done, "escape leaves the note, it does not dismiss the batch")
	require.False(t, q.noteOpen(q.activeNoteKey))
	require.True(t, f.isAnswered(0), "the answer survives closing the note")
	_, ok := f.Outcome()
	require.False(t, ok, "the batch is still open")

	done, _ = f.HandleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.True(t, done)
	outcome, ok := f.Outcome()
	require.True(t, ok)
	require.True(t, outcome.Cancelled)
}

// Escape also belongs to a focused fill-in: it leaves the textarea
// without answering, rather than submitting the question or throwing
// the batch away.
func TestQuestionFormEscapeLeavesFillIn(t *testing.T) {
	t.Parallel()

	s := newQuestionStyles()
	f := NewQuestionForm(s, question.Request{
		ID: "batch",
		Questions: []question.Question{
			{ID: "q1", Type: question.TypeSingleChoice, Text: "Which database?", Choices: []question.Choice{{ID: "a", Label: "PostgreSQL"}}},
			{ID: "q2", Type: question.TypeYesNo, Text: "Deploy?"},
		},
	})
	f.SetFocused(true)

	q := f.questions[0].(*SingleChoice)
	q.cursorIdx = len(q.Request.Choices)
	q.fillIn.Focus()
	q.fillIn.InsertRune('x')

	done, _ := f.HandleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, done)
	require.False(t, q.fillIn.Focused(), "escape leaves the fill-in")
	require.Equal(t, 0, f.activeIdx, "the question is not answered")
}

// The step line says which steps are answered and which is current
// with a glyph rather than with colour alone, and a name keeps its
// column as its state changes.
func TestQuestionStepStateGlyphs(t *testing.T) {
	t.Parallel()

	s := newQuestionStyles()
	f := NewQuestionForm(s, question.Request{
		ID: "batch",
		Questions: []question.Question{
			{ID: "q1", Type: question.TypeYesNo, Label: "Deploy", Text: "Deploy?"},
			{ID: "q2", Type: question.TypeYesNo, Label: "Restart", Text: "Restart?"},
		},
	})
	f.SetFocused(true)

	rows := renderComponent(t, f, 80, 20)
	require.Contains(t, rows[0], questionStepCurrent+" Deploy")
	require.Contains(t, rows[0], questionStepOpen+" Restart")
	deployColumn := columnOf(rows[0], "Deploy")
	require.GreaterOrEqual(t, deployColumn, 0)

	f.HandleKey(tea.KeyPressMsg{Code: 'y', Text: "y"})

	rows = renderComponent(t, f, 80, 20)
	require.Contains(t, rows[0], questionStepAnswered+" Deploy", "an answered step carries a check")
	require.Contains(t, rows[0], questionStepCurrent+" Restart", "the current step carries a pointer")
	require.Equal(t, deployColumn, columnOf(rows[0], "Deploy"),
		"a name keeps its column as its state changes")
}

// Answers survive moving between questions and are summarised on the
// review step.
func TestQuestionFormReview(t *testing.T) {
	t.Parallel()

	s := newQuestionStyles()
	f := NewQuestionForm(s, question.Request{
		ID: "batch",
		Questions: []question.Question{
			{ID: "q1", Type: question.TypeSingleChoice, Label: "Database", Text: "Which database?", Choices: []question.Choice{{ID: "a", Label: "PostgreSQL"}}},
			{ID: "q2", Type: question.TypeYesNo, Label: "Deploy", Text: "Deploy?"},
		},
	})
	f.SetFocused(true)

	// Answer the first question with the default selection.
	f.HandleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	f.HandleKey(tea.KeyPressMsg{Code: 'n', Text: "n"})
	f.switchTab(f.numQuestions)

	rows := renderComponent(t, f, 80, 20)
	summary := strings.Join(rows, "\n")
	require.Contains(t, summary, "Ready to go?")
	require.Contains(t, summary, "PostgreSQL")
	require.NotContains(t, summary, "unanswered")

	done, _ := f.HandleKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, done)
	outcome, ok := f.Outcome()
	require.True(t, ok)
	require.False(t, outcome.Cancelled)
	require.Len(t, outcome.Responses, 2)
	require.Equal(t, []string{"a"}, outcome.Responses[0].SelectedIDs)
	require.NotNil(t, outcome.Responses[1].Yes)
	require.False(t, *outcome.Responses[1].Yes)
}

// The review step flags what is still missing instead of submitting it
// silently.
func TestQuestionFormReviewFlagsUnanswered(t *testing.T) {
	t.Parallel()

	s := newQuestionStyles()
	f := NewQuestionForm(s, question.Request{
		ID: "batch",
		Questions: []question.Question{
			{ID: "q1", Type: question.TypeFreeText, Label: "Context", Text: "Why?"},
			{ID: "q2", Type: question.TypeFreeText, Label: "Note", Text: "Anything else?"},
		},
	})
	f.SetFocused(true)
	f.switchTab(f.numQuestions)

	rows := renderComponent(t, f, 80, 20)
	require.Contains(t, strings.Join(rows, "\n"), "2 questions unanswered")
}

// No row may exceed the area it was drawn into, however narrow the
// terminal is.
func TestQuestionFitsNarrowWidth(t *testing.T) {
	t.Parallel()

	s := newQuestionStyles()
	f := NewQuestionForm(s, question.Request{
		ID: "batch",
		Questions: []question.Question{{
			ID:   "q1",
			Type: question.TypeSingleChoice,
			Text: "Which database should the service use for persistence, and why?",
			Choices: []question.Choice{
				{ID: "a", Label: "PostgreSQL", Description: "Relational, mature, what the rest of the stack uses."},
				{ID: "b", Label: "SQLite"},
			},
		}},
	})
	f.SetFocused(true)

	for _, width := range []int{28, 40, 60, 120} {
		rows := renderComponent(t, f, width, 30)
		for i, row := range rows {
			require.LessOrEqual(t, ansi.StringWidth(row), width, "row %d at width %d", i, width)
		}
	}
}
