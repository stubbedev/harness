package completions

import (
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/sahilm/fuzzy"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/list"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// promptItem is one past prompt in the editor's history search: a
// single-row list item with the characters the fuzzy query matched
// underlined, the way every other filtered list marks a match.
type promptItem struct {
	*list.Versioned

	id      string
	entry   message.PromptHistoryEntry
	t       *styles.Styles
	match   fuzzy.Match
	focused bool
	cache   map[int]string
}

var _ list.FilterableItem = (*promptItem)(nil)

// newPromptItem returns the row for one history entry; id keeps the
// selection on the same prompt across a rebuild, where two identical
// prompts are still two rows.
func newPromptItem(t *styles.Styles, id string, entry message.PromptHistoryEntry) *promptItem {
	return &promptItem{Versioned: list.NewVersioned(), id: id, entry: entry, t: t}
}

// entryOf returns the prompt the row stands for.
func (p *promptItem) entryOf() message.PromptHistoryEntry { return p.entry }

// Filter implements list.FilterableItem: the prompt text is what the
// query matches.
func (p *promptItem) Filter() string { return p.entry.Text }

// ID implements list.Identifiable.
func (p *promptItem) ID() string { return p.id }

// Finished implements list.Item: the row renders from immutable content
// plus (match, focus) state, which bump the version.
func (p *promptItem) Finished() bool { return true }

// SetMatch implements list.MatchSettable.
func (p *promptItem) SetMatch(m fuzzy.Match) {
	if p.match.Str == m.Str && p.match.Score == m.Score &&
		slices.Equal(p.match.MatchedIndexes, m.MatchedIndexes) {
		return
	}
	p.cache = nil
	p.match = m
	p.Bump()
}

// SetFocused implements list.Focusable.
func (p *promptItem) SetFocused(focused bool) {
	if p.focused == focused {
		return
	}
	p.cache = nil
	p.focused = focused
	p.Bump()
}

// Render implements list.Item: one line, the matched characters
// underlined, padded to the row width.
func (p *promptItem) Render(width int) string {
	if cached, ok := p.cache[width]; ok {
		return cached
	}
	style := p.t.Dialog.NormalItem
	if p.focused {
		style = p.t.Dialog.SelectedItem
	}
	inner := max(0, width-style.GetHorizontalFrameSize())
	// A prompt may span lines; the row is one line of it.
	text := ansi.Truncate(strings.ReplaceAll(p.entry.Text, "\n", " "), inner, "…")
	content := underlineMatch(text, p.match)
	if pad := inner - ansi.StringWidth(content); pad > 0 {
		content += strings.Repeat(" ", pad)
	}
	rendered := style.Render(content)
	if p.cache == nil {
		p.cache = make(map[int]string)
	}
	p.cache[width] = rendered
	return rendered
}

// underlineMatch renders label with the characters a fuzzy match found
// underlined.
func underlineMatch(label string, m fuzzy.Match) string {
	if len(m.MatchedIndexes) == 0 {
		return label
	}
	width := ansi.StringWidth(label)
	var parts []string
	last := 0
	for _, rng := range list.MatchedRanges(m.MatchedIndexes) {
		start, stop := list.BytePosToVisibleCharPos(label, rng)
		if start > last {
			parts = append(parts, ansi.Cut(label, last, start))
		}
		parts = append(parts,
			ansi.NewStyle().Underline(true).String(),
			ansi.Cut(label, start, stop+1),
			ansi.NewStyle().Underline(false).String(),
		)
		last = stop + 1
	}
	if last < width {
		parts = append(parts, ansi.Cut(label, last, width))
	}
	return strings.Join(parts, "")
}

// HistorySearch is the editor's search over past prompts: the search
// prompt plus a fuzzy-filtered list of the prompts, newest first. It is
// the same filtered list the pickers use, so ranking, match marking and
// selection walking come from there rather than from a second search.
type HistorySearch struct {
	open  bool
	query Search
	t     *styles.Styles
	list  *list.FilterableList
}

// Open shows the search over entries, which the caller orders newest
// first.
func (h *HistorySearch) Open(t *styles.Styles, entries []message.PromptHistoryEntry) {
	items := make([]list.FilterableItem, len(entries))
	for i, entry := range entries {
		items[i] = newPromptItem(t, strconv.Itoa(i), entry)
	}
	h.open = true
	h.t = t
	h.query.Open()
	h.list = list.NewFilterableList(items...)
	h.list.SelectFirst()
}

// Close ends the search and drops its list.
func (h *HistorySearch) Close() {
	h.open = false
	h.query.Close()
	h.list = nil
}

// Active reports whether the search is open for typing.
func (h *HistorySearch) Active() bool { return h.open }

// Query returns the query typed so far.
func (h *HistorySearch) Query() string { return h.query.Query() }

// Edit applies a key press to the query and reports whether the query
// took it.
func (h *HistorySearch) Edit(msg tea.KeyPressMsg) bool {
	if !h.open {
		return false
	}
	if !h.query.Edit(msg) {
		return false
	}
	h.refilter()
	return true
}

// refilter re-ranks the list for the current query, putting the
// selection back on the top match.
func (h *HistorySearch) refilter() {
	if h.list == nil {
		return
	}
	h.list.SetFilter(h.query.Query())
	h.list.SelectFirst()
	h.list.ScrollToTop()
}

// SelectPrev moves the selection one prompt up.
func (h *HistorySearch) SelectPrev() {
	if h.list != nil {
		h.list.SelectPrev()
	}
}

// SelectNext moves the selection one prompt down.
func (h *HistorySearch) SelectNext() {
	if h.list != nil {
		h.list.SelectNext()
	}
}

// Selected returns the prompt the selection sits on.
func (h *HistorySearch) Selected() (message.PromptHistoryEntry, bool) {
	if h.list == nil {
		return message.PromptHistoryEntry{}, false
	}
	item, ok := h.list.SelectedItem().(*promptItem)
	if !ok {
		return message.PromptHistoryEntry{}, false
	}
	return item.entryOf(), true
}

// Render draws the surface — the query line above the matching prompts —
// into rows rows of the given width.
func (h *HistorySearch) Render(width, rows int) string {
	if !h.open || h.list == nil || width <= 0 || rows <= 0 {
		return ""
	}
	queryLine := h.t.Dialog.SecondaryText.Render(
		ansi.Truncate("search history: "+h.query.Query(), width, "…"),
	)
	if h.list.Len() == 0 {
		if rows < 2 {
			return queryLine
		}
		return lipgloss.JoinVertical(
			lipgloss.Left,
			queryLine,
			h.t.Dialog.SecondaryText.Render(ansi.Truncate("No matches.", width, "…")),
		)
	}
	if rows < 2 {
		return queryLine
	}
	h.list.SetSize(width, rows-1)
	return lipgloss.JoinVertical(lipgloss.Left, queryLine, h.list.Render())
}
