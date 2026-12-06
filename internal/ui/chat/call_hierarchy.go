package chat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// CallHierarchyToolRenderContext renders call hierarchy tool messages.
type CallHierarchyToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (r *CallHierarchyToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	var params tools.LSPParams
	_ = json.Unmarshal([]byte(opts.ToolCall.Input), &params)
	// The caller/callee count is only in the report's leading line, not
	// in metadata.
	outcome := ToolOutcome{Duration: opts.Elapsed}
	if opts.Result != nil {
		for line := range strings.SplitSeq(opts.Result.Content, "\n") {
			var count int
			if _, err := fmt.Sscanf(line, "%d caller(s):", &count); err == nil {
				outcome.Results = count
				break
			}
			if _, err := fmt.Sscanf(line, "%d callee(s):", &count); err == nil {
				outcome.Results = count
				break
			}
		}
	}
	return renderStandardTool(sty, width, opts, opts.Name, outcome, func() ([]string, bool) {
		direction := "incoming"
		if params.Direction == "outgoing" {
			direction = "outgoing"
		}
		return []string{params.Symbol, "", direction}, true
	}, nil)
}
