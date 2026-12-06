package common

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/ui/styles"
)

const diffTestBefore = "package main\n\nfunc main() {\n\tprintln(\"one\")\n}\n"

const diffTestAfter = "package main\n\nfunc main() {\n\tprintln(\"two\")\n\tprintln(\"three\")\n}\n"

func renderTestDiff(t *testing.T, mode config.DiffMode, width int) string {
	t.Helper()
	sty := styles.CharmtonePantera()
	return DiffFormatter(&sty, mode, width).
		Before("main.go", diffTestBefore).
		After("main.go", diffTestAfter).
		String()
}

// TestDiffFormatterSplitOnlyWhenTheWidthFits is #171: a configured split
// renders side by side at a wide width and falls back to the unified
// layout when two panels would not fit.
func TestDiffFormatterSplitOnlyWhenTheWidthFits(t *testing.T) {
	t.Parallel()

	wide := renderTestDiff(t, config.DiffModeSplit, SplitDiffMinWidth+40)
	wideUnified := renderTestDiff(t, config.DiffModeUnified, SplitDiffMinWidth+40)
	require.NotEqual(t, wideUnified, wide, "a split at a wide width must render side by side")

	narrow := renderTestDiff(t, config.DiffModeSplit, SplitDiffMinWidth-1)
	narrowUnified := renderTestDiff(t, config.DiffModeUnified, SplitDiffMinWidth-1)
	require.Equal(t, narrowUnified, narrow,
		"a split that does not fit must fall back to the unified layout")

	for _, line := range strings.Split(ansi.Strip(wide), "\n") {
		require.LessOrEqual(t, ansi.StringWidth(line), SplitDiffMinWidth+40,
			"a split line must stay inside the width it was rendered at")
	}
}

// TestDiffFormatterAutoStaysUnified pins the default layout: auto picks
// today's behaviour whatever the width.
func TestDiffFormatterAutoStaysUnified(t *testing.T) {
	t.Parallel()

	for _, width := range []int{SplitDiffMinWidth - 1, SplitDiffMinWidth + 40} {
		require.Equal(t, renderTestDiff(t, config.DiffModeUnified, width), renderTestDiff(t, config.DiffModeAuto, width),
			"auto must render the unified layout at width %d", width)
	}
}
