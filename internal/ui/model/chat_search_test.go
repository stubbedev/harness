package model

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/ui/chat"
)

// drainSearch runs a command tree the way the Bubble Tea runtime would and
// feeds every scan result back into Update, so a test settles itself the
// way the app does rather than poking the search's fields.
func drainSearch(u *UI, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		for _, c := range batch {
			drainSearch(u, c)
		}
		return
	}
	if result, ok := msg.(searchScanMsg); ok {
		_, next := u.Update(result)
		drainSearch(u, next)
	}
}

// typeSearch types s into the open search prompt one key press at a time,
// the way a user types it, settling the scan each keystroke starts.
func typeSearch(t *testing.T, u *UI, s string) {
	t.Helper()
	for _, r := range s {
		cmd, handled := u.handleTranscriptSearchKey(tea.KeyPressMsg{Code: r, Text: string(r)})
		require.True(t, handled, "the open prompt reads typed characters")
		drainSearch(u, cmd)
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

// scanHits runs one scan over the transcript as it stands, batch by
// batch, the way the update loop does.
func scanHits(u *UI, query string) []SearchHit {
	scan := u.chat.newSearchScan()
	scan.query = query
	for !scan.step(searchScanBudget) {
	}
	return scan.hits
}

// TestSearchScanTakesBatches pins that a pass is taken in batches on the
// update loop: a step renders for a bounded time and leaves the rest of
// the transcript for the next message, so a keystroke never waits for a
// whole transcript to be rendered. Rendering items anywhere but the update
// loop would race every streaming append.
func TestSearchScanTakesBatches(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	items := make([]chat.MessageItem, 0, 200)
	for i := range 200 {
		items = append(items, testMessageItem{id: fmt.Sprintf("%d", i), text: "alpha " + strings.Repeat("text ", 40)})
	}
	u.chat.SetMessages("", items...)
	u.updateLayoutAndSize()

	scan := u.chat.newSearchScan()
	scan.query = "alpha"

	done := scan.step(time.Microsecond)
	require.False(t, done, "one microsecond cannot render 200 items")
	require.Positive(t, scan.next, "the step rendered what it could")
	require.Less(t, scan.next, len(scan.items), "and left the rest for the next one")
	require.Len(t, scan.hits, scan.next, "the hits found so far are a prefix of the pass")

	for !done {
		done = scan.step(searchScanBudget)
	}
	require.Len(t, scan.hits, 200, "every item is matched once the pass completes")
}

// TestTranscriptSearchFindsEveryMatch pins match finding: every
// occurrence in rendered text, in reading order, with the cells it
// covers.
func TestTranscriptSearchFindsEveryMatch(t *testing.T) {
	t.Parallel()

	u := searchTestUI(t)
	hits := scanHits(u, "alpha")
	require.Len(t, hits, 3)
	require.Equal(t, []SearchHit{
		{Item: "0", Line: 0, Col: 0, Width: 5},
		{Item: "1", Line: 0, Col: 3, Width: 5},
		{Item: "2", Line: 0, Col: 0, Width: 5},
	}, hits, "matching is case-insensitive over the rendered lines")

	require.Equal(t, hits, scanHits(u, "ALPHA"))
	require.Empty(t, scanHits(u, "missing"))
	require.Empty(t, scanHits(u, ""))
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

	typeSearch(t, u, "ab")
	require.Equal(t, "ab", u.transcriptSearch.query.Query(), "typing filters")
	require.Equal(t, "no matches: ab", u.status.msg.Msg)
	cmd, handled := u.handleTranscriptSearchKey(tea.KeyPressMsg{Code: tea.KeyBackspace})
	require.True(t, handled)
	drainSearch(u, cmd)
	require.Equal(t, "a", u.transcriptSearch.query.Query(), "backspace edits the query")

	u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.transcriptSearch.active())

	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	typeSearch(t, u, "alpha")
	require.Len(t, u.searchHits(), 3)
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
	typeSearch(t, u, "zzz")

	require.Empty(t, u.searchHits())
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
	typeSearch(t, u, "alpha")
	u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, u.transcriptSearch.active())
	require.False(t, u.chat.HasHighlight())
	require.Empty(t, u.status.msg.Msg)

	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	typeSearch(t, u, "alpha")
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

// TestTranscriptSearchScanIsDeferred pins that typing never scans on the
// update loop: a keystroke hands the pass back as a command, and only its
// message installs the hits.
func TestTranscriptSearchScanIsDeferred(t *testing.T) {
	t.Parallel()

	u := searchTestUI(t)
	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})

	cmd, handled := u.handleTranscriptSearchKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
	require.True(t, handled)
	require.NotNil(t, u.transcriptSearch.scan, "the pass is handed to a command")
	require.Empty(t, u.searchHits(), "typing installs nothing on the update loop")

	// A second keystroke while the first pass runs does not start another:
	// the running pass lands for the newest query and starts the next one.
	cmd2, handled := u.handleTranscriptSearchKey(tea.KeyPressMsg{Code: 'l', Text: "l"})
	require.True(t, handled)
	require.Nil(t, cmd2, "one pass in flight, so no backlog of scans")

	drainSearch(u, cmd)
	require.Nil(t, u.transcriptSearch.scan)
	require.Equal(t, "al", u.transcriptSearch.displayQuery())
}

// TestTranscriptSearchSupersededScanIsDiscarded pins that a pass the
// search is no longer waiting for cannot install its hits: the search
// holds the pass it wants, so a result from any other one is a different
// value.
func TestTranscriptSearchSupersededScanIsDiscarded(t *testing.T) {
	t.Parallel()

	u := searchTestUI(t)
	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})

	cmd, _ := u.handleTranscriptSearchKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
	require.NotNil(t, cmd)
	stale := u.transcriptSearch.scan
	require.NotNil(t, stale)

	// Leaving the search drops the pass in flight.
	u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.Nil(t, u.transcriptSearch.scan)

	// The stale result lands after the search is gone: it installs nothing
	// and paints nothing.
	u.Update(searchScanMsg{scan: stale})
	require.Empty(t, u.transcriptSearch.hits)
	require.False(t, u.transcriptSearch.active())
	require.False(t, u.chat.HasHighlight())
	require.Empty(t, u.status.msg.Msg)

	// A pass superseded by a newer one is dropped the same way: a new
	// search holds its own pass, so an older one can never be mistaken for
	// it.
	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	_, _ = u.handleTranscriptSearchKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
	first := u.transcriptSearch.scan
	require.NotNil(t, first)

	u.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	newer, _ := u.handleTranscriptSearchKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
	drainSearch(u, newer)
	before := u.searchHits()
	require.NotEmpty(t, before)

	u.Update(searchScanMsg{scan: first})
	require.Equal(t, before, u.searchHits(), "the superseded pass did not replace the hits")
	require.Equal(t, "a", u.transcriptSearch.displayQuery())
}

// TestTranscriptSearchScanOfReplacedTranscriptIsDiscarded pins that a pass
// whose transcript was replaced meanwhile describes nothing on screen, so
// it is scanned again instead of installed.
func TestTranscriptSearchScanOfReplacedTranscriptIsDiscarded(t *testing.T) {
	t.Parallel()

	u := searchTestUI(t)
	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	cmd, _ := u.handleTranscriptSearchKey(tea.KeyPressMsg{Code: 'a', Text: "a"})
	require.NotNil(t, cmd)

	u.chat.SetMessages("other",
		testMessageItem{id: "x", text: "beta"},
		testMessageItem{id: "y", text: "alpha elsewhere"},
	)
	// The pass from the replaced transcript lands with the item IDs that
	// transcript had; it is scanned again rather than installed.
	drainSearch(u, cmd)
	require.Nil(t, u.transcriptSearch.scan)
	for _, hit := range u.searchHits() {
		require.Contains(t, []string{"x", "y"}, hit.Item,
			"the hits name items of the transcript on screen")
	}
	require.Equal(t, "1 of 3 · a", u.status.msg.Msg)
}

// TestTranscriptSearchSwitchClearsHighlight pins that a search belongs to
// the transcript it was run in: replacing that transcript drops both its
// painted hit and its hits.
func TestTranscriptSearchSwitchClearsHighlight(t *testing.T) {
	t.Parallel()

	u := searchTestUI(t)
	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	typeSearch(t, u, "alpha")
	u.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	require.True(t, u.chat.HasHighlight())
	require.Len(t, u.searchHits(), 3)

	u.chat.SetMessages("other",
		testMessageItem{id: "x", text: "alpha elsewhere"},
		testMessageItem{id: "y", text: "beta"},
	)
	require.False(t, u.chat.HasHighlight(), "the switch drops the painting")
	require.Empty(t, u.searchHits(), "hits name rows of the transcript that is gone")

	// Stepping a search that has no transcript left walks nothing.
	u.Update(tea.KeyPressMsg{Code: 'n', Text: "n"})
	require.False(t, u.chat.HasHighlight())
	require.Equal(t, 1, u.chat.list.Selected(), "the selection stays where the switch left it")
}

// TestTranscriptSearchHitsFollowItemIdentity pins that hits are keyed by
// item ID and line, not by list index: when the rows move under them, they
// still resolve to the item they matched.
func TestTranscriptSearchHitsFollowItemIdentity(t *testing.T) {
	t.Parallel()

	u := searchTestUI(t)
	u.Update(tea.KeyPressMsg{Code: '/', Text: "/"})
	typeSearch(t, u, "alpha")
	require.Len(t, u.searchHits(), 3)

	// Streaming and removals shift every index below the change; the item
	// that matched keeps its ID.
	u.chat.AppendMessages(testMessageItem{id: "3", text: "alpha later"})
	u.chat.RemoveMessage("0")

	require.Equal(t, 0, u.chat.idInxMap["1"], "the remaining rows moved")
	hit := SearchHit{Item: "2", Line: 0, Col: 0, Width: 5}
	drainSearch(u, u.chat.ShowSearchHit(hit))
	require.Equal(t, "2", u.chat.list.SelectedItem().(interface{ ID() string }).ID(),
		"the hit paints the item it matched, wherever that item now sits")
	require.True(t, u.chat.HasHighlight())

	// A hit whose item is gone paints nothing rather than a wrong row.
	before := u.chat.list.Selected()
	drainSearch(u, u.chat.ShowSearchHit(SearchHit{Item: "0", Line: 0, Col: 0, Width: 5}))
	require.Equal(t, before, u.chat.list.Selected())
}
