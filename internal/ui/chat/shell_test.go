package chat

import (
	"fmt"
	"image/color"
	"strconv"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/list"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// benchmarkShellOutput is a package-level sink that prevents the
// compiler from optimizing away benchmark results.
var benchmarkShellOutput string

// TestShellRenderFillsContentWidth pins the width contract: Render
// hands the row width to RawRender, which derives the content width
// once through messageContentWidth. A long command line must fill
// the content width exactly, not lose another padding of columns,
// and the bar prefix must bring the row back up to the full width.
func TestShellRenderFillsContentWidth(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewShellItem(&sty, "echo "+strings.Repeat("x", 300), "", 0)

	width := 200
	require.Equal(t, messageContentWidth(width), maxLineWidth(item.RawRender(width)),
		"the command line must fill the content width exactly")
	require.Equal(t, width, maxLineWidth(item.Render(width)),
		"the bar prefix must complete the row to its full width")
}

// TestPendingShellItemRendersStreamedOutput verifies that a pending shell
// item surfaces output appended during execution, rather than hiding it
// behind the spinner until completion.
func TestPendingShellItemRendersStreamedOutput(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewPendingShellItem(&sty, styles.Display{}, "ping -c 3 localhost")

	require.NotContains(t, ansi.Strip(item.Render(80)), "bytes from",
		"freshly created pending item should have no output yet")

	item.AppendOutput("64 bytes from localhost: icmp_seq=0\n")
	item.AppendOutput("64 bytes from localhost: icmp_seq=1\n")

	rendered := ansi.Strip(item.Render(80))
	require.Contains(t, rendered, "icmp_seq=0",
		"streamed output must be visible while the command is still running")
	require.Contains(t, rendered, "icmp_seq=1")
}

// TestPendingShellItemShowsTail verifies that while streaming, the most
// recent lines are shown (tail) rather than the first lines.
func TestPendingShellItemShowsTail(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewPendingShellItem(&sty, styles.Display{}, "seq 30")

	for i := 1; i <= 30; i++ {
		item.AppendOutput(strconv.Itoa(i) + "\n")
	}

	rendered := ansi.Strip(item.Render(80))
	require.Contains(t, rendered, "30", "the newest line must be visible while streaming")
	require.Contains(t, rendered, "earlier lines", "older lines should be summarized as a count")
}

// TestCompletedShellItemRendersOutput verifies completion still shows output.
func TestCompletedShellItemRendersOutput(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewPendingShellItem(&sty, styles.Display{}, "echo hi")
	item.Complete("hi\n", 0)

	require.Contains(t, ansi.Strip(item.Render(80)), "hi")
}

func TestShellItemPreservesOutputAcrossChunks(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewPendingShellItem(&sty, styles.Display{}, "printf")
	item.AppendOutput("first\n\x1b[")
	item.AppendOutput("31msecond\x1b[0m\n")

	require.Equal(t, "first\n\x1b[31msecond\x1b[0m\n", item.output.String())
	require.Contains(t, ansi.Strip(item.RawRender(80)), "second")
}

func TestShellItemCompleteReplacesPartialOutputAndIgnoresLateChunks(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewPendingShellItem(&sty, styles.Display{}, "printf")
	item.AppendOutput("partial\n")
	item.Complete("complete\nresult\n", 0)
	item.AppendOutput("late duplicate\n")

	require.Equal(t, "complete\nresult\n", item.output.String())
	require.NotContains(t, ansi.Strip(item.RawRender(80)), "late duplicate")
}

func TestPendingShellItemPreservesANSIBoundaryInCollapsedTail(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewPendingShellItem(&sty, styles.Display{}, "seq 12")
	item.AppendOutput("1\n2\n\x1b[")
	item.AppendOutput("31m3\x1b[0m\n4\n5\n6\n7\n8\n9\n10\n11\n12\n")

	rendered := item.RawRender(80)
	require.Contains(t, ansi.Strip(rendered), "3")
	require.Contains(t, rendered, common.RemapANSI16("\x1b[31m3\x1b[0m", sty.ANSI))
	require.Contains(t, ansi.Strip(rendered), "2 earlier lines")
}

func TestCompletedShellItemShowsHeadAndAccurateCount(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewPendingShellItem(&sty, styles.Display{}, "seq 12")
	item.Complete("1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n11\n12\n\x1b[0m\n", 0)

	rendered := ansi.Strip(item.RawRender(80))
	lines := strings.Split(rendered, "\n")
	require.Len(t, lines, 12)
	require.Equal(t, "$ seq 12", lines[0])
	require.Equal(t, []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "10"}, lines[1:11])
	require.Equal(t, "… (2 lines hidden) [click or space to expand]", lines[11])
}

// TestShellOutputWindows pins where the visible window sits: a streaming
// command shows its newest lines under the count of the ones that scrolled
// past, a settled one shows its oldest first, and expanding drops the fold
// entirely.
func TestShellOutputWindows(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewPendingShellItem(&sty, styles.Display{}, "seq 12")
	for i := 1; i <= 12; i++ {
		item.AppendOutput(strconv.Itoa(i) + "\n")
	}

	streaming := shellRenderedLines(t, item, 80)
	require.Equal(t, "$ seq 12", streaming[0])
	require.Contains(t, streaming[1], "2 earlier lines", "older lines are summarized above the tail")
	require.Equal(t, []string{"3", "4", "5", "6", "7", "8", "9", "10", "11", "12"}, streaming[2:])

	item.ToggleExpanded()
	expanded := shellRenderedLines(t, item, 80)
	require.Equal(t, []string{
		"1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12",
	}, expanded[1:], "expanding shows every line, with no fold notice")
}

// TestShellItemTrailingTrimFollowsStreamEnd pins the incremental processing:
// the stream's trailing whitespace is only trimmed once it is the end of the
// output, so a chunk boundary inside a padded line must not eat its padding.
func TestShellItemTrailingTrimFollowsStreamEnd(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewPendingShellItem(&sty, styles.Display{}, "printf")

	item.AppendOutput("a   ")
	require.Equal(t, "a", shellRenderedLines(t, item, 40)[1], "trailing padding is trimmed while nothing follows it")

	item.AppendOutput("b\n")
	require.Equal(t, "a   b", shellRenderedLines(t, item, 40)[1], "padding inside the line survives output arriving behind it")
}

// TestShellItemSelectionMatchesPlainMessage pins issue #218: highlight
// columns are content space, so the item must paint its selection where a
// plain message item of the same content paints it. The shell used to prefix
// its two-cell bar first and highlight afterwards, which painted the cells
// two columns left of the drag and of what the copy path selects.
func TestShellItemSelectionMatchesPlainMessage(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	const width = 40

	item := NewShellItem(&sty, "echo", "hello world", 0).(*ShellItem)
	// Line 0 is the command header, so the output line is content line 1.
	item.SetHighlight(1, 2, 1, 7)
	shellCols := selectionCols(t, &sty, item.Render(width), width)

	// The reference: the plain message item shape, which highlights at the
	// content width and only then prefixes the row's chrome.
	plain := defaultHighlighter(&sty, list.NewVersioned())
	plain.SetHighlight(0, 2, 0, 7)
	content := plain.renderHighlighted("hello world", messageContentWidth(width), 1)
	plainCols := selectionCols(t, &sty, prefixLines(content, strings.Repeat(" ", MessageLeftPaddingTotal)), width)

	require.Len(t, plainCols[0], 5, "the reference must paint the dragged columns")
	require.Equal(t, plainCols[0], shellCols[1],
		"the shell selection must paint where a plain message item paints it")
}

// TestShellItemTickCostDoesNotScaleWithOutput pins issue #201: one animation
// tick re-renders a pending item, and that render must cost the visible
// window rather than the whole output. Timing is the thing that regressed -
// the old code rescanned every byte written so far on each tick - and the
// spread has to be wide, because styling the window is a fixed cost that
// drowns the scan out on a small item.
func TestShellItemTickCostDoesNotScaleWithOutput(t *testing.T) {
	// Not parallel: testing.Benchmark refuses to run in a parallel test.
	sty := styles.CharmtonePantera()
	tick := func(size int) float64 {
		item := pendingShellWithOutput(t, &sty, size)
		res := testing.Benchmark(func(b *testing.B) {
			for b.Loop() {
				item.Advance()
				benchmarkShellOutput = item.Render(120)
			}
		})
		return float64(res.NsPerOp())
	}

	small, large := tick(1<<20), tick(16<<20)
	require.Less(t, large, small*3+2000,
		"a tick on a 16 MB item must cost about what a tick on a 1 MB item costs: %.0fns vs %.0fns", large, small)
}

// shellRenderedLines renders item at width and returns its painted lines with
// the ANSI stripped and the pending spinner's row dropped.
func shellRenderedLines(t *testing.T, item *ShellItem, width int) []string {
	t.Helper()
	lines := strings.Split(ansi.Strip(item.RawRender(width)), "\n")
	if item.pending {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// selectionCols draws rendered into a screen buffer and returns, per row, the
// columns whose background is the selection's, so a test can compare painted
// selection geometry across items.
func selectionCols(t *testing.T, sty *styles.Styles, rendered string, width int) map[int][]int {
	t.Helper()

	height := lipgloss.Height(rendered)
	scr := uv.NewScreenBuffer(width, height)
	uv.NewStyledString(rendered).Draw(scr, uv.Rect(0, 0, width, height))

	bg := list.ToStyle(sty.TextSelection).Bg
	cols := make(map[int][]int, height)
	for y := range height {
		line := scr.Line(y)
		for x := range width {
			cell := line.At(x)
			if cell != nil && sameColor(cell.Style.Bg, bg) {
				cols[y] = append(cols[y], x)
			}
		}
	}
	return cols
}

// sameColor compares two colors by value, so a color that a render re-parsed
// from SGR codes still matches the style it came from.
func sameColor(a, b color.Color) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	ar, ag, ab, aa := a.RGBA()
	br, bg, bb, ba := b.RGBA()
	return ar == br && ag == bg && ab == bb && aa == ba
}

// shellSnapshot returns roughly size bytes of numbered, newline-terminated
// output lines, as a live stream window hands them over.
func shellSnapshot(tb testing.TB, size int) string {
	tb.Helper()

	var out strings.Builder
	for i := 0; out.Len() < size; i++ {
		fmt.Fprintf(&out, "%06d %s\n", i, strings.Repeat("x", 72))
	}
	return out.String()
}

// pendingShellWithOutput returns a pending item that has streamed roughly
// size bytes of numbered output lines.
func pendingShellWithOutput(tb testing.TB, sty *styles.Styles, size int) *ShellItem {
	tb.Helper()

	item := NewPendingShellItem(sty, styles.Display{}, "benchmark")
	item.AppendOutput(shellSnapshot(tb, size))
	return item
}

func BenchmarkShellItemAppendOutput(b *testing.B) {
	for _, chunkSize := range []int{100, 1024} {
		b.Run(strconv.Itoa(chunkSize)+"B_chunks", func(b *testing.B) {
			sty := styles.CharmtonePantera()
			chunk := strings.Repeat("x", chunkSize-1) + "\n"
			const outputSize = 1 << 20

			b.ReportAllocs()
			b.SetBytes(outputSize)
			b.ResetTimer()
			for b.Loop() {
				item := NewPendingShellItem(&sty, styles.Display{}, "benchmark")
				for written := 0; written < outputSize; written += chunkSize {
					remaining := outputSize - written
					if remaining < chunkSize {
						item.AppendOutput(chunk[:remaining])
					} else {
						item.AppendOutput(chunk)
					}
				}
				benchmarkShellOutput = item.output.String()
			}
		})
	}
}

// TestShellItemScrollClampCoversWidestVisibleLine pins that the clamp is
// the width of the widest line on screen: scrolling right must not reach
// into a line the collapsed fold hides, so the offset stops at what the
// reader can see.
func TestShellItemScrollClampCoversWidestVisibleLine(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewPendingShellItem(&sty, styles.Display{}, "seq")
	item.AppendOutput(strings.Repeat("x", 200) + "\n")
	for i := range 12 {
		item.AppendOutput("line " + strconv.Itoa(i) + "\n")
	}

	const width = 80
	item.RawRender(width)
	item.ScrollHorizontal(500)
	require.Equal(t, 0, item.xOffset,
		"the wide line is behind the fold, so there is nothing to scroll to")

	// A wide line inside the window sets the clamp.
	wide := NewPendingShellItem(&sty, styles.Display{}, "seq")
	for i := range 4 {
		wide.AppendOutput("line " + strconv.Itoa(i) + "\n")
	}
	wide.AppendOutput(strings.Repeat("x", 200) + "\n")
	wide.RawRender(width)
	wide.ScrollHorizontal(500)
	require.Equal(t, 200-messageContentWidth(width), wide.xOffset)
}

// BenchmarkShellItemTickByOutputSize reports what one animation tick costs
// (advance the spinner, then render as the list does) as the output grows:
// the sizes must all land within a small factor of each other.
func BenchmarkShellItemTickByOutputSize(b *testing.B) {
	sty := styles.CharmtonePantera()
	for _, size := range []int{100 << 10, 1 << 20, 16 << 20} {
		b.Run(fmt.Sprintf("%dKB", size>>10), func(b *testing.B) {
			item := pendingShellWithOutput(b, &sty, size)

			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				item.Advance()
				benchmarkShellOutput = item.Render(120)
			}
		})
	}
}

func BenchmarkShellItemCollapsedRender(b *testing.B) {
	sty := styles.CharmtonePantera()
	item := NewPendingShellItem(&sty, styles.Display{}, "benchmark")
	item.AppendOutput(strings.Repeat("0123456789abcdef\n", (1<<20)/17))

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		benchmarkShellOutput = item.RawRender(120)
	}
}

// TestPendingShellItemSettlesToTheSameRowAsAFreshItem pins that streaming is
// only a live view: once the result arrives, the row must be byte for byte
// the one an item that never streamed renders.
func TestPendingShellItemSettlesToTheSameRowAsAFreshItem(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	const command = "make"
	const output = "compile a\ncompile b\n"

	streamed := NewPendingShellItem(&sty, styles.Display{}, command)
	streamed.AppendOutput("compile a\n")
	require.Contains(t, ansi.Strip(streamed.OutputBody(messageContentWidth(80))), "compile a",
		"a chunk must reach the pending item's output window")
	streamed.AppendOutput("compile b\n")
	streamed.Complete(output, 0)

	fresh := NewShellItem(&sty, command, output, 0)
	require.Equal(t, fresh.Render(80), streamed.Render(80))
}

// TestShellLiveSnapshotMatchesFullReset pins that folding a stream snapshot
// in incrementally renders exactly what reprocessing the whole snapshot does,
// for every shape a live tail takes: growth, a line rewritten in place, a
// shrunk or rotated window, and a sequence that arrives in several chunks
// (some split mid-line, so they fall back).
func TestShellLiveSnapshotMatchesFullReset(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		snapshots []string
	}{
		{"growing", []string{"step 1\n", "step 1\nstep 2\n", "step 1\nstep 2\nstep 3\n"}},
		{"rewritten line", []string{"[####    ] 50%\n", "[########] 100%\n"}},
		{"shrunk window", []string{"a\nb\nc\nd\ne\n", "b\nc\nd\n", "c\nd\ne\n"}},
		{"several chunks", []string{"l1\n", "l1\nl2", "l1\nl2\n", "l1\nl2\nl3\n", "l1\nl2\nl3\nl4\nl5\n"}},
	}

	sty := styles.CharmtonePantera()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			live := NewPendingShellItem(&sty, styles.Display{}, "make")
			for _, snapshot := range tc.snapshots {
				live.setOutputSnapshot(snapshot)

				full := NewPendingShellItem(&sty, styles.Display{}, "make")
				full.replaceOutput(snapshot)
				require.Equal(t, full.Render(80), live.Render(80),
					"incremental render must match a full reset for snapshot %q", snapshot)
			}
		})
	}
}

// TestShellLiveSnapshotPrefixExtensionIsIncremental pins that a snapshot that
// only extends the previous one at a line boundary processes just the appended
// bytes: on a 32 KiB snapshot a 100-byte delta must cost far less than the
// full reprocess a reset performs.
func TestShellLiveSnapshotPrefixExtensionIsIncremental(t *testing.T) {
	t.Parallel()

	sty := styles.CharmtonePantera()
	item := NewPendingShellItem(&sty, styles.Display{}, "make")

	base := shellSnapshot(t, 32<<10)
	item.setOutputSnapshot(base)

	const delta = "one more line of output\n"
	before := item.out.processed
	item.setOutputSnapshot(base + delta)
	require.Equal(t, len(delta), item.out.processed-before,
		"a prefix extension processes only the appended bytes")

	// A full reset reprocesses the whole snapshot - what the incremental path
	// avoids.
	item.replaceOutput(base)
	require.Equal(t, len(base), item.out.processed,
		"a full reset reprocesses the whole snapshot")
	require.Less(t, len(delta)*50, len(base),
		"the delta is far below the snapshot it extends, so the saving is real")
}
