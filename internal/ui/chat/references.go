package chat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// ReferencesToolRenderContext renders references tool messages.
type ReferencesToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (r *ReferencesToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	var params tools.LSPParams
	_ = json.Unmarshal([]byte(opts.ToolCall.Input), &params)
	// The counts are only in the report's leading line, not in metadata.
	outcome := ToolOutcome{Duration: opts.Elapsed}
	if opts.Result != nil {
		line, _, _ := strings.Cut(opts.Result.Content, "\n")
		var refs, files int
		if _, err := fmt.Sscanf(line, "Found %d reference(s) in %d file(s):", &refs, &files); err == nil {
			outcome.Results = refs
			outcome.Files = files
		}
	}
	return renderStandardTool(sty, width, opts, opts.Name, outcome, func() ([]string, bool) {
		toolParams := []string{params.Symbol}
		if params.Path != "" {
			toolParams = append(toolParams, "path", opts.ShortPath(params.Path))
		}
		return toolParams, true
	}, nil)
}
