package completions

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/sahilm/fuzzy"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/list"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// mentionRow is a minimal filterable row the ranking tests filter with;
// the real rows are dialog.PickerItem values.
type mentionRow struct {
	*list.Versioned
	filter string
	match  fuzzy.Match
}

func (m *mentionRow) Render(int) string      { return "" }
func (m *mentionRow) ID() string             { return m.filter }
func (m *mentionRow) Filter() string         { return m.filter }
func (m *mentionRow) SetMatch(f fuzzy.Match) { m.match = f }
func (m *mentionRow) Finished() bool         { return true }

func rows(paths ...string) []list.FilterableItem {
	items := make([]list.FilterableItem, len(paths))
	for i, p := range paths {
		items[i] = &mentionRow{Versioned: list.NewVersioned(), filter: p}
	}
	return items
}

func rowTexts(l *list.FilterableList) []string {
	texts := make([]string, 0, l.Len())
	for _, item := range l.FilteredItems() {
		if r, ok := item.(*mentionRow); ok {
			texts = append(texts, r.filter)
		}
	}
	return texts
}

func TestFilterPrefersExactBasenameStem(t *testing.T) {
	t.Parallel()

	l := list.NewFilterableList()
	items := rows("internal/ui/chat/search.go", "internal/ui/chat/user.go")
	FilterMentionItems(l, items, "user")

	filtered := rowTexts(l)
	require.NotEmpty(t, filtered)
	require.Equal(t, "internal/ui/chat/user.go", filtered[0])
}

func TestFilterPrefersBasenamePrefix(t *testing.T) {
	t.Parallel()

	l := list.NewFilterableList()
	items := rows("internal/ui/chat/mcp.go", "internal/ui/model/chat.go")
	FilterMentionItems(l, items, "chat.g")

	filtered := rowTexts(l)
	require.NotEmpty(t, filtered)
	require.Equal(t, "internal/ui/model/chat.go", filtered[0])
}

func TestNamePriorityTier(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		path     string
		query    string
		wantTier int
	}{
		{
			name:     "exact stem",
			path:     "internal/ui/chat/user.go",
			query:    "user",
			wantTier: tierExactName,
		},
		{
			name:     "basename prefix",
			path:     "internal/ui/model/chat.go",
			query:    "chat.g",
			wantTier: tierPrefixName,
		},
		{
			name:     "path segment exact",
			path:     "internal/ui/chat/mcp.go",
			query:    "chat",
			wantTier: tierPathSegment,
		},
		{
			name:     "fallback",
			path:     "internal/ui/chat/search.go",
			query:    "user",
			wantTier: tierFallback,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.wantTier, namePriorityTier(tt.path, tt.query))
		})
	}
}

func TestFilterPrefersPathSegmentExact(t *testing.T) {
	t.Parallel()

	l := list.NewFilterableList()
	items := rows("internal/ui/model/xychat.go", "internal/ui/chat/mcp.go")
	FilterMentionItems(l, items, "chat")

	filtered := rowTexts(l)
	require.NotEmpty(t, filtered)
	require.Equal(t, "internal/ui/chat/mcp.go", filtered[0])
}

// TestRangesMatchesCaseInsensitively pins the transcript search matcher:
// every occurrence, folded case, and matches that do not overlap.
func TestRangesMatchesCaseInsensitively(t *testing.T) {
	t.Parallel()

	require.Equal(t, [][2]int{{0, 5}, {10, 15}}, Ranges("Error and error", "ERROR"))
	require.Equal(t, [][2]int{{0, 2}, {2, 4}}, Ranges("aaaa", "aa"), "matches must not overlap")
	require.Empty(t, Ranges("plain text", "missing"))
	require.Empty(t, Ranges("anything", ""), "an empty query matches nothing")
	require.Equal(t, [][2]int{{8, 9}}, Ranges("grüße wörld", "W"), "byte offsets must survive multibyte text")
}

// TestSearchEditTypesAndDeletes pins the shared search prompt's typing
// path: printable keys and space append, backspace drops, everything
// else is left to the caller.
func TestSearchEditTypesAndDeletes(t *testing.T) {
	t.Parallel()

	var s Search
	s.Open()
	require.True(t, s.Active())

	require.True(t, s.Edit(tea.KeyPressMsg{Code: 'a', Text: "a"}))
	require.True(t, s.Edit(tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}))
	require.True(t, s.Edit(tea.KeyPressMsg{Code: 'b', Text: "b"}))
	require.Equal(t, "a b", s.Query())

	require.True(t, s.Edit(tea.KeyPressMsg{Code: tea.KeyBackspace}))
	require.Equal(t, "a ", s.Query())

	require.False(t, s.Edit(tea.KeyPressMsg{Code: tea.KeyTab}), "tab is not a typing key")
	require.Equal(t, "a ", s.Query())

	s.Close()
	require.False(t, s.Active())
	require.Empty(t, s.Query())
}

// TestHistorySearchNewestFirstAndFiltering pins the history search:
// the newest prompt is selected on open, typing narrows the list, and
// the selection resolves back to the prompt it shows.
func TestHistorySearchNewestFirstAndFiltering(t *testing.T) {
	t.Parallel()

	sty := styles.ThemeForProvider("")
	entries := []message.PromptHistoryEntry{
		{Text: "deploy the service"},
		{Text: "fix the tests"},
		{Text: "deploy the docs", Shell: true},
	}

	var h HistorySearch
	h.Open(&sty, entries)

	entry, ok := h.Selected()
	require.True(t, ok)
	require.Equal(t, entries[0], entry, "the newest prompt is selected first")

	for _, r := range "docs" {
		require.True(t, h.Edit(tea.KeyPressMsg{Code: r, Text: string(r)}))
	}
	entry, ok = h.Selected()
	require.True(t, ok)
	require.Equal(t, entries[2], entry)
	require.True(t, entry.Shell, "a shell prompt keeps its mode")

	h.SelectNext()
	entry, ok = h.Selected()
	require.True(t, ok)
	require.Equal(t, entries[2], entry, "a single match stays selected at the end")
}

// TestHistorySearchNoMatchState pins the empty state: a query that
// matches nothing says so instead of rendering an empty surface.
func TestHistorySearchNoMatchState(t *testing.T) {
	t.Parallel()

	sty := styles.ThemeForProvider("")
	var h HistorySearch
	h.Open(&sty, []message.PromptHistoryEntry{{Text: "fix the tests"}})

	for _, r := range "zzz" {
		h.Edit(tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	_, ok := h.Selected()
	require.False(t, ok, "nothing is selected when nothing matches")
	require.Contains(t, h.Render(40, 5), "No matches.")
}
