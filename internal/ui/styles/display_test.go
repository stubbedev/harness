package styles

import (
	"testing"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/ui/anim"
)

// TestMarksPerGlyphSet is #212: the icon vocabulary is one value per glyph
// set, and the ASCII set is 7-bit and one cell wide, so no transcript row
// has to choose a fallback of its own.
func TestMarksPerGlyphSet(t *testing.T) {
	t.Parallel()

	sets := map[string]Icons{
		"nerd":    Display{}.Marks(),
		"unicode": Display{Icons: config.IconSetUnicode}.Marks(),
		"ascii":   Display{Icons: config.IconSetASCII}.Marks(),
	}
	for name, icons := range sets {
		for field, glyph := range map[string]string{
			"Agent": icons.Agent, "MainAgent": icons.MainAgent,
			"Job": icons.Job, "Subagent": icons.Subagent,
			"Queued": icons.Queued, "Model": icons.Model,
			"Success": icons.Success, "Failure": icons.Failure,
			"Cancelled": icons.Cancelled, "ArrowRight": icons.ArrowRight,
			"Separator": icons.Separator, "Times": icons.Times,
			"Newline": icons.Newline, "Up": icons.Up, "Down": icons.Down,
			"Dot": icons.Dot, "RowBar": icons.RowBar,
			"RowBarQuiet": icons.RowBarQuiet,
		} {
			require.NotEmpty(t, glyph, "%s: %s is unset", name, field)
			require.Equal(t, 1, lipgloss.Width(glyph), "%s: %s is not one cell", name, field)
		}
		// The truncation marker is a suffix, so it is allowed more than
		// one cell, but it is never empty: text cut to fit always says so.
		require.NotEmpty(t, icons.Truncation, "%s: Truncation is unset", name)
		require.NotEmpty(t, icons.RadioOn, "%s: RadioOn is unset", name)
		require.NotEmpty(t, icons.RadioOff, "%s: RadioOff is unset", name)
	}

	// The default vocabulary keeps the style tokens; the fallbacks
	// replace every private-use icon.
	require.Equal(t, AgentIcon, sets["nerd"].Agent)
	require.Equal(t, ToolFailure, sets["nerd"].Failure)
	for name, icons := range sets {
		for _, glyph := range []string{icons.Agent, icons.MainAgent, icons.Job, icons.Queued} {
			if name == "nerd" {
				continue
			}
			require.False(t, isPrivateUse(glyph), "%s: private-use glyph %q", name, glyph)
		}
	}
	for _, glyph := range []string{
		sets["ascii"].Agent, sets["ascii"].MainAgent, sets["ascii"].Job,
		sets["ascii"].Subagent, sets["ascii"].Queued, sets["ascii"].Model,
		sets["ascii"].Success, sets["ascii"].Failure, sets["ascii"].Cancelled,
		sets["ascii"].ArrowRight, sets["ascii"].Truncation, sets["ascii"].Separator,
		sets["ascii"].Times, sets["ascii"].Newline, sets["ascii"].Up,
		sets["ascii"].Down, sets["ascii"].Dot, sets["ascii"].RadioOn,
		sets["ascii"].RadioOff, sets["ascii"].RowBar, sets["ascii"].RowBarQuiet,
	} {
		for _, r := range glyph {
			require.Less(t, r, rune(0x80), "the ASCII vocabulary holds %q", glyph)
		}
	}
}

// isPrivateUse reports whether a glyph lies in a private-use area, which a
// terminal without a Nerd Font draws as tofu.
func isPrivateUse(glyph string) bool {
	for _, r := range glyph {
		if (r >= 0xE000 && r <= 0xF8FF) || (r >= 0xF0000 && r <= 0xFFFFD) {
			return true
		}
	}
	return false
}

// TestDisplayForReadsEveryOption is #212: the three display options are
// resolved once, together, so a consumer taking the value cannot pick up
// one of them and miss the others.
func TestDisplayForReadsEveryOption(t *testing.T) {
	t.Parallel()

	off := false
	configured := DisplayFor(&config.TUIOptions{
		Icons:      config.IconSetASCII,
		Animations: &off,
		Color:      config.ColorNever,
	})
	require.Equal(t, config.IconSet(config.IconSetASCII), configured.Icons)
	require.False(t, configured.Animates())
	require.True(t, configured.Plain)
	require.Equal(t, anim.ASCIIGlyphs, configured.Glyphs())

	// The nil options block and the zero value both mean the default
	// display: Nerd Font glyphs, animation and colour on.
	unset := DisplayFor(nil)
	require.Equal(t, config.IconSet(config.IconSetNerd), unset.Icons)
	require.True(t, unset.Animates())
	require.False(t, unset.Plain)
	require.Equal(t, anim.UnicodeGlyphs, unset.Glyphs())
	require.True(t, Display{}.Animates())
	require.False(t, Display{}.Plain)
	require.Equal(t, anim.UnicodeGlyphs, Display{}.Glyphs())
}

// TestSetDisplayRebindsBoundGlyphs is #212: a style that carries its own
// mark - a status dot, a radio, a tool's success mark, an arrow, a row
// bar - follows the display, so switching to a fallback vocabulary moves
// every one of them and none is left on the Nerd Font glyph.
func TestSetDisplayRebindsBoundGlyphs(t *testing.T) {
	t.Parallel()

	s := ThemeForProvider("")
	require.Equal(t, NerdIcons.Dot, ansi.Strip(s.Resource.OnlineIcon.String()), "a theme binds the default vocabulary")

	s.SetDisplay(Display{Icons: config.IconSetASCII})
	want := ASCIIIcons
	for name, pair := range map[string][2]string{
		"tool success":       {ansi.Strip(s.ToolCallSuccess.String()), want.Success},
		"tool icon success":  {ansi.Strip(s.Tool.IconSuccess.String()), want.Success},
		"mcp arrow":          {ansi.Strip(s.Tool.MCPArrow.String()), want.ArrowRight},
		"radio on":           {ansi.Strip(s.Radio.On.String()), want.RadioOn},
		"radio off":          {ansi.Strip(s.Radio.Off.String()), want.RadioOff},
		"question check on":  {ansi.Strip(s.Editor.QuestionCheckOn.String()), want.RadioOn},
		"question check off": {ansi.Strip(s.Editor.QuestionCheckOff.String()), want.RadioOff},
		"offline":            {ansi.Strip(s.Resource.OfflineIcon.String()), want.Dot},
		"busy":               {ansi.Strip(s.Resource.BusyIcon.String()), want.Dot},
		"error":              {ansi.Strip(s.Resource.ErrorIcon.String()), want.Dot},
		"online":             {ansi.Strip(s.Resource.OnlineIcon.String()), want.Dot},
		"needs auth":         {ansi.Strip(s.Resource.NeedsAuthIcon.String()), want.Dot},
		"disabled":           {ansi.Strip(s.Resource.DisabledIcon.String()), want.Dot},
		"focused bar":        {s.Messages.UserFocused.GetBorderStyle().Left, want.RowBar},
		"quiet bar":          {s.Messages.UserBlurred.GetBorderStyle().Left, want.RowBarQuiet},
		"tool call bar":      {s.Messages.ToolCallFocused.GetBorderStyle().Left, want.RowBar},
		"tool call quiet bar": {
			s.Messages.ToolCallHovered.GetBorderStyle().Left, want.RowBarQuiet,
		},
	} {
		require.Equal(t, pair[1], pair[0], "%s does not follow the display", name)
		for _, r := range pair[0] {
			require.Less(t, r, rune(0x80), "%s is not seven-bit: %q", name, pair[0])
		}
	}
}
