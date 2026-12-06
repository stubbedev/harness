package dialog

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/dustin/go-humanize"
	"github.com/sahilm/fuzzy"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/ui/list"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// sameFuzzyMatch reports whether two fuzzy.Match values are
// observably equal. Because Match contains a slice (MatchedIndexes)
// it is not directly comparable with ==; we compare the scalar
// fields and then walk the indexes. The dialog list items use this
// to skip gratuitous version bumps when SetMatch reapplies the same
// match.
func sameFuzzyMatch(a, b fuzzy.Match) bool {
	return a.Str == b.Str &&
		a.Index == b.Index &&
		a.Score == b.Score &&
		slices.Equal(a.MatchedIndexes, b.MatchedIndexes)
}

// ListItem represents a selectable and searchable item in a dialog list.
type ListItem interface {
	list.FilterableItem
	list.Focusable
	list.MatchSettable

	// ID returns the unique identifier of the item.
	ID() string
}

// SessionItem wraps a [session.Session] to implement the [ListItem] interface.
type SessionItem struct {
	*list.Versioned
	session.Session
	t                *styles.Styles
	sessionsMode     sessionsMode
	m                fuzzy.Match
	cache            map[int]string
	updateTitleInput textinput.Model
	// titleKeepable reports whether the rename input is still untouched,
	// with the current title shown only as a ghost placeholder. Until the
	// first keystroke, the keep-title binding promotes the title to an
	// editable value; anything else replaces the ghost with what is typed.
	titleKeepable bool
	focused       bool
	hideInfo      bool
}

// Finished implements list.Item. Session items are render-stable
// outside of explicit SetFocused / SetMatch calls, both of which
// bump Version() and therefore invalidate the F6 frozen entry.
func (s *SessionItem) Finished() bool {
	return true
}

var (
	_ ListItem   = &SessionItem{}
	_ PickerItem = (*SessionItem)(nil)
)

// Filter returns the filterable value of the session.
func (s *SessionItem) Filter() string {
	return s.Title
}

// ID returns the unique identifier of the session.
func (s *SessionItem) ID() string {
	return s.Session.ID
}

// Value implements PickerItem; the payload the dialog resolves a
// selection to is the wrapped session.
func (s *SessionItem) Value() any { return s.Session }

// Label implements PickerItem; the session title is the row's main text.
func (s *SessionItem) Label() string { return s.Title }

// RightLabel implements PickerItem; the relative timestamp is the
// row's right-aligned info column.
func (s *SessionItem) RightLabel() string { return s.InfoText() }

// SetMatch sets the fuzzy match for the session item.
func (s *SessionItem) SetMatch(m fuzzy.Match) {
	if sameFuzzyMatch(s.m, m) {
		return
	}
	s.cache = nil
	s.m = m
	if s.Versioned != nil {
		s.Bump()
	}
}

// InputValue returns the updated title value
func (s *SessionItem) InputValue() string {
	return s.updateTitleInput.Value()
}

// CanKeepTitle reports whether [SessionItem.KeepTitle] still applies: the
// rename input is untouched and there is a current title to keep.
func (s *SessionItem) CanKeepTitle() bool {
	return s.titleKeepable && s.Title != ""
}

// KeepTitle promotes the ghost title to the editable value of the rename
// input.
func (s *SessionItem) KeepTitle() {
	s.titleKeepable = false
	s.updateTitleInput.SetValue(s.Title)
	if s.Versioned != nil {
		s.Bump()
	}
}

// HandleInput forwards msg to the update title input and returns the
// command the input asks for. The first keystroke, or any input that
// fills the field, ends the window in which the title can be kept.
func (s *SessionItem) HandleInput(msg tea.Msg) tea.Cmd {
	var cmd tea.Cmd
	s.updateTitleInput, cmd = s.updateTitleInput.Update(msg)
	if _, ok := msg.(tea.KeyPressMsg); ok || s.updateTitleInput.Value() != "" {
		s.titleKeepable = false
	}
	if s.Versioned != nil {
		s.Bump()
	}
	return cmd
}

// Cursor returns the cursor of the update title input
func (s *SessionItem) Cursor() *tea.Cursor {
	return s.updateTitleInput.Cursor()
}

// InfoText returns the secondary text shown on the right of the item.
func (s *SessionItem) InfoText() string {
	return humanize.Time(time.Unix(s.UpdatedAt, 0))
}

// SetHideInfo controls whether the timestamp info column is shown. The
// dialog hides it uniformly when it would crowd the title.
func (s *SessionItem) SetHideInfo(v bool) {
	if s.hideInfo == v {
		return
	}
	s.cache = nil
	s.hideInfo = v
	if s.Versioned != nil {
		s.Bump()
	}
}

// Render returns the string representation of the session item.
func (s *SessionItem) Render(width int) string {
	info := s.InfoText()
	if s.hideInfo {
		info = ""
	}
	styles := pickerItemStyles(s.t)

	// The destructive and renaming modes restyle only the row styles
	// on top of the shared picker assembly; the info column is shared.
	switch s.sessionsMode {
	case sessionsModeDeleting:
		styles.ItemBlurred = s.t.Dialog.Sessions.DeletingItemBlurred
		styles.ItemFocused = s.t.Dialog.Sessions.DeletingItemFocused
	case sessionsModeUpdating:
		styles.ItemBlurred = s.t.Dialog.Sessions.RenamingItemBlurred
		styles.ItemFocused = s.t.Dialog.Sessions.RenamingingItemFocused
		if s.focused {
			const cursorPadding = 1
			inputWidth := max(0, width-styles.ItemFocused.GetHorizontalFrameSize()-cursorPadding)
			s.updateTitleInput.SetWidth(inputWidth)
			s.updateTitleInput.Placeholder = ansi.Truncate(s.Title, inputWidth, "…")
			return styles.ItemFocused.Render(s.updateTitleInput.View())
		}
	default:
	}

	return renderItem(styles, s.Title, info, s.focused, width, s.cache, &s.m)
}

type ListItemStyles struct {
	ItemBlurred     lipgloss.Style
	ItemFocused     lipgloss.Style
	InfoTextBlurred lipgloss.Style
	InfoTextFocused lipgloss.Style
}

func renderItem(t ListItemStyles, title string, info string, focused bool, width int, cache map[int]string, m *fuzzy.Match) string {
	if cache == nil {
		cache = make(map[int]string)
	}

	cached, ok := cache[width]
	if ok {
		return cached
	}

	style := t.ItemBlurred
	if focused {
		style = t.ItemFocused
	}

	// Build content to the width left after the item style's own padding,
	// so the final rendered line is exactly `width` wide. Otherwise the
	// padding pushes the line past the list width and it wraps.
	lineWidth := max(0, width-style.GetHorizontalFrameSize())

	var infoText string
	var infoWidth int
	if len(info) > 0 {
		// Cap the info column so a long value (e.g. a provider name) can
		// truncate instead of overflowing the row or squeezing the title
		// to nothing; the title keeps at least half the width.
		if maxInfo := lineWidth / 2; lipgloss.Width(info)+2 > maxInfo {
			info = ansi.Truncate(info, max(0, maxInfo-2), "…")
		}
		infoText = fmt.Sprintf(" %s ", info)
		if focused {
			infoText = t.InfoTextFocused.Render(infoText)
		} else {
			infoText = t.InfoTextBlurred.Render(infoText)
		}

		infoWidth = lipgloss.Width(infoText)
	}

	title = ansi.Truncate(title, max(0, lineWidth-infoWidth), "…")
	titleWidth := lipgloss.Width(title)
	gap := strings.Repeat(" ", max(0, lineWidth-titleWidth-infoWidth))
	content := title
	if m != nil && len(m.MatchedIndexes) > 0 {
		var lastPos int
		parts := make([]string, 0)
		ranges := list.MatchedRanges(m.MatchedIndexes)
		for _, rng := range ranges {
			start, stop := list.BytePosToVisibleCharPos(title, rng)
			if start > lastPos {
				parts = append(parts, ansi.Cut(title, lastPos, start))
			}
			// NOTE: We're using [ansi.Style] here instead of [lipglosStyle]
			// because we can control the underline start and stop more
			// precisely via [ansi.AttrUnderline] and [ansi.AttrNoUnderline]
			// which only affect the underline attribute without interfering
			// with other style attributes.
			parts = append(
				parts,
				ansi.NewStyle().Underline(true).String(),
				ansi.Cut(title, start, stop+1),
				ansi.NewStyle().Underline(false).String(),
			)
			lastPos = stop + 1
		}
		if lastPos < ansi.StringWidth(title) {
			parts = append(parts, ansi.Cut(title, lastPos, ansi.StringWidth(title)))
		}

		content = strings.Join(parts, "")
	}

	content = style.Render(content + gap + infoText)
	cache[width] = content
	return content
}

// SetFocused sets the focus state of the session item.
func (s *SessionItem) SetFocused(focused bool) {
	if s.focused == focused {
		return
	}
	s.cache = nil
	s.focused = focused
	if s.Versioned != nil {
		s.Bump()
	}
}

// NewSessionItem returns one session list row. It is the same row the
// sessions dialog draws, so a surface that lists sessions outside the
// dialog (the landing screen's recent sessions) renders them identically
// instead of growing a second copy of the layout.
func NewSessionItem(t *styles.Styles, sess session.Session) *SessionItem {
	return newSessionItem(t, sess, sessionsModeNormal)
}

func newSessionItem(t *styles.Styles, sess session.Session, mode sessionsMode) *SessionItem {
	return &SessionItem{
		Versioned:    list.NewVersioned(),
		Session:      sess,
		t:            t,
		sessionsMode: mode,
	}
}

// sessionItems takes a slice of [session.Session]s and convert them to a slice
// of [ListItem]s.
func sessionItems(t *styles.Styles, mode sessionsMode, sessions ...session.Session) []list.FilterableItem {
	items := make([]list.FilterableItem, len(sessions))
	for i, s := range sessions {
		item := newSessionItem(t, s, mode)
		if mode == sessionsModeUpdating {
			item.updateTitleInput = textinput.New()
			item.updateTitleInput.SetVirtualCursor(false)
			item.updateTitleInput.Prompt = ""
			inputStyle := t.TextInput
			inputStyle.Focused.Placeholder = t.Dialog.Sessions.RenamingPlaceholder
			item.updateTitleInput.SetStyles(inputStyle)
			// The current title starts out as a ghost placeholder. Typing
			// any character replaces it; the keep-title binding keeps it
			// by promoting it to an editable value (see KeepTitle).
			item.titleKeepable = true
			item.updateTitleInput.Focus()
		}
		items[i] = item
	}
	return items
}
