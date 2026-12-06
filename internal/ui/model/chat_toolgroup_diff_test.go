package model

import (
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/chat"
)

// A folded run spends one line on what it did: how many calls, which
// kinds, how many files and how much changed. The patches themselves are
// one key away, so a refactor does not bury the conversation.
func TestToolRunSummarisesChangesWhileCollapsed(t *testing.T) {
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
	require.Equal(t, 1, len(splitLines(out)), "a collapsed run is one line")
	require.Contains(t, out, "2 calls")
	require.Contains(t, out, "1 file")
	require.Contains(t, out, "+1 -1")
	require.NotContains(t, out, "internal/app/app.go", "the patch is not printed while folded")

	group.SetExpansionLevel(1)
	expanded := ansi.Strip(group.Render(100))
	require.Contains(t, expanded, "internal/app/app.go")
	require.Contains(t, expanded, "+ new")
}

func splitLines(s string) []string {
	lines := []string{}
	start := 0
	for i, r := range s {
		if r == '\n' {
			lines = append(lines, s[start:i])
			start = i + 1
		}
	}
	return append(lines, s[start:])
}
