package chat

import (
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// newEditItem builds a finished edit call that changed a file by one
// line, with the diff the tool records in its result metadata.
func newEditItem(t *testing.T, sty *styles.Styles, id, path string) ToolMessageItem {
	t.Helper()
	return newEditItemWithStat(t, sty, id, path, 1, 1)
}

// newEditItemWithStat builds a finished edit call reporting the given
// change counts.
func newEditItemWithStat(t *testing.T, sty *styles.Styles, id, path string, added, removed int) ToolMessageItem {
	t.Helper()
	return NewToolMessageItem(sty, "msg",
		message.ToolCall{
			ID:       id,
			Name:     tools.EditToolName,
			Input:    `{"file_path":"` + path + `","edits":[{"old_string":"old","new_string":"new"}]}`,
			Finished: true,
		},
		&message.ToolResult{
			ToolCallID: id,
			Name:       tools.EditToolName,
			Content:    "edited",
			Metadata: `{"diff":"--- a/` + path + `\n+++ b/` + path + `\n@@ -1 +1 @@\n-old\n+new\n","additions":` +
				strconv.Itoa(added) + `,"removals":` + strconv.Itoa(removed) + `}`,
		},
		false,
	)
}

func newShellItem(sty *styles.Styles, id string) ToolMessageItem {
	return NewToolMessageItem(sty, "msg",
		message.ToolCall{ID: id, Name: "Bash", Input: `{"command":"go build ./..."}`, Finished: true},
		&message.ToolResult{ToolCallID: id, Name: "Bash", Content: "ok"},
		false,
	)
}

// A collapsed run keeps its file changes in one summary line: the
// changed file's patch waits for an expansion instead of flooding the
// transcript while the run is folded.
func TestCollapsedGroupSummarizesFileChanges(t *testing.T) {
	t.Parallel()

	s := styles.CharmtonePantera()
	group := NewToolGroupMessageItem(&s, newShellItem(&s, "t1"))
	group.AddTool(newEditItem(t, &s, "t2", "internal/app/app.go"))

	out := ansi.Strip(group.Render(80))

	require.Contains(t, out, "Ran (2 calls")
	require.Contains(t, out, "Bash, Edit")
	require.Contains(t, out, "1 file")
	require.Contains(t, out, "+1 -1")
	require.NotContains(t, out, "internal/app/app.go", "the file name belongs to the expanded one-liner")
	require.NotContains(t, out, "+ new", "the patch belongs behind an expansion")
	require.Equal(t, 1, strings.Count(out, "\n")+1, "the run stays one line")
}

// A call that changed nothing adds no files or diff stat.
func TestCollapsedGroupHidesCallsWithoutChanges(t *testing.T) {
	t.Parallel()

	s := styles.CharmtonePantera()
	group := NewToolGroupMessageItem(&s, newShellItem(&s, "t1"))
	group.AddTool(newShellItem(&s, "t2"))

	out := ansi.Strip(group.Render(80))

	require.NotContains(t, out, "go build", "a shell call adds no diff block")
	require.NotContains(t, out, "file")
	require.Equal(t, 1, strings.Count(out, "\n")+1, "the run stays one line")
}

// A failed edit contributes no file or diff stat: what it produced is
// not on disk.
func TestCollapsedGroupSkipsFailedEdits(t *testing.T) {
	t.Parallel()

	s := styles.CharmtonePantera()
	failed := NewToolMessageItem(&s, "msg",
		message.ToolCall{
			ID:       "t2",
			Name:     tools.EditToolName,
			Input:    `{"file_path":"a.go","edits":[{"old_string":"old","new_string":"new"}]}`,
			Finished: true,
		},
		&message.ToolResult{
			ToolCallID: "t2",
			Name:       tools.EditToolName,
			IsError:    true,
			Content:    "denied",
			Metadata:   `{"diff":"--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n","additions":1,"removals":1}`,
		},
		false,
	)
	group := NewToolGroupMessageItem(&s, newShellItem(&s, "t1"))
	group.AddTool(failed)

	out := ansi.Strip(group.Render(80))
	require.NotContains(t, out, "+1 -1")
	require.NotContains(t, out, "1 file")
}

// The summary tracks a child result that replaces an earlier one, and
// survives a width change without walking the run again.
func TestCollapsedGroupSummaryTracksChanges(t *testing.T) {
	t.Parallel()

	s := styles.CharmtonePantera()
	group := NewToolGroupMessageItem(&s, newShellItem(&s, "t1"))
	edit := newEditItemWithStat(t, &s, "t2", "a.go", 1, 1)
	group.AddTool(edit)

	require.Contains(t, ansi.Strip(group.Render(80)), "+1 -1")

	edit.SetResult(&message.ToolResult{
		ToolCallID: "t2",
		Name:       tools.EditToolName,
		Content:    "edited again",
		Metadata:   `{"diff":"--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+newer\n","additions":5,"removals":2}`,
	})
	group.Bump()

	require.Contains(t, ansi.Strip(group.Render(80)), "+5 -2")
	require.Contains(t, ansi.Strip(group.Render(120)), "+5 -2")
}

// The header sheds the file count before the diff stat, and the diff
// stat before the duration.
func TestGroupHeaderDropsDetailsWhenNarrow(t *testing.T) {
	t.Parallel()

	s := styles.CharmtonePantera()
	g := NewToolGroupMessageItem(&s, newShellItem(&s, "t1"))
	g.AddTool(newEditItemWithStat(t, &s, "t2", "a.go", 12, 3))

	require.Contains(t, ansi.Strip(g.Render(120)), "1 file")
	require.Contains(t, ansi.Strip(g.Render(120)), "+12 -3")

	// Narrow enough to lose the file count but keep the diff stat.
	narrow := ansi.Strip(g.Render(38))
	require.NotContains(t, narrow, "1 file")
	require.Contains(t, narrow, "+12 -3")

	// Narrower still loses the diff stat.
	narrower := ansi.Strip(g.Render(30))
	require.NotContains(t, narrower, "+12 -3")
	require.Contains(t, narrower, "2 calls")
}

// countingToolItem counts the calls the group makes on a child's content
// while building a render, so a test can tell a memo hit from a rebuild.
type countingToolItem struct {
	*baseToolMessageItem
	calls int
}

func (c *countingToolItem) EffectiveStatus() ToolStatus {
	c.calls++
	return c.baseToolMessageItem.EffectiveStatus()
}

func (c *countingToolItem) Result() *message.ToolResult {
	c.calls++
	return c.baseToolMessageItem.Result()
}

func (c *countingToolItem) RawRender(width int) string {
	c.calls++
	return c.baseToolMessageItem.RawRender(width)
}

func (c *countingToolItem) BodyRender(width int) string {
	c.calls++
	return c.baseToolMessageItem.BodyRender(width)
}

func (c *countingToolItem) Render(width int) string {
	c.calls++
	return c.baseToolMessageItem.Render(width)
}

func newCountingItem(t *testing.T, sty *styles.Styles, id string) *countingToolItem {
	t.Helper()
	inner := newEditItemWithStat(t, sty, id, "a.go", 1, 1)
	return &countingToolItem{baseToolMessageItem: inner.(*baseToolMessageItem)}
}

// A collapsed group is rebuilt once, not on every spinner frame: the
// summary is not walked again and no child renders while a sibling's
// glyph advances.
func TestCollapsedGroupRenderMemoSurvivesSpinnerFrames(t *testing.T) {
	t.Parallel()

	s := styles.CharmtonePantera()
	counting := newCountingItem(t, &s, "t1")
	g := NewToolGroupMessageItem(&s, counting)
	g.AddTool(bashTool("t2", "npm test", false))
	require.True(t, g.Spinning())

	first := g.Render(80)
	require.Positive(t, counting.calls, "the first render builds the summary")
	built := counting.calls

	for range pulseTestFrames {
		if g.Advance() {
			break
		}
	}
	g.Bump()
	require.Equal(t, first, g.Render(80), "the collapsed line has no spinner to draw")
	require.Equal(t, built, counting.calls, "a spinner frame must not re-walk the run")
}

// A settled expanded group is rendered once: a second render with no
// child change serves the memo instead of re-rendering the children.
func TestExpandedGroupRenderMemoizesChildren(t *testing.T) {
	t.Parallel()

	s := styles.CharmtonePantera()
	counting := newCountingItem(t, &s, "t1")
	g := NewToolGroupMessageItem(&s, counting)
	g.AddTool(newShellItem(&s, "t2"))
	require.True(t, g.ToggleExpanded())
	require.False(t, g.Spinning())

	first := g.Render(80)
	built := counting.calls
	require.Positive(t, built)

	require.Equal(t, first, g.Render(80))
	require.Equal(t, built, counting.calls, "a second render with no change must do no child work")

	raw := g.RawRender(80)
	require.Equal(t, built, counting.calls, "RawRender serves the same memoized body work")
	require.Equal(t, raw, g.RawRender(80))
	require.Equal(t, built, counting.calls)
}
