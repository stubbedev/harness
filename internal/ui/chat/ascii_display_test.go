package chat

import (
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// asciiStyles builds the styles a terminal without Nerd Fonts or
// Unicode draws with, the display installed once from options.tui.
func asciiStyles() *styles.Styles {
	s := styles.ThemeForProvider("")
	s.SetDisplay(styles.Display{Icons: config.IconSetASCII})
	return &s
}

// requireSevenBit fails on the first rune that cannot reach an ASCII
// terminal, naming the surface and the line that carried it.
func requireSevenBit(t *testing.T, surface, rendered string) {
	t.Helper()
	for line := range strings.SplitSeq(ansi.Strip(rendered), "\n") {
		for _, r := range line {
			require.Less(t, r, rune(0x80), "%s renders %q on an ASCII display: %q", surface, r, line)
		}
	}
}

// TestASCIIDisplayRendersSevenBitOnly is #212 and #237: every mark a
// transcript row draws - the status glyph, the count of a repeated kind,
// the separator between clauses, the model's icon and arrow, the queued
// prompt's clock and the truncation marker - comes from the one
// vocabulary, so an ASCII display emits no non-ASCII rune anywhere.
func TestASCIIDisplayRendersSevenBitOnly(t *testing.T) {
	t.Parallel()
	sty := asciiStyles()

	failed := NewToolMessageItem(sty, "msg", message.ToolCall{
		ID: "t1", Name: "shell", Input: shellRunInput("false"), Finished: true,
	}, &message.ToolResult{ToolCallID: "t1", Name: "shell", Content: "boom", IsError: true}, false)
	g := NewToolGroupMessageItem(sty, failed)
	g.AddTool(settledTool(sty, "t2", "shell", shellRunInput("ls")))
	g.AddTool(took(settledTool(sty, "t3", "shell", shellRunInput("pwd")), 2*time.Second))

	// A tool row: a failed call's status glyph, the kinds it repeated,
	// the separators and the duration badge.
	header := ansi.Strip(g.Render(120))
	require.Contains(t, header, "Shell x3", "the count uses the ASCII times mark")
	require.Contains(t, header, " | ", "the clauses are split by the ASCII separator")
	require.Contains(t, header, "Shell x3 x", "the failed kind carries the ASCII failure mark")
	requireSevenBit(t, "a tool row", header)

	// A folded body: the run opened to one line per call, each carrying
	// its own status glyph.
	g.SetExpansionLevel(1)
	folded := ansi.Strip(g.Render(60))
	require.Contains(t, folded, "Ran")
	require.Contains(t, folded, "x Shell false", "the failed call's one-liner carries the ASCII status mark")
	requireSevenBit(t, "a folded body", folded)

	// A queued prompt carries the queued mark.
	q := NewQueuedMessageItem(sty, "queued-1", []string{"wait for the tests"})
	requireSevenBit(t, "a queued prompt", q.Render(80))

	// The model footer carries the model icon and the routing arrow.
	cfg := config.NewTestStore(&config.Config{}).Config()
	info := NewAssistantInfoItem(sty, &message.Message{
		ID:    "info",
		Role:  message.Assistant,
		Parts: []message.ContentPart{message.Finish{Reason: message.FinishReasonEndTurn, Time: time.Now().Unix()}},
	}, cfg, time.Unix(0, 0))
	requireSevenBit(t, "the model footer", info.Render(80))

	// A named prompt invocation carries the arrow.
	requireSevenBit(t, "a prompt invocation row", promptInvocationRow(sty, "review"))
}

// TestASCIITruncationMarkIsSevenBit pins the truncation marker itself:
// the suffix ansi.Truncate spends is the vocabulary's, and the ASCII
// vocabulary spells it out.
func TestASCIITruncationMarkIsSevenBit(t *testing.T) {
	t.Parallel()

	sty := asciiStyles()
	truncated := ToolOneLiner(sty, settledTool(sty, "t1", "shell",
		shellRunInput("echo a-command-long-enough-to-need-cutting")), 20, false)
	require.Contains(t, ansi.Strip(truncated), styles.ASCIIIcons.Truncation)
	requireSevenBit(t, "a truncated one-liner", truncated)
}
