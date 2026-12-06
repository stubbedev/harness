package anim

import (
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
)

// TestFrameInterval covers the shared animation clock: every Anim in the
// UI is driven by a single tea.Tick chain at this interval.
func TestFrameInterval(t *testing.T) {
	t.Parallel()
	require.Equal(t, time.Second/time.Duration(fps), FrameInterval())
}

// TestAdvanceMovesStep verifies that each Advance call advances the frame
// step counter and wraps it so the prerendered frames loop.
func TestAdvanceMovesStep(t *testing.T) {
	t.Parallel()

	a := New(Settings{ID: "test", Size: 5})

	require.Equal(t, int64(0), a.framesSinceStart.Load())
	for range prerenderedFrames * 3 {
		require.True(t, a.Advance(), "an advance must report that output changed")
	}
	require.Equal(t, int64(prerenderedFrames*3), a.framesSinceStart.Load(),
		"every frame must be counted")
	require.Less(t, int(a.step.Load()), len(a.cyclingFrames),
		"step must wrap within the prerendered frame range")
}

// TestAdvanceInitializesBirth verifies that the birth animation completes
// after maxBirthSteps frames and that the ellipsis only animates once all
// characters have been initialized.
func TestAdvanceInitializesBirth(t *testing.T) {
	t.Parallel()

	a := New(Settings{ID: "test", Size: 5, Label: "Generating"})
	require.False(t, a.initialized.Load())

	ellipsisBefore := int(a.ellipsisStep.Load())
	for range maxBirthSteps - 1 {
		a.Advance()
	}
	require.False(t, a.initialized.Load(), "birth must not complete before maxBirthSteps frames")

	a.Advance()
	require.True(t, a.initialized.Load())

	for i := 1; i <= ellipsisAnimSpeed*2; i++ {
		a.Advance()
	}
	require.NotEqual(t, ellipsisBefore, int(a.ellipsisStep.Load()),
		"the ellipsis must animate once initialized")
}

// TestAdvanceIndependentInstances verifies that two Anim instances advance
// their own counters; the shared clock simply calls Advance on each.
func TestAdvanceIndependentInstances(t *testing.T) {
	t.Parallel()

	a1 := New(Settings{ID: "a1", Size: 5})
	a2 := New(Settings{ID: "a2", Size: 5})

	a1.Advance()
	require.Equal(t, int64(1), a1.framesSinceStart.Load())
	require.Equal(t, int64(0), a2.framesSinceStart.Load())

	a2.Advance()
	require.Equal(t, int64(1), a2.framesSinceStart.Load())
}

// TestCacheSeparatesScrambleModes covers the shared cache entry between a
// scrambled spinner and a label-only one. Both orders matter: whichever mode
// populates the entry first imposes its frame width on the other, and a width
// wider than the cached frames is indexed past the end of cyclingFrames.
func TestCacheSeparatesScrambleModes(t *testing.T) {
	t.Parallel()

	settings := func(noScramble bool) Settings {
		return Settings{Size: 12, Label: "Working", NoScramble: noScramble}
	}

	t.Run("LabelOnlyFirst", func(t *testing.T) {
		t.Parallel()
		labelOnly := New(settings(true))
		scrambled := New(settings(false))

		require.Equal(t, 12+labelGapWidth+len("Working"), scrambled.width,
			"the scrambled spinner must keep the width of its own mode")
		require.Equal(t, len("Working"), labelOnly.width,
			"the label-only spinner has no cycling cells")
		require.NotPanics(t, func() { scrambled.Render(); labelOnly.Render() })
	})

	t.Run("ScrambledFirst", func(t *testing.T) {
		t.Parallel()
		scrambled := New(settings(false))
		labelOnly := New(settings(true))

		require.Equal(t, len("Working"), labelOnly.width,
			"the label-only spinner must not inherit the cycling width")
		require.NotPanics(t, func() { labelOnly.Render(); scrambled.Render() })
	})
}

// TestGlyphSets verifies the two glyph vocabularies: the Unicode set keeps the
// braille and currency glyphs, the ASCII set is a complete printable-ASCII
// fallback for terminals that cannot render them.
func TestGlyphSets(t *testing.T) {
	t.Parallel()

	require.NotEmpty(t, UnicodeGlyphs.Pulse)
	require.NotEmpty(t, UnicodeGlyphs.Scramble)
	require.Equal(t, UnicodeGlyphs.Pulse, DefaultPulseGlyphs)

	require.NotEmpty(t, ASCIIGlyphs.Pulse)
	require.NotEmpty(t, ASCIIGlyphs.Scramble)
	for _, glyph := range ASCIIGlyphs.Pulse {
		for _, r := range glyph {
			require.Lessf(t, r, rune(0x7f), "pulse glyph %q must be ASCII", glyph)
		}
	}
	for _, r := range ASCIIGlyphs.Scramble {
		require.Lessf(t, r, rune(0x7f), "scramble rune %q must be ASCII", r)
	}
}

// TestASCIIGlyphsRender verifies that the ASCII vocabulary reaches both the
// pulse frames and the scrambled runes, so a no-Unicode caller never sees a
// braille or currency glyph.
func TestASCIIGlyphsRender(t *testing.T) {
	t.Parallel()

	pulse := New(Settings{ID: "ascii-pulse", Glyphs: ASCIIGlyphs})
	require.NotPanics(t, func() { pulse.Render() })
	for _, frame := range pulse.cyclingFrames {
		require.Contains(t, ASCIIGlyphs.Pulse, ansi.Strip(frame[0]))
	}

	scrambled := New(Settings{ID: "ascii-scramble", Size: 8, Glyphs: ASCIIGlyphs})
	for range prerenderedFrames {
		for _, r := range ansi.Strip(scrambled.Render()) {
			require.Lessf(t, r, rune(0x7f), "render must stay ASCII")
		}
		scrambled.Advance()
	}
}
