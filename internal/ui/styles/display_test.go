package styles

import (
	"testing"

	"charm.land/lipgloss/v2"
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
		} {
			require.NotEmpty(t, glyph, "%s: %s is unset", name, field)
			require.Equal(t, 1, lipgloss.Width(glyph), "%s: %s is not one cell", name, field)
		}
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
		sets["ascii"].ArrowRight,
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
