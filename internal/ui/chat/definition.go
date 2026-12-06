package chat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// DefinitionToolRenderContext renders definition tool messages.
type DefinitionToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (r *DefinitionToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	var params tools.LSPParams
	_ = json.Unmarshal([]byte(opts.ToolCall.Input), &params)
	// The count is only in the report's leading line, not in metadata.
	outcome := ToolOutcome{Duration: opts.Elapsed}
	if opts.Result != nil {
		line, _, _ := strings.Cut(opts.Result.Content, "\n")
		var count int
		if _, err := fmt.Sscanf(line, "Found %d definition(s):", &count); err == nil {
			outcome.Results = count
		}
	}
	return renderStandardTool(sty, width, opts, opts.Name, outcome, func() ([]string, bool) {
		return []string{params.Symbol}, true
	}, func() string {
		// Render code with syntax highlighting when metadata has it.
		var meta tools.DefinitionResponseMetadata
		if err := json.Unmarshal([]byte(opts.Result.Metadata), &meta); err == nil && meta.Content != "" {
			return toolOutputCodeContent(sty, meta.FilePath, meta.Content, 0, width, opts.ExpandedContent)
		}
		return toolPlainBody(sty, opts, width)
	})
}
