package dialog

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/agent/tools/mcp"
)

// The two-phase pickers keep their filter input focused in both phases,
// so a key that types must never be read as navigation. Back used to
// match "h" and any backspace, which made the detail filter impossible
// to type into and every typo a step back to the previous phase.

// enterRewindDetail opens the mode picker of a rewind over the newest
// turn.
func enterRewindDetail(t *testing.T) *Rewind {
	t.Helper()
	r := newRewindForTest(t)
	r.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	r.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, pickerPhaseDetail, r.phase)
	return r
}

// TestRewindDetailFilterTypesH verifies "h" is a filter character in
// the mode picker rather than the back key.
func TestRewindDetailFilterTypesH(t *testing.T) {
	t.Parallel()

	r := enterRewindDetail(t)
	r.HandleMsg(tea.KeyPressMsg{Code: 'h', Text: "h"})

	require.Equal(t, pickerPhaseDetail, r.phase, "typing must not leave the detail phase")
	require.Equal(t, "h", r.input.Value())
}

// TestRewindDetailBackspaceEditsFilter verifies backspace deletes typed
// filter text instead of leaving the detail phase, and only steps back
// once the filter is empty.
func TestRewindDetailBackspaceEditsFilter(t *testing.T) {
	t.Parallel()

	r := enterRewindDetail(t)
	r.HandleMsg(tea.KeyPressMsg{Code: 'h', Text: "h"})

	r.HandleMsg(tea.KeyPressMsg{Code: tea.KeyBackspace})
	require.Equal(t, pickerPhaseDetail, r.phase, "backspace must delete the filter first")
	require.Empty(t, r.input.Value())

	r.HandleMsg(tea.KeyPressMsg{Code: tea.KeyBackspace})
	require.Equal(t, pickerPhaseList, r.phase, "backspace on an empty filter steps back")
}

// TestMCPServersDetailFilterTypesH verifies the shared picker behaves
// the same in the server managers' detail view.
func TestMCPServersDetailFilterTypesH(t *testing.T) {
	t.Parallel()

	d := NewMCPServers(newServersTestCommon(), map[string]mcp.ClientInfo{})
	d.HandleMsg(tea.KeyPressMsg{Code: 'a', Text: "a"})
	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, pickerPhaseDetail, d.phase)

	d.HandleMsg(tea.KeyPressMsg{Code: 'h', Text: "h"})
	require.Equal(t, pickerPhaseDetail, d.phase, "typing must not leave the detail phase")
	require.Equal(t, "h", d.input.Value())

	d.HandleMsg(tea.KeyPressMsg{Code: tea.KeyBackspace})
	require.Equal(t, pickerPhaseDetail, d.phase, "backspace must delete the filter first")
	require.Empty(t, d.input.Value())
}

// TestTwoPhasePickerHintsOneLabelPerEsc pins issue #160: the detail
// phase hinted both Back and Close, which bind the same key, so esc
// carried two labels and one of them was wrong. In the detail phase esc
// goes back, so that is the only thing it says.
func TestTwoPhasePickerHintsOneLabelPerEsc(t *testing.T) {
	t.Parallel()

	r := newRewindForTest(t)
	list := helpDescs(r.ShortHelp())
	require.Contains(t, list, r.keyMap.Close.Help().Desc)
	require.NotContains(t, list, r.keyMap.Back.Help().Desc)

	r.HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	r.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.Equal(t, pickerPhaseDetail, r.phase)

	detail := helpDescs(r.ShortHelp())
	require.Contains(t, detail, r.keyMap.Back.Help().Desc)
	require.NotContains(t, detail, r.keyMap.Close.Help().Desc,
		"esc goes back here, so the close label would be a second name for the same key")
}
