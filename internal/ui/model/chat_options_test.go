package model

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// chatOptionsForTest resolves the transcript options from a config
// carrying the given TUI options, the way the model does at construction.
func chatOptionsForTest(tui *config.TUIOptions) ChatOptions {
	return ChatOptionsFor(&config.Config{Options: &config.Options{TUI: tui}})
}

// TestCompactModeChangesRenderedToolRow is #170: a configured
// options.tui.compact_mode changes the row a tool call renders as, applied
// by the install path so the call site does not have to remember it.
func TestCompactModeChangesRenderedToolRow(t *testing.T) {
	t.Parallel()

	render := func(compact bool) string {
		u := newTestUI()
		u.chat.opts = chatOptionsForTest(&config.TUIOptions{CompactMode: compact})
		u.chat.SetMessages("", commandToolItem(u, "t1", "ls"))
		item := u.chat.ToolItem("t1")
		require.NotNil(t, item)
		// Every row is a one-liner collapsed, so open the call to see the
		// layout the option picks.
		item.SetExpansionLevel(1)
		return ansi.Strip(item.Render(100))
	}

	off := render(false)
	on := render(true)
	require.NotEqual(t, off, on, "the configured compact mode must change the rendered row")
	require.Greater(t, strings.Count(off, "\n"), strings.Count(on, "\n"),
		"compact renders the header alone, the default renders the call's body")
}

// TestColorNeverStripsTheFrame is #212: options.tui.color never leaves no
// colour in the frame, whatever component drew it.
func TestColorNeverStripsTheFrame(t *testing.T) {
	t.Parallel()

	render := func(display styles.Display) string {
		u := newFrameTestUI(t)
		u.chat.opts.Display = display
		u.chat.SetMessages("", commandToolItem(u, "t1", "ls"))
		u.updateLayoutAndSize()
		return u.View().Content
	}

	colored := render(styles.Display{})
	require.Contains(t, colored, "\x1b[", "the default display emits colour")
	require.NotContains(t, render(styles.Display{Plain: true}), "\x1b[",
		"options.tui.color never emits no colour at all")
}

// TestAnimationsOffStopTheFrameClock is #212: with animations off the
// shared clock never arms, so spinners keep the frame they were built with.
func TestAnimationsOffStopTheFrameClock(t *testing.T) {
	t.Parallel()

	u, _, _ := newAnimTestUI(t)
	require.NotNil(t, u.chat.EnsureAnimating(), "the default display animates")

	u.chat.opts.Display.Static = true
	require.Nil(t, u.chat.EnsureAnimating(), "animations off must not arm the clock")
	require.False(t, u.chat.animRunning)
}

// TestASCIIIconSetReplacesTheLogoMark is #212: the icon set reaches the
// logo, whose block art a 7-bit terminal cannot draw.
func TestASCIIIconSetReplacesTheLogoMark(t *testing.T) {
	t.Parallel()

	render := func(display styles.Display) string {
		u := newTestUI()
		u.chat.opts.Display = display
		u.setState(uiLanding, uiFocusEditor)
		u.updateLayoutAndSize()
		return ansi.Strip(u.landingView())
	}

	block := render(styles.Display{})
	require.Contains(t, block, "█")

	ascii := render(styles.Display{Icons: config.IconSetASCII})
	require.NotEqual(t, block, ascii)
	require.NotContains(t, ascii, "█", "the ASCII glyph set must not draw block art")
	require.Contains(t, ascii, "H")
}
