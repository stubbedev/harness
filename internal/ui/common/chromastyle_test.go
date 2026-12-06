package common

import (
	"testing"

	"github.com/alecthomas/chroma/v2"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// The theme is applied by mutating the shared *Styles value, so the memo
// cannot notice a change on its own: whoever applies a theme must
// invalidate it, and the invalidation must actually produce a new style.
func TestInvalidateChromaStylePicksUpAnInPlaceThemeChange(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	shared := &sty
	before := ChromaStyle(shared, nil).Get(chroma.Keyword).Colour

	*shared = styles.ThemeFromConfig("gruvbox-dark")
	InvalidateChromaStyle()
	after := ChromaStyle(shared, nil).Get(chroma.Keyword).Colour

	require.NotEqual(t, before, after, "a new theme must produce a new chroma style")
}
