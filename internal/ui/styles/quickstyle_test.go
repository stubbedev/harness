package styles

import (
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/ui/diffview"
)

// TestBuiltinDiffForegroundsAreReadable pins #235: once the diff palette
// became token-driven, the delete gutter fell to 4.05:1 and the
// unchanged-line gutter to 4.40:1 in the default theme (Gruvbox's delete
// gutter was worse still, 2.56:1), all under WCAG AA. The measured ratio,
// not a hex value, is what is pinned here, so a palette change is free as
// long as every diff foreground stays readable on every background it is
// painted on. The two pairs the issue measured are the delete gutter and
// the unchanged line numbers; both are covered by the sweep.
func TestBuiltinDiffForegroundsAreReadable(t *testing.T) {
	t.Parallel()

	for _, name := range BuiltinThemeNames() {
		s, err := LoadTheme(name)
		require.NoError(t, err)

		for _, line := range []struct {
			name  string
			style diffview.LineStyle
		}{
			{"divider", s.Diff.DividerLine},
			{"missing", s.Diff.MissingLine},
			{"equal", s.Diff.EqualLine},
			{"insert", s.Diff.InsertLine},
			{"delete", s.Diff.DeleteLine},
			{"filename", s.Diff.Filename},
		} {
			for _, part := range []struct {
				name  string
				style lipgloss.Style
			}{
				{"line number", line.style.LineNumber},
				{"symbol", line.style.Symbol},
				{"code", line.style.Code},
			} {
				if part.style.GetForeground() == (lipgloss.NoColor{}) {
					continue
				}
				ratio := diffview.ContrastRatio(part.style.GetForeground(), part.style.GetBackground())
				require.GreaterOrEqualf(t, ratio, diffview.WCAGAA,
					"%s diff %s %s is only %.2f:1 against its background",
					name, line.name, part.name, ratio)
			}
		}
	}
}
