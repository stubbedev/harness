package chat

import (
	"encoding/json"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// TestItemEnvDiffModeReachesTheDiffRenderer is #171: the configured diff
// layout travels through ItemEnv into the call's ToolRenderOpts, so the
// transcript renders file diffs in it.
func TestItemEnvDiffModeReachesTheDiffRenderer(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	diff := "diff --git a/x.go b/x.go\n--- a/x.go\n+++ b/x.go\n@@ -1,3 +1,3 @@\n package main\n \n-var a = 1\n+var a = 2\n"
	meta, err := json.Marshal(tools.EditResponseMetadata{Diff: diff})
	require.NoError(t, err)

	render := func(mode config.DiffMode) string {
		item := NewToolMessageItem(&sty, "msg", message.ToolCall{
			ID: "t1", Name: tools.EditToolName,
			Input:    `{"file_path":"x.go"}`,
			Finished: true,
		}, &message.ToolResult{
			ToolCallID: "t1", Name: tools.EditToolName,
			Metadata: string(meta),
		}, false, &ItemEnv{DiffMode: mode})
		item.SetExpansionLevel(1)
		require.Equal(t, mode, item.DiffMode())
		return ansi.Strip(item.BodyRender(ToolBodyWidth(140, 0)))
	}

	unified := render(config.DiffModeUnified)
	split := render(config.DiffModeSplit)
	require.NotEqual(t, unified, split, "the configured layout must reach the rendered diff")

	auto := render(config.DiffModeAuto)
	require.Equal(t, unified, auto, "auto keeps the unified layout")
}
