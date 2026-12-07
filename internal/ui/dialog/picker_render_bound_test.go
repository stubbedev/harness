package dialog

import (
	"fmt"
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/list"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// countingPickerItem records every Render call so a test can count the work
// a picker does per frame. Its output depends only on its immutable label,
// so the list may freeze it once rendered.
type countingPickerItem struct {
	*list.Versioned
	label   string
	renders *int
}

func (c *countingPickerItem) Filter() string { return c.label }

func (c *countingPickerItem) Render(int) string {
	*c.renders++
	return c.label
}

func (c *countingPickerItem) Finished() bool { return true }

// newCountingPicker builds a simple picker holding n counting rows and
// returns it with the shared render counter. The first row carries a "q"
// that no other row does, so a single keystroke can narrow the list to it.
func newCountingPicker(t *testing.T, n int) (*simplePicker[string], *int) {
	t.Helper()
	s := styles.CharmtonePantera()
	com := &common.Common{Styles: &s}
	p := newSimplePicker[string](com, ThemesID, "Test", 0, 20, nil, carryCmd)
	renders := 0
	items := make([]list.FilterableItem, n)
	for i := range n {
		label := fmt.Sprintf("item-%05d", i)
		if i == 0 {
			label += "q"
		}
		items[i] = &countingPickerItem{
			Versioned: list.NewVersioned(),
			label:     label,
			renders:   &renders,
		}
	}
	p.list.SetItems(items...)
	return p, &renders
}

func drawCountingPicker(p *simplePicker[string]) {
	scr := uv.NewScreenBuffer(fitTerminalCols, tallTerminalRows)
	p.Draw(scr, image.Rect(0, 0, fitTerminalCols, tallTerminalRows))
}

// TestPickerFilterKeystrokeIsBounded pins that a filter keystroke renders a
// viewport's worth of rows, not the whole list. It narrows the list to one
// row (dropping every other row's cached render) and then widens it back,
// so the widen keystroke must render again every row the list re-admits. The
// same keystroke must cost the same whether the list holds tens or thousands
// of rows.
func TestPickerFilterKeystrokeIsBounded(t *testing.T) {
	t.Parallel()

	const (
		smallList = 60
		bigList   = 3000
	)

	// widenRenders returns how many rows a single widen keystroke renders
	// over a list of n rows.
	widenRenders := func(n int) int {
		p, renders := newCountingPicker(t, n)
		// Open mid-typing so the opening draw is bounded as well.
		p.beginFilterTyping()
		drawCountingPicker(p)

		// Narrow to the single row carrying "q", which drops every other
		// row's cached render.
		p.HandleMsg(tea.KeyPressMsg{Code: 'q', Text: "q"})
		drawCountingPicker(p)

		// Widen back to the whole list: the keystroke under test.
		*renders = 0
		p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyBackspace})
		drawCountingPicker(p)
		return *renders
	}

	small := widenRenders(smallList)
	big := widenRenders(bigList)

	// A keystroke's render count is bound by the viewport, not the list
	// length, so it does not grow when the list grows.
	require.Equal(t, small, big,
		"per-keystroke row renders must not grow with the number of items: small=%d big=%d", small, big)
	require.Less(t, big, bigList/10,
		"a widen keystroke must not render the whole list: %d of %d rows", big, bigList)
}
