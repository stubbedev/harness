package dialog

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/keys"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// The notification picker opens on the configured style, not the one
// after it.
func TestNotificationsPreselectsConfiguredStyle(t *testing.T) {
	t.Parallel()

	s := styles.CharmtonePantera()
	cfg := &config.Config{Options: &config.Options{Notifications: "bell"}}
	com := &common.Common{Workspace: &stubWorkspace{cfg: cfg}, Styles: &s}

	p, ok := NewNotifications(com).(*simplePicker[string])
	require.True(t, ok)
	item, ok := p.list.SelectedItem().(PickerItem)
	require.True(t, ok)
	require.Equal(t, "bell", item.Value())
}

// TestPickersHintTheBindingTheyRoute pins issue #159: the hint came from
// dialog.up_down while the selection moved on dialog.next and
// dialog.previous, so rebinding one of them made the hint lie or the
// movement invisible.
func TestPickersHintTheBindingTheyRoute(t *testing.T) {
	// Not parallel: this installs the process keymap.
	t.Cleanup(func() { keys.Install(nil) })
	keys.Install(map[string][]string{
		"dialog.next":     {"j"},
		"dialog.previous": {"k"},
	})

	p := newPointerTestPicker(t, 5)
	require.Equal(t, []string{"j"}, p.keyMap.Next.Keys())

	p.HandleMsg(tea.KeyPressMsg{Code: 'j', Text: "j"})
	value, _ := p.selected()
	require.Equal(t, "v01", value, "the rebound key moves the selection")

	p.HandleMsg(tea.KeyPressMsg{Code: 'k', Text: "k"})
	value, _ = p.selected()
	require.Equal(t, "v00", value)

	// The arrow key is no longer one of the picker's moves once the
	// binding has moved, and the hint names the binding that is routed.
	p.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	value, _ = p.selected()
	require.Equal(t, "v00", value, "a key the picker does not route must not move it")
	require.NotContains(t, helpDescs(p.ShortHelp()), "choose")
	require.Contains(t, helpDescs(p.ShortHelp()), p.keyMap.Next.Help().Desc)
}

// TestPickersRenderAnEmptyState pins issue #162: filtering a picker down
// to nothing used to leave a bare title and input box with no
// explanation.
func TestPickersRenderAnEmptyState(t *testing.T) {
	t.Parallel()

	d := newTestThemes(t, "")
	typeFilter(d, "no-such-theme")
	require.Empty(t, d.list.FilteredItems())

	rows := drawDialogRows(d, fitTerminalCols, tallTerminalRows)
	require.GreaterOrEqual(t, rowIndex(rows, pickerEmptyText), 0,
		"a picker with nothing to show says so:\n%s", strings.Join(rows, "\n"))

	// The row goes away as soon as something matches again.
	typeFilter(d, "")
	d.list.SetFilter("")
	rows = drawDialogRows(d, fitTerminalCols, tallTerminalRows)
	require.Equal(t, -1, rowIndex(rows, pickerEmptyText))
}
