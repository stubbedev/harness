package common

import (
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/ui/styles"
)

func TestFormatCount(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		n    int64
		want string
	}{
		{0, "0"},
		{-1, "0"},
		{1, "1"},
		{999, "999"},
		{1_000, "1.0k"},
		{12_345, "12.3k"},
		{999_999, "999.9k"},
		{1_000_000, "1.0M"},
		{1_234_567, "1.2M"},
	} {
		require.Equal(t, tc.want, FormatCount(tc.n), "FormatCount(%d)", tc.n)
	}
}

func TestFormatBytes(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		n    int64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{1024, "1.0 KB"},
		{15 * 1024, "15.0 KB"},
		{3 * 1024 * 1024, "3.0 MB"},
		{2 * 1024 * 1024 * 1024, "2.0 GB"},
	} {
		require.Equal(t, tc.want, FormatBytes(tc.n), "FormatBytes(%d)", tc.n)
	}
}

func TestPlural(t *testing.T) {
	t.Parallel()

	require.Equal(t, "0 files", Plural(0, "file"))
	require.Equal(t, "1 file", Plural(1, "file"))
	require.Equal(t, "2 files", Plural(2, "file"))
	require.Equal(t, "3 more files", MoreCount(3, "file"))
	require.Equal(t, "1 more file", MoreCount(1, "file"))
}

func TestFormatDiffStat(t *testing.T) {
	t.Parallel()

	require.Equal(t, "", FormatDiffStat(0, 0))
	require.Equal(t, "+4", FormatDiffStat(4, 0))
	require.Equal(t, "-7", FormatDiffStat(0, 7))
	require.Equal(t, "+4 -7", FormatDiffStat(4, 7))
}

func TestPadToWidth(t *testing.T) {
	t.Parallel()

	require.Equal(t, "ab  ", PadToWidth("ab", 4))
	require.Equal(t, "abcd", PadToWidth("abcd", 4))
	require.Equal(t, "abcdef", PadToWidth("abcdef", 4))
	require.Equal(t, "\x1b[31mab\x1b[0m  ", PadToWidth("\x1b[31mab\x1b[0m", 4))
	require.Equal(t, "", PadToWidth("", 0))
}

func TestSectionKeepsInfoWhenItCannotFit(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	rendered := ansi.Strip(Section(&sty, "Title", 20, "12 items"))

	require.Contains(t, rendered, "Title")
	require.Contains(t, rendered, "12 items", "right-aligned info must not disappear")
	require.LessOrEqual(t, ansi.StringWidth(rendered), 20)

	narrow := ansi.Strip(Section(&sty, "A very long section title", 20, "12 items"))
	require.LessOrEqual(t, ansi.StringWidth(narrow), 20)
}
