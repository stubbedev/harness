package styles

import (
	"fmt"
	"image/color"
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/stretchr/testify/require"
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
func TestDiffIsTokenDriven(t *testing.T) {
	t.Parallel()

	for _, name := range BuiltinThemeNames() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := ThemeFromConfig(name)
			opts := builtinThemes[name]()

			require.Equal(t, colorHex(opts.success), colorHex(s.Diff.InsertLine.LineNumber.GetForeground()),
				"insert gutter must use the success token")
			require.Equal(t, colorHex(opts.error), colorHex(s.Diff.DeleteLine.LineNumber.GetForeground()),
				"delete gutter must use the error token")
			require.Equal(t, colorHex(opts.success), colorHex(s.Diff.InsertLine.Symbol.GetForeground()),
				"insert symbol must use the success token")
			require.Equal(t, colorHex(opts.error), colorHex(s.Diff.DeleteLine.Symbol.GetForeground()),
				"delete symbol must use the error token")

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
