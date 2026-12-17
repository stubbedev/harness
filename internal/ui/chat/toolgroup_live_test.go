package chat

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// setStartedAt rewrites a tool item's live start time so a test can
// exercise the running header's elapsed badge without sleeping.
func setStartedAt(t *testing.T, item ToolMessageItem, startedAt time.Time) {
	t.Helper()
	base, ok := item.(*baseToolMessageItem)
	require.True(t, ok)
	base.startedAt = startedAt
	base.finishedAt = time.Time{}
}

// freezeElapsed pins a running call's elapsed time at zero so render
// loops do not start showing a duration badge.
func freezeElapsed(t *testing.T, item ToolMessageItem) {
	t.Helper()
	base, ok := item.(*baseToolMessageItem)
	require.True(t, ok)
	base.startedAt = time.Now()
	base.finishedAt = base.startedAt
}

func TestCollapsedRunningGroupStaysOneLineWithManyCalls(t *testing.T) {
	t.Parallel()
	sty := groupStyles()

	longDiff := strings.Repeat("+ very long diff line that must stay hidden\n", 80)
	meta := `{"diff":` + quoteJSON(longDiff) + `,"additions":120,"removals":12}`
	edit := NewToolMessageItem(sty, "msg", message.ToolCall{
		ID:       "edit-1",
		Name:     "edit",
		Input:    `{"file_path":"internal/app/app.go","edits":[{"old_string":"old","new_string":"new"}]}`,
		Finished: true,
	}, &message.ToolResult{
		ToolCallID: "edit-1",
		Name:       "edit",
		Content:    "edited",
		Metadata:   meta,
	}, false)

	first := bashTool("t1", "go test ./...", true)
	g := NewToolGroupMessageItem(sty, first)
	longCommand := strings.Repeat("very-long-command-argument ", 8)
	for i := range 8 {
		g.AddTool(bashTool(fmt.Sprintf("t%d", i+2), longCommand, true))
	}
	g.AddTool(edit)

	out := ansi.Strip(g.Render(120))
	require.Equal(t, 1, strings.Count(out, "\n")+1, "a collapsed running group is one line")
	require.Equal(t, uint8(0), g.ExpansionLevel())
	require.Contains(t, out, "Running (1/10 calls")
	require.Contains(t, out, "Shell go test ./...")
	require.NotContains(t, out, "very long diff line", "the diff body belongs behind expansion")
	require.NotContains(t, out, "very-long-command-argument", "settled sibling commands are not named")
	require.NotContains(t, out, "internal/app/app.go")
}

func TestRunningGroupStepUpdatesAsCallsSettle(t *testing.T) {
	t.Parallel()
	sty := groupStyles()

	first := bashTool("t1", "first-cmd", true)
	second := bashTool("t2", "second-cmd", true)
	g := NewToolGroupMessageItem(sty, first)
	g.AddTool(second)

	header := ansi.Strip(strings.Split(g.Render(120), "\n")[0])
	require.Contains(t, header, "Running (0/2 calls")
	require.Contains(t, header, "Shell first-cmd")
	require.NotContains(t, header, "second-cmd")

	first.SetResult(&message.ToolResult{ToolCallID: "t1", Name: "shell", Content: "ok"})
	header = ansi.Strip(strings.Split(g.Render(120), "\n")[0])
	require.Contains(t, header, "Running (1/2 calls")
	require.Contains(t, header, "Shell second-cmd")
	require.NotContains(t, header, "first-cmd")

	second.SetResult(&message.ToolResult{ToolCallID: "t2", Name: "shell", Content: "ok"})
	header = ansi.Strip(strings.Split(g.Render(120), "\n")[0])
	require.Contains(t, header, "Ran (2 calls")
	require.NotContains(t, header, "Running")
}

func TestRunningGroupSurfacesFailures(t *testing.T) {
	t.Parallel()
	sty := groupStyles()

	failed := bashTool("t1", "false", true)
	failed.SetResult(&message.ToolResult{
		ToolCallID: "t1",
		Name:       "shell",
		Content:    "boom",
		IsError:    true,
	})
	g := NewToolGroupMessageItem(sty, failed)
	g.AddTool(bashTool("t2", "go test ./...", true))

	require.Equal(t, uint8(0), g.ExpansionLevel())
	header := ansi.Strip(strings.Split(g.Render(120), "\n")[0])
	require.Contains(t, header, "Running (1/2 calls, 1 failed")
	require.Contains(t, header, "Shell ×2 "+styles.ToolFailure,
		"the failing kind must be marked while the run is still live")
	require.Contains(t, header, "Shell go test ./...")
}

func TestRunningGroupNeverAutoExpands(t *testing.T) {
	t.Parallel()
	sty := groupStyles()

	first := bashTool("t1", "alpha", true)
	g := NewToolGroupMessageItem(sty, first)
	check := func(stage string) {
		t.Helper()
		assert.Equal(t, uint8(0), g.ExpansionLevel(), stage)
		assert.False(t, g.ExpandedLevel(), stage)
		out := ansi.Strip(g.Render(80))
		assert.Equal(t, 1, strings.Count(out, "\n")+1, stage)
	}

	check("initial")
	second := bashTool("t2", "beta", true)
	g.AddTool(second)
	check("after adding a call")

	first.SetResult(&message.ToolResult{ToolCallID: "t1", Name: "shell", Content: "ok"})
	check("after a result arrives")

	third := bashTool("t3", "gamma", true)
	g.AddTool(third)
	check("after another call")

	second.SetResult(&message.ToolResult{ToolCallID: "t2", Name: "shell", Content: "ok"})
	third.SetResult(&message.ToolResult{ToolCallID: "t3", Name: "shell", Content: "ok"})
	check("after all calls settle")
}

func TestRunningGroupElapsedTicks(t *testing.T) {
	t.Parallel()
	sty := groupStyles()

	first := bashTool("t1", "sleep", true)
	second := bashTool("t2", "wait", true)
	g := NewToolGroupMessageItem(sty, first)
	g.AddTool(second)

	setStartedAt(t, first, time.Now().Add(-12*time.Second))
	version := g.Version()
	header := ansi.Strip(strings.Split(g.Render(120), "\n")[0])
	require.Contains(t, header, "12s")
	require.Equal(t, version, g.Version())

	setStartedAt(t, first, time.Now().Add(-65*time.Second))
	header = ansi.Strip(strings.Split(g.Render(120), "\n")[0])
	require.Contains(t, header, "1m 5s")
}

func TestRunningGroupHeaderFitsWidth(t *testing.T) {
	t.Parallel()
	sty := groupStyles()

	longCommand := strings.Repeat("very-long-command-argument ", 12)
	first := bashTool("t1", longCommand, true)
	g := NewToolGroupMessageItem(sty, first)
	second := bashTool("t2", "second", true)
	g.AddTool(second)
	setStartedAt(t, first, time.Now().Add(-12*time.Second))
	setStartedAt(t, second, time.Now().Add(-11*time.Second))

	for _, width := range []int{6, 12, 20, 40, 80} {
		for line := range strings.SplitSeq(ansi.Strip(g.Render(width)), "\n") {
			assert.LessOrEqual(t, ansi.StringWidth(line), width, "width %d: %q", width, line)
		}
	}
}

func TestToolBuiltWithResultHasNoRunningClock(t *testing.T) {
	t.Parallel()
	settled := NewToolMessageItem(groupStyles(), "msg", message.ToolCall{
		ID: "t1", Name: "shell", Input: `{"command":"ls"}`, Finished: true,
	}, &message.ToolResult{ToolCallID: "t1", Name: "shell", Content: "ok"}, false)

	require.True(t, settled.StartedAt().IsZero())
	require.Zero(t, settled.Elapsed())

	g := NewToolGroupMessageItem(groupStyles(), settled)
	running := bashTool("t2", "sleep", true)
	g.AddTool(running)
	setStartedAt(t, running, time.Now().Add(-12*time.Second))
	header := ansi.Strip(strings.Split(g.Render(120), "\n")[0])
	require.NotContains(t, header, "12s", "a settled call of unknown start must not feed the live sum")
}
