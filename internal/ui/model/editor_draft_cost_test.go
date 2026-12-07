package model

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
)

// TestPlainKeystrokeDoesNotCopyTheDraft pins the cost of one plain
// character insert on a long prompt. textarea.Value joins every row
// into one string, so a handler that reads the draft per keystroke -
// once for the mention trigger, once for the shell-mode check, once
// for the history sync - pays several whole-draft copies per typed
// character. Each of those reads now sits in the branch that needs it,
// so a plain insert reads no draft at all.
//
// Not parallel: testing.Benchmark measures the allocations of the whole
// process, so another test running alongside would be counted here.
// testing.AllocsPerRun cannot express this bound: it counts
// allocations, and the textarea's own key handling allocates per row
// (around 150,000 allocations on this draft, which is one allocation
// per row for the row it touches), while a whole-draft copy is only 19
// allocations and 210 KB. The copied bytes are what a keystroke pays
// for, so the measurement is bytes per operation.
func TestPlainKeystrokeDoesNotCopyTheDraft(t *testing.T) {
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
	// from its own editor.
	bytesPerOp := func(fn func(*UI)) int64 {
		return testing.Benchmark(func(b *testing.B) {
			b.ReportAllocs()
			u := newUI()
			for range b.N {
				fn(u)
			}
		}).AllocedBytesPerOp()
	}

	key := tea.KeyPressMsg{Code: 'x', Text: "x"}
	draftCopy := bytesPerOp(func(u *UI) { _ = u.textarea.Value() })
	textareaOnly := bytesPerOp(func(u *UI) { _, _ = u.textarea.Update(key) })
	keystroke := bytesPerOp(func(u *UI) { _ = u.handleKeyPressMsg(key) })
	editorSide := keystroke - textareaOnly

	t.Logf("draft copy %d B, textarea alone %d B, whole keystroke %d B, editor side %d B (%.1f copies)",
		draftCopy, textareaOnly, keystroke, editorSide, float64(editorSide)/float64(draftCopy))

	// The editor side before the fix was three whole-draft copies plus
	// a full rune slice of the draft, around seven copies in all. Two
	// copies remain, and neither is this keystroke's: the deletion
	// probe in paste.go reads the draft before it knows the key is not
	// a deletion (see handleDeletionKey).
	require.Less(t, editorSide, 3*draftCopy,
		"a plain keystroke costs the editor %d bytes, %.1f whole-draft copies of %d bytes",
		editorSide, float64(editorSide)/float64(draftCopy), draftCopy)
}
