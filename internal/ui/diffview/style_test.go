package diffview_test

import (
	"image/color"
	"math"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/ui/diffview"
)

// readableContrast is the WCAG AA ratio for normal text against its
// background. Diff gutters are small and dense, so they must clear it.
const readableContrast = 4.5

// contrastRatio returns the WCAG contrast ratio between two colors.
func contrastRatio(a, b color.Color) float64 {
	la, lb := relativeLuminance(a), relativeLuminance(b)
	return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
}

// relativeLuminance returns the WCAG relative luminance of a color.
func relativeLuminance(c color.Color) float64 {
	r, g, b, _ := c.RGBA()
	linear := func(v uint32) float64 {
		s := float64(v) / math.MaxUint16
		if s <= 0.04045 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*linear(r) + 0.7152*linear(g) + 0.0722*linear(b)
}

// requireReadable checks every styled part of a line type against the
// background it is painted over.
func requireReadable(t *testing.T, name string, line diffview.LineStyle) {
	t.Helper()
	for part, style := range map[string]lipgloss.Style{
		"line number": line.LineNumber,
		"symbol":      line.Symbol,
		"code":        line.Code,
	} {
		fg := style.GetForeground()
		if fg == (lipgloss.NoColor{}) {
			continue
		}
		ratio := contrastRatio(fg, style.GetBackground())
		require.GreaterOrEqualf(t, ratio, readableContrast,
			"%s %s is only %.2f:1 against its background", name, part, ratio)
	}
}

// TestDefaultPalettesAreReadable covers the light palette's gutters, which
// were unreadable (insert 1.27:1, delete 2.41:1, divider 2.13:1) and left
// missing lines on the terminal's default foreground. Every foreground must
// now clear WCAG AA on the background it sits on.
func TestDefaultPalettesAreReadable(t *testing.T) {
	t.Parallel()

	for name, style := range map[string]diffview.Style{
		"light": diffview.DefaultLightStyle(),
		"dark":  diffview.DefaultDarkStyle(),
	} {
		requireReadable(t, name+" insert", style.InsertLine)
		requireReadable(t, name+" delete", style.DeleteLine)
		requireReadable(t, name+" equal", style.EqualLine)
		requireReadable(t, name+" divider", style.DividerLine)
		requireReadable(t, name+" filename", style.Filename)
		requireReadable(t, name+" missing", style.MissingLine)
		require.NotEqualf(t, lipgloss.NoColor{}, style.MissingLine.Code.GetForeground(),
			"%s missing lines must not fall back to the terminal default foreground", name)
	}
}

// TestDefaultLightPaletteContrast pins the measured failing pairs so they
// cannot regress to the previous, nearly invisible gutter colors.
func TestDefaultLightPaletteContrast(t *testing.T) {
	t.Parallel()

	s := diffview.DefaultLightStyle()
	measure := func(style lipgloss.Style) float64 {
		return contrastRatio(style.GetForeground(), style.GetBackground())
	}
	require.GreaterOrEqual(t, measure(s.InsertLine.LineNumber), readableContrast)
	require.GreaterOrEqual(t, measure(s.DeleteLine.LineNumber), readableContrast)
	require.GreaterOrEqual(t, measure(s.DividerLine.LineNumber), readableContrast)
	require.GreaterOrEqual(t, measure(s.Filename.Code), readableContrast)
}
