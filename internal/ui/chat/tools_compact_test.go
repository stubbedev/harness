package chat

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// compactTestTool builds a settled tool call the group can hold.
func compactTestTool(sty *styles.Styles, id string) ToolMessageItem {
	return NewToolMessageItem(sty, "msg", message.ToolCall{
		ID: id, Name: "Bash", Input: `{"command":"ls"}`, Finished: true,
	}, &message.ToolResult{ToolCallID: id, Name: "Bash", Content: "ok"}, false)
}

// TestSetCompactReachesGroupChildren is #170: the one setter applied by
// the install path compacts a whole run, because the group forwards the
// mode to its children.
func TestSetCompactReachesGroupChildren(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	first := compactTestTool(&sty, "t1")
	second := compactTestTool(&sty, "t2")
	group := NewToolGroupMessageItem(&sty, first)
	group.AddTool(second)

	SetCompact([]MessageItem{group}, true)

	for _, child := range group.ToolChildren() {
		c, ok := child.(Compactable)
		require.True(t, ok)
		require.True(t, c.IsCompact(), "a group must forward the mode to every child")
	}
	require.True(t, group.IsCompact())

	SetCompact([]MessageItem{group}, false)
	require.False(t, group.IsCompact())
	for _, child := range group.ToolChildren() {
		require.False(t, child.(Compactable).IsCompact())
	}
}
