package chat

import (
	"strings"

	"github.com/stubbedev/harness/internal/ui/styles"
)

// GenericToolRenderContext renders unknown/generic tool messages.
type GenericToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (g *GenericToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	return renderStandardTool(sty, width, opts, humanizedToolName(opts.ToolCall.Name), ToolOutcome{Duration: opts.Elapsed}, func() ([]string, bool) {
		summary := ToolCallSummary(opts.ToolCall, opts.WorkingDir)
		return []string{summary}, true
	}, func() string {
		args := expandedToolInputRows(sty, opts.ToolCall.Input, width, opts.ExpandedContent)
		if opts.Result.Data != "" && strings.HasPrefix(opts.Result.MIMEType, "image/") {
			return joinToolParts(args, sty.Tool.Body.Render(toolOutputImageContent(sty, opts.Result.Data, opts.Result.MIMEType)))
		}
		body := renderToolResultTextContent(sty, opts.Result.Content, toolResultContentWidths{Body: width, Diff: width}, opts.ExpandedContent)
		return joinToolParts(args, body)
	})
}
