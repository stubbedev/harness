package dialog

import (
	"testing"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// runeKey is the key press of a printable character.
func runeKey(r rune) tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: r, Text: string(r)}
}

// noteKeyMsg is the key press that opens a question's note.
func noteKeyMsg() tea.KeyPressMsg {
	return tea.KeyPressMsg{Code: 'n', Mod: tea.ModCtrl}
}

// TestChoiceFillInTypesJK checks that the fill-in takes j and k as
// text: as navigation keys they made it impossible to type a word with
// either letter into the free-form option.
func TestChoiceFillInTypesJK(t *testing.T) {
	t.Parallel()

	t.Run("single choice", func(t *testing.T) {
		t.Parallel()

		d := newTestSingleChoice(t)
		d.cursorIdx = len(d.Request.Choices)
		d.fillIn.Focus()

		for _, r := range "kj" {
			d.HandleKey(runeKey(r))
		}

		require.Equal(t, "kj", d.fillIn.Value())
		require.Equal(t, len(d.Request.Choices), d.cursorIdx, "typing must not move the cursor")
	})

	t.Run("multi choice", func(t *testing.T) {
		t.Parallel()

		d := newTestMultiChoice(t)
		d.cursorIdx = len(d.Request.Choices)
		d.fillIn.Focus()

		for _, r := range "kj" {
			d.HandleKey(runeKey(r))
		}

		require.Equal(t, "kj", d.fillIn.Value())
		require.Equal(t, len(d.Request.Choices), d.cursorIdx, "typing must not move the cursor")
	})
}

// TestChoiceArrowNavigates checks the arrow keys still move between
// the options once j and k stopped doing it.
func TestChoiceArrowNavigates(t *testing.T) {
	t.Parallel()

	d := newTestSingleChoice(t)

	d.HandleKey(tea.KeyPressMsg{Code: tea.KeyDown})
	require.Equal(t, 1, d.cursorIdx)

	d.HandleKey(tea.KeyPressMsg{Code: tea.KeyUp})
	require.Equal(t, 0, d.cursorIdx)
}

// TestNoteTypesJK checks that j and k are text while a note is open
// instead of closing the note and moving the cursor.
func TestNoteTypesJK(t *testing.T) {
	t.Parallel()

	t.Run("single choice", func(t *testing.T) {
		t.Parallel()

		d := newTestSingleChoice(t)
		d.HandleKey(noteKeyMsg())
		require.True(t, d.noteOpen(d.activeNoteKey))

		for _, r := range "kj" {
			d.HandleKey(runeKey(r))
		}

		require.True(t, d.noteOpen(d.activeNoteKey), "typing must not close the note")
		require.Equal(t, "kj", d.noteEditor.Value())
		require.Equal(t, 0, d.cursorIdx, "typing must not move the cursor")
	})

	t.Run("multi choice", func(t *testing.T) {
		t.Parallel()

		d := newTestMultiChoice(t)
		d.HandleKey(noteKeyMsg())
		require.True(t, d.noteOpen(d.activeNoteKey))

		for _, r := range "kj" {
			d.HandleKey(runeKey(r))
		}

		require.True(t, d.noteOpen(d.activeNoteKey), "typing must not close the note")
		require.Equal(t, "kj", d.noteEditor.Value())
	})

	t.Run("yes no", func(t *testing.T) {
		t.Parallel()

		d := newTestYesNo(t)
		d.HandleKey(noteKeyMsg())
		require.True(t, d.noteOpen(d.activeNoteKey))

		for _, r := range "kj" {
			d.HandleKey(runeKey(r))
		}

		require.True(t, d.noteOpen(d.activeNoteKey), "typing must not close the note")
		require.Equal(t, "kj", d.noteEditor.Value())
	})
}

// newTwoQuestionForm builds a batch of two free-text questions, the
// multi-step case where the step keys compete with typing.
func newTwoQuestionForm(t *testing.T) *QuestionForm {
	t.Helper()
	s := styles.CharmtonePantera()
	return NewQuestionForm(&s, question.Request{
		ID: "batch",
		Questions: []question.Question{
			{ID: "q1", Type: question.TypeFreeText, Label: "First", Text: "First answer?"},
			{ID: "q2", Type: question.TypeFreeText, Label: "Second", Text: "Second answer?"},
		},
	})
}

// TestStepSwitchDoesNotStealTyping verifies the step keys "[" and "]"
// stay literal characters while a text field owns the keyboard, and
// that the modifier variants still switch steps.
func TestStepSwitchDoesNotStealTyping(t *testing.T) {
	t.Parallel()

	t.Run("brackets are typed", func(t *testing.T) {
		t.Parallel()

		f := newTwoQuestionForm(t)
		f.SetFocused(true)

		for _, r := range "a]b[c" {
			f.HandleKey(runeKey(r))
		}

		require.Equal(t, 0, f.activeIdx, "a typed bracket must not switch steps")
		require.Equal(t, "a]b[c", f.questions[0].(*FreeText).editor.Value())
	})

	t.Run("ctrl arrows still switch steps", func(t *testing.T) {
		t.Parallel()

		f := newTwoQuestionForm(t)
		f.SetFocused(true)

		f.HandleKey(tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModCtrl})
		require.Equal(t, 1, f.activeIdx)

		f.HandleKey(tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModCtrl})
		require.Equal(t, f.numQuestions, f.activeIdx, "the last step is the review")

		f.HandleKey(tea.KeyPressMsg{Code: tea.KeyRight, Mod: tea.ModCtrl})
		require.Equal(t, 0, f.activeIdx, "steps wrap around")

		f.HandleKey(tea.KeyPressMsg{Code: tea.KeyLeft, Mod: tea.ModCtrl})
		require.Equal(t, f.numQuestions, f.activeIdx)
	})

	t.Run("brackets switch steps on choices", func(t *testing.T) {
		t.Parallel()

		s := styles.CharmtonePantera()
		f := NewQuestionForm(&s, question.Request{
			ID: "batch",
			Questions: []question.Question{
				{ID: "q1", Type: question.TypeYesNo, Label: "Deploy", Text: "Deploy?"},
				{ID: "q2", Type: question.TypeYesNo, Label: "Restart", Text: "Restart?"},
			},
		})
		f.SetFocused(true)

		f.HandleKey(runeKey(']'))
		require.Equal(t, 1, f.activeIdx)

		f.HandleKey(runeKey('['))
		require.Equal(t, 0, f.activeIdx)
	})
}

// TestStepHintsFollowTyping verifies the help only advertises step
// keys that are routed: printable ones are hidden while text is being
// typed, the modifier variants stay.
func TestStepHintsFollowTyping(t *testing.T) {
	t.Parallel()

	f := newTwoQuestionForm(t)
	f.SetFocused(true)

	hints := helpKeys(f.ShortHelp())
	require.NotContains(t, hints, "[", "a key that types must not be hinted as a step switch")
	require.NotContains(t, hints, "]", "a key that types must not be hinted as a step switch")
	require.Contains(t, hints, "ctrl+left")
	require.Contains(t, hints, "ctrl+right")

	s := styles.CharmtonePantera()
	choices := NewQuestionForm(&s, question.Request{
		ID: "batch",
		Questions: []question.Question{
			{ID: "q1", Type: question.TypeYesNo, Label: "Deploy", Text: "Deploy?"},
			{ID: "q2", Type: question.TypeYesNo, Label: "Restart", Text: "Restart?"},
		},
	})
	choices.SetFocused(true)

	hints = helpKeys(choices.ShortHelp())
	require.Contains(t, hints, "[")
	require.Contains(t, hints, "]")
}

// A quick-select digit acts on the option it names in both choice
// types: it answers the single choice, as it toggles the multi
// choice, instead of only moving the cursor in the first.
func TestNumberKeyQuickSelect(t *testing.T) {
	t.Parallel()

	t.Run("single choice answers", func(t *testing.T) {
		t.Parallel()

		d := newTestSingleChoice(t)
		done, _ := d.HandleKey(runeKey('2'))

		require.True(t, done, "the digit answers the question")
		require.Equal(t, []string{"b"}, d.Response().SelectedIDs)
	})

	t.Run("multi choice toggles", func(t *testing.T) {
		t.Parallel()

		d := newTestMultiChoice(t)
		done, _ := d.HandleKey(runeKey('2'))

		require.False(t, done, "the digit only toggles the option")
		require.Equal(t, []string{"b"}, d.Response().SelectedIDs)
	})
}

// helpKeys returns the key labels of the given bindings' hints.
func helpKeys(bindings []key.Binding) []string {
	out := make([]string, 0, len(bindings))
	for _, b := range bindings {
		out = append(out, b.Help().Key)
	}
	return out
}
