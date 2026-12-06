package chat

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// -----------------------------------------------------------------------------
// View Tool
// -----------------------------------------------------------------------------

// ViewToolRenderContext renders view tool messages.
type ViewToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (v *ViewToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	if opts.IsPending() {
		return pendingToolView(sty, opts, opts.Name, "", width)
	}

	var params tools.ViewParams
	if err := json.Unmarshal([]byte(opts.ToolCall.Input), &params); err != nil {
		return toolErrorContent(sty, &message.ToolResult{Content: "Invalid parameters"}, width)
	}

	file := opts.ShortPath(params.FilePath)
	toolParams := []string{file}
	if params.Limit != 0 {
		toolParams = append(toolParams, "limit", fmt.Sprintf("%d", params.Limit))
	}
	if params.Offset != 0 {
		toolParams = append(toolParams, "offset", fmt.Sprintf("%d", params.Offset))
	}

	// The file's own content, from the metadata when the call carries it.
	var meta tools.ViewResponseMetadata
	content := opts.Result.Content
	if opts.Result != nil {
		if err := json.Unmarshal([]byte(opts.Result.Metadata), &meta); err == nil && meta.Content != "" {
			content = meta.Content
		}
	}

	outcome := ToolOutcome{Duration: opts.Elapsed}
	if content != "" && meta.ResourceType != tools.ViewResourceSkill {
		outcome.Lines = lineCount(content)
	}
	header := toolHeaderWith(sty, opts.Name, width, opts, outcome, toolParams...)
	if opts.Compact {
		return header
	}

	if earlyState, ok := toolEarlyStateContent(sty, opts, width); ok {
		return joinToolParts(header, earlyState)
	}

	if !opts.HasResult() {
		return header
	}

	// Handle image content.
	if opts.Result.Data != "" && strings.HasPrefix(opts.Result.MIMEType, "image/") {
		body := toolOutputImageContent(sty, opts.Result.Data, opts.Result.MIMEType)
		return joinToolParts(header, body)
	}

	// Handle skill content.
	if meta.ResourceType == tools.ViewResourceSkill {
		body := toolOutputSkillContent(sty, meta.ResourceName, meta.ResourceDescription)
		return joinToolParts(header, body)
	}

	if content == "" {
		return header
	}

	// Render code content with syntax highlighting.
	body := toolOutputCodeContent(sty, params.FilePath, content, params.Offset, width, opts.ExpandedContent)
	return joinToolParts(header, body)
}

// lineCount counts the lines a rendered body carries.
func lineCount(content string) int {
	if content == "" {
		return 0
	}
	return strings.Count(content, "\n") + 1
}

// -----------------------------------------------------------------------------
// Write Tool
// -----------------------------------------------------------------------------

// WriteToolRenderContext renders write tool messages.
type WriteToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (w *WriteToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	if opts.IsPending() {
		if path, ok := partialStringField(opts.ToolCall.Input, "file_path"); ok && path != "" {
			return pendingToolView(sty, opts, opts.Name, opts.ShortPath(path), width)
		}
		return pendingToolView(sty, opts, opts.Name, "", width)
	}

	var params tools.WriteParams
	if err := json.Unmarshal([]byte(opts.ToolCall.Input), &params); err != nil {
		return toolErrorContent(sty, &message.ToolResult{Content: "Invalid parameters"}, width)
	}

	file := opts.ShortPath(params.FilePath)

	// The change counts ride in the result metadata; the header shows
	// them so folding and expanding report the same numbers.
	var meta tools.WriteResponseMetadata
	hasMeta := false
	if opts.HasResult() && !opts.Result.IsError {
		hasMeta = json.Unmarshal([]byte(opts.Result.Metadata), &meta) == nil
	}
	headerParams := []string{file}
	if hasMeta {
		if stat := styleDiffStat(sty, meta.Additions, meta.Removals); stat != "" {
			headerParams = append(headerParams, "", stat)
		}
	}
	header := toolHeaderWith(sty, opts.Name, width, opts, ToolOutcome{}, headerParams...)
	if opts.Compact {
		return header
	}

	if !opts.HasResult() {
		if earlyState, ok := toolEarlyStateContent(sty, opts, width); ok {
			return joinToolParts(header, earlyState)
		}
		return header
	}

	// On error with diff metadata (e.g. denied permission), show error + diff.
	if opts.Result.IsError {
		if err := json.Unmarshal([]byte(opts.Result.Metadata), &meta); err == nil && meta.Diff != "" {
			errLine := toolErrorContent(sty, opts.Result, width)
			diff := toolOutputDiffContentFromUnified(sty, opts.DiffMode, meta.Diff, width, opts.ExpandedContent)
			return strings.Join([]string{header, "", errLine, "", diff}, "\n")
		}
		return joinToolParts(header, toolErrorContent(sty, opts.Result, width))
	}

	// Expanding shows the change, not the whole file: the written
	// content is what the diff already says, in full and at a glance.
	if hasMeta && meta.Diff != "" {
		return joinToolParts(header, toolOutputDiffContentFromUnified(sty, opts.DiffMode, meta.Diff, width, opts.ExpandedContent))
	}
	if params.Content != "" {
		body := toolOutputCodeContent(sty, params.FilePath, params.Content, 0, width, opts.ExpandedContent)
		return joinToolParts(header, body)
	}

	return header
}

// toolChangeDiff renders the compact diff of a file-changing call, or
// "" for a call that changed nothing, is still running, or failed. The
// file's own label lives on the call's one-liner, so the digest that
// pairs them under a collapsed group needs the patch alone.
func toolChangeDiff(sty *styles.Styles, t ToolMessageItem, width int) string {
	result := t.Result()
	if result == nil || result.IsError || result.Metadata == "" || t.EffectiveStatus() != ToolStatusSuccess {
		return ""
	}
	switch t.ToolCall().Name {
	case tools.EditToolName:
		var params tools.EditParams
		if err := json.Unmarshal([]byte(t.ToolCall().Input), &params); err != nil {
			return ""
		}
		var meta tools.EditResponseMetadata
		if err := json.Unmarshal([]byte(result.Metadata), &meta); err != nil {
			return ""
		}
		if meta.Diff == "" && meta.OldContent == "" && meta.NewContent == "" {
			return ""
		}
		return toolOutputEditDiffContent(sty, t.DiffMode(), common.ShortPath(t.WorkingDir(), params.FilePath), meta, len(params.Edits), width, false)
	case tools.WriteToolName:
		var meta tools.WriteResponseMetadata
		if err := json.Unmarshal([]byte(result.Metadata), &meta); err != nil || meta.Diff == "" {
			return ""
		}
		return toolOutputDiffContentFromUnified(sty, t.DiffMode(), meta.Diff, width, false)
	default:
		return ""
	}
}

// -----------------------------------------------------------------------------
// Edit Tool
// -----------------------------------------------------------------------------

// EditToolRenderContext renders multi-edit tool messages.
type EditToolRenderContext struct{}

// RenderTool implements the [ToolRenderer] interface.
func (m *EditToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	// Edit tool uses full width for diffs.
	if opts.IsPending() {
		if path, ok := partialStringField(opts.ToolCall.Input, "file_path"); ok && path != "" {
			return pendingToolView(sty, opts, opts.Name, opts.ShortPath(path), width)
		}
		return pendingToolView(sty, opts, opts.Name, "", width)
	}

	var params tools.EditParams
	if err := json.Unmarshal([]byte(opts.ToolCall.Input), &params); err != nil {
		return toolErrorContent(sty, &message.ToolResult{Content: "Invalid parameters"}, width)
	}

	file := opts.ShortPath(params.FilePath)
	toolParams := []string{file}
	if len(params.Edits) > 0 {
		toolParams = append(toolParams, "edits", fmt.Sprintf("%d", len(params.Edits)))
	}

	header := toolHeader(sty, opts.Name, width, opts, toolParams...)
	if opts.Compact {
		return header
	}

	if !opts.HasResult() {
		if earlyState, ok := toolEarlyStateContent(sty, opts, width); ok {
			return joinToolParts(header, earlyState)
		}
		return header
	}

	// Get diff content from metadata.
	var meta tools.EditResponseMetadata
	if err := json.Unmarshal([]byte(opts.Result.Metadata), &meta); err != nil {
		body := sty.Tool.Body.Render(toolOutputPlainContent(sty, opts.Result.Content, width, opts.ExpandedContent))
		return joinToolParts(header, body)
	}

	// Render diff with optional failed edits note.
	diff := toolOutputEditDiffContent(sty, opts.DiffMode, file, meta, len(params.Edits), width, opts.ExpandedContent)

	// On error (e.g. denied permission), show error above the diff.
	if opts.Result.IsError {
		errLine := toolErrorContent(sty, opts.Result, width)
		return strings.Join([]string{header, "", errLine, "", diff}, "\n")
	}

	return joinToolParts(header, diff)
}
