package styles

import (
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/ui/anim"
)

// Display is the vocabulary the TUI emits: the glyph set, whether the
// frame clock animates and whether colour is emitted at all. It is
// resolved once from options.tui (see [DisplayFor]) and carried by the
// settings each surface is built from, so no glyph, tick or colour can
// bypass the configured fallbacks.
//
// The zero value is the default display - Nerd Font glyphs, animation on,
// colour on - so a component built without options still draws what it
// drew before the options existed.
type Display struct {
	// Icons is the glyph set in effect (options.tui.icons). Empty means
	// the default, [config.IconSetNerd].
	Icons config.IconSet
	// Static renders spinners on one frame instead of ticking the frame
	// clock (options.tui.animations off).
	Static bool
	// Plain emits no colour at all (options.tui.color never).
	Plain bool
}

// DisplayFor resolves the display settings in effect for a TUI options
// block; a nil block means every default. It is the one place the three
// options are read, so a consumer that takes the [Display] value cannot
// pick up one of them and miss the others.
func DisplayFor(t *config.TUIOptions) Display {
	return Display{
		Icons:  t.IconSet(),
		Static: !t.AnimationsEnabled(),
		Plain:  t.ColorMode() == config.ColorNever,
	}
}

// Animates reports whether the frame clock ticks spinners.
func (d Display) Animates() bool { return !d.Static }

// Glyphs returns the spinner vocabulary for the glyph set: braille pulse
// frames and a symbol scramble on Unicode terminals, a printable ASCII
// spinner and alphabet on 7-bit ones.
func (d Display) Glyphs() anim.GlyphSet {
	if d.Icons == config.IconSetASCII {
		return anim.ASCIIGlyphs
	}
	return anim.UnicodeGlyphs
}
