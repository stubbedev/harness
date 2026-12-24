package chat

import (
	"fmt"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/styles"
	memory "github.com/stubbedev/memory-go"
)

// TestAssistantMessageItemExpandable guards the Expandable contract on
// AssistantMessageItem along the keyboard-driven expand path. The earlier
// implementation returned no value, which meant the type silently did
// not satisfy chat.Expandable and the keyboard-driven expand path in
// model/chat.go skipped thinking blocks.
//
// We exercise the contract through the bare Expandable interface (the
// same dispatch site model.Chat.ToggleExpandedSelectedItem uses), which
// proves both that AssistantMessageItem still satisfies the interface
// and that the bool return reports the right semantic state at every
// point in the cycle.
func TestAssistantMessageItemExpandable(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	// Short thinking: under the tail-window cap, so the cycle is
	// collapsed -> full -> collapsed (tail-window is skipped).
	msg := thinkingMessage("m1", "step one\nstep two\nstep three", "")
	item := NewAssistantMessageItem(&sty, msg).(*AssistantMessageItem)

	exp, ok := any(item).(Expandable)
	require.True(t, ok, "AssistantMessageItem must satisfy Expandable")

	require.Equal(t, thinkingCollapsed, item.thinkingViewMode,
		"new items must start in the collapsed view-mode")
	require.True(t, exp.ToggleExpanded(),
		"first toggle of a non-empty thinking block must report expanded")
	require.Equal(t, thinkingFullExpanded, item.thinkingViewMode,
		"short blocks must skip tail-window and land in full expansion")
	require.False(t, exp.ToggleExpanded(),
		"second toggle must report collapsed (cycle closed)")
	require.Equal(t, thinkingCollapsed, item.thinkingViewMode)
}

// TestAssistantMessageItemExpandableEmptyThinkingNoOp guards the B2
// fix: a message with no thinking text must treat ToggleExpanded as a
// no-op. Mutating the view mode in that case would thrash the
// thinking-section cache key for no visible benefit and would surprise
// the caller (model.Chat.ToggleExpandedSelectedItem would treat a
// "now collapsed" return as a real state change and re-scroll on it).
func TestAssistantMessageItemExpandableEmptyThinkingNoOp(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	msg := &message.Message{ID: "m1-empty", Role: message.Assistant}
	item := NewAssistantMessageItem(&sty, msg).(*AssistantMessageItem)

	exp, ok := any(item).(Expandable)
	require.True(t, ok, "AssistantMessageItem must satisfy Expandable")

	require.Equal(t, thinkingCollapsed, item.thinkingViewMode)
	require.False(t, exp.ToggleExpanded(),
		"empty thinking must report current (collapsed) state without flipping")
	require.Equal(t, thinkingCollapsed, item.thinkingViewMode,
		"empty-thinking toggle must not mutate thinkingViewMode")

	// Whitespace-only thinking is still effectively empty.
	item.message.Parts = []message.ContentPart{
		message.ReasoningContent{Thinking: "  \n\n\t  ", StartedAt: testStartedAt},
	}
	require.False(t, exp.ToggleExpanded())
	require.Equal(t, thinkingCollapsed, item.thinkingViewMode)
}

// TestAssistantMessageItemTailWindowBoundary guards the B1 fix: the
// tail-window heuristic must compare logical line counts (1 +
// newline count) against the cap, not raw newline counts. A source
// whose logical line count exactly equals the cap must NOT trip the
// tail-window step (full render still fits cleanly under the cap),
// while one logical line over the cap must trip it.
func TestAssistantMessageItemTailWindowBoundary(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()

	atCap := buildLines(maxExpandedThinkingTailLines)
	overCap := buildLines(maxExpandedThinkingTailLines + 1)

	atItem := NewAssistantMessageItem(&sty, thinkingMessage("at-cap", atCap, "")).(*AssistantMessageItem)
	require.False(t, atItem.tailWindowWouldTruncate(),
		"a source with exactly N logical lines must not trip the tail-window step")

	overItem := NewAssistantMessageItem(&sty, thinkingMessage("over-cap", overCap, "")).(*AssistantMessageItem)
	require.True(t, overItem.tailWindowWouldTruncate(),
		"a source with N+1 logical lines must trip the tail-window step")
}

// buildLines returns a string of n logical lines (n-1 newlines). Each
// line is a unique short token so callers can distinguish head from
// tail in rendered output if they need to.
func buildLines(n int) string {
	if n <= 0 {
		return ""
	}
	var b []byte
	for i := 1; i <= n; i++ {
		if i > 1 {
			b = append(b, '\n')
		}
		b = append(b, 'l', 'n')
		b = append(b, []byte(itoa(i))...)
	}
	return string(b)
}

// TestAssistantMessageItemHandleMouseClick ensures HandleMouseClick does not
// toggle expansion on its own. The generic Expandable path in
// model/chat.go does the toggle; doing it here too would double-toggle and
// net to no change.
func TestAssistantMessageItemHandleMouseClick(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	msg := &message.Message{ID: "m2", Role: message.Assistant}
	item := NewAssistantMessageItem(&sty, msg).(*AssistantMessageItem)
	item.thinkingBoxHeight = 5

	// Click inside the thinking box signals handled but must not mutate
	// the view-mode state.
	require.True(t, item.HandleMouseClick(ansi.MouseLeft, 0, 2))
	require.Equal(t, thinkingCollapsed, item.thinkingViewMode,
		"HandleMouseClick must not toggle expansion on its own")

	// Click outside the thinking box is ignored entirely.
	require.False(t, item.HandleMouseClick(ansi.MouseLeft, 0, 10))
	require.Equal(t, thinkingCollapsed, item.thinkingViewMode)

	// Non-left button is ignored.
	require.False(t, item.HandleMouseClick(ansi.MouseRight, 0, 2))
	require.Equal(t, thinkingCollapsed, item.thinkingViewMode)
}

// --- Streaming tick budget (#209) -------------------------------------

// TestAssistantStreamingRenderReusesTheStableSide pins the split render
// of a streaming answer: a flush that only grows the tail must hand back
// the cached stable side untouched instead of re-rendering the answer,
// while the bytes on screen keep carrying the whole answer.
func TestAssistantStreamingRenderReusesTheStableSide(t *testing.T) {
	sty := styles.CharmtonePantera()
	const width = 80

	var text strings.Builder
	for i := range 40 {
		fmt.Fprintf(&text, "Paragraph %d explains one more part of the answer.\n\n", i)
	}
	msg := &message.Message{ID: "stream", Role: message.Assistant}
	msg.AppendContent(text.String())
	item := NewAssistantMessageItem(&sty, msg).(*AssistantMessageItem)
	// The flush that seeds the content's stable prefix renders the whole
	// answer; the flush after it is the one that serves the prefix, which
	// is the state a streaming tick runs in.
	for step := range 2 {
		msg.AppendContent(fmt.Sprintf("seed%d ", step))
		item.SetMessage(msg)
		require.NotEmpty(t, item.Render(width))
	}
	require.NotEmpty(t, item.prefixedStable.out,
		"a multi-paragraph answer must keep a prefixed stable side")
	stable := memory.IdentityOf(item.prefixedStable.out)

	for step := range 20 {
		msg.AppendContent(fmt.Sprintf("tok%d ", step))
		item.SetMessage(msg)
		got := item.Render(width)

		require.True(t, stable == memory.IdentityOf(item.prefixedStable.out),
			"flush %d must reuse the cached stable side", step)
		require.Contains(t, got, "Paragraph 0",
			"flush %d dropped the answer's stable side", step)
		require.Contains(t, got, fmt.Sprintf("tok%d", step),
			"flush %d dropped the arrived token", step)
		require.Equal(t, got, item.Render(width),
			"flush %d must be stable for an unchanged message", step)
	}
}

// --- Part counting (#207) ---------------------------------------------

// toolCallMessage builds a finished assistant message carrying the given
// number of tool calls, with thinking and text beside them.
func toolCallMessage(id string, calls int) *message.Message {
	parts := []message.ContentPart{
		message.ReasoningContent{Thinking: "Weighing the options.", StartedAt: testStartedAt, FinishedAt: testFinishedAt},
		message.TextContent{Text: "Here is the answer."},
	}
	for i := range calls {
		parts = append(parts, message.ToolCall{ID: fmt.Sprintf("c%d", i), Name: "View", Finished: true})
	}
	parts = append(parts, message.Finish{Reason: message.FinishReasonEndTurn, Time: testFinishTime})
	return &message.Message{ID: id, Role: message.Assistant, Parts: parts}
}

// bytesAllocatedPerRun reports the bytes one call allocates, averaged over
// runs. Only meaningful for tests that do not run in parallel: the
// reading is process-wide.
func bytesAllocatedPerRun(runs int, fn func()) float64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	for range runs {
		fn()
	}
	runtime.ReadMemStats(&after)
	return float64(after.TotalAlloc-before.TotalAlloc) / float64(runs)
}

// TestAssistantRenderDoesNotScaleWithToolCallCount guards the render's
// part scans: counting tool calls by building their slice allocated once
// per call per render site. A render must cost the same whether the turn
// made one call or hundreds.
func TestAssistantRenderDoesNotScaleWithToolCallCount(t *testing.T) {
	sty := styles.CharmtonePantera()
	const width = 80

	few := NewAssistantMessageItem(&sty, toolCallMessage("few", 1)).(*AssistantMessageItem)
	many := NewAssistantMessageItem(&sty, toolCallMessage("many", 400)).(*AssistantMessageItem)
	// Warm both caches: the assertion is about a steady-state render.
	require.NotEmpty(t, few.Render(width))
	require.NotEmpty(t, many.Render(width))

	fewBytes := bytesAllocatedPerRun(50, func() { _ = few.Render(width) })
	manyBytes := bytesAllocatedPerRun(50, func() { _ = many.Render(width) })
	require.InDelta(t, fewBytes, manyBytes, 256,
		"a render must not allocate with the number of tool calls (%0.f B with 400 calls, %0.f B with 1)",
		manyBytes, fewBytes)
}

// --- Render-time clock (#204) -----------------------------------------

// TestAssistantThinkingDurationUsesTheItemClock pins the thinking footer
// to the time the item carries. A render used to read the wall clock for
// a still-streaming reasoning block, which made it a function of when it
// ran and forced memos to key on a tick.
func TestAssistantThinkingDurationUsesTheItemClock(t *testing.T) {
	sty := styles.CharmtonePantera()
	const width = 90

	// Open reasoning plus a tool call: the footer shows while the
	// duration is still running, which is the case that read the clock.
	msg := &message.Message{ID: "clock", Role: message.Assistant, Parts: []message.ContentPart{
		message.ReasoningContent{Thinking: "Working through it.", StartedAt: testStartedAt},
		message.ToolCall{ID: "c1", Name: "View", Finished: true},
	}}
	item := NewAssistantMessageItem(&sty, msg).(*AssistantMessageItem)

	item.clock = time.Unix(testStartedAt+95, 0)
	first := ansi.Strip(item.Render(width))
	require.Contains(t, first, "Thought for 1m35s")
	require.Equal(t, first, ansi.Strip(item.Render(width)),
		"the same item state must render the same bytes: no clock reads in render")

	item.clock = time.Unix(testStartedAt+125, 0)
	require.Contains(t, ansi.Strip(item.Render(width)), "Thought for 2m5s",
		"the footer takes its time from the item, not the wall clock")
}

// TestAssistantElapsedSuffixIsSampled guards the spinner's elapsed suffix:
// it renders the value the item sampled, and the animation frame is what
// keeps that value ticking.
func TestAssistantElapsedSuffixIsSampled(t *testing.T) {
	sty := styles.CharmtonePantera()
	const width = 90

	msg := &message.Message{ID: "elapsed", Role: message.Assistant}
	item := NewAssistantMessageItem(&sty, msg).(*AssistantMessageItem)
	require.True(t, item.isSpinning())

	item.elapsed = "42s"
	require.Contains(t, ansi.Strip(item.Render(width)), "42s",
		"the suffix must come from the sampled elapsed time")

	common.StartTurn()
	t.Cleanup(common.StopTurn)
	// A pulse only changes glyph every other frame, so a single Advance
	// may report no visible change.
	advanced := false
	for range 4 {
		if advanced = item.Advance(); advanced {
			break
		}
	}
	require.True(t, advanced)
	require.Equal(t, common.Elapsed(), item.elapsed,
		"the animation frame refreshes the elapsed suffix")
}

// TestAssistantSummaryElapsedSuffixUsesTheItemClock covers the summary
// message timer, which is anchored on the item rather than on the turn.
func TestAssistantSummaryElapsedSuffixUsesTheItemClock(t *testing.T) {
	sty := styles.CharmtonePantera()
	const width = 90

	msg := &message.Message{ID: "summary", Role: message.Assistant, IsSummaryMessage: true}
	item := NewAssistantMessageItem(&sty, msg).(*AssistantMessageItem)
	require.Contains(t, ansi.Strip(item.Render(width)), "0s")

	item.clock = item.summaryStartedAt.Add(3 * time.Second)
	require.Contains(t, ansi.Strip(item.Render(width)), "3s",
		"the summary timer reads the item's clock, not time.Since")
}

// --- One truncation vocabulary (#195) ---------------------------------

var hiddenLinesPattern = regexp.MustCompile(`… (?:\d+ earlier lines hidden|(?:\(\d+ lines hidden\)))`)

// TestAssistantFoldsKeepOneHintWording asserts that every folded
// assistant block states its hidden lines with the shared helper, once,
// above the lines it hides - and never with a second vocabulary.
func TestAssistantFoldsKeepOneHintWording(t *testing.T) {
	sty := styles.CharmtonePantera()
	const width = 97

	cases := []struct {
		name string
		item *AssistantMessageItem
	}{
		{
			name: "collapsed",
			item: NewAssistantMessageItem(&sty, thinkingMessageWithLines("hint-collapsed", 50)).(*AssistantMessageItem),
		},
		{
			name: "tail-window",
			item: NewAssistantMessageItem(&sty, thinkingMessageWithLines("hint-tail", maxExpandedThinkingTailLines*2)).(*AssistantMessageItem),
		},
	}
	require.True(t, cases[1].item.ToggleExpanded())
	require.Equal(t, thinkingTailWindow, cases[1].item.thinkingViewMode)

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			plain := ansi.Strip(c.item.Render(width))
			lines := strings.Split(plain, "\n")

			var hints []int
			for i, line := range lines {
				if strings.Contains(line, "lines hidden") {
					hints = append(hints, i)
				}
			}
			require.Len(t, hints, 1, "a fold states its hidden lines exactly once\n%s", plain)

			hint := strings.TrimSpace(lines[hints[0]])
			match := hiddenLinesPattern.FindString(hint)
			require.NotEmpty(t, match, "the hint must use the shared wording, got %q", hint)
			hidden := hiddenCountOf(t, hint)
			require.Equal(t, hiddenLinesHint(&sty, hidden, true), hint,
				"the hint must be the shared helper's output for its own count")

			require.Equal(t, 0, hints[0],
				"the hint opens the folded block, above the lines it hides\n%s", plain)
			require.NotContains(t, plain, "more lines",
				"the transcript has one truncation vocabulary")
		})
	}
}

// hiddenCountOf reads the count back out of a hint line, so the test can
// rebuild it with the shared helper.
func hiddenCountOf(t *testing.T, hint string) int {
	t.Helper()
	digits := regexp.MustCompile(`\d+`).FindString(hint)
	require.NotEmpty(t, digits, "a hint names how many lines it hides: %q", hint)
	n, err := strconv.Atoi(digits)
	require.NoError(t, err)
	return n
}

// TestAssistantSpinnerIsAlwaysLabeled covers the stretch between a tool
// result landing and the model's first token, when the assistant message is
// still empty. The spinner there used to carry no label, which reads as the
// finished tool call above it still running rather than as the model working.
func TestAssistantSpinnerIsAlwaysLabeled(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()

	waiting := &message.Message{ID: "m1", Role: message.Assistant}
	item := NewAssistantMessageItem(&sty, waiting).(*AssistantMessageItem)
	require.True(t, item.isSpinning(), "an empty unfinished assistant message spins")
	require.Contains(t, ansi.Strip(item.renderSpinning()), "Thinking")

	summary := &message.Message{ID: "m2", Role: message.Assistant, IsSummaryMessage: true}
	summaryItem := NewAssistantMessageItem(&sty, summary).(*AssistantMessageItem)
	require.Contains(t, ansi.Strip(summaryItem.renderSpinning()), "Summarizing")
}

// TestASCIIAssistantSpinnerIsASCII is #212: the spinner's pulse frames come
// from the display, so a 7-bit terminal gets an ASCII spinner rather than
// braille it draws as tofu.
func TestASCIIAssistantSpinnerIsASCII(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	env := &ItemEnv{Display: styles.Display{Icons: config.IconSetASCII}}
	item := NewAssistantMessageItem(&sty,
		&message.Message{ID: "ascii-spinner", Role: message.Assistant}, env,
	).(*AssistantMessageItem)

	spinner := ansi.Strip(item.renderSpinning())
	require.Contains(t, spinner, "Thinking")
	requireASCII(t, spinner)

	// Every frame the pulse advances to stays 7-bit, not just the first.
	for range 8 {
		item.Advance()
		requireASCII(t, ansi.Strip(item.renderSpinning()))
	}

	// The default display keeps the braille frames the pulse is built from.
	plain := NewAssistantMessageItem(&sty,
		&message.Message{ID: "unicode-spinner", Role: message.Assistant},
	).(*AssistantMessageItem)
	require.NotEqual(t, spinner, ansi.Strip(plain.renderSpinning()))
}

// requireASCII fails when s holds any non-ASCII rune, control codes aside.
func requireASCII(t *testing.T, s string) {
	t.Helper()
	for _, r := range s {
		require.Less(t, r, rune(0x80), "a 7-bit display must not emit %q in: %q", r, s)
	}
}
