package styles

import (
	"fmt"
	"image/color"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/ui/diffview"
)

func TestLoadTheme(t *testing.T) {
	t.Parallel()

	t.Run("empty name yields default", func(t *testing.T) {
		t.Parallel()
		s, err := LoadTheme("")
		require.NoError(t, err)
		require.Equal(t, CharmtonePantera(), s)
	})

	t.Run("case-insensitive", func(t *testing.T) {
		t.Parallel()
		lower, err := LoadTheme("catppuccin-mocha")
		require.NoError(t, err)
		upper, err := LoadTheme("Catppuccin-Mocha")
		require.NoError(t, err)
		require.Equal(t, lower, upper)
	})

	t.Run("unknown name errors and lists themes", func(t *testing.T) {
		t.Parallel()
		_, err := LoadTheme("nope")
		require.ErrorContains(t, err, "unknown theme")
		require.ErrorContains(t, err, "charmtone")
		require.ErrorContains(t, err, "catppuccin-mocha")
		require.ErrorContains(t, err, "gruvbox-dark")
	})

	t.Run("every builtin loads", func(t *testing.T) {
		t.Parallel()
		for _, name := range BuiltinThemeNames() {
			s, err := LoadTheme(name)
			require.NoError(t, err, "builtin %s must load", name)
			require.NotNil(t, s.Header.Percentage, "builtin %s must produce styles", name)
		}
	})

	t.Run("catppuccin-mocha uses the palette", func(t *testing.T) {
		t.Parallel()
		s, err := LoadTheme("catppuccin-mocha")
		require.NoError(t, err)
		// mauve (#cba6f7) drives the working gradient.
		require.Equal(t, "#cba6f7", colorHex(s.WorkingGradFromColor))
		// base (#1e1e2e) is the background.
		require.Equal(t, "#1e1e2e", colorHex(s.Background))
	})

	t.Run("themes are distinct", func(t *testing.T) {
		t.Parallel()
		charmtone := ThemeFromConfig("charmtone")
		mocha := ThemeFromConfig("catppuccin-mocha")
		gruvbox := ThemeFromConfig("gruvbox-dark")
		require.NotEqual(t, colorHex(charmtone.WorkingGradFromColor), colorHex(mocha.WorkingGradFromColor))
		require.NotEqual(t, colorHex(mocha.WorkingGradFromColor), colorHex(gruvbox.WorkingGradFromColor))
	})
}

// TestDiffIsTokenDriven pins that the diff colours come from the theme
// palette rather than from literals: insert and delete gutters carry the
// palette's success and error colors, the missing-line gutter has a readable
// foreground of its own, and the tints behind them follow the theme's own
// backgrounds, so two themes cannot render the same diff identically.
//
// A gutter takes its token verbatim whenever the token already clears
// WCAG AA on its background; a palette whose token is too dark to read
// there (Gruvbox's error red is 2.7:1 on its own background) gets the
// token lifted toward the theme's readable foreground, and only as far as
// the threshold requires (#235). The gutter therefore stays near its
// token rather than becoming a literal.
func TestDiffIsTokenDriven(t *testing.T) {
	t.Parallel()

	for _, name := range BuiltinThemeNames() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := ThemeFromConfig(name)
			opts := builtinThemes[name]()

			requireGutterFromToken(t, "insert gutter", opts.success, opts.fgBase, s.Diff.InsertLine.LineNumber)
			requireGutterFromToken(t, "delete gutter", opts.error, opts.fgBase, s.Diff.DeleteLine.LineNumber)
			requireGutterFromToken(t, "insert symbol", opts.success, opts.fgBase, s.Diff.InsertLine.Symbol)
			requireGutterFromToken(t, "delete symbol", opts.error, opts.fgBase, s.Diff.DeleteLine.Symbol)

			require.NotEqualf(t, lipgloss.NoColor{}, s.Diff.MissingLine.Code.GetForeground(),
				"missing lines must not fall back to the terminal default foreground")
			require.Equal(t, colorHex(s.Diff.MissingLine.Code.GetForeground()),
				colorHex(s.Diff.DividerLine.LineNumber.GetForeground()),
				"missing lines read like the divider gutter")
		})
	}

	require.NotEqual(t, colorHex(ThemeFromConfig("charmtone").Diff.InsertLine.LineNumber.GetForeground()),
		colorHex(ThemeFromConfig("catppuccin-mocha").Diff.InsertLine.LineNumber.GetForeground()),
		"the diff must follow the theme")
}

// requireGutterFromToken checks one gutter foreground against the palette
// token it is built from.
func requireGutterFromToken(t *testing.T, name string, token, fgBase color.Color, style lipgloss.Style) {
	t.Helper()

	fg, bg := style.GetForeground(), style.GetBackground()
	if diffview.ContrastRatio(token, bg) >= diffview.WCAGAA {
		require.Equal(t, colorHex(token), colorHex(fg), "%s keeps its token", name)
		return
	}

	require.GreaterOrEqualf(t, diffview.ContrastRatio(fg, bg), diffview.WCAGAA,
		"%s is only %.2f:1 against its background", name, diffview.ContrastRatio(fg, bg))
	require.Lessf(t, colorDistance(fg, token), colorDistance(fg, fgBase),
		"%s must stay near its token, not become a literal", name)
}

// colorDistance returns the squared RGB distance between two colors.
func colorDistance(a, b color.Color) uint64 {
	ar, ag, ab, _ := a.RGBA()
	br, bg, bb, _ := b.RGBA()
	sq := func(x, y uint32) uint64 { d := uint64(x) - uint64(y); return d * d }
	return sq(ar, br) + sq(ag, bg) + sq(ab, bb)
}

func TestThemeFromConfig_FallsBackOnUnknown(t *testing.T) {
	t.Parallel()
	s := ThemeFromConfig("not-a-theme")
	require.Equal(t, CharmtonePantera(), s)
}

func colorHex(c color.Color) string {
	r, g, b, _ := c.RGBA()
	return fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
}

func TestScrollbarGlyphsMatchStyledRender(t *testing.T) {
	t.Parallel()

	for _, name := range BuiltinThemeNames() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s, err := LoadTheme(name)
			require.NoError(t, err)
			opts := builtinThemes[name]()
			base := lipgloss.NewStyle().Foreground(opts.fgBase)
			require.Equal(t, base.Foreground(opts.secondary).Render(ScrollbarThumb), s.Dialog.ScrollbarThumb)
			require.Equal(t, base.Foreground(opts.separator).Render(ScrollbarTrack), s.Dialog.ScrollbarTrack)
		})
	}
}

// TestRadioSelectionIsEmphasised pins that a selected radio differs from
// an unselected one in more than its glyph: the selected marker and its
// label carry emphasis the unselected pair does not. Every builtin theme
// must satisfy it, so the emphasis is token-driven, not accidental.
func TestRadioSelectionIsEmphasised(t *testing.T) {
	t.Parallel()

	for _, name := range BuiltinThemeNames() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := ThemeFromConfig(name)
			require.NotEqual(t, s.Radio.Off.Render(RadioOff), s.Radio.On.Render(RadioOn))
			require.NotEqual(t, s.Radio.Label.Render("label"), s.Radio.LabelSelected.Render("label"))
		})
	}
}

// TestDialogSpinnerIsOneToken pins that every dialog spinner renders the
// shared Dialog.Spinner style, so the dialog surfaces cannot drift into
// different spinner colors.
func TestDialogSpinnerIsOneToken(t *testing.T) {
	t.Parallel()

	for _, name := range BuiltinThemeNames() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := ThemeFromConfig(name)
			want := s.Dialog.Spinner.Render("\u22ef")
			require.Equal(t, want, s.Dialog.APIKey.Spinner.Render("\u22ef"))
			require.Equal(t, want, s.Dialog.OAuth.Spinner.Render("\u22ef"))
		})
	}
}
