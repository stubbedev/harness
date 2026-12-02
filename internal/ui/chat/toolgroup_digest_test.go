package chat

import (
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
			Metadata:   `{"diff":"--- a/` + path + `\n+++ b/` + path + `\n@@ -1 +1 @@\n-old\n+new\n","additions":1,"removals":1}`,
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

// A collapsed run keeps the patch of every call that changed a file in
// the transcript, so edits stay followable while the run is folded.
func TestCollapsedGroupShowsFileChanges(t *testing.T) {
	t.Parallel()

	s := styles.CharmtonePantera()
	group := NewToolGroupMessageItem(&s, newShellItem(&s, "t1"))
	group.AddTool(newEditItem(t, &s, "t2", "internal/app/app.go"))

	out := ansi.Strip(group.Render(80))

	require.Contains(t, out, "Ran (2 calls")
	require.Contains(t, out, "internal/app/app.go")
	require.Contains(t, out, "+ new", "the edited line is on screen while the run is collapsed")
	require.Equal(t, 1, strings.Count(out, "+ new"), "the diff is shown once")
}

// A call that changed nothing keeps folding into the header.
func TestCollapsedGroupHidesCallsWithoutChanges(t *testing.T) {
	t.Parallel()

	s := styles.CharmtonePantera()
	group := NewToolGroupMessageItem(&s, newShellItem(&s, "t1"))
	group.AddTool(newShellItem(&s, "t2"))

	out := ansi.Strip(group.Render(80))

	require.NotContains(t, out, "go build", "a shell call adds no diff block")
	require.Equal(t, 1, strings.Count(out, "\n")+1, "the run stays one line")
}

// A failed edit shows no patch: what it produced is not on disk.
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
			Metadata:   `{"diff":"--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+new\n"}`,
		},
		false,
	)
	group := NewToolGroupMessageItem(&s, newShellItem(&s, "t1"))
	group.AddTool(failed)

	require.NotContains(t, ansi.Strip(group.Render(80)), "+ new")
}

// The digest is memoized per width, so a running group's spinner frames
// do not reformat settled patches, and a child update still redraws
// them.
func TestCollapsedGroupDigestTracksChanges(t *testing.T) {
	t.Parallel()

	s := styles.CharmtonePantera()
	running := NewToolMessageItem(&s, "msg",
		message.ToolCall{ID: "t1", Name: "Bash", Input: `{"command":"sleep 1"}`, Finished: true},
		nil, false)
	group := NewToolGroupMessageItem(&s, running)
	edit := newEditItem(t, &s, "t2", "a.go")
	group.AddTool(edit)

	require.Contains(t, ansi.Strip(group.Render(80)), "+ new")
	require.Contains(t, ansi.Strip(group.Render(80)), "+ new", "the memoized digest is reused")

	edit.SetResult(&message.ToolResult{
		ToolCallID: "t2",
		Name:       tools.EditToolName,
		Content:    "edited again",
		Metadata:   `{"diff":"--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-old\n+newer\n","additions":1,"removals":1}`,
	})
	group.Bump()

	require.Contains(t, ansi.Strip(group.Render(80)), "+ newer")
	require.Contains(t, ansi.Strip(group.Render(80)), "- old")
}
