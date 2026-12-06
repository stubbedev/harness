package completions

import (
	"unicode"

	tea "charm.land/bubbletea/v2"
)

// Search is the query of a search prompt: the text typed so far, and
// whether the prompt is open. Both searches the UI offers — the editor's
// prompt history and the transcript — read and edit their query through
// it, so typing, deleting and clearing cannot drift apart between them.
type Search struct {
	open  bool
	query []rune
}

// Open starts a search with an empty query.
func (s *Search) Open() {
	s.open = true
	s.query = s.query[:0]
}

// Close ends the search and drops the query.
func (s *Search) Close() {
	s.open = false
	s.query = s.query[:0]
}

// Active reports whether the search prompt is open for typing.
func (s *Search) Active() bool { return s.open }

// Query returns the query typed so far.
func (s *Search) Query() string { return string(s.query) }

// Insert appends a typed rune to the query.
func (s *Search) Insert(r rune) { s.query = append(s.query, r) }

// Backspace drops the last rune of the query.
func (s *Search) Backspace() {
	if n := len(s.query); n > 0 {
		s.query = s.query[:n-1]
	}
}

// Edit applies a key press to the query and reports whether the query
// took it: a printable character, space, backspace or delete. Both
// searches route their keys through it, so a key that types in one
// filters in the other.
func (s *Search) Edit(msg tea.KeyPressMsg) bool {
	switch msg.Code {
	case tea.KeyBackspace:
		s.Backspace()
		return true
	case tea.KeySpace:
		s.Insert(' ')
		return true
	}
	if msg.Text == "" {
		return false
	}
	for _, r := range msg.Text {
		if !unicode.IsPrint(r) {
			return false
		}
	}
	for _, r := range msg.Text {
		s.Insert(r)
	}
	return true
}

// Ranges returns the byte ranges where query occurs in text. Matching is
// case-insensitive and matches do not overlap, so "aa" in "aaaa" is two
// matches and callers can walk them in order.
func Ranges(text, query string) [][2]int {
	if query == "" || text == "" {
		return nil
	}
	q := []rune(query)
	// Byte offset of every rune, plus one past the last, so a match
	// converts to byte ranges without rescanning the text.
	offsets := make([]int, 0, len(text)+1)
	for i := range text {
		offsets = append(offsets, i)
	}
	offsets = append(offsets, len(text))

	runes := []rune(text)
	var out [][2]int
	for i := 0; i < len(runes); {
		if !foldedAt(runes[i:], q) {
			i++
			continue
		}
		out = append(out, [2]int{offsets[i], offsets[i+len(q)]})
		i += len(q)
	}
	return out
}

// foldedAt reports whether text starts with query, comparing runes
// case-insensitively.
func foldedAt(text, query []rune) bool {
	if len(text) < len(query) {
		return false
	}
	for i, r := range query {
		if !foldedEqual(text[i], r) {
			return false
		}
	}
	return true
}

// foldedEqual compares two runes case-insensitively.
func foldedEqual(a, b rune) bool {
	return a == b || unicode.ToLower(a) == unicode.ToLower(b)
}
