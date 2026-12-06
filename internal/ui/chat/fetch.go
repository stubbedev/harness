package chat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// -----------------------------------------------------------------------------
// Fetch Tool
// -----------------------------------------------------------------------------

// FetchToolRenderContext renders fetch tool messages.
type FetchToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (f *FetchToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	var params tools.FetchParams
	parseErr := json.Unmarshal([]byte(opts.ToolCall.Input), &params)
	// The response status and the size of the body the server sent are
	// not recorded in the result metadata, so the header reports what the
	// result carries: its size and line count.
	outcome := ToolOutcome{Duration: opts.Elapsed}
	if opts.Result != nil && opts.Result.Content != "" {
		outcome.Bytes = int64(len(opts.Result.Content))
		outcome.Lines = len(strings.Split(opts.Result.Content, "\n"))
	}
	return renderStandardTool(sty, width, opts, opts.Name, outcome, func() ([]string, bool) {
		if parseErr != nil {
			return nil, false
		}
		toolParams := []string{params.URL}
		if params.Format != "" {
			toolParams = append(toolParams, "format", params.Format)
		}
		if params.Timeout != 0 {
			toolParams = append(toolParams, "timeout", formatTimeout(params.Timeout))
		}
		return toolParams, true
	}, func() string {
		// Determine file extension for syntax highlighting based on format.
		file := getFileExtensionForFormat(params.Format)
		return toolOutputCodeContent(sty, file, opts.Result.Content, 0, width, opts.ExpandedContent)
	})
}

// getFileExtensionForFormat returns a filename with appropriate extension for syntax highlighting.
func getFileExtensionForFormat(format string) string {
	switch format {
	case "text":
		return "fetch.txt"
	case "html":
		return "fetch.html"
	default:
		return "fetch.md"
	}
}

// -----------------------------------------------------------------------------
// WebSearch Tool
// -----------------------------------------------------------------------------

// WebSearchToolRenderContext renders web_search tool messages.
type WebSearchToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (w *WebSearchToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	outcome := ToolOutcome{Duration: opts.Elapsed}
	// The result count is only in the report's leading line; there is no
	// metadata count to read.
	if opts.Result != nil {
		var count int
		line, _, _ := strings.Cut(opts.Result.Content, "\n")
		if _, err := fmt.Sscanf(line, "Found %d search results:", &count); err == nil {
			outcome.Results = count
		}
	}
	return renderStandardTool(sty, width, opts, opts.Name, outcome, func() ([]string, bool) {
		var params tools.WebSearchParams
		if err := json.Unmarshal([]byte(opts.ToolCall.Input), &params); err != nil {
			return nil, false
		}
		return []string{params.Query}, true
	}, func() string {
		return toolOutputMarkdownContent(sty, opts.Result.Content, width, opts.ExpandedContent)
	})
}
