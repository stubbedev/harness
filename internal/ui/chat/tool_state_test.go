package chat

import (
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/hooks"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// A hook that produced unusable output is not guarding the call, so it
// must not read as a healthy one.
func TestHookDetailReportsInvalidDecision(t *testing.T) {
	t.Parallel()
	sty := styles.CharmtonePantera()

	detail := ansi.Strip(hookDetail(&sty, hooks.HookInfo{
		Name:     "fmt",
		Decision: hooks.DecisionInvalid,
		Reason:   "hook output unusable",
	}))
	require.Contains(t, detail, "WARN")
	require.Contains(t, detail, "hook output unusable")
	require.NotContains(t, detail, "OK")
}

// A failure keeps its line structure once the call is expanded, while
// the folded form stays one row: an unreadable compiler or test error is
// the most actionable thing the transcript carries.
func TestToolErrorStateContentExpands(t *testing.T) {
	t.Parallel()
	sty := groupStyles()

	result := &message.ToolResult{
		Content: "main.go:3:2: undefined: frob\nmain.go:9:1: too many arguments",
		IsError: true,
	}

	folded := ansi.Strip(toolErrorStateContent(sty, result, 120, false))
	require.NotContains(t, folded, "\n")
	require.Contains(t, folded, "undefined: frob")

	expanded := ansi.Strip(toolErrorStateContent(sty, result, 120, true))
	require.Contains(t, expanded, "undefined: frob")
	require.Contains(t, expanded, "too many arguments")
	require.Contains(t, expanded, "\n")
}

// A canceled call stays a one-line warning whatever detail it carries.
func TestCanceledToolErrorStaysOneLine(t *testing.T) {
	t.Parallel()
	sty := groupStyles()

	result := &message.ToolResult{Content: "canceled\nsecond line", Canceled: true}
	expanded := ansi.Strip(toolErrorStateContent(sty, result, 120, true))
	require.Contains(t, expanded, "WARN")
	require.NotContains(t, expanded, "\n", "a canceled call is always one row")
}

func TestHiddenLinesHintNamesDirection(t *testing.T) {
	t.Parallel()

	sty := groupStyles()
	require.Equal(t,
		"… (4 lines hidden) [click or space to expand]",
		hiddenLinesHint(sty, 4, false))
	require.Equal(t,
		"… 4 earlier lines hidden [click or space for full view]",
		hiddenLinesHint(sty, 4, true))
}
