package chat

import (
	"encoding/json"
	"strings"

	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// SymbolsToolRenderContext renders symbols tool messages.
type SymbolsToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (r *SymbolsToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	var params tools.LSPParams
	_ = json.Unmarshal([]byte(opts.ToolCall.Input), &params)
	// Each symbol the tool lists carries its line; counting them is the
	// only count available, since symbols results carry no metadata.
	outcome := ToolOutcome{Duration: opts.Elapsed}
	if opts.Result != nil {
		outcome.Results = strings.Count(opts.Result.Content, "(line ")
	}
	return renderStandardTool(sty, width, opts, opts.Name, outcome, func() ([]string, bool) {
		return []string{opts.ShortPath(params.Path)}, true
	}, func() string {
		// Render as code to preserve tree indentation.
		return toolOutputCodeContent(sty, params.Path, opts.Result.Content, 0, width, opts.ExpandedContent)
	})
}
