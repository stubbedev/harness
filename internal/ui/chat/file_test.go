package chat

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/message"
)

// newWriteItem builds a finished Write call whose result carries the
// unified diff and change counts the tool records.
func newWriteItem(t *testing.T) ToolMessageItem {
	t.Helper()
	input, err := json.Marshal(tools.WriteParams{
		FilePath: "main.go",
		Content:  "package main\n\nfunc main() {}\n// only in the file, never in the diff\n",
	})
	require.NoError(t, err)
	meta, err := json.Marshal(tools.WriteResponseMetadata{
		Diff:      "--- a/main.go\n+++ b/main.go\n@@ -1,2 +1,2 @@\n-package main\n+package app\n func main() {}\n",
		Additions: 1,
		Removals:  1,
	})
	require.NoError(t, err)
	return NewToolMessageItem(groupStyles(), "msg",
		message.ToolCall{ID: "w1", Name: tools.WriteToolName, Input: string(input), Finished: true},
		&message.ToolResult{ToolCallID: "w1", Name: tools.WriteToolName, Content: "written", Metadata: string(meta)},
		false,
	)
}

// Expanding a Write shows the change, not the whole written file.
func TestWriteExpansionShowsDiff(t *testing.T) {
	t.Parallel()

	item := newWriteItem(t)
	item.SetExpansionLevel(1)

	out := ansi.Strip(item.RawRender(80))
	require.Contains(t, out, "+ package app")
	require.Contains(t, out, "- package main")
	require.NotContains(t, out, "only in the file", "expansion must not dump the written content")
}

// The Write header reports the diff stat from the same metadata its
// one-liner and its body use.
func TestWriteHeaderReportsDiffStat(t *testing.T) {
	t.Parallel()

	item := newWriteItem(t)
	header, _, _ := strings.Cut(ansi.Strip(item.RawRender(80)), "\n")
	require.Contains(t, header, "+1 -1")
	require.NotContains(t, header, "1 file", "a file count is not a diff stat")
}
