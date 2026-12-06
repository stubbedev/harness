package chat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// LSPRestartToolRenderContext renders lsprestart tool messages.
type LSPRestartToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (r *LSPRestartToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	var params tools.LSPRestartParams
	_ = json.Unmarshal([]byte(opts.ToolCall.Input), &params)
	// The restarted-client count is only in the result's first line.
	outcome := ToolOutcome{Duration: opts.Elapsed}
	if opts.Result != nil {
		line, _, _ := strings.Cut(opts.Result.Content, "\n")
		var count int
		if _, err := fmt.Sscanf(line, "Successfully restarted %d LSP client(s):", &count); err == nil {
			outcome.Results = count
		}
	}
	return renderStandardTool(sty, width, opts, opts.Name, outcome, func() ([]string, bool) {
		if params.Name == "" {
			return []string{"all"}, true
		}
		return []string{params.Name}, true
	}, nil)
}
