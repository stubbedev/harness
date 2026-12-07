package model

import (
	"fmt"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/lsp"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/chat"
)

// newToolItemForGroup builds a finished shell tool item for grouping tests.
func newToolItemForGroup(u *UI, id string) chat.MessageItem {
	return chat.NewToolMessageItem(
		u.com.Styles,
		"msg",
		message.ToolCall{ID: id, Name: "Bash", Input: `{"command":"ls"}`, Finished: true},
		&message.ToolResult{ToolCallID: id, Name: "Bash", Content: "ok"},
		false,
	)
}

func TestChatFoldsToolRunsIntoGroups(t *testing.T) {
	t.Parallel()
	u := newTestUI()

	text := chat.NewAssistantMessageItem(u.com.Styles, &message.Message{
		ID: "m-text", Role: message.Assistant,
		Parts: []message.ContentPart{message.TextContent{Text: "working on it"}},
	})
	info := chat.NewAssistantInfoItem(u.com.Styles, &message.Message{ID: "m-a"}, &config.Config{}, time.Time{})

	// tool, tool, info footer, tool (same run), text, tool (new run).
	u.chat.SetMessages("",
		newToolItemForGroup(u, "t1"),
		newToolItemForGroup(u, "t2"),
		info,
		newToolItemForGroup(u, "t3"),
		text,
		newToolItemForGroup(u, "t4"),
	)

	// Four list items: group(t1,t2,t3), the trailing info footer, text,
	// group(t4).
	require.Equal(t, 4, u.chat.Len())

	g1, ok := u.chat.list.ItemAt(0).(*chat.ToolGroupMessageItem)
	require.True(t, ok, "first item should be the tool group")
	assert.Len(t, g1.ToolChildren(), 3)

	// Children resolve through the group; unknown IDs do not.
	require.NotNil(t, u.chat.ToolItem("t3"))
	require.NotNil(t, u.chat.ToolItem("t4"))
	assert.Nil(t, u.chat.ToolItem("missing"))

	// A trailing text item closes the run, so the next tool opens a new
	// group; an info footer between appends does not.
	u.chat.AppendMessages(newToolItemForGroup(u, "t5"))
	require.Equal(t, 4, u.chat.Len())
	u.chat.AppendMessages(chat.NewAssistantInfoItem(u.com.Styles, &message.Message{ID: "m-b"}, &config.Config{}, time.Time{}))
	u.chat.AppendMessages(newToolItemForGroup(u, "t6"))
	require.Equal(t, 5, u.chat.Len())
	g2, ok := u.chat.list.ItemAt(3).(*chat.ToolGroupMessageItem)
	require.True(t, ok, "t5 and the footer should not close the run")
	assert.Len(t, g2.ToolChildren(), 3)
}

func TestChatUpdateToolItemMutatesThroughGroup(t *testing.T) {
	t.Parallel()
	u := newTestUI()

	u.chat.SetMessages("", newToolItemForGroup(u, "t1"), newToolItemForGroup(u, "t2"))
	group, ok := u.chat.list.ItemAt(0).(*chat.ToolGroupMessageItem)
	require.True(t, ok)

	before := group.Version()
	u.chat.UpdateToolItem("t2", func(item chat.ToolMessageItem) {
		item.SetResult(&message.ToolResult{ToolCallID: "t2", Name: "Bash", Content: "changed", IsError: true})
	})
	require.NotNil(t, u.chat.ToolItem("t2").Result())
	assert.True(t, u.chat.ToolItem("t2").Result().IsError)
	assert.Greater(t, group.Version(), before, "the group must bump so the list re-renders")
}

// TestChatAppendPreservesBatchOrder is the fragmentation regression: a
// batch extracted as [text, tool, tool] must append the text first and
// group only the tools that follow it. Absorbing the batch's tools
// before its text merged them into the previous run and rendered the
// text after its own tool calls.
func TestChatAppendPreservesBatchOrder(t *testing.T) {
	t.Parallel()
	u := newTestUI()

	text := chat.NewAssistantMessageItem(u.com.Styles, &message.Message{
		ID: "m-text", Role: message.Assistant,
		Parts: []message.ContentPart{message.TextContent{Text: "digging in"}},
	})

	// A first run, then a text-separated batch, then more calls that
	// must join the batch's run across an info footer.
	u.chat.AppendMessages(newToolItemForGroup(u, "a1"), newToolItemForGroup(u, "a2"))
	u.chat.AppendMessages(text, newToolItemForGroup(u, "b1"), newToolItemForGroup(u, "b2"))
	u.chat.AppendMessages(
		chat.NewAssistantInfoItem(u.com.Styles, &message.Message{ID: "m-info"}, &config.Config{}, time.Time{}),
		newToolItemForGroup(u, "b3"),
	)

	// List shape: run 1, text, run 2 (with b3 absorbed past the footer),
	// then the footer itself.
	require.Equal(t, 4, u.chat.Len(), "two runs, one text message, one trailing footer")
	g1, ok := u.chat.list.ItemAt(0).(*chat.ToolGroupMessageItem)
	require.True(t, ok)
	assert.Len(t, g1.ToolChildren(), 2)
	_, isText := u.chat.list.ItemAt(1).(*chat.AssistantMessageItem)
	assert.True(t, isText, "the text must render between the two runs")
	g2, ok := u.chat.list.ItemAt(2).(*chat.ToolGroupMessageItem)
	require.True(t, ok)
	assert.Len(t, g2.ToolChildren(), 3, "b3 joins b1/b2's run past the info footer")
	_, isInfo := u.chat.list.ItemAt(3).(*chat.AssistantInfoItem)
	assert.True(t, isInfo, "the footer renders after the group it trailed")
}

// TestGroupSubCursorNavigation covers the keyboard flow inside a group:
// expand, descend into the calls, expand one call to its full view, and
// leave via focus loss which clears the sub-cursor.
func TestGroupSubCursorNavigation(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.chat.SetMessages("", newToolItemForGroup(u, "t1"), newToolItemForGroup(u, "t2"))
	u.chat.Focus()
	u.chat.SelectLast()

	group, ok := u.chat.list.SelectedItem().(*chat.ToolGroupMessageItem)
	require.True(t, ok)

	// Enter expands the run to one-liners and drops the cursor on the
	// first call.
	u.chat.EnterSelectedItem()
	require.True(t, group.ExpandedLevel())
	require.Equal(t, 0, group.SelectedChild())

	// Space expands exactly that one call to its full view.
	u.chat.ToggleExpandedSelectedItem()
	assert.True(t, chat.ShowsFullView(u.chat.ToolItem("t1")), "the sub-cursor's call renders its full view")
	assert.False(t, chat.ShowsFullView(u.chat.ToolItem("t2")))

	// Escape collapses t1's full view, down to the second call, enter
	// there expands that call without resetting the cursor.
	require.True(t, u.chat.AscendSelectedItem())
	assert.False(t, chat.ShowsFullView(u.chat.ToolItem("t1")))
	require.True(t, u.chat.SubCursorDown())
	require.Equal(t, 1, group.SelectedChild())
	u.chat.EnterSelectedItem()
	assert.True(t, chat.ShowsFullView(u.chat.ToolItem("t2")), "enter expands the call under the cursor")
	require.Equal(t, 1, group.SelectedChild(), "the cursor stays on the entered call")

	// Up parks back on the group row.
	require.True(t, u.chat.SubCursorUp())
	require.True(t, u.chat.SubCursorUp())
	require.Equal(t, -1, group.SelectedChild())
	require.False(t, u.chat.SubCursorUp(), "up from the group row falls through to list navigation")

	// Escape climbs out one level at a time: the open group, then
	// nothing left to consume.
	require.True(t, u.chat.AscendSelectedItem())
	require.False(t, group.ExpandedLevel())
	require.False(t, u.chat.AscendSelectedItem())

	// Losing focus keeps the sub-cursor, so it is still there when
	// focus comes back; the selection moving off the group clears it.
	u.chat.EnterSelectedItem()
	require.True(t, u.chat.SubCursorDown())
	u.chat.Blur()
	group.SetFocused(false)
	require.Equal(t, 1, group.SelectedChild(), "focus leaving keeps the sub-cursor")
	group.SetSelected(false)
	require.Equal(t, -1, group.SelectedChild(), "the selection leaving clears it")
}

// TestSelectPrevLandsOnGroupFromBelow pins the from-below landing
// while walking the transcript upward: an expanded run parks the
// sub-cursor on its bottommost call so the next up walks the run's
// calls, while a collapsed run keeps the group row.
func TestSelectPrevLandsOnGroupFromBelow(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.chat.SetMessages("",
		newToolItemForGroup(u, "t1"),
		newToolItemForGroup(u, "t2"),
		chat.NewAssistantMessageItem(u.com.Styles, &message.Message{
			ID: "m-text", Role: message.Assistant,
			Parts: []message.ContentPart{message.TextContent{Text: "after the run"}},
		}),
	)
	u.chat.Focus()
	u.chat.SelectLast()

	group, ok := u.chat.list.ItemAt(0).(*chat.ToolGroupMessageItem)
	require.True(t, ok)

	// Collapsed: the group row wins.
	require.True(t, u.chat.SelectPrev())
	require.Equal(t, 0, u.chat.Selected())
	require.Equal(t, -1, group.SelectedChild())

	// Expanded: walking up onto the run lands on its bottommost call,
	// and the next up walks the calls instead of skipping the run.
	require.True(t, group.ToggleExpanded())
	require.True(t, u.chat.SelectNext())
	require.True(t, u.chat.SelectPrev())
	require.Equal(t, 1, group.SelectedChild())
	require.True(t, u.chat.SubCursorUp())
	require.Equal(t, 0, group.SelectedChild())
}

// TestFocusSelectingNewestLandsFromBelow pins the directional focus
// entry: it always lands on the newest entry, with the same from-below
// sub-cursor landing SelectPrev applies when that entry is an expanded
// run.
func TestFocusSelectingNewestLandsFromBelow(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.chat.SetMessages("",
		chat.NewAssistantMessageItem(u.com.Styles, &message.Message{
			ID: "m-text", Role: message.Assistant,
			Parts: []message.ContentPart{message.TextContent{Text: "before the run"}},
		}),
		newToolItemForGroup(u, "t1"),
		newToolItemForGroup(u, "t2"),
	)
	group, ok := u.chat.list.ItemAt(1).(*chat.ToolGroupMessageItem)
	require.True(t, ok)
	require.True(t, group.ToggleExpanded())

	// A kept selection elsewhere must not survive the directional entry.
	u.chat.SetSelected(0)
	require.True(t, u.chat.HasManualSelection())

	_ = u.chat.FocusSelectingNewest()
	require.Equal(t, 1, u.chat.Selected())
	require.False(t, u.chat.HasManualSelection())
	require.Equal(t, 1, group.SelectedChild(), "arrival from below parks the sub-cursor on the bottommost call")
}

// TestCollapseRestoresView is the "reset the render after collapsing"
// regression: expanding a group pushes later content off-screen, and
// collapsing it (via escape) must re-anchor the view on the group so
// that content comes back instead of staying scrolled past it.
func TestCollapseRestoresView(t *testing.T) {
	t.Parallel()
	u := newTestUI()

	// A group followed by enough text items to fill the viewport.
	u.chat.SetMessages("",
		newToolItemForGroup(u, "t1"),
		newToolItemForGroup(u, "t2"),
	)
	for i := range 30 {
		_ = i
		u.chat.AppendMessages(chat.NewAssistantMessageItem(u.com.Styles, &message.Message{
			ID:   fmt.Sprintf("m-%d", i),
			Role: message.Assistant,
			Parts: []message.ContentPart{
				message.TextContent{Text: fmt.Sprintf("filler line %d", i)},
			},
		}))
	}
	u.chat.SetSize(80, 10)
	u.chat.Focus()
	u.chat.SetSelected(0)

	// Expand the run, then scroll down as the expanded content pushes
	// the filler off-screen.
	u.chat.EnterSelectedItem()
	require.True(t, u.chat.list.SelectedItem().(*chat.ToolGroupMessageItem).ExpandedLevel())
	u.chat.ScrollBy(15)

	offsetBefore, _ := u.chat.list.ScrollPosition()
	require.Greater(t, offsetBefore, 0, "the expanded content should have scrolled the view")

	// Escaping out re-anchors the group: the offset returns to it
	// rather than staying wherever the expansion pushed the view.
	require.True(t, u.chat.AscendSelectedItem())
	g := u.chat.list.SelectedItem().(*chat.ToolGroupMessageItem)
	require.False(t, g.ExpandedLevel())
	offsetAfter, _ := u.chat.list.ScrollPosition()
	assert.Equal(t, 0, offsetAfter, "collapsing must restore the view to the group")
}

// clickItemLine clicks line of the item at idx, then delivers the
// delayed single-click the list schedules for it, and reports whether
// the click was handled.
func clickItemLine(t *testing.T, u *UI, idx, line int) bool {
	t.Helper()
	// Each call stands for its own single click, not the second half of
	// a double click on the previous one.
	u.chat.lastClickTime = time.Time{}
	u.chat.clickCount = 0
	if handled, _ := u.chat.HandleMouseDown(0, yOfItem(t, u, idx)+line); !handled {
		return false
	}
	return u.chat.HandleDelayedClick(DelayedClickMsg{
		ClickID: u.chat.pendingClickID,
		ItemIdx: idx,
		X:       0,
		Y:       line,
	})
}

// TestGroupClickOnCallExpandsThatCall is the click half of the
// sub-cursor contract: a click on a call's line in an open run opens
// that call's full view, the way clicking a bare tool call did before
// calls were folded into a run. Before, the click toggled the run
// itself, so a call inside it could never be opened with the mouse.
func TestGroupClickOnCallExpandsThatCall(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.chat.SetMessages("", commandToolItem(u, "t1", "ls"), commandToolItem(u, "t2", "pwd"))
	u.chat.SetSize(80, 16)
	group, ok := u.chat.list.ItemAt(0).(*chat.ToolGroupMessageItem)
	require.True(t, ok)
	require.True(t, group.ToggleExpanded())

	line := -1
	for i, ln := range strings.Split(ansi.Strip(group.RawRender(80)), "\n") {
		if strings.Contains(ln, "pwd") {
			line = i
		}
	}
	require.Greater(t, line, 0, "the second call has a line of its own")

	require.True(t, clickItemLine(t, u, 0, line))
	assert.True(t, chat.ShowsFullView(u.chat.ToolItem("t2")), "the clicked call opens")
	assert.False(t, chat.ShowsFullView(u.chat.ToolItem("t1")), "its sibling stays a one-liner")
	assert.Equal(t, 1, group.SelectedChild(), "the click parks the sub-cursor on the call")
	assert.True(t, group.ExpandedLevel(), "the run around the call stays open")
}

// TestGroupClickOnHeaderTogglesTheRun covers the other target: a
// click on the run's own row still folds and unfolds the whole run.
func TestGroupClickOnHeaderTogglesTheRun(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.chat.SetMessages("", commandToolItem(u, "t1", "ls"), commandToolItem(u, "t2", "pwd"))
	u.chat.SetSize(80, 16)
	group, ok := u.chat.list.ItemAt(0).(*chat.ToolGroupMessageItem)
	require.True(t, ok)

	require.True(t, clickItemLine(t, u, 0, 0))
	assert.True(t, group.ExpandedLevel(), "a click on the collapsed row opens the run")

	require.True(t, clickItemLine(t, u, 0, 0))
	assert.False(t, group.ExpandedLevel(), "a click on the open run's row folds it again")
}

// commandToolItem builds a finished shell tool item whose one-liner
// shows the given command, so tests can tell the calls apart in
// rendered output.
func commandToolItem(u *UI, id, command string) chat.MessageItem {
	return chat.NewToolMessageItem(
		u.com.Styles,
		"msg",
		message.ToolCall{ID: id, Name: "Bash", Input: fmt.Sprintf(`{"command":%q}`, command), Finished: true},
		&message.ToolResult{ToolCallID: id, Name: "Bash", Content: "ok"},
		false,
	)
}

// viewShows renders the chat viewport and reports which of the given
// needles are on screen.
func viewShows(u *UI, needles ...string) (shown, hidden []string) {
	view := ansi.Strip(u.chat.list.Render())
	for _, needle := range needles {
		if strings.Contains(view, needle) {
			shown = append(shown, needle)
		} else {
			hidden = append(hidden, needle)
		}
	}
	return shown, hidden
}

// TestSubCursorStaysInView pins the user-facing invariant for runs
// expanded past the viewport: walking the sub-cursor, parking on the
// group row, and arriving from below all keep the selected call's
// line on screen instead of leaving the selection outside the
// viewport.
func TestSubCursorStaysInView(t *testing.T) {
	t.Parallel()
	u := newTestUI()

	items := make([]chat.MessageItem, 0, 15)
	for i := range 15 {
		items = append(items, commandToolItem(u, fmt.Sprintf("t%02d", i), fmt.Sprintf("cmd-%02d", i)))
	}
	u.chat.SetMessages("", items...)
	u.chat.SetSize(80, 6)
	u.chat.Focus()
	u.chat.SelectLast()
	u.chat.EnterSelectedItem()

	// Walking the sub-cursor down to the last call scrolls along; the
	// first call is long gone off screen.
	for range 14 {
		require.True(t, u.chat.SubCursorDown())
	}
	shown, hidden := viewShows(u, "cmd-00", "cmd-14")
	require.Contains(t, shown, "cmd-14")
	require.Contains(t, hidden, "cmd-00")

	// Walking back up to the first call brings it back.
	for range 14 {
		require.True(t, u.chat.SubCursorUp())
	}
	shown, hidden = viewShows(u, "cmd-00", "cmd-14")
	require.Contains(t, shown, "cmd-00")
	require.Contains(t, hidden, "cmd-14")

	// Parking on the group row keeps the header line visible.
	require.True(t, u.chat.SubCursorUp())
	shown, _ = viewShows(u, "Ran (15 calls")
	require.Contains(t, shown, "Ran (15 calls")

	// Arriving from below lands on the bottommost call, on screen.
	text := chat.NewAssistantMessageItem(u.com.Styles, &message.Message{
		ID: "m-text", Role: message.Assistant,
		Parts: []message.ContentPart{message.TextContent{Text: "after the run"}},
	})
	u.chat.AppendMessages(text)
	u.chat.SelectLast()
	require.True(t, u.chat.SelectPrev())
	u.chat.ScrollToSelected()
	shown, hidden = viewShows(u, "cmd-00", "cmd-14")
	require.Contains(t, shown, "cmd-14", "the from-below landing must show the bottommost call")
	require.Contains(t, hidden, "cmd-00")
}

// TestAppendKeepsTheIndexEqualToARebuild streams a turn through
// AppendMessages - tool calls joining a group, text closing it, a spinner
// swept to the end - and requires the incrementally kept ID index to be
// exactly what a full rebuild produces after every append.
func TestAppendKeepsTheIndexEqualToARebuild(t *testing.T) {
	t.Parallel()
	u := newTestUI()

	spinner := chat.NewAssistantMessageItem(u.com.Styles, &message.Message{ID: "m-spin", Role: message.Assistant})
	text := chat.NewAssistantMessageItem(u.com.Styles, &message.Message{
		ID: "m-text", Role: message.Assistant,
		Parts: []message.ContentPart{message.TextContent{Text: "done"}},
	})
	steps := [][]chat.MessageItem{
		{spinner},
		{newToolItemForGroup(u, "t1")},
		{newToolItemForGroup(u, "t2"), newToolItemForGroup(u, "t3")},
		{text},
		{newToolItemForGroup(u, "t4")},
	}
	for i, step := range steps {
		u.chat.AppendMessages(step...)
		incremental := maps.Clone(u.chat.idInxMap)
		u.chat.rebuildIndices()
		require.Equal(t, u.chat.idInxMap, incremental, "after step %d", i)
	}
}

// TestSettledGroupRerendersWhenLiveDiagnosticsChange pins the group's
// render cache to its children: an expanded group holding a finished
// diagnostics call must stop showing the call's errors as the last word
// once the language servers report the file clean, even though the group
// itself was rendered and cached before the push.
func TestSettledGroupRerendersWhenLiveDiagnosticsChange(t *testing.T) {
	t.Parallel()
	u := newTestUI()

	diag := chat.NewToolMessageItem(
		u.com.Styles,
		"msg",
		message.ToolCall{ID: "d1", Name: "lsp", Input: `{"action":"diagnostics","path":"/x/f.go"}`, Finished: true},
		&message.ToolResult{ToolCallID: "d1", Name: "lsp", Content: "Error: /x/f.go:1:1 boom"},
		false,
	)
	u.chat.SetMessages("", diag)
	group, ok := u.chat.list.ItemAt(0).(*chat.ToolGroupMessageItem)
	require.True(t, ok)
	group.ToggleExpanded()
	require.False(t, group.Spinning(), "a finished call settles the group")

	before := ansi.Strip(group.Render(100))
	require.Contains(t, before, "boom")
	require.NotContains(t, before, "resolved")

	u.chat.SetLiveDiagnostics(map[string]lsp.DiagnosticCounts{"/x/f.go": {}})

	require.Contains(t, ansi.Strip(group.Render(100)), "resolved",
		"a child's change must invalidate the group's cached render")
}
