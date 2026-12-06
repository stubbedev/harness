package styles

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/ui/anim"
)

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
