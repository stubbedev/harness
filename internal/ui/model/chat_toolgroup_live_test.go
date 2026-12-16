package model

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/chat"
)

// runningToolItemForLiveGroup builds a shell call that is still awaiting
// its result, so the group stays live.
func runningToolItemForLiveGroup(u *UI, id, command string) chat.MessageItem {
	return chat.NewToolMessageItem(
		u.com.Styles,
		"msg",
		message.ToolCall{
			ID:       id,
			Name:     "Bash",
			Input:    fmt.Sprintf(`{"command":%q}`, command),
			Finished: true,
		},
		nil,
		false,
	)
}

// liveGroupEditItem builds a settled edit carrying a large diff body
// that must stay behind the collapsed group.
func liveGroupEditItem(u *UI, id string) chat.MessageItem {
	diff := strings.Repeat("+secret-diff-line\n", 40)
	meta := `{"diff":` + strconv.Quote(diff) + `,"additions":40,"removals":0}`
	return chat.NewToolMessageItem(
		u.com.Styles,
		"msg",
		message.ToolCall{
			ID:       id,
			Name:     tools.EditToolName,
			Input:    `{"file_path":"internal/app/app.go","edits":[{"old_string":"old","new_string":"new"}]}`,
			Finished: true,
		},
		&message.ToolResult{
			ToolCallID: id,
			Name:       tools.EditToolName,
			Content:    "edited",
			Metadata:   meta,
		},
		false,
	)
}

// TestRunningToolGroupKeepsConversationVisibleInViewport pins that a
// long live tool run stays a single collapsed row: the conversation
// around it and the live running summary stay on screen while the diff
// body waits behind an expansion, and a result does not expand it.
func TestRunningToolGroupKeepsConversationVisibleInViewport(t *testing.T) {
	t.Parallel()
	u := newTestUI()

	user := chat.NewUserMessageItem(u.com.Styles, &message.Message{
		ID:   "user-1",
		Role: message.User,
		Parts: []message.ContentPart{
			message.TextContent{Text: "please fix the build"},
		},
	})
	assistant := chat.NewAssistantMessageItem(u.com.Styles, &message.Message{
		ID:   "assistant-1",
		Role: message.Assistant,
		Parts: []message.ContentPart{
			message.TextContent{Text: "I will run the checks now"},
		},
	})
	u.chat.AppendMessages(user, assistant)
	u.chat.AppendMessages(runningToolItemForLiveGroup(u, "shell-1", "go test ./..."))
	for i := range 7 {
		u.chat.AppendMessages(runningToolItemForLiveGroup(
			u,
			fmt.Sprintf("shell-%d", i+2),
			fmt.Sprintf("long-running-step-%d", i+2),
		))
	}
	u.chat.AppendMessages(liveGroupEditItem(u, "edit-1"))

	u.chat.SetSize(80, 12)

	require.NotNil(t, u.chat.MessageItem("user-1"))
	require.NotNil(t, u.chat.MessageItem("assistant-1"))
	require.NotNil(t, u.chat.ToolItem("shell-1"))
	require.NotNil(t, u.chat.ToolItem("edit-1"))
	require.Equal(t, 3, u.chat.Len(), "user, assistant and one folded group")

	group, ok := u.chat.list.ItemAt(2).(*chat.ToolGroupMessageItem)
	require.True(t, ok, "the tool calls fold into one group")
	require.Equal(t, uint8(0), group.ExpansionLevel())
	require.Len(t, group.ToolChildren(), 9)
	require.Equal(t, 1, len(splitLines(ansi.Strip(group.Render(80)))),
		"the collapsed group is one line")

	shown, hidden := viewShows(u,
		"please fix the build",
		"I will run the checks now",
		"Running (1/9 calls",
		"secret-diff-line",
	)
	require.Contains(t, shown, "please fix the build")
	require.Contains(t, shown, "I will run the checks now")
	require.Contains(t, shown, "Running (1/9 calls")
	require.Contains(t, hidden, "secret-diff-line")

	u.chat.UpdateToolItem("shell-1", func(item chat.ToolMessageItem) {
		item.SetResult(&message.ToolResult{ToolCallID: "shell-1", Name: "Bash", Content: "ok"})
	})
	require.Equal(t, uint8(0), group.ExpansionLevel())
	require.Equal(t, 1, len(splitLines(ansi.Strip(group.Render(80)))))

	shown, hidden = viewShows(u, "Running (2/9 calls", "secret-diff-line")
	require.Contains(t, shown, "Running (2/9 calls")
	require.Contains(t, hidden, "secret-diff-line")
}
