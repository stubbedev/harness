package dialog

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// The inline prompt's glyph is multi-byte, so the columns it takes are its
// display width, not its byte length.
func TestQuestionEditorPromptMeasuredInCells(t *testing.T) {
	t.Parallel()

	require.Equal(t, ansi.StringWidth(questionEditorPrompt), questionPromptCells)
	require.Less(t, questionPromptCells, len(questionEditorPrompt), "the glyph is multi-byte")
	require.Equal(t, questionGutterCells+1+questionPromptCells, questionEditorTextCells)
}

// The note editor is sized by the prompt's cell width: measuring "❯ " by
// bytes used to steal two columns from every note, wrapping it early.
func TestNoteEditorSizedByPromptCells(t *testing.T) {
	t.Parallel()

	e := newQuestionEditor(newQuestionStyles())
	e.openNote(questionNoteKey)
	e.noteEditor.SetValue(strings.Repeat("x", 8))

	const width = 12
	lines, _, _ := e.noteLines(width, questionNoteKey)

	require.Equal(t, width-questionPromptCells, e.noteEditor.Width())
	require.Len(t, lines, 1, "eight cells fit beside the prompt")
	row := ansi.Strip(questionEditorPrompt + lines[0])
	require.Equal(t, questionPromptCells+8, ansi.StringWidth(strings.TrimRight(row, " ")))
}
