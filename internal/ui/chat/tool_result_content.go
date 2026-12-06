package chat

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/diffdetect"
	"github.com/stubbedev/harness/internal/stringext"
	"github.com/stubbedev/harness/internal/ui/styles"
)

type toolResultContentWidths struct {
	Body int
	Diff int
}

func humanizedToolName(name string) string {
	name = strings.ReplaceAll(name, "_", " ")
	name = strings.ReplaceAll(name, "-", " ")
	return stringext.Capitalize(name)
}

func looksLikeMarkdown(content string) bool {
	patterns := []string{
		"# ",
		"## ",
		"**",
		"```",
		"- ",
		"1. ",
		"> ",
		"---",
		"***",
	}
	for _, p := range patterns {
		if strings.Contains(content, p) {
			return true
		}
	}
	return false
}

// toolOutputTerminalContent renders command output: highlighted as a
// unified diff when it is one (a `git diff`, a patch), plain text
// otherwise. Command output names no language, so a diff is the one
// shape worth recognizing; guessing a lexer from content would recolor
// ordinary logs.
func toolOutputTerminalContent(sty *styles.Styles, content string, width int, expanded bool) string {
	if diffdetect.IsUnifiedDiff(content) {
		// Command output is not a file change: it keeps the default
		// layout, so options.tui.diff_mode stays about the transcript's
		// own file diffs.
		return toolOutputDiffContentFromUnified(sty, config.DiffModeAuto, content, width, expanded)
	}
	return sty.Tool.Body.Render(toolOutputPlainContent(sty, content, width, expanded))
}

// expandedToolInputRows renders a call's scalar input parameters as sorted
// key=value rows for the expanded body. Folded, or with no scalar parameters,
// it renders nothing: the one-line header summary already names the call.
func expandedToolInputRows(sty *styles.Styles, input string, width int, expanded bool) string {
	if !expanded {
		return ""
	}
	var params map[string]any
	dec := json.NewDecoder(strings.NewReader(input))
	dec.UseNumber()
	if err := dec.Decode(&params); err != nil {
		return ""
	}
	var rows []string
	for _, key := range slices.Sorted(maps.Keys(params)) {
		var value string
		switch v := params[key].(type) {
		case string:
			value = v
		case json.Number:
			value = v.String()
		case bool:
			value = fmt.Sprint(v)
		default:
			// Nested objects and arrays are not scalar parameters, so
			// they are left out rather than dumped as JSON.
			continue
		}
		rows = append(rows, key+"="+FirstLine(value))
	}
	if len(rows) == 0 {
		return ""
	}
	return sty.Tool.Body.Render(toolOutputPlainContent(sty, strings.Join(rows, "\n"), width, true))
}

func renderToolResultTextContent(sty *styles.Styles, content string, widths toolResultContentWidths, expanded bool) string {
	var result json.RawMessage
	if err := json.Unmarshal([]byte(content), &result); err == nil {
		// Only an explicit expand pretty-prints a JSON body; folded it
		// stays a short plain preview instead of a JSON dump.
		if expanded {
			if prettyResult, err := json.MarshalIndent(result, "", "  "); err == nil {
				return sty.Tool.Body.Render(toolOutputCodeContent(sty, "result.json", string(prettyResult), 0, widths.Body, expanded))
			}
		}
		return sty.Tool.Body.Render(toolOutputPlainContent(sty, content, widths.Body, expanded))
	}
	if diffdetect.IsUnifiedDiff(content) {
		// A tool result body that happens to be a diff is not a file
		// change; see toolOutputTerminalContent.
		return toolOutputDiffContentFromUnified(sty, config.DiffModeAuto, content, widths.Diff, expanded)
	}
	if looksLikeMarkdown(content) {
		return sty.Tool.Body.Render(toolOutputCodeContent(sty, "result.md", content, 0, widths.Body, expanded))
	}
	return sty.Tool.Body.Render(toolOutputPlainContent(sty, content, widths.Body, expanded))
}
