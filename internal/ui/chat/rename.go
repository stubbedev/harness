package chat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// RenameToolRenderContext renders rename tool messages.
type RenameToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (r *RenameToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	var params tools.LSPParams
	_ = json.Unmarshal([]byte(opts.ToolCall.Input), &params)
	// A rename reports the files it changed in its first line; it has no
	// metadata of its own.
	outcome := ToolOutcome{Duration: opts.Elapsed}
	if opts.Result != nil {
		line, _, _ := strings.Cut(opts.Result.Content, "\n")
		if idx := strings.LastIndex(line, " in "); idx >= 0 {
			var files int
			if _, err := fmt.Sscanf(line[idx+len(" in "):], "%d file(s):", &files); err == nil {
				outcome.Files = files
			}
		}
	}
	return renderStandardTool(sty, width, opts, opts.Name, outcome, func() ([]string, bool) {
		toolParams := []string{params.Symbol + " → " + params.NewName}
		if params.Path != "" {
			toolParams = append(toolParams, "path", opts.ShortPath(params.Path))
		}
		return toolParams, true
	}, nil)
}
