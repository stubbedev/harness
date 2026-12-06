package model

import (
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// parentBreadcrumbLine renders a one-line breadcrumb indicating the parent
// session. It returns an empty string when title is empty. The dot is colored
// with the subagent's palette color. The rendered line fits within width
// terminal columns.
func parentBreadcrumbLine(t *styles.Styles, color, title string, width int) string {
	if title == "" {
		return ""
	}

	dot := t.SubagentDot(color)
	prefix := " " + t.Display.Marks().Up + " parent: "
	maxTitleWidth := max(width-lipgloss.Width(dot)-lipgloss.Width(prefix), 0)
	truncated := ansi.Truncate(title, maxTitleWidth, t.Display.Marks().Truncation)

	return dot + t.Resource.AdditionalText.Render(prefix+truncated)
}
