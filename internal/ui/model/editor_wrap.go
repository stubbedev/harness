package model

import (
	"strings"
	"unicode"

	"charm.land/bubbles/v2/textarea"
)

// The editor's selection speaks in cells, and the textarea maps a cell to
// a text position but never the other way round. Asking it costs one walk
// of every row above the target per bisection step - 39ms for a single
// press on a 2000-line draft - so a draft of plain ASCII is mapped here
// instead, in one pass.
//
// Plain ASCII is the case worth having: a rune is a grapheme, a grapheme
// is one cell, so the textarea's word wrap is reproducible. A draft with
// anything else in it (a wide character, an emoji, a combining mark) is
// wrapped by grapheme and measured by the segmenter; guessing those rules
// wrong would place a selection a few columns off, so those drafts are
// measured with the textarea's own PositionAt instead.
//
// editorWrapASCII follows the textarea's wrapping (bubbles v2 textarea:
// wrap, repeatSpaces), which the package keeps unexported.
// TestEditorCellMatchesTheTextarea checks it against PositionAt for every
// position of many ASCII drafts and widths, so a dependency that wraps
// differently fails the build rather than quietly drawing a selection in
// the wrong place. When bubbles changes that function, follow it and keep
// the test.

// editorWrapASCII breaks one ASCII row of the draft into the display
// lines it occupies, word-wrapped so a line never breaks inside a word
// unless the word is wider than the line.
func editorWrapASCII(runes []rune, limit int) [][]rune {
	var (
		lines = [][]rune{{}}
		word  = []rune{}
		row   int
		// lineW and wordW are the display widths of lines[row] and of the
		// word being collected, so no width is measured twice. spaces
		// counts the space runes collected since the last flush, which the
		// textarea treats as one cell each.
		lineW, wordW int
		spaces       int
	)

	for _, r := range runes {
		if unicode.IsSpace(r) {
			spaces++
		} else {
			word = append(word, r)
			wordW++
		}

		if spaces > 0 {
			if lineW+wordW+spaces > limit {
				row++
				lines = append(lines, []rune{})
				lineW = 0
			}
			lines[row] = append(lines[row], word...)
			lines[row] = append(lines[row], repeatSpaces(spaces)...)
			lineW += wordW + spaces
			word, wordW, spaces = nil, 0, 0
			continue
		}
		// A character that cannot fit may not push the line past the
		// width, so a word that fills it is placed and the line is
		// closed: the rest of the word starts the next one.
		if wordW+1 > limit {
			if len(lines[row]) > 0 {
				row++
				lines = append(lines, []rune{})
				lineW = 0
			}
			lines[row] = append(lines[row], word...)
			lineW += wordW
			word, wordW = nil, 0
		}
	}

	return editorWrapTail(lines, row, word, lineW+wordW, spaces, limit)
}

// editorWrapTail closes the row: the last word joins the current line
// unless it would cross the limit, and the trailing cell the cursor sits
// on goes on the line the cursor can reach.
func editorWrapTail(lines [][]rune, row int, word []rune, filled, spaces, limit int) [][]rune {
	if filled+spaces > limit {
		row++
		lines = append(lines, []rune{})
		lines[row] = append(lines[row], word...)
		spaces++
		lines[row] = append(lines[row], repeatSpaces(spaces)...)
		return lines
	}
	lines[row] = append(lines[row], word...)
	if filled+spaces == limit {
		// The last word fills the line exactly, so only the trailing
		// cursor cell moves to the next row.
		row++
		lines = append(lines, []rune{})
	}
	spaces++
	lines[row] = append(lines[row], repeatSpaces(spaces)...)
	return lines
}

// repeatSpaces returns n spaces.
func repeatSpaces(n int) []rune {
	return []rune(strings.Repeat(" ", n))
}

// isASCII reports whether a text has nothing but plain ASCII in it, where
// a rune is one cell and one grapheme.
func isASCII(text string) bool {
	for _, r := range text {
		if r > unicode.MaxASCII {
			return false
		}
	}
	return true
}

// editorCellFor maps a text position of an ASCII draft to the cell the
// textarea's selection takes: the display row it renders on and the
// column within that row.
func editorCellFor(rows []string, limit int, pos textarea.Position) (x, y int) {
	row := min(max(pos.Row, 0), len(rows)-1)
	for i := range row {
		y += len(editorWrapASCII([]rune(rows[i]), limit))
	}

	wrapped := editorWrapASCII([]rune(rows[row]), limit)
	col := min(max(pos.Col, 0), len([]rune(rows[row])))
	base, segment := 0, len(wrapped)-1
	for i, line := range wrapped {
		if col < base+len(line) {
			segment = i
			break
		}
		base += len(line)
	}
	y += segment
	return min(max(col-base, 0), len(wrapped[segment])), y
}
