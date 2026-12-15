package model

import (
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
)

const (
	// draftCostHelperEnv marks the re-executed process that measures.
	draftCostHelperEnv = "HARNESS_TEST_EDITOR_DRAFT_COST_HELPER"
	// draftCostReport starts every measured number the child prints.
	draftCostReport = "draft-cost"
)

// draftCosts is what one measuring process reports: the bytes a single
// call of each driven closure allocates.
type draftCosts struct {
	draftCopy    int64
	textareaOnly int64
	keystroke    int64
}

// TestPlainKeystrokeDoesNotCopyTheDraft pins the cost of one plain
// character insert on a long prompt. textarea.Value joins every row
// into one string, so a handler that reads the draft per keystroke -
// once for the mention trigger, once for the shell-mode check, once
// for the history sync - pays several whole-draft copies per typed
// character. Each of those reads now sits in the branch that needs it,
// so a plain insert reads no draft at all.
//
// The numbers come from a helper process: testing.Benchmark counts the
// allocations of the whole process, and the rest of this package's
// tests leave goroutines behind that allocate megabytes while this test
// runs, which used to be charged to the keystroke and made the bound
// flake by platform. The child runs nothing but the measurements and
// prints them; this test parses them and asserts on them.
//
// testing.AllocsPerRun cannot express this bound: it counts
// allocations, and the textarea's own key handling allocates per row
// (around 150,000 allocations on this draft, which is one allocation
// per row for the row it touches), while a whole-draft copy is only 19
// allocations and 210 KB. The copied bytes are what a keystroke pays
// for, so the measurement is bytes per operation.
func TestPlainKeystrokeDoesNotCopyTheDraft(t *testing.T) {
	if os.Getenv(draftCostHelperEnv) != "" {
		reportDraftCosts()
		return
	}

	costs := measureDraftCosts(t)
	editorSide := costs.keystroke - costs.textareaOnly

	t.Logf("draft copy %d B, textarea alone %d B, whole keystroke %d B, editor side %d B (%.1f copies)",
		costs.draftCopy, costs.textareaOnly, costs.keystroke, editorSide,
		float64(editorSide)/float64(costs.draftCopy))

	// The editor side before the fix was three whole-draft copies plus
	// a full rune slice of the draft, around seven copies in all. Two
	// copies remain, and neither is this keystroke's: the deletion
	// probe in paste.go reads the draft before it knows the key is not
	// a deletion (see handleDeletionKey).
	require.Less(t, editorSide, 3*costs.draftCopy,
		"a plain keystroke costs the editor %d bytes, %.1f whole-draft copies of %d bytes",
		editorSide, float64(editorSide)/float64(costs.draftCopy), costs.draftCopy)
}

// reportDraftCosts is the child half: it measures in a process where no
// other test goroutine allocates and prints one line per driven closure.
func reportDraftCosts() {
	const draft = "a line of prompt text\n"
	const lines = 2_000

	// newUI builds a fresh editor holding the same draft, so the draft
	// every measurement runs on is the same size.
	newUI := func() *UI {
		u := newSelectionTestUI()
		u.keyMap = DefaultKeyMap()
		u.textarea.InsertString(strings.Repeat(draft, lines))
		return u
	}

	// bytesPerOp reports the bytes one call allocates. A benchmark
	// inserts into the draft it measured, so each measurement starts
	// from its own editor. Building that editor is not part of the
	// measurement: the benchmark runs a fast closure hundreds of times
	// and a slow one a handful, and dividing the fixture's allocations
	// by those counts charged the slower measurement more, which made
	// the editor side read as whole-draft copies on a slow runner.
	bytesPerOp := func(name string, fn func(*UI)) {
		result := testing.Benchmark(func(b *testing.B) {
			b.ReportAllocs()
			u := newUI()
			b.ResetTimer()
			for range b.N {
				fn(u)
			}
		})
		fmt.Printf("%s %s %d\n", draftCostReport, name, result.AllocedBytesPerOp())
	}

	key := tea.KeyPressMsg{Code: 'x', Text: "x"}
	bytesPerOp("draftCopy", func(u *UI) { _ = u.textarea.Value() })
	bytesPerOp("textareaOnly", func(u *UI) { _, _ = u.textarea.Update(key) })
	bytesPerOp("keystroke", func(u *UI) { _ = u.handleKeyPressMsg(key) })
}

// measureDraftCosts re-executes this test binary with only this test
// selected, so its benchmarks run in a process nothing else allocates
// in, and returns the numbers that process printed.
func measureDraftCosts(t *testing.T) draftCosts {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), os.Args[0],
		"-test.run=^TestPlainKeystrokeDoesNotCopyTheDraft$", "-test.count=1")
	cmd.Env = append(os.Environ(), draftCostHelperEnv+"=1")
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "The measuring process failed:\n%s", out)

	var costs draftCosts
	reported := 0
	for line := range strings.Lines(string(out)) {
		fields := strings.Fields(line)
		if len(fields) != 3 || fields[0] != draftCostReport {
			continue
		}
		bytes, err := strconv.ParseInt(fields[2], 10, 64)
		require.NoError(t, err, "Unreadable measurement %q", line)
		switch fields[1] {
		case "draftCopy":
			costs.draftCopy = bytes
		case "textareaOnly":
			costs.textareaOnly = bytes
		case "keystroke":
			costs.keystroke = bytes
		default:
			require.Failf(t, "Unknown measurement", "%q", line)
		}
		reported++
	}
	require.Equal(t, 3, reported,
		"The measuring process reported %d of 3 numbers:\n%s", reported, out)

	return costs
}
