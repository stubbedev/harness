package model

import (
	"fmt"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textarea"
	"github.com/rivo/uniseg"
	"github.com/stretchr/testify/require"
)

// editorMirrorDrafts are drafts whose wrapping exercises the rules the
// mirrored wrap has to reproduce: no spaces at all, words longer than the
// width, spaces that land a word exactly on the edge, wide characters
// that cannot be split, emoji built from several runes, tabs, trailing
// spaces and empty lines.
var editorMirrorDrafts = map[string]string{
	"empty":            "",
	"one line":         "a line of prompt text",
	"no spaces":        strings.Repeat("x", 60),
	"long word":        "short " + strings.Repeat("y", 40) + " tail",
	"exact fit":        "abcd efgh ijkl",
	"trailing spaces":  "trailing   ",
	"empty middle":     "first\n\nthird",
	"blank lines":      "\n\n\n",
	"tabs":             "a\tb\tc\td",
	"multiline prompt": "one two three\nfour five six\nseven eight nine",
}

// editorMeasuredDrafts wrap by grapheme, so the cell comes from the
// textarea itself rather than from the ASCII wrap.
var editorMeasuredDrafts = map[string]string{
	"cjk":       "日本語のテキストを入力します もっと長い行",
	"emoji":     "a 👨‍👩‍👧‍👦 family 🎉 and more text here",
	"wide mix":  "ab 日本 cd 🎉 ef 👨‍👩‍👧‍👦 gh ij kl mn",
	"combining": "e\u0301clair café",
}

// editorMirrorWidths are the content widths the drafts are wrapped at.
var editorMirrorWidths = []int{5, 8, 10, 17, 33, 80}

// TestEditorCellMatchesTheTextarea pins the wrap mirror against the
// textarea itself: for every position of every draft at every width, the
// cell this package computes maps back to exactly that position, and it
// is the first cell that does. The wrap in editor_wrap.go is a copy of
// the dependency's unexported one, so this is what fails if the two ever
// disagree.
func TestEditorCellMatchesTheTextarea(t *testing.T) {
	t.Parallel()

	for name, draft := range editorMirrorDrafts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for _, width := range editorMirrorWidths {
				u := newSelectionTestUI()
				u.textarea.SetWidth(width)
				u.textarea.InsertString(draft)

				rows := strings.Split(u.textarea.Value(), "\n")
				gutter := u.editorGutter()
				for row := range rows {
					// Only grapheme boundaries are positions the cursor
					// can be at, and so the only ones a cell names.
					for _, col := range graphemeBoundaries([]rune(rows[row])) {
						pos := textarea.Position{Row: row, Col: col}
						x, y := u.editorCell(pos)

						require.Equal(t, pos, u.textarea.PositionAt(x, y),
							"%q at width %d: cell (%d,%d) must map back to %v", draft, width, x, y, pos)
						if x > gutter {
							require.NotEqual(t, pos, u.textarea.PositionAt(x-1, y),
								"%q at width %d: cell (%d,%d) is not the first cell of %v", draft, width, x, y, pos)
						}
					}
				}
			}
		})
	}
}

// graphemeBoundaries lists the rune indices a cursor can occupy in a row:
// the start of every grapheme and the row's end.
func graphemeBoundaries(row []rune) []int {
	cols := make([]int, 0, len(row)+1)
	at := 0
	g := uniseg.NewGraphemes(string(row))
	for g.Next() {
		cols = append(cols, at)
		at += len(g.Runes())
	}
	return append(cols, len(row))
}

// TestMeasuredDraftsMatchTheTextarea pins the fallback: a draft the
// segmenter wraps is mapped by the textarea itself, so every cell it
// names maps back to its position whatever the widths inside it.
func TestMeasuredDraftsMatchTheTextarea(t *testing.T) {
	t.Parallel()

	for name, draft := range editorMeasuredDrafts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for _, width := range editorMirrorWidths {
				u := newSelectionTestUI()
				u.textarea.SetWidth(width)
				u.textarea.InsertString(draft)

				rows := strings.Split(u.textarea.Value(), "\n")
				for row := range rows {
					for _, col := range graphemeBoundaries([]rune(rows[row])) {
						pos := textarea.Position{Row: row, Col: col}
						x, y := u.editorCell(pos)
						require.Equal(t, pos, u.textarea.PositionAt(x, y),
							"%q at width %d: cell (%d,%d) must map back to %v", draft, width, x, y, pos)
					}
				}
			}
		})
	}
}

// TestEditorGutterFollowsTheTextarea pins the measured offset against
// textareas configured differently: the default prompt, the prompt the
// editor sets, and line numbers on. A cell includes the offset, so a
// wrong one would place every selection a few columns off.
func TestEditorGutterFollowsTheTextarea(t *testing.T) {
	t.Parallel()

	cases := map[string]func(*textarea.Model){
		"default prompt": func(ta *textarea.Model) {},
		"editor prompt": func(ta *textarea.Model) {
			ta.SetPromptFunc(editorPromptCells, func(textarea.PromptInfo) string { return "❯ " })
		},
		"no prompt": func(ta *textarea.Model) { ta.SetPromptFunc(0, func(textarea.PromptInfo) string { return "" }) },
		"line numbers": func(ta *textarea.Model) {
			ta.ShowLineNumbers = true
			ta.MaxHeight = 120
			ta.SetPromptFunc(2, func(textarea.PromptInfo) string { return "> " })
		},
	}

	for name, configure := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			u := newSelectionTestUI()
			u.textarea.SetWidth(40)
			configure(&u.textarea)
			u.textarea.SetValue("abc def ghi")

			// The truth: the first column starts one cell after the last
			// cell that still resolves to the line's start.
			want := 0
			for x := range 40 {
				if u.textarea.PositionAt(x, 0).Col > 0 {
					want = x - 1
					break
				}
			}
			require.Equal(t, want, u.editorGutter(), "the measured gutter")

			x, _ := u.editorCell(textarea.Position{Row: 0, Col: 2})
			require.Equal(t, want+2, x, "a cell is the gutter plus the columns before it")
		})
	}
}

// TestEditorCellResolvesWithoutBisecting pins the shape of the work: a
// cell comes from one pass over the draft, not from a textarea walk per
// bisection step. The bound is generous - the pass measured 1.7ms here
// against 39ms for the bisection - so a slower machine cannot fail it
// while a regression to per-step walks still does. The race detector
// inflates every measurement severalfold, so its bound is scaled to
// match and still sits far below an instrumented bisection.
func TestEditorCellResolvesWithoutBisecting(t *testing.T) {
	// Not parallel: the benchmark below measures the whole process.
	u := newSelectionTestUI()
	u.textarea.SetWidth(80)
	u.textarea.InsertString(strings.Repeat("a line of prompt text\n", 2_000))

	pos := textarea.Position{Row: 1_999, Col: 5}
	resolved := testing.Benchmark(func(b *testing.B) {
		for range b.N {
			u.editorCellMemo.ok = false
			_, _ = u.editorCell(pos)
		}
	})
	bound := int64(10_000_000)
	if raceEnabled {
		bound *= 10
	}
	require.Less(t, resolved.NsPerOp(), bound,
		fmt.Sprintf("resolving one cell takes %dns", resolved.NsPerOp()))
}
