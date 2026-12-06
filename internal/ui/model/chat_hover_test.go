package model

import (
	"image"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/subagents"
	"github.com/stubbedev/harness/internal/ui/chat"
)

func mouseMotion(x, y int) tea.MouseMotionMsg {
	return tea.MouseMotionMsg(tea.Mouse{X: x, Y: y})
}

// TestChatHoverMarksClickableItem pins the transcript affordance: the
// item under the pointer carries the hover bar, a repeated motion over
// the same item does not churn, and leaving it drops the mark.
func TestChatHoverMarksClickableItem(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.chat.SetMessages("", commandToolItem(u, "t1", "ls"))
	u.chat.SetSize(80, 8)
	blurred := u.chat.list.Render()

	require.True(t, u.chat.HandleMouseMove(0, 0))
	hovered := u.chat.list.Render()
	require.NotEqual(t, blurred, hovered)
	require.Contains(t, hovered, u.com.Styles.Messages.ToolCallHovered.Render())

	require.False(t, u.chat.HandleMouseMove(0, 0), "staying on the same item must not churn the render")

	require.True(t, u.chat.HandleMouseMove(0, 7), "moving off the item must clear the mark")
	require.Equal(t, blurred, u.chat.list.Render())
}

// TestChatHoverIgnoresDragAndClearsOnRebuild pins the two ways a hover
// mark would go stale: a selection drag owns the pointer, and a rebuilt
// list must not keep the old index.
func TestChatHoverIgnoresDragAndClearsOnRebuild(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.chat.SetMessages("", commandToolItem(u, "t1", "ls"))
	u.chat.SetSize(80, 8)
	blurred := u.chat.list.Render()

	u.chat.mouseDown = true
	require.False(t, u.chat.HandleMouseMove(0, 0), "motion during a drag belongs to selection")
	require.Equal(t, blurred, u.chat.list.Render())

	u.chat.mouseDown = false
	require.True(t, u.chat.HandleMouseMove(0, 0))
	u.chat.SetMessages("", commandToolItem(u, "t2", "pwd"))
	require.Nil(t, u.chat.hovered, "a rebuilt list drops the old hover mark")
	require.NotContains(t, u.chat.list.Render(), u.com.Styles.Messages.ToolCallHovered.Render())
}

// yOfItem returns the first viewport row showing the item at idx.
func yOfItem(t *testing.T, u *UI, idx int) int {
	t.Helper()
	for y := range u.chat.list.Height() {
		if got, _ := u.chat.list.ItemIndexAtPosition(0, y); got == idx {
			return y
		}
	}
	t.Fatalf("item %d is not in view", idx)
	return 0
}

// groupIndexOf returns the index of the run holding the given tool call.
func groupIndexOf(t *testing.T, u *UI, id string) int {
	t.Helper()
	for i := range u.chat.Len() {
		if c, ok := u.chat.list.ItemAt(i).(chat.ToolGroupContainer); ok && c.ChildTool(id) != nil {
			return i
		}
	}
	t.Fatalf("no run holds %s", id)
	return -1
}

// TestChatHoverFollowsItemAcrossSpinnerSweep pins #155: a tool call that
// lands while a spinner sits above the hovered item sweeps the spinner to
// the end of the list, renumbering every item. The mark must stay on the
// item under the pointer.
func TestChatHoverFollowsItemAcrossSpinnerSweep(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	spinner := chat.NewAssistantMessageItem(u.com.Styles, &message.Message{ID: "spin", Role: message.Assistant})
	u.chat.SetMessages("", spinner, commandToolItem(u, "t1", "ls"))
	u.chat.SetSize(80, 10)
	require.Equal(t, 2, u.chat.Len())
	require.Equal(t, 1, groupIndexOf(t, u, "t1"))

	marked := u.chat.list.ItemAt(1)
	require.True(t, u.chat.HandleMouseMove(0, yOfItem(t, u, 1)))
	require.Equal(t, marked, u.chat.hovered)

	// Another call joins the run; the spinner is swept below it.
	u.chat.AppendMessages(commandToolItem(u, "t2", "pwd"))
	require.Equal(t, 0, groupIndexOf(t, u, "t2"), "the spinner moved below the run")
	require.Equal(t, marked, u.chat.hovered, "the mark belongs to the item, not its index")
	require.NotEqual(t, marked, spinner, "the spinner was never hoverable")
	require.Contains(t, u.chat.list.Render(), u.com.Styles.Messages.ToolCallHovered.Render())
}

// TestChatHoverFollowsGroupAcrossFold pins the fold half of #155: folding
// another call into the hovered run keeps the mark on the group, and leaves
// no mark on whatever item the group used to be indexed under.
func TestChatHoverFollowsGroupAcrossFold(t *testing.T) {
	t.Parallel()
	u := newTestUI()
	u.chat.SetMessages("", commandToolItem(u, "t1", "ls"))
	u.chat.SetSize(80, 10)
	group := u.chat.list.ItemAt(0)
	require.True(t, u.chat.HandleMouseMove(0, yOfItem(t, u, 0)))
	require.Equal(t, group, u.chat.hovered)

	u.chat.AppendMessages(commandToolItem(u, "t2", "pwd"), commandToolItem(u, "t3", "cat"))
	require.Equal(t, 1, u.chat.Len(), "the calls fold into one group")
	require.Equal(t, group, u.chat.list.ItemAt(0))
	require.Equal(t, group, u.chat.hovered)
	require.Contains(t, u.chat.list.Render(), u.com.Styles.Messages.ToolCallHovered.Render())

	// Folding leaves nothing else marked: every other item is off the
	// pointer, so moving it away clears the group's mark.
	require.True(t, u.chat.HandleMouseMove(0, 9))
	require.Nil(t, u.chat.hovered)
	require.NotContains(t, u.chat.list.Render(), u.com.Styles.Messages.ToolCallHovered.Render())
}

// TestTasksStripHoverPrefersCursor pins the strip affordance: the row
// under the pointer gets the hover bar, and the keyboard cursor wins
// when both point at the same row.
func TestTasksStripHoverPrefersCursor(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.agentTasks = []*agentTask{{
		toolCallID:  "a1",
		description: "Audit the dispatch path",
		status:      subagents.StatusRunning,
	}}
	// Line 0 is the strip header; the row sits under it.
	u.taskHoverY = 1

	hovered := u.renderTasks(80, time.Now())
	require.Contains(t, hovered, u.com.Styles.Messages.ToolCallHovered.Render())

	u.focus = uiFocusTasks
	u.taskCursor = 0
	focused := u.renderTasks(80, time.Now())
	require.Contains(t, focused, u.com.Styles.Messages.ToolCallFocused.Render())
	require.NotContains(t, focused, u.com.Styles.Messages.ToolCallHovered.Render())

	u.taskHoverY = -1
	require.NotContains(t, u.renderTasks(80, time.Now()), u.com.Styles.Messages.ToolCallHovered.Render())
}

// TestUpdateHoverRoutesRegions pins the pointer mapping: the transcript
// and the strip each get the mark only while the pointer is inside them.
func TestUpdateHoverRoutesRegions(t *testing.T) {
	t.Parallel()

	u := newTestUI()
	u.chat.SetMessages("", commandToolItem(u, "t1", "ls"))
	u.chat.SetSize(80, 8)
	u.agentTasks = []*agentTask{{toolCallID: "a1", description: "one", status: subagents.StatusRunning}}
	u.layout.main = image.Rect(0, 0, 80, 8)
	u.layout.tasks = image.Rect(0, 8, 80, 9)

	u.updateHover(mouseMotion(0, 0))
	require.Equal(t, -1, u.taskHoverY)
	require.NotNil(t, u.chat.hovered)

	u.updateHover(mouseMotion(0, 8))
	require.Equal(t, 0, u.taskHoverY)
	require.Nil(t, u.chat.hovered)

	u.updateHover(mouseMotion(0, 20))
	require.Equal(t, -1, u.taskHoverY)
	require.Nil(t, u.chat.hovered)
}

// TestHoverMotionReusesFrameWhenNothingChanged pins the cost of
// all-motion mouse reporting: a pointer wandering within the same item
// changes nothing, so the update stays eligible for the memoized frame
// instead of forcing a full redraw per motion event.
func TestHoverMotionReusesFrameWhenNothingChanged(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	u.chat.SetMessages("", commandToolItem(u, "t1", "ls"))
	u.updateLayoutAndSize()

	_, _ = u.Update(mouseMotion(u.layout.main.Min.X, u.layout.main.Min.Y))
	require.False(t, u.scrollOnlyUpdate, "the first hover change must redraw")

	_, _ = u.Update(mouseMotion(u.layout.main.Min.X, u.layout.main.Min.Y))
	require.True(t, u.scrollOnlyUpdate, "an unchanged hover must reuse the frame")
}
