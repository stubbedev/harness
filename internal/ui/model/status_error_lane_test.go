package model

import (
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/util"
)

// newLaneStatus is a status bar with no UI around it: the lanes are a
// property of the widget, so they are tested without one.
func newLaneStatus() *Status {
	return NewStatus(common.DefaultCommon(nil), &flipKM{desc: "tab"})
}

// drawStatus renders the status bar for an area rows high and returns the
// screen's text, one string per row.
func drawStatus(t *testing.T, s *Status, width, rows int) []string {
	t.Helper()
	scr := uv.NewScreenBuffer(width, rows)
	s.Draw(scr, uv.Rect(0, 0, width, rows))
	return strings.Split(ansi.Strip(scr.Render()), "\n")
}

// TestErrorLaneIsStickyAndFullText pins #198: an error arms no clear, does
// not take the transient lane, and is drawn in full instead of being cut
// to one row.
func TestErrorLaneIsStickyAndFullText(t *testing.T) {
	t.Parallel()
	s := newLaneStatus()

	cmd := s.ShowInfoMsg(util.InfoMsg{
		Type: util.InfoTypeError,
		Msg:  "Agent run failed: provider overloaded, giving up after three retries",
	})
	require.Nil(t, cmd, "an error must arm no TTL")
	require.True(t, s.HasError(), "an error must land in the sticky slot")
	require.True(t, s.msg.IsEmpty(), "an error must not take the transient lane")

	rows := s.ExtraRows(40)
	require.Greater(t, rows, 1, "a long error wraps instead of being cut to one line")

	drawn := strings.Join(drawStatus(t, s, 40, rows+1), " ")
	require.Contains(t, drawn, "overloaded", "the whole error must be on screen")
	require.Contains(t, drawn, "three retries", "the tail of the error must survive")
	require.NotContains(t, drawn, "…", "nothing is elided at this width")
}

// TestErrorLaneSurvivesToastsAndClears pins #198 the other way round: a
// toast neither displaces the error nor clears it, and only an explicit
// dismissal does.
func TestErrorLaneSurvivesToastsAndClears(t *testing.T) {
	t.Parallel()
	s := newLaneStatus()

	s.ShowInfoMsg(util.InfoMsg{Type: util.InfoTypeError, Msg: "boom"})
	require.NotNil(t, s.ShowInfoMsg(util.InfoMsg{Type: util.InfoTypeInfo, Msg: "saved"}),
		"a transient message keeps its own TTL")
	require.Equal(t, "saved", s.msg.Msg)
	require.True(t, s.HasError(), "a toast must not displace the error")

	s.ClearInfoMsg()
	require.True(t, s.HasError(), "clearing the toast must not clear the error")

	require.True(t, s.DismissError(), "the dismiss key drops the error")
	require.False(t, s.HasError())
	require.False(t, s.DismissError(), "dismissing an empty slot reports nothing to dismiss")
}

// TestStatusDrawsBothLanesWithoutSharingARow pins #198's layout rule: the
// error keeps the rows above the hints, the toast borrows the hint row,
// so both are readable at once.
func TestStatusDrawsBothLanesWithoutSharingARow(t *testing.T) {
	t.Parallel()
	s := newLaneStatus()
	s.ShowInfoMsg(util.InfoMsg{Type: util.InfoTypeError, Msg: "boom failure"})
	s.SetInfoMsg(util.InfoMsg{Type: util.InfoTypeSuccess, Msg: "saved"})

	rows := s.ExtraRows(40) + 1
	lines := drawStatus(t, s, 40, rows)
	require.Len(t, lines, rows)
	require.Contains(t, lines[0], "boom", "the error sits above the hints")
	require.Contains(t, lines[rows-1], "saved", "the toast sits on the hint row")
	for _, line := range lines {
		require.False(t, strings.Contains(line, "boom") && strings.Contains(line, "saved"),
			"the two lanes never share a row")
	}
}

// TestStatusLanesShrinkWithoutAnError pins that the sticky lane costs no
// rows when it is empty: the layout reserves exactly what is drawn.
func TestStatusLanesShrinkWithoutAnError(t *testing.T) {
	t.Parallel()
	s := newLaneStatus()
	require.Zero(t, s.ExtraRows(40))

	s.SetInfoMsg(util.InfoMsg{Type: util.InfoTypeWarn, Msg: "retrying"})
	require.Zero(t, s.ExtraRows(40), "a transient message costs the hints no rows")

	s.SetError(util.InfoMsg{Msg: "boom"})
	require.Equal(t, 1, s.ExtraRows(40))

	s.ClearError()
	require.Zero(t, s.ExtraRows(40))
}

// TestStatusInfoLineIsFormattedOnce pins #229: the rendered line is
// memoized on its inputs, so a steady frame does no string work and every
// input that changes the output rebuilds it.
func TestStatusInfoLineIsFormattedOnce(t *testing.T) {
	t.Parallel()
	com := common.DefaultCommon(nil)
	s := NewStatus(com, &flipKM{desc: "tab"})
	s.ShowInfoMsg(util.InfoMsg{Type: util.InfoTypeInfo, Msg: "hello world"})

	drawStatus(t, s, 60, 1)
	require.Equal(t, uint64(1), s.toastLine.renders)
	drawStatus(t, s, 60, 1)
	require.Equal(t, uint64(1), s.toastLine.renders,
		"a steady frame must not reformat the line")

	// The width is part of the memo key.
	drawStatus(t, s, 30, 1)
	require.Equal(t, uint64(2), s.toastLine.renders)

	// So is the message, together with its severity.
	s.SetInfoMsg(util.InfoMsg{Type: util.InfoTypeWarn, Msg: "hello world"})
	drawStatus(t, s, 30, 1)
	require.Equal(t, uint64(3), s.toastLine.renders, "the severity is part of the key")

	s.SetInfoMsg(util.InfoMsg{Type: util.InfoTypeWarn, Msg: "hello again"})
	drawStatus(t, s, 30, 1)
	require.Equal(t, uint64(4), s.toastLine.renders, "the message is part of the key")

	// A theme switch re-renders the line in the new colours.
	com.Styles.Status.WarnMessage = com.Styles.Status.WarnMessage.Foreground(lipgloss.Color("#123456"))
	drawStatus(t, s, 30, 1)
	require.Equal(t, uint64(5), s.toastLine.renders, "a style change re-renders the line")
}

// TestStatusErrorLineIsFormattedOnce pins #229 for the sticky lane, whose
// rows the layout also asks for: measuring must not re-wrap the error on
// every frame.
func TestStatusErrorLineIsFormattedOnce(t *testing.T) {
	t.Parallel()
	s := newLaneStatus()
	s.SetError(util.InfoMsg{Msg: strings.Repeat("boom ", 40)})

	rows := s.ExtraRows(40)
	require.Greater(t, rows, 1)
	require.Equal(t, uint64(1), s.errorLine.renders, "measuring the lane renders it once")
	drawStatus(t, s, 40, rows+1)
	require.Equal(t, uint64(1), s.errorLine.renders, "drawing reuses the measured rows")
	s.ExtraRows(40)
	require.Equal(t, uint64(1), s.errorLine.renders)
}

// TestErrorLaneElidesPastItsCap pins the one truncation the sticky lane
// keeps: a wall of text stops at errorLaneMaxRows rather than taking the
// whole screen.
func TestErrorLaneElidesPastItsCap(t *testing.T) {
	t.Parallel()
	s := newLaneStatus()
	s.SetError(util.InfoMsg{Msg: strings.Repeat("line ", 400)})

	require.Equal(t, errorLaneMaxRows, s.ExtraRows(20))
	drawn := strings.Join(drawStatus(t, s, 20, errorLaneMaxRows+1), " ")
	require.Contains(t, drawn, "…", "the elided tail is marked")
}
