package common

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/ui/styles"
)

func TestFormatTokensAndCostPrefixesEstimatedUsage(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()

	rendered := formatTokensAndCost(&sty, 120, 1000, 0, true)
	actual := ansi.Strip(rendered)

	require.Contains(t, actual, "~12%")
	require.Contains(t, actual, "(120)")
	require.Contains(t, actual, "$0.00")
	require.True(t, strings.Contains(rendered, sty.ModelInfo.TokenPercentage.Render("~12%")))
}

func TestFormatTokensAndCostOmitsEstimatedPrefix(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()

	actual := ansi.Strip(formatTokensAndCost(&sty, 120, 1000, 0, false))

	require.Contains(t, actual, "12%")
	require.NotContains(t, actual, "~12%")
}

func TestDialogTitleAppliesItsGradient(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	from, to := sty.Dialog.TitleGradFromColor, sty.Dialog.TitleGradToColor
	base := sty.Dialog.Title.Padding(0)

	got := DialogTitle(&sty, "ab", 4, from, to)

	require.Equal(t, base.Foreground(from).Render("a")+base.Foreground(to).Render("b")+"  ", got,
		"each grapheme must take its own colour from the ramp")
	require.Equal(t, 4, ansi.StringWidth(got))
	require.Equal(t, "Configure",
		strings.TrimRight(ansi.Strip(DialogTitle(&sty, "Configure", 20, from, to)), " "))
	require.NotEqual(t, ansi.Strip(DialogTitle(&sty, "Configure", 20, from, to)),
		DialogTitle(&sty, "Configure", 20, from, to), "the title must not render unstyled")
}

func TestDialogTitleTruncatesStyledTitles(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	got := DialogTitle(&sty, sty.Dialog.Title.Render("A very long dialog title"), 10,
		sty.Dialog.TitleGradFromColor, sty.Dialog.TitleGradToColor)

	require.Equal(t, " A very l…", ansi.Strip(got),
		"a caller's surrounding padding survives, the styling does not")
	require.Equal(t, 10, ansi.StringWidth(got))
}

func TestFormatSubagentTokenCountIsCompact(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		prompt, completion int64
		want               string
	}{
		{0, 0, ""},
		{800, 40, "840 tok"},
		{999, 0, "999 tok"},
		{1_000, 0, "1.0k tok"},
		{12_000, 345, "12.3k tok"},
		{999_999, 0, "999.9k tok"},
		{1_000_000, 0, "1.0M tok"},
		{1_234_567, 0, "1.2M tok"},
	} {
		require.Equal(t, tc.want, FormatSubagentTokenCount(tc.prompt, tc.completion), "%d+%d", tc.prompt, tc.completion)
	}
}
