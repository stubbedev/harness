package chat

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/hooks"
	"github.com/stubbedev/harness/internal/message"
)

// hookResultMetadata renders the metadata blob the agent attaches to a
// tool result, through the same types the agent and the renderer share.
func hookResultMetadata(t *testing.T, meta hooks.HookMetadata) string {
	t.Helper()
	data, err := json.Marshal(meta)
	require.NoError(t, err)
	return `{"hook":` + string(data) + `}`
}

// A hook that failed has no verdict, so its indicator line must say what
// went wrong, and the call's failures must also be countable from one
// summary line above the detail.
func TestHookIndicatorReportsFailures(t *testing.T) {
	t.Parallel()

	sty := groupStyles()
	meta := hookResultMetadata(t, hooks.HookMetadata{
		HookCount: 2,
		Decision:  hooks.DecisionNone.String(),
		Hooks: []hooks.HookInfo{
			{
				Name:     "lint",
				Event:    hooks.EventPreToolUse,
				Decision: hooks.DecisionNone,
				Failure:  &hooks.Failure{Kind: hooks.FailureTimeout, Reason: "timed out after 30s"},
			},
			{Name: "fmt", Event: hooks.EventPreToolUse, Decision: hooks.DecisionAllow},
		},
	})

	lines := strings.Split(ansi.Strip(toolOutputHookIndicator(sty, meta, 120)), "\n")
	require.Len(t, lines, 3, "one summary line, then one line per hook")

	require.Contains(t, lines[0], "WARN")
	require.Contains(t, lines[0], "1 hook failure")
	require.Contains(t, lines[0], "timed out after 30s")

	require.Contains(t, lines[1], "WARN")
	require.Contains(t, lines[1], "timed out after 30s")
	require.NotContains(t, lines[1], "OK", "a hook that never answered is not healthy")

	require.Contains(t, lines[2], "OK")
}

// A hook deny is the policy's decision, so a blocked call reads as one
// instead of as an ordinary tool failure.
func TestBlockedCallRendersAsHookDecision(t *testing.T) {
	t.Parallel()

	sty := groupStyles()
	opts := &ToolRenderOpts{
		ToolCall: message.ToolCall{Name: "shell"},
		Result: &message.ToolResult{
			Content: "Tool call blocked by hook. Reason: no rm -rf here",
			IsError: true,
			Metadata: hookResultMetadata(t, hooks.HookMetadata{
				HookCount: 1,
				Decision:  hooks.DecisionDeny.String(),
				Reason:    "no rm -rf here",
				Hooks: []hooks.HookInfo{{
					Name:     "guard",
					Event:    hooks.EventPreToolUse,
					Decision: hooks.DecisionDeny,
					Reason:   "no rm -rf here",
				}},
			}),
		},
		Status: ToolStatusError,
	}

	folded, ok := toolEarlyStateContent(sty, opts, 100)
	require.True(t, ok)
	folded = ansi.Strip(folded)
	require.Contains(t, folded, "Denied")
	require.Contains(t, folded, "no rm -rf here")
	require.NotContains(t, folded, "ERROR")
	require.NotContains(t, folded, "\n", "a folded block is one row")

	opts.ExpandedContent = true
	expanded, ok := toolEarlyStateContent(sty, opts, 100)
	require.True(t, ok)
	expanded = ansi.Strip(expanded)
	require.Contains(t, expanded, "Denied")
	require.Contains(t, expanded, "no rm -rf here")
	require.NotContains(t, expanded, "ERROR")
}

// A PostToolUse deny is feedback on a call that already ran, so a failed
// call keeps its error instead of claiming a hook blocked it.
func TestPostToolUseDenyIsNotABlock(t *testing.T) {
	t.Parallel()

	sty := groupStyles()
	opts := &ToolRenderOpts{
		ToolCall: message.ToolCall{Name: "shell"},
		Result: &message.ToolResult{
			Content: "exit status 1",
			IsError: true,
			Metadata: hookResultMetadata(t, hooks.HookMetadata{
				HookCount: 1,
				Decision:  hooks.DecisionDeny.String(),
				Reason:    "lint failed",
				Hooks: []hooks.HookInfo{{
					Name:     "lint",
					Event:    hooks.EventPostToolUse,
					Decision: hooks.DecisionDeny,
					Reason:   "lint failed",
				}},
			}),
		},
		Status: ToolStatusError,
	}

	out, ok := toolEarlyStateContent(sty, opts, 100)
	require.True(t, ok)
	out = ansi.Strip(out)
	require.Contains(t, out, "ERROR")
	require.Contains(t, out, "exit status 1")
	require.NotContains(t, out, "Denied")
}

// The truncation hint sits where every other body puts it: last.
func TestFoldedEditDiffEndsWithHiddenLinesHint(t *testing.T) {
	t.Parallel()

	sty := groupStyles()
	var diff strings.Builder
	diff.WriteString("--- a/file.go\n+++ b/file.go\n")
	for i := range 20 {
		fmt.Fprintf(&diff, "@@ -%d,1 +%d,1 @@\n-old line %d\n+new line %d\n", i+1, i+1, i, i)
	}

	out := ansi.Strip(toolOutputEditDiffContent(sty, config.DiffModeAuto, "file.go", tools.EditResponseMetadata{
		Diff: diff.String(),
	}, 1, 80, false))
	lines := strings.Split(out, "\n")

	require.Contains(t, lines[0], "@@ -1,20 +1,20 @@", "the diff opens the block")
	require.Contains(t, lines[len(lines)-1], hiddenLinesHint(sty, 1, false),
		"the hint closes the block, as it does for every other body")
}
