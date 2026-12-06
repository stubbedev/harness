package chat

import (
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/message"
)

// A view says how much it showed: the header carries the line count of the
// content the call returned, so a truncated read is visible without
// expanding it.
func TestViewHeaderReportsLineCount(t *testing.T) {
	t.Parallel()

	sty := groupStyles()
	item := NewToolMessageItem(sty, "msg", message.ToolCall{
		ID:       "t1",
		Name:     "view",
		Input:    `{"file_path":"internal/ui/chat/file.go","limit":3}`,
		Finished: true,
	}, &message.ToolResult{
		ToolCallID: "t1",
		Name:       "view",
		Content:    "1  package chat\n2\n3  import (",
	}, false)

	rendered := ansi.Strip(item.Render(120))
	require.Contains(t, rendered, "3 lines")
}

func TestViewHeaderOmitsLinesForSkillContent(t *testing.T) {
	t.Parallel()

	sty := groupStyles()
	item := NewToolMessageItem(sty, "msg", message.ToolCall{
		ID:       "t1",
		Name:     "view",
		Input:    `{"file_path":"skill://demo"}`,
		Finished: true,
	}, &message.ToolResult{
		ToolCallID: "t1",
		Name:       "view",
		Content:    "skill body",
		Metadata:   `{"resource_type":"skill","resource_name":"demo"}`,
	}, false)

	rendered := ansi.Strip(item.Render(120))
	require.NotContains(t, rendered, "lines")
}
