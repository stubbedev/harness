package list

import (
	"image"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// The cached parse must produce exactly what an uncached highlight
// produces, for every range and after the content or size changes.
func TestHighlightCacheMatchesUncached(t *testing.T) {
	t.Parallel()

	content := "\x1b[31mred\x1b[0m plain\nsecond line\nthird line"
	area := image.Rect(0, 0, 40, 3)

	for _, rng := range [][4]int{
		{0, 0, 0, 3},
		{0, 2, 2, 5},
		{1, 0, 1, 40},
		{2, 4, 2, -1},
	} {
		cache := HighlightCache{}
		for range 3 {
			require.Equal(t,
				Highlight(content, area, rng[0], rng[1], rng[2], rng[3], nil),
				cache.Highlight(content, area, rng[0], rng[1], rng[2], rng[3], nil),
			)
		}
	}

	cache := HighlightCache{}
	_ = cache.Highlight(content, area, 0, 0, 0, 3, nil)
	other := "totally different content\nwith two lines"
	require.Equal(t,
		Highlight(other, area, 0, 0, 0, 5, nil),
		cache.Highlight(other, area, 0, 0, 0, 5, nil),
	)
}

// A selection drag re-highlights the same items with a new range on every
// mouse event; the parse must not be repeated.
func BenchmarkHighlightCacheDrag(b *testing.B) {
	content := strings.Repeat("\x1b[38;5;201mstyled\x1b[0m message text here\n", 20)
	area := image.Rect(0, 0, 80, 20)
	cache := HighlightCache{}
	cache.Highlight(content, area, 0, 0, 0, 10, nil)

	b.ReportAllocs()
	for b.Loop() {
		sink = cache.Highlight(content, area, 0, 0, 5, 40, nil)
	}
}

var sink string
