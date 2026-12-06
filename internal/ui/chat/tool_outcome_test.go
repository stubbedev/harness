package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/message"
)

// renderToolHeader renders one finished call at a width that never truncates
// and returns its header line, stripped of styling.
func renderToolHeader(t *testing.T, name, input string, result *message.ToolResult) string {
	t.Helper()
	sty := groupStyles()
	item := NewToolMessageItem(sty, "msg", message.ToolCall{
		ID: "t1", Name: name, Input: input, Finished: true,
	}, result, false)
	return firstRenderedLine(item.Render(200))
}

// renderToolHeaderAfter renders one finished call whose elapsed time is known,
// so the duration badge is in reach.
func renderToolHeaderAfter(t *testing.T, name, input string, result *message.ToolResult, elapsed time.Duration) string {
	t.Helper()
	sty := groupStyles()
	item := NewToolMessageItem(sty, "msg", message.ToolCall{
		ID: "t1", Name: name, Input: input, Finished: true,
	}, result, false)
	ageToolItem(item, elapsed)
	return firstRenderedLine(item.Render(200))
}

func firstRenderedLine(rendered string) string {
	line, _, _ := strings.Cut(ansi.Strip(rendered), "\n")
	return line
}

// ageToolItem pins an item's elapsed time by hand: a call built with
// Finished already set never saw the running-to-finished transition that
// starts the clock.
func ageToolItem(item ToolMessageItem, elapsed time.Duration) {
	end := time.Now()
	start := end.Add(-elapsed)
	switch it := item.(type) {
	case *baseToolMessageItem:
		it.startedAt, it.finishedAt = start, end
	case *LSPToolMessageItem:
		it.startedAt, it.finishedAt = start, end
	}
}

func TestFetchHeaderCarriesOutcome(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "fetch",
		Content:    "Fetched https://example.com\n\nline one\nline two",
	}
	header := renderToolHeaderAfter(t, "fetch", `{"url":"https://example.com"}`, result, 2*time.Second)

	require.Contains(t, header, "line", "the header reports the result's line count")
	require.Contains(t, header, "B", "the header reports the result's size")
	require.Contains(t, header, "2s", "the settled call carries its duration")
}

func TestWebSearchHeaderCarriesResultCount(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "web_search",
		Content:    "Found 10 search results:\n\n1. One\n   URL: https://a\n\n2. Two\n   URL: https://b\n",
	}
	header := renderToolHeader(t, "web_search", `{"query":"golang"}`, result)

	require.Contains(t, header, "10 results")
}

func TestDiagnosticsHeaderCarriesCounts(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "lsp",
		Content: "<file_diagnostics>\nError at x.go:1:1: broken\n</file_diagnostics>\n" +
			"<diagnostic_summary>\nCurrent file: 3 errors, 1 warning\nProject: 4 errors, 2 warnings\n</diagnostic_summary>\n",
	}
	header := renderToolHeader(t, "lsp", `{"action":"diagnostics","path":"x.go"}`, result)

	require.Contains(t, header, "3 errors, 1 warning")
}

func TestDiagnosticsHeaderUsesProjectCounts(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "lsp",
		Content: "<diagnostic_summary>\nCurrent file: 0 errors, 0 warnings\n" +
			"Project: 2 errors, 0 warnings\n</diagnostic_summary>\n",
	}
	header := renderToolHeader(t, "lsp", `{"action":"diagnostics"}`, result)

	require.Contains(t, header, "2 errors")
}

func TestReferencesHeaderCarriesCounts(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "lsp",
		Content:    "Found 12 reference(s) in 3 file(s):\n\nx.go (12 reference(s)):\n",
	}
	header := renderToolHeader(t, "lsp", `{"action":"references","symbol":"Foo"}`, result)

	require.Contains(t, header, "12 results")
	require.Contains(t, header, "3 files")
}

func TestDefinitionHeaderCarriesCount(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "lsp",
		Content:    "Found 2 definition(s):\n\nx.go:1\n",
	}
	header := renderToolHeader(t, "lsp", `{"action":"definition","symbol":"Foo"}`, result)

	require.Contains(t, header, "2 results")
}

func TestSymbolsHeaderCarriesCount(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "lsp",
		Content:    "Function Foo (line 3)\nMethod Bar (line 10)\n",
	}
	header := renderToolHeader(t, "lsp", `{"action":"symbols","path":"x.go"}`, result)

	require.Contains(t, header, "2 results")
}

func TestRenameHeaderCarriesFileCount(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "lsp",
		Content:    "Renamed 'Old' to 'New' in 3 file(s):\n\n  a.go\n  b.go\n  c.go\n",
	}
	header := renderToolHeader(t, "lsp", `{"action":"rename","symbol":"Old","new_name":"New"}`, result)

	require.Contains(t, header, "3 files")
}

func TestReplaceSymbolHeaderCarriesChangeCount(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "lsp",
		Content:    "Replaced symbol 'Foo' in x.go (lines 3-5)\n",
	}
	header := renderToolHeader(t, "lsp", `{"action":"replace_symbol","symbol":"Foo","path":"x.go","replacement":"bar"}`, result)

	require.Contains(t, header, "1 file")
}

func TestCallHierarchyHeaderCarriesCount(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "lsp",
		Content:    "Call hierarchy for 'Foo':\n\n2 caller(s):\n\n  a.go:3 — Bar\n",
	}
	header := renderToolHeader(t, "lsp", `{"action":"call_hierarchy","symbol":"Foo"}`, result)

	require.Contains(t, header, "2 results")
}

func TestLSPRestartHeaderCarriesCount(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "lsp",
		Content:    "Successfully restarted 2 LSP client(s): gopls, pyright\n",
	}
	header := renderToolHeader(t, "lsp", `{"action":"restart"}`, result)

	require.Contains(t, header, "2 results")
}

func TestWaitHeaderShowsCollectedOutcome(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "wait",
		Content:    "All waited jobs finished.\n\nbackground job job-1 (ls): exited\n",
	}
	header := renderToolHeader(t, "wait", `{"wait_for":["job-1"]}`, result)

	require.Contains(t, header, "job-1")
	require.Contains(t, header, "All waited jobs finished.")
}

func TestTimerHeaderShowsArmedLength(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "timer",
		Content:    "[timer timer-1 armed for 5m0s; it fires at 2026-10-28T12:00:00Z]\n",
	}
	header := renderToolHeader(t, "timer", `{"seconds":300}`, result)

	require.Contains(t, header, "5m 0s")
}

func TestMCPHeaderSummarisesCall(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "mcp_github_search",
		Content:    `{"items":[{"name":"one"}]}`,
	}
	header := renderToolHeaderAfter(t, "mcp_github_search", `{"query":"hello","limit":5}`, result, 2*time.Second)

	require.Contains(t, header, "hello", "the header summarises the call's scalar arguments")
	require.NotContains(t, header, `{"query"`, "the header no longer dumps the raw input")
	require.Contains(t, header, "2s", "the settled call carries its duration")
}

func TestGenericHeaderSummarisesCall(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "custom_tool",
		Content:    "plain result",
	}
	header := renderToolHeaderAfter(t, "custom_tool", `{"query":"hello","limit":5}`, result, 2*time.Second)

	require.Contains(t, header, "hello")
	require.NotContains(t, header, `{"query"`)
	require.Contains(t, header, "2s")
}

func TestMCPExpandedBodyShowsArgumentsAndPrettyJSON(t *testing.T) {
	t.Parallel()

	sty := groupStyles()
	item := NewToolMessageItem(sty, "msg", message.ToolCall{
		ID: "t1", Name: "mcp_github_search", Input: `{"query":"hello","limit":5}`, Finished: true,
	}, &message.ToolResult{
		ToolCallID: "t1",
		Name:       "mcp_github_search",
		Content:    `{"items":[{"name":"one"}]}`,
	}, false)
	item.SetExpansionLevel(1)

	rendered := ansi.Strip(item.Render(120))
	require.Contains(t, rendered, "query=hello", "an expanded call shows its arguments as key=value rows")
	require.Contains(t, rendered, "\"name\": \"one\"", "an expanded call pretty-prints its JSON result")
}

func TestAgentControlHeaderCarriesDuration(t *testing.T) {
	t.Parallel()

	result := &message.ToolResult{
		ToolCallID: "t1",
		Name:       "agent",
		Content:    "Message sent to bg-1.",
	}
	header := renderToolHeaderAfter(t, "agent", `{"message":"hi","handles":["bg-1"]}`, result, 2*time.Second)

	require.Contains(t, header, "bg-1")
	require.Contains(t, header, "2s")
}
