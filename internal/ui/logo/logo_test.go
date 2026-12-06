package logo

import (
	"image/color"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

func TestRenderMark(t *testing.T) {
	t.Parallel()

	mark := RenderMark(lipgloss.NewStyle(), Opts{
		TitleColorA: color.RGBA{R: 255, A: 255},
		TitleColorB: color.RGBA{B: 255, A: 255},
	})

	lines := strings.Split(mark, "\n")
	require.Len(t, lines, 6, "the letter mark is six rows tall")
	for _, line := range lines {
		require.Equal(t, lipgloss.Width(lines[0]), lipgloss.Width(line), "block letters must stay rectangular")
	}
	require.Contains(t, mark, "\x1b[", "the mark must be painted with the gradient")

	truncated := RenderMark(lipgloss.NewStyle(), Opts{
		TitleColorA: color.RGBA{R: 255, A: 255},
		TitleColorB: color.RGBA{B: 255, A: 255},
		Width:       4,
	})
	for line := range strings.SplitSeq(truncated, "\n") {
		require.LessOrEqual(t, lipgloss.Width(ansi.Strip(line)), 4, "every line must honor the width")
	}
}

// logoOpts returns the gradient options the logo tests paint with.
func logoOpts(width int) Opts {
	return Opts{
		TitleColorA: color.RGBA{R: 255, A: 255},
		TitleColorB: color.RGBA{B: 255, A: 255},
		Width:       width,
	}
}

// TestRenderFallsBackToLetterMark covers a narrow surface: the wordmark does
// not fit, so the logo renders the letter mark whole instead of slicing block
// glyphs down the middle.
func TestRenderFallsBackToLetterMark(t *testing.T) {
	t.Parallel()

	letterWidth := lipgloss.Width(firstLine(UnicodeMarks.Letter))
	require.Greater(t, lipgloss.Width(firstLine(UnicodeMarks.Wordmark)), letterWidth,
		"the wordmark must be wider than the letter mark")

	full := Render(lipgloss.NewStyle(), "v1.0.0", logoOpts(0))
	require.Contains(t, ansi.Strip(full), "██╗  ██╗ █████╗", "a wide logo renders the wordmark")

	narrow := Render(lipgloss.NewStyle(), "v1.0.0", logoOpts(letterWidth))
	rows := strings.Split(ansi.Strip(narrow), "\n")
	require.Len(t, rows, 7, "the version row and the six letter-mark rows")
	for _, row := range rows {
		require.LessOrEqual(t, lipgloss.Width(row), letterWidth, "the fallback must fit the width")
	}
	require.Equal(t,
		strings.Split(ansi.Strip(RenderMark(lipgloss.NewStyle(), logoOpts(letterWidth))), "\n"),
		rows[1:], "the fallback must be the letter mark, not a cut wordmark")
}

// TestRenderASCIIMarks verifies the ASCII vocabulary reaches both renderers
// and stays printable when even the block letter cannot fit.
func TestRenderASCIIMarks(t *testing.T) {
	t.Parallel()

	ascii := logoOpts(0)
	ascii.Marks = ASCIIMarks
	rows := strings.Split(ansi.Strip(Render(lipgloss.NewStyle(), "v1", ascii)), "\n")
	require.Equal(t, "Harness", rows[len(rows)-1], "the ASCII wordmark is plain text")

	tiny := logoOpts(1)
	tiny.Marks = ASCIIMarks
	require.Equal(t, "H", ansi.Strip(RenderMark(lipgloss.NewStyle(), tiny)))

	unicode := RenderMark(lipgloss.NewStyle(), logoOpts(1))
	require.Equal(t, "H", ansi.Strip(unicode),
		"a mark too narrow for block art falls back to plain text")
}
