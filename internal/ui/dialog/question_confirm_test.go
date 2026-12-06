package dialog

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// newTestConfirm builds a review step over one question.
func newTestConfirm(t *testing.T) *ConfirmComponent {
	t.Helper()
	s := styles.CharmtonePantera()
	req := question.Question{ID: "q1", Type: question.TypeYesNo, Text: "Deploy?"}
	return NewConfirmComponent(&s, "", "", []string{"Deploy"},
		[]question.Question{req}, make([]*question.Answer, 1))
}

// y and n answer the review the way they answer a yes/no question: y
// submits and n goes back, rather than only moving the highlight.
func TestReviewYesNoKeys(t *testing.T) {
	t.Parallel()

	var submitted, backed int
	c := newTestConfirm(t)
	c.OnConfirm = func() { submitted++ }
	c.OnReject = func() { backed++ }

	require.True(t, c.confirmYes, "the default is Submit, as on a yes/no question")

	done, _ := c.HandleKey(runeKey('n'))
	require.False(t, done)
	require.False(t, c.confirmYes, "n moves the highlight to Back")
	require.Equal(t, 1, backed)
	require.Zero(t, submitted)

	done, _ = c.HandleKey(runeKey('y'))
	require.True(t, done)
	require.True(t, c.confirmYes, "y moves the highlight to Submit")
	require.Equal(t, 1, submitted)

	hints := helpKeys(c.ShortHelp())
	require.Contains(t, hints, "y")
	require.Contains(t, hints, "n")
}

// The review step's escape hint reads what the key does: it goes back
// to the questions instead of exiting the batch.
func TestReviewEscapeHintSaysBack(t *testing.T) {
	t.Parallel()

	var backed int
	c := newTestConfirm(t)
	c.OnReject = func() { backed++ }

	desc := ""
	for _, b := range c.ShortHelp() {
		if b.Help().Key == CloseKey().Help().Key {
			desc = b.Help().Desc
		}
	}
	require.Equal(t, "back", desc)

	done, _ := c.HandleKey(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, done)
	require.Equal(t, 1, backed)
}
