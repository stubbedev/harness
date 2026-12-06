package dialog

import (
	"fmt"
	"image"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/agent/tools/mcp"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// The pointer gestures belong to the shared picker, so every picker that
// is a list answers them the same way. These tests drive one ordinary
// picker (the option picker behind themes, notifications and reasoning)
// and one two-phase picker (the server managers) through the same
// gestures.

func newPointerTestPicker(t *testing.T, n int) *simplePicker[string] {
	t.Helper()
	st := styles.CharmtonePantera()
	options := make([]pickerOption, n)
	for i := range options {
		value := fmt.Sprintf("v%02d", i)
		options[i] = pickerOption{value: value, title: fmt.Sprintf("Option %02d", i)}
	}
	return newOptionPicker(&common.Common{Styles: &st}, ID("pointer-test"), "Pointer", 0, 40,
		options, "v00", func(value string) Action { return ActionSelectTheme{Name: value} })
}

// drawPointerPicker draws d at a typical terminal size and returns the
// list area it recorded.
func drawPointerPicker(t *testing.T, d *simplePicker[string]) image.Rectangle {
	t.Helper()
	d.Draw(uv.NewScreenBuffer(80, 30), image.Rect(0, 0, 80, 30))
	area := d.listArea()
	require.False(t, area.Empty(), "the drawn picker must report where its list is")
	return area
}

func TestPickerClickSelectsRowUnderPointer(t *testing.T) {
	t.Parallel()

	d := newPointerTestPicker(t, 10)
	area := drawPointerPicker(t, d)

	action := d.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      area.Min.X,
		Y:      area.Min.Y + 2,
		Button: tea.MouseLeft,
	}))
	require.Nil(t, action, "one click only moves the selection")
	value, ok := d.selected()
	require.True(t, ok)
	require.Equal(t, "v02", value)
}

func TestPickerDoubleClickChoosesRowUnderPointer(t *testing.T) {
	t.Parallel()

	d := newPointerTestPicker(t, 10)
	area := drawPointerPicker(t, d)
	click := tea.MouseClickMsg(tea.Mouse{
		X:      area.Min.X + 3,
		Y:      area.Min.Y + 1,
		Button: tea.MouseLeft,
	})

	require.Nil(t, d.HandleMsg(click))
	require.Equal(t, ActionSelectTheme{Name: "v01"}, d.HandleMsg(click),
		"a second click chooses the row, exactly as enter does")
}

func TestPickerHoverMarksRowUnderPointer(t *testing.T) {
	t.Parallel()

	d := newPointerTestPicker(t, 10)
	area := drawPointerPicker(t, d)

	require.Nil(t, d.HandleMsg(tea.MouseMotionMsg(tea.Mouse{X: area.Min.X, Y: area.Min.Y + 3})))
	value, _ := d.selected()
	require.Equal(t, "v03", value, "the row under the pointer is marked before it is clicked")

	// A drag is not a hover: the button is held.
	d.HandleMsg(tea.MouseMotionMsg(tea.Mouse{X: area.Min.X, Y: area.Min.Y + 5, Button: tea.MouseLeft}))
	value, _ = d.selected()
	require.Equal(t, "v03", value)
}

func TestPickerWheelScrollsWithoutMovingSelection(t *testing.T) {
	t.Parallel()

	d := newPointerTestPicker(t, 40)
	area := drawPointerPicker(t, d)
	require.Zero(t, d.list.Offset())

	d.HandleMsg(common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: area.Min.X, Y: area.Min.Y},
		DeltaY: 3,
	})
	require.Equal(t, 3, d.list.Offset())
	value, _ := d.selected()
	require.Equal(t, "v00", value, "the wheel scrolls the view, not the selection")

	// The next frame keeps the offset the wheel chose.
	drawPointerPicker(t, d)
	require.Equal(t, 3, d.list.Offset())
}

func TestPickerIgnoresPointerOutsideItsList(t *testing.T) {
	t.Parallel()

	d := newPointerTestPicker(t, 10)
	drawPointerPicker(t, d)

	require.Nil(t, d.HandleMsg(tea.MouseClickMsg(tea.Mouse{X: 0, Y: 0, Button: tea.MouseLeft})))
	require.Nil(t, d.HandleMsg(tea.MouseMotionMsg(tea.Mouse{X: 0, Y: 0})))
	d.HandleMsg(common.CoalescedWheelMsg{Mouse: tea.Mouse{X: 0, Y: 0}, DeltaY: 3})
	value, _ := d.selected()
	require.Equal(t, "v00", value)
	require.Zero(t, d.list.Offset())
}

// TestPickerHitTestFollowsThePlacement pins that the shared hit test
// reads the frame the dialog drew: it lands on the row under the pointer
// in both placements instead of assuming the floating box's chrome.
func TestPickerHitTestFollowsThePlacement(t *testing.T) {
	// Not parallel: this installs the process placement.
	t.Cleanup(func() { InstallPlacement(config.DialogPlacementBottom) })
	InstallPlacement(config.DialogPlacementTop)

	d := newPointerTestPicker(t, 10)
	area := drawPointerPicker(t, d)

	require.Nil(t, d.HandleMsg(tea.MouseClickMsg(tea.Mouse{
		X:      area.Min.X,
		Y:      area.Min.Y + 3,
		Button: tea.MouseLeft,
	})))
	value, _ := d.selected()
	require.Equal(t, "v03", value)
}

func TestServersDialogAcceptsPointerGestures(t *testing.T) {
	t.Parallel()

	d := NewMCPServers(newServersTestCommon(), map[string]mcp.ClientInfo{})
	d.Draw(uv.NewScreenBuffer(80, 30), image.Rect(0, 0, 80, 30))
	area := d.listArea()
	require.False(t, area.Empty())

	// A server row carries its status line, so each row is two lines and
	// the second one starts two lines down.
	click := tea.MouseClickMsg(tea.Mouse{X: area.Min.X, Y: area.Min.Y + 2, Button: tea.MouseLeft})
	require.Nil(t, d.HandleMsg(click))
	item, ok := d.list.SelectedItem().(PickerItem)
	require.True(t, ok)
	require.Equal(t, d.listNames[1], item.Label(), "the click selects the row under the pointer")

	require.Nil(t, d.HandleMsg(click))
	require.Equal(t, pickerPhaseDetail, d.phase, "a second click opens the row, as enter does")
}
