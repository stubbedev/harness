package model

import (
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/chat"
)

// An edit that lands in the transcript keeps its patch on screen while
// the tool run it belongs to is still folded, so the user can follow
// what changed without expanding every run.
func TestToolRunShowsFileChangesWhileCollapsed(t *testing.T) {
	t.Parallel()
	u := newTestUI()

	edit := chat.NewToolMessageItem(u.com.Styles, "msg",
		message.ToolCall{
			ID:       "edit-1",
			Name:     tools.EditToolName,
			Input:    `{"file_path":"internal/app/app.go","edits":[{"old_string":"old","new_string":"new"}]}`,
			Finished: true,
		},
		nil,
		false,
	)
	u.chat.AppendMessages(newToolItemForGroup(u, "shell-1"), edit)

	u.chat.UpdateToolItem("edit-1", func(item chat.ToolMessageItem) {
		item.SetResult(&message.ToolResult{
			ToolCallID: "edit-1",
			Name:       tools.EditToolName,
			Content:    "edited",
			Metadata: `{"diff":"--- a/internal/app/app.go\n+++ b/internal/app/app.go\n@@ -1 +1 @@\n-old\n+new\n",
				"additions":1,"removals":1}`,
		})
	})

	group, ok := u.chat.list.ItemAt(0).(*chat.ToolGroupMessageItem)
	require.True(t, ok, "consecutive calls fold into one run")

	out := ansi.Strip(group.Render(100))
	require.Contains(t, out, "internal/app/app.go")
	require.Contains(t, out, "+ new", "the patch is in the transcript while the run is collapsed")
}
