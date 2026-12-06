package model

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
)

// typeRunes feeds s to the model one key press at a time, the way a user
// types it.
func typeRunes(u *UI, s string) {
	for _, r := range s {
		u.Update(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
}

// searchTestUI is a transcript-focused UI holding three messages whose
// rendered text the search can match.
func searchTestUI(t *testing.T) *UI {
	t.Helper()
	u := newFrameTestUI(t)
	u.chat.SetMessages("",
		testMessageItem{id: "0", text: "alpha one"},
		testMessageItem{id: "1", text: "be alpha"},
		testMessageItem{id: "2", text: "alpha again"},
	)
	u.updateLayoutAndSize()
	return u
}

// TestTranscriptSearchFindsEveryMatch pins match finding: every
// occurrence in rendered text, in reading order, with the cells it
// covers.
func TestTranscriptSearchFindsEveryMatch(t *testing.T) {
	t.Parallel()

	u := searchTestUI(t)
	hits := u.chat.FindSearchHits("alpha")
	require.Len(t, hits, 3)
	require.Equal(t, []SearchHit{
		{Item: 0, Line: 0, Col: 0, Width: 5},
		{Item: 1, Line: 0, Col: 3, Width: 5},
		{Item: 2, Line: 0, Col: 0, Width: 5},
	}, hits, "matching is case-insensitive over the rendered lines")

	require.Equal(t, hits, u.chat.FindSearchHits("ALPHA"))
	require.Empty(t, u.chat.FindSearchHits("missing"))
	require.Empty(t, u.chat.FindSearchHits(""))
}

// TestTranscriptSearchTypesAndJumps pins the prompt: typing filters the
// transcript live, enter keeps the matches, and n/N walk them with
// wrap-around.
func TestTranscriptSearchTypesAndJumps(t *testing.T) {
	t.Parallel()

	u := searchTestUI(t)
	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	require.True(t, u.transcriptSearch.query.Active(), "the search key opens the prompt")
	require.Equal(t, "search transcript", u.status.msg.Msg)

	u.Update(tea.KeyPressMsg{Code: 'a', Text: "a"})
	u.Update(tea.KeyPressMsg{Code: 'b', Text: "b"})
	require.Equal(t, "ab", u.transcriptSearch.query.Query(), "typing filters")
	u.Update(tea.KeyPressMsg{Code: tea.KeyBackspace})
	require.Equal(t, "a", u.transcriptSearch.query.Query(), "backspace edits the query")

	u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.transcriptSearch.active())

	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	typeRunes(u, "alpha")
	require.Len(t, u.transcriptSearch.hits, 3)
	require.Equal(t, "1 of 3 · alpha", u.status.msg.Msg)
	require.True(t, u.chat.HasHighlight(), "the current match is painted like a selection")

	u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.False(t, u.transcriptSearch.query.Active())
	require.Equal(t, "alpha", u.transcriptSearch.submitted)

	u.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	require.Equal(t, "2 of 3 · alpha", u.status.msg.Msg)
	u.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	require.Equal(t, "3 of 3 · alpha", u.status.msg.Msg)
	u.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	require.Equal(t, "1 of 3 · alpha", u.status.msg.Msg, "next wraps at the end")

	u.Update(tea.KeyPressMsg{Code: 'N', Text: "N"})
	require.Equal(t, "3 of 3 · alpha", u.status.msg.Msg, "previous wraps at the start")
}

// TestTranscriptSearchNoMatchState pins the no-match state: the status
// bar says so and nothing is highlighted.
func TestTranscriptSearchNoMatchState(t *testing.T) {
	t.Parallel()

	u := searchTestUI(t)
	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	typeRunes(u, "zzz")

	require.Empty(t, u.transcriptSearch.hits)
	require.Equal(t, "no matches: zzz", u.status.msg.Msg)
	require.False(t, u.chat.HasHighlight())

	// Stepping with no matches is a no-op rather than a modulo panic.
	u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	u.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	require.Equal(t, "no matches: zzz", u.status.msg.Msg)
}

// TestTranscriptSearchEscapeLeaves pins escape: it closes the prompt
// before any query is submitted, and clears a submitted search's
// highlight and status.
func TestTranscriptSearchEscapeLeaves(t *testing.T) {
	t.Parallel()

	u := searchTestUI(t)
	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	typeRunes(u, "alpha")
	u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.transcriptSearch.active())
	require.False(t, u.chat.HasHighlight())
	require.Empty(t, u.status.msg.Msg)

	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	typeRunes(u, "alpha")
	u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.chat.HasHighlight())

	u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.transcriptSearch.active())
	require.False(t, u.chat.HasHighlight(), "leaving the search drops its painting")
	require.Empty(t, u.status.msg.Msg)

	// An empty query has nothing to walk, so enter leaves the search too.
	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.False(t, u.transcriptSearch.active())
}
