package list

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// Item represents a single item in the lazy-loaded list.
//
// Items participate in the list-level render memo (F6). The cache key
// for each item is (pointer, width, version). Items must:
//
//   - Bump their version (via the embedded *Versioned helper) on every
//     mutation that changes the rendered output.
//   - Return Finished() == true once their rendered output will not
//     change again unless an explicit mutator is invoked. Frozen
//     entries are emitted verbatim — no Render call — until either
//     Version() bumps, the viewport width changes, or the list
//     explicitly invalidates the entry.
type Item interface {
	// Render returns the string representation of the item for the given
	// width.
	Render(width int) string

	// Version returns a monotonic counter that the list-level cache
	// uses to detect mutations. Items must increment the version
	// (via Versioned.Bump) on every state change that would alter
	// the rendered output.
	Version() uint64

	// Finished reports whether the item's rendered output has reached
	// a terminal state and may be frozen by the list cache. Items
	// that animate, stream, or otherwise still mutate must return
	// false. A finished item that later mutates must bump its
	// version on the mutation; the cache treats version bumps as
	// implicit unfreeze + invalidate.
	Finished() bool
}

// Versioned is a tiny embeddable helper that satisfies Item.Version(),
// [VersionObserver] and provides a Bump() method to call from every
// state-mutating method. Items typically embed *Versioned alongside
// their other helpers; see chat.AssistantMessageItem for the canonical
// wiring.
//
// Bump() is not safe for concurrent use; callers must hold whatever
// synchronization their item type already requires for state
// mutations. The list itself never reads Version() from a goroutine
// other than the UI thread.
type Versioned struct {
	v uint64

	// observe is the single notification slot the owning list
	// installs (see [Versioned.Observe]). It stays nil for items no
	// list holds, so the Bump fast path is one nil check.
	observe func()
}

// VersionObserver is the notification half of [Versioned]: a list
// installs a callback here to hear an item mutate without walking its
// items. Every item that embeds *Versioned satisfies it, so the list's
// fold stays O(1) for the items the UI builds; an item that does not is
// folded the slow way rather than quietly going unnoticed.
type VersionObserver interface {
	// Observe registers fn to run after every version bump,
	// replacing any previous observer; nil unregisters. It is called
	// once per item per install, never on the bump path.
	Observe(fn func())
}

// NewVersioned returns a fresh *Versioned at version zero.
func NewVersioned() *Versioned {
	return &Versioned{}
}

// Version returns the current version counter.
func (vc *Versioned) Version() uint64 {
	return vc.v
}

// Observe sets the callback that runs after every [Versioned.Bump],
// replacing the previous one (the list that holds an item is the only
// party that needs to hear from it). Passing nil unregisters. It is
// called once per item per install, never on the bump path, and Bump
// allocates nothing to reach it.
func (vc *Versioned) Observe(fn func()) {
	vc.observe = fn
}

// Bump advances the version counter by one. Mutators on items that
// affect the rendered output must call Bump exactly once per
// observable state change. Bumping more than once per change is
// harmless other than a single extra cache miss.
func (vc *Versioned) Bump() {
	vc.v++
	if vc.observe != nil {
		vc.observe()
	}
}

// RawRenderable represents an item that can provide a raw rendering
// without additional styling.
type RawRenderable interface {
	// RawRender returns the raw rendered string without any additional
	// styling.
	RawRender(width int) string
}

// Identifiable represents an item that carries a stable unique identifier.
// Lists use it to recognise the same logical item across a rebuild that
// replaces the item values.
type Identifiable interface {
	// ID returns the unique identifier of the item.
	ID() string
}

// Focusable represents an item that can be aware of focus state changes.
type Focusable interface {
	// SetFocused sets the focus state of the item.
	SetFocused(focused bool)
}

// Hoverable represents an item that can react to the mouse pointer
// being over it. It is implemented by clickable items so the transcript
// can show the affordance a click would act on; an item that cannot act
// on a click stays unhovered.
type Hoverable interface {
	// SetHovered reports whether the pointer is over the item.
	SetHovered(hovered bool)
}

// SelectionAware represents an item that must know whether it is the
// list's selected item, independent of whether the list has focus. An
// item keeping a sub-selection resets it here, when the selection moves
// off it, rather than in SetFocused: focus also leaves while the item
// stays selected (another region takes the keyboard), and the
// sub-selection must survive that to be there when focus returns.
type SelectionAware interface {
	// SetSelected reports whether the item is the list's selection.
	SetSelected(selected bool)
}

// SubSelectable represents an item that carries an internal
// sub-selection with its own on-screen location, such as an expanded
// tool group with the keyboard sub-cursor on one of its calls. For
// such items the list's selection scrolls to the sub-selection's
// lines instead of treating the whole item as the selection, which an
// item taller than the viewport would otherwise satisfy with any
// visible part.
type SubSelectable interface {
	// SelectedLineRange returns the inclusive line range of the
	// sub-selection within the item's rendered output at the given
	// width. ok is false when the item as a whole is the selection.
	SelectedLineRange(width int) (start, end int, ok bool)
}

// Highlightable represents an item that can highlight a portion of its content.
type Highlightable interface {
	// SetHighlight highlights the content from the given start to end
	// positions. Columns are in item content space (the item's raw
	// rendered lines, without the message chrome), matching what
	// Highlight returns. Use -1 for no highlight.
	SetHighlight(startLine, startCol, endLine, endCol int)
	// Highlight returns the current highlight positions within the
	// item, in content space.
	Highlight() (startLine, startCol, endLine, endCol int)
}

// MouseClickable represents an item that can handle mouse click events.
type MouseClickable interface {
	// HandleMouseClick processes a mouse click event at the given coordinates.
	// It returns true if the event was handled, false otherwise.
	HandleMouseClick(btn ansi.MouseButton, x, y int) bool
}

// SpacerItem is a spacer item that adds vertical space in the list.
type SpacerItem struct {
	*Versioned
	Height int
}

// NewSpacerItem creates a new [SpacerItem] with the specified height.
func NewSpacerItem(height int) *SpacerItem {
	return &SpacerItem{
		Versioned: NewVersioned(),
		Height:    max(0, height-1),
	}
}

// Render implements the Item interface for [SpacerItem].
func (s *SpacerItem) Render(width int) string {
	return strings.Repeat("\n", s.Height)
}

// Finished implements Item. SpacerItems are immutable in practice and
// safe to freeze; any mutation goes through Versioned.Bump which
// invalidates the frozen entry.
func (s *SpacerItem) Finished() bool {
	return true
}
