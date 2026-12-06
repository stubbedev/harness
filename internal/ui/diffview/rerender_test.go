package diffview

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A diff is rendered once per frame while a panel resizes, so a re-render
// of unchanged content must produce the same bytes without copying the
// file contents again.
func TestStringIsStableAcrossRerenders(t *testing.T) {
	t.Parallel()

	before := strings.ReplaceAll("func main() {\n\tprintln(1)\n}\n", "\n", "\r\n")
	after := "func main() {\n\tprintln(2)\n}\n"

	dv := New().Before("a.go", before).After("a.go", after).Width(80)

	first := dv.String()
	for range 3 {
		require.Equal(t, first, dv.String())
	}
	require.Contains(t, first, "println")
	require.NotContains(t, first, "\r")
	require.NotContains(t, first, "\t")
}

// Changing the tab width after a render must re-normalise, so the same
// view can be reused rather than rebuilt.
func TestTabWidthChangeRenormalises(t *testing.T) {
	t.Parallel()

	dv := New().Before("a.go", "a\tb\n").After("a.go", "a\tc\n").Width(80).TabWidth(2)
	require.Contains(t, dv.String(), "a  b")

	dv.TabWidth(4)
	require.Contains(t, dv.String(), "a    b")
}

func BenchmarkStringWarmRerender(b *testing.B) {
	body := strings.Repeat("line of text that is unchanged in the diff\n", 200)
	dv := New().
		Before("a.go", body).
		After("a.go", body+"one changed line\n").
		Width(120)

	_ = dv.String()
	b.ReportAllocs()
	for b.Loop() {
		benchSink = dv.String()
	}
}

var benchSink string
