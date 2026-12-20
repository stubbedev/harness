package list

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi/kitty"
	"github.com/stretchr/testify/require"
)

func placeholderRow(row, cols int) string {
	var b strings.Builder
	b.WriteString("\x1b[38;5;16m")
	for col := range cols {
		b.WriteRune(kitty.Placeholder)
		b.WriteRune(kitty.Diacritic(row))
		b.WriteRune(kitty.Diacritic(col))
	}
	b.WriteString("\x1b[m")
	return b.String()
}

func imageContent() string {
	return strings.Join([]string{"before", placeholderRow(0, 4), placeholderRow(1, 4), "png · 1 KB", "after"}, "\n")
}

func TestCopyHoldsTheImageCaptionNotItsCells(t *testing.T) {
	t.Parallel()

	content := imageContent()
	got := HighlightContent(content, uv.Rect(0, 0, 40, lipgloss.Height(content)), 0, 0, -1, -1)
	require.Equal(t, "before\npng · 1 KB\nafter\n", got)
}

func TestSelectionLeavesImageCellsUnpainted(t *testing.T) {
	t.Parallel()

	content := imageContent()
	buf := HighlightBuffer(content, uv.Rect(0, 0, 40, lipgloss.Height(content)), 0, 0, -1, -1, DefaultHighlighter)
	for x := range 4 {
		cell := buf.CellAt(x, 1)
		require.True(t, imagePlaceholder(cell))
		require.Zero(t, cell.Style.Attrs&uv.AttrReverse, "reversing a placeholder would address another image")
	}
	require.NotZero(t, buf.CellAt(0, 0).Style.Attrs&uv.AttrReverse, "text around the image is still selected")
}
