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

// Icons is the icon vocabulary the TUI draws its marks from: the glyph
// for every place a surface shows an icon instead of a word. The whole
// vocabulary is one value, so a terminal without a Nerd Font, or without
// Unicode at all, gets its fallback everywhere at once rather than each
// site choosing its own.
type Icons struct {
	// Agent marks a subagent row in the background tasks strip.
	Agent string
	// MainAgent marks the pinned main-session row.
	MainAgent string
	// Job marks a background shell job's row.
	Job string
	// Subagent marks a subagent dispatch.
	Subagent string
	// Queued marks a prompt queued behind the running turn.
	Queued string
	// Model marks the model information.
	Model string
	// Success marks a settled, successful item.
	Success string
	// Failure marks a failed item, where colour alone would be the
	// only cue.
	Failure string
	// Cancelled marks a canceled item, likewise.
	Cancelled string
	// ArrowRight separates a source from what it leads to.
	ArrowRight string
	// Truncation marks text cut to fit the width. It is a suffix, not
	// an icon, so the ASCII set spells it out.
	Truncation string
	// Separator sits between the clauses of a summary line.
	Separator string
	// Times prefixes how often a call kind ran ("Shell ×3").
	Times string
	// Newline stands in for a line break inside a value flattened to
	// one line.
	Newline string
	// Up and Down count the rows hidden above and below a window.
	Up   string
	Down string
	// Dot marks a resource's status; the colour says which one.
	Dot string
	// RadioOn and RadioOff mark a selected and an unselected option.
	RadioOn  string
	RadioOff string
	// RowBar is the bar marking a focused transcript row; RowBarQuiet
	// the lighter one marking an unfocused or hovered row.
	RowBar      string
	RowBarQuiet string
}

var (
	// NerdIcons is the default vocabulary: Nerd Font marks where the
	// style tokens carry a private-use icon, plain Unicode symbols
	// elsewhere.
	NerdIcons = Icons{
		Agent:       AgentIcon,
		MainAgent:   MainAgentIcon,
		Job:         JobIcon,
		Subagent:    SubagentIcon,
		Queued:      QueuedIcon,
		Model:       ModelIcon,
		Success:     ToolSuccess,
		Failure:     ToolFailure,
		Cancelled:   ToolCancelled,
		ArrowRight:  ArrowRightIcon,
		Truncation:  "…",
		Separator:   "·",
		Times:       "×",
		Newline:     "¶",
		Up:          "↑",
		Down:        "↓",
		Dot:         "●",
		RadioOn:     RadioOn,
		RadioOff:    RadioOff,
		RowBar:      "▌",
		RowBarQuiet: "│",
	}

	// UnicodeIcons is the fallback for terminals without a Nerd Font:
	// no private-use glyphs, so an unpatched font still draws every
	// mark.
	UnicodeIcons = Icons{
		Agent:       "●",
		MainAgent:   "⌂",
		Job:         "▣",
		Subagent:    SubagentIcon,
		Queued:      "○",
		Model:       ModelIcon,
		Success:     ToolSuccess,
		Failure:     ToolFailure,
		Cancelled:   ToolCancelled,
		ArrowRight:  ArrowRightIcon,
		Truncation:  "…",
		Separator:   "·",
		Times:       "×",
		Newline:     "¶",
		Up:          "↑",
		Down:        "↓",
		Dot:         "●",
		RadioOn:     RadioOn,
		RadioOff:    RadioOff,
		RowBar:      "▌",
		RowBarQuiet: "│",
	}

	// ASCIIIcons is the fallback for terminals and readers that cannot
	// render the others: every mark is 7-bit ASCII and one cell wide.
	ASCIIIcons = Icons{
		Agent:       "*",
		MainAgent:   "#",
		Job:         "$",
		Subagent:    "*",
		Queued:      "~",
		Model:       "=",
		Success:     "+",
		Failure:     "x",
		Cancelled:   "!",
		ArrowRight:  ">",
		Truncation:  "...",
		Separator:   "|",
		Times:       "x",
		Newline:     "|",
		Up:          "^",
		Down:        "v",
		Dot:         "*",
		RadioOn:     "(x)",
		RadioOff:    "( )",
		RowBar:      "|",
		RowBarQuiet: "|",
	}
)

// Animates reports whether the frame clock ticks spinners.
func (d Display) Animates() bool { return !d.Static }

// Marks returns the icon vocabulary for the glyph set: Nerd Font icons on
// the default set, plain Unicode without private-use glyphs on the
// Unicode set, 7-bit ASCII on the ASCII set.
func (d Display) Marks() Icons {
	switch d.Icons {
	case config.IconSetASCII:
		return ASCIIIcons
	case config.IconSetUnicode:
		return UnicodeIcons
	default:
		return NerdIcons
	}
}

// Glyphs returns the spinner vocabulary for the glyph set: braille pulse
// frames and a symbol scramble on Unicode terminals, a printable ASCII
// spinner and alphabet on 7-bit ones.
func (d Display) Glyphs() anim.GlyphSet {
	if d.Icons == config.IconSetASCII {
		return anim.ASCIIGlyphs
	}
	return anim.UnicodeGlyphs
}
