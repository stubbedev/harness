package chat

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/list"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// ToolGroupMessageItem groups the consecutive tool calls of a turn into
// one collapsed row - "Running (N calls)" while calls are in flight,
// "Ran (N calls)" once the run has settled - so the transcript is not
// dominated by tool bodies nobody asked for. The header carries what
// fits of the run's story: failures, which kinds of call it made, and
// how long it took.
//
// Expansion has two levels: the first shows one line per call (status
// glyph, tool name, argument summary, diff stat, duration), the second
// renders the calls' full output. A singleton group renders as the bare
// one-liner; expanding it shows the full render.
//
// Children are never list items of their own: their IDs are aliased to
// the group's index in the chat idInxMap and Chat.ToolItem resolves
// through the group.
type ToolGroupMessageItem struct {
	*list.Versioned
	*cachedMessageItem
	*focusableMessageItem
	*hoverableMessageItem

	sty      *styles.Styles
	id       string
	tools    []ToolMessageItem
	expanded bool
	// selectedChild is the keyboard sub-cursor: -1 sits on the group
	// row itself, >=0 on that child's line. It only shows while the
	// group is focused, and is cleared when the selection moves off the
	// group - not when focus merely leaves the list, so it is still
	// there when focus comes back.
	selectedChild int

	// render memoizes the group's rendered output. A running group is
	// re-rendered on every spinner frame, but only the child whose glyph
	// moved has changed; the key folds the children's content
	// generations so a collapsed header is built once, not per frame.
	render groupRenderCache

	// summary memoizes the run's numbers and text - statuses, kinds,
	// files and diff stat, duration - keyed by the same children fold
	// as render, so a width change re-lays the header without walking
	// the run again.
	summary    runSummary
	summaryKey uint64
	summaryOK  bool

	// summary scratch is reused by every rebuild of the summary: the
	// maps are cleared and the slices resliced to zero, never
	// reallocated, so a streamed chunk of any child does not allocate
	// just to recount the run.
	summaryCounts map[string]int
	summaryFailed map[string]int
	summaryOrder  []string
	summaryKinds  []string
	summaryFiles  map[string]struct{}

	// childGen counts each child's content changes; childSeen records
	// the child version last reconciled. Advance absorbs the version
	// bump its own animation causes, so a spinner frame does not look
	// like content and the collapsed render key stays put.
	childGen  []uint64
	childSeen []uint64

	// childCache memoizes each child's one-liner, diff and full-view
	// lines by the child's raw version and width: a running run redraws
	// only the child whose spinner moved, not every settled sibling's
	// patch or body.
	childCache []childRenderCache

	// childLines is each child's inclusive line span in the last render,
	// empty unless the run shows one row per call. A click resolves the
	// line under the pointer through it.
	childLines []childLineRange
}

// childLineRange is one child's span in the group's rendered output.
type childLineRange struct{ start, end int }

// groupRenderKey is the whole input to a group's rendered output. A
// struct, not packed bits, so every input the render reads has a field
// of its own and the key comparison cannot quietly ignore one.
type groupRenderKey struct {
	width         int
	focused       bool
	hovered       bool
	expanded      bool
	selectedChild int
	// children folds the children's content generations. It carries no
	// animation step, because a spinner frame is not content: an
	// expanded run re-renders only the child whose glyph moved, while
	// the group's own memo stays keyed on content.
	children uint64
	// liveDuration is the running header's elapsed badge, recomputed per
	// render key so the header refreshes when it ticks without busting
	// the memo on every spinner frame.
	liveDuration string
}

// groupRenderCache is the one memo owning the group's render.
type groupRenderCache struct {
	key groupRenderKey
	out string
	ok  bool
}

// childRenderCache holds one child's memoized one-liner and diff lines,
// each keyed by the version and width it was built at. The versions stay
// separate so refreshing one does not make the other look current.
type childRenderCache struct {
	oneLiner        string
	oneLinerVersion uint64
	oneLinerWidth   int
	oneLinerSelect  bool
	oneLinerOK      bool
	diff            []string
	diffVersion     uint64
	diffWidth       int
	diffOK          bool
	// body is the child's full view split into lines and prefixed with
	// the caller's indent, cached by version and width so an expanded
	// run does not re-split a settled sibling's body on every tick.
	body        []string
	bodyVersion uint64
	bodyWidth   int
	bodyIndent  string
	bodyOK      bool
}

// oneLinerFresh reports whether the cached one-liner matches the mask
// it would be built with.
func (c *childRenderCache) oneLinerFresh(v uint64, width int, selected bool) bool {
	return c.oneLinerOK && c.oneLinerVersion == v && c.oneLinerWidth == width && c.oneLinerSelect == selected
}

// diffFresh reports whether the cached diff lines match the mask they
// would be built with.
func (c *childRenderCache) diffFresh(v uint64, width int) bool {
	return c.diffOK && c.diffVersion == v && c.diffWidth == width
}

// bodyFresh reports whether the cached full-view lines match the mask
// they would be built with.
func (c *childRenderCache) bodyFresh(v uint64, width int, indent string) bool {
	return c.bodyOK && c.bodyVersion == v && c.bodyWidth == width && c.bodyIndent == indent
}

var (
	_ MessageItem         = (*ToolGroupMessageItem)(nil)
	_ Expandable          = (*ToolGroupMessageItem)(nil)
	_ Animatable          = (*ToolGroupMessageItem)(nil)
	_ KeyEventHandler     = (*ToolGroupMessageItem)(nil)
	_ list.MouseClickable = (*ToolGroupMessageItem)(nil)
	_ ToolGroupContainer  = (*ToolGroupMessageItem)(nil)
	_ list.SubSelectable  = (*ToolGroupMessageItem)(nil)
	_ list.SelectionAware = (*ToolGroupMessageItem)(nil)
	_ Compactable         = (*ToolGroupMessageItem)(nil)
)

// ToolGroupContainer is implemented by tool group items so the chat can
// resolve child tool calls through the group.
type ToolGroupContainer interface {
	ChildTool(id string) ToolMessageItem
	ToolChildren() []ToolMessageItem
}

// NewToolGroupMessageItem creates a group holding the given tool items.
func NewToolGroupMessageItem(sty *styles.Styles, first ToolMessageItem) *ToolGroupMessageItem {
	v := list.NewVersioned()
	g := &ToolGroupMessageItem{
		Versioned:            v,
		cachedMessageItem:    newCachedMessageItem(v),
		focusableMessageItem: newFocusableMessageItem(v),
		hoverableMessageItem: newHoverableMessageItem(v),
		sty:                  sty,
		id:                   "toolgroup-" + first.ID(),
		tools:                []ToolMessageItem{first},
		// The sub-cursor starts on the group row. Without this the
		// zero value reads as "on the first child", which the render
		// path only got away with because it also checks focus.
		selectedChild: -1,
	}
	return g
}

// ID implements [Identifiable].
func (g *ToolGroupMessageItem) ID() string { return g.id }

// SetSelected implements [list.SelectionAware], clearing the sub-cursor
// when the selection moves off the group, so a later arrival starts on
// the group row.
func (g *ToolGroupMessageItem) SetSelected(selected bool) {
	if !selected && g.selectedChild != -1 {
		g.selectedChild = -1
		g.invalidate()
	}
}

// ExpandedLevel reports whether the group shows its one-liner level.
func (g *ToolGroupMessageItem) ExpandedLevel() bool { return g.expanded }

// showsChildRows reports whether the group renders one row per call:
// the one-liner level open on a multi-call run. A singleton never
// does; its only line is the call itself.
func (g *ToolGroupMessageItem) showsChildRows() bool {
	return g.expanded && len(g.tools) > 1
}

// FullyRenderedChildren counts the calls currently showing their full
// view, so callers can tell whether a level change shrank the render.
func (g *ToolGroupMessageItem) FullyRenderedChildren() int {
	n := 0
	for _, t := range g.tools {
		if ShowsFullView(t) {
			n++
		}
	}
	return n
}

// SelectedChild returns the sub-cursor's child index, or -1 when the
// cursor is on the group row.
func (g *ToolGroupMessageItem) SelectedChild() int { return g.selectedChild }

// SelectChildNext advances the sub-cursor one line down, descending
// from the group row into the children. Reports whether the cursor
// moved (the caller otherwise falls through to list navigation).
func (g *ToolGroupMessageItem) SelectChildNext() bool {
	if !g.expanded || g.selectedChild >= len(g.tools)-1 {
		return false
	}
	g.selectedChild++
	g.invalidate()
	return true
}

// SelectChildPrev moves the sub-cursor one line up. At the first child
// it parks the cursor back on the group row rather than leaving the
// group; a second up then leaves via list navigation.
func (g *ToolGroupMessageItem) SelectChildPrev() bool {
	if !g.expanded || g.selectedChild == -1 {
		return false
	}
	g.selectedChild--
	g.invalidate()
	return true
}

// SelectChildFromBelow places the sub-cursor for a selection arriving
// from the item below: on the bottommost child while the one-liner
// level is open. A collapsed group, or a singleton whose only line is
// the call itself, keeps the cursor on the group row.
func (g *ToolGroupMessageItem) SelectChildFromBelow() {
	child := -1
	if g.showsChildRows() {
		child = len(g.tools) - 1
	}
	if g.selectedChild != child {
		g.selectedChild = child
		g.invalidate()
	}
}

// SelectedLineRange implements [list.SubSelectable]: the inclusive
// line range of the selection within the group's rendered output at
// the given width — the sub-cursor's child while it sits on one, the
// group row itself while the one-liner level is open. ok is false
// when the group renders as a single row (collapsed, or a singleton
// whose only line is the call), where item-level visibility already
// says it all.
func (g *ToolGroupMessageItem) SelectedLineRange(width int) (start, end int, ok bool) {
	if !g.showsChildRows() {
		return 0, 0, false
	}
	if g.selectedChild < 0 {
		return 0, 0, true
	}
	_, start, end = g.renderLines(g.renderKey(width))
	return start, end, start >= 0
}

// ToggleSelectedChild expands or collapses the sub-cursor's child
// between its one-liner and full render. Reports whether a child was
// selected.
func (g *ToolGroupMessageItem) ToggleSelectedChild() bool {
	if g.selectedChild < 0 || g.selectedChild >= len(g.tools) {
		return false
	}
	g.tools[g.selectedChild].ToggleExpanded()
	g.invalidate()
	return true
}

// AddTool adds a tool call to the group.
func (g *ToolGroupMessageItem) AddTool(tool ToolMessageItem) {
	g.tools = append(g.tools, tool)
	g.childGen = append(g.childGen, 0)
	g.childSeen = append(g.childSeen, tool.Version())
	g.invalidate()
}

// SetCompact implements [Compactable]: the mode belongs to the calls, so
// the group forwards it to every child. A run folded together after the
// install path set the mode keeps it, because the group it joined
// carries no mode of its own to fall out of step with.
func (g *ToolGroupMessageItem) SetCompact(compact bool) {
	for _, t := range g.tools {
		if c, ok := t.(Compactable); ok {
			c.SetCompact(compact)
		}
	}
}

// IsCompact reports whether every call in the group renders compact.
func (g *ToolGroupMessageItem) IsCompact() bool {
	for _, t := range g.tools {
		if c, ok := t.(Compactable); !ok || !c.IsCompact() {
			return false
		}
	}
	return len(g.tools) > 0
}

// clearCache implements [cacheClearable]: the group's render, its
// children's memoized lines and the children's own renders all carry the
// styles they were drawn with.
func (g *ToolGroupMessageItem) clearCache() {
	g.render = groupRenderCache{}
	g.childCache = nil
	g.summaryOK = false
	for _, t := range g.tools {
		if cc, ok := t.(cacheClearable); ok {
			cc.clearCache()
		}
	}
}

// SetImageStore implements [ImageHolder] by forwarding to the calls. The
// group's own version moves when a call draws an image, since the list
// does not see a child's.
func (g *ToolGroupMessageItem) SetImageStore(store *common.ImageStore) {
	for _, t := range g.tools {
		if h, ok := t.(ImageHolder); ok {
			h.SetImageStore(store)
		}
	}
	if len(g.InlineImages()) > 0 {
		g.invalidate()
	}
}

// InlineImages implements [ImageHolder]: the calls' images in run order.
func (g *ToolGroupMessageItem) InlineImages() []common.InlineImage {
	var imgs []common.InlineImage
	for _, t := range g.tools {
		if h, ok := t.(ImageHolder); ok {
			imgs = append(imgs, h.InlineImages()...)
		}
	}
	return imgs
}

// PendingImages implements [ImageHolder].
func (g *ToolGroupMessageItem) PendingImages() []*common.ImageSource {
	var sources []*common.ImageSource
	for _, t := range g.tools {
		if h, ok := t.(ImageHolder); ok {
			sources = append(sources, h.PendingImages()...)
		}
	}
	return sources
}

// ResolveImage implements [ImageHolder] through the call the image is
// of.
func (g *ToolGroupMessageItem) ResolveImage(msg common.ImageDecodedMsg) bool {
	for _, t := range g.tools {
		if h, ok := t.(ImageHolder); ok && h.ResolveImage(msg) {
			g.invalidate()
			return true
		}
	}
	return false
}

// ImageAt implements [ImageTarget] through the call whose lines hold the
// line.
func (g *ToolGroupMessageItem) ImageAt(line int) (common.InlineImage, bool) {
	if len(g.tools) == 1 {
		if !g.expanded {
			return common.InlineImage{}, false
		}
		return imageAt(g.tools[0], line)
	}
	child := g.childAtLine(line)
	if child < 0 {
		return common.InlineImage{}, false
	}
	return imageAt(g.tools[child], line-g.childLines[child].start)
}

// SelectedImage implements [ImageTarget] through the call under the
// sub-cursor, or a singleton's only call.
func (g *ToolGroupMessageItem) SelectedImage() (common.InlineImage, bool) {
	child := g.selectedChild
	if len(g.tools) == 1 {
		child = 0
	}
	if child < 0 || child >= len(g.tools) {
		return common.InlineImage{}, false
	}
	target, ok := g.tools[child].(ImageTarget)
	if !ok {
		return common.InlineImage{}, false
	}
	return target.SelectedImage()
}

func imageAt(t ToolMessageItem, line int) (common.InlineImage, bool) {
	target, ok := t.(ImageTarget)
	if !ok {
		return common.InlineImage{}, false
	}
	return target.ImageAt(line)
}

// ChildTool returns the child tool call with the given ID, or nil.
func (g *ToolGroupMessageItem) ChildTool(id string) ToolMessageItem {
	for _, t := range g.tools {
		if t.ID() == id {
			return t
		}
	}
	return nil
}

// ToolChildren returns the group's tool calls.
func (g *ToolGroupMessageItem) ToolChildren() []ToolMessageItem {
	return g.tools
}

// Spinning implements [Animatable]: the group animates while any of its
// calls is still in flight.
func (g *ToolGroupMessageItem) Spinning() bool {
	for _, t := range g.tools {
		if a, ok := t.(Animatable); ok && a.Spinning() {
			return true
		}
	}
	return false
}

// Advance implements [Animatable]. Advances every spinning child in
// one frame, bumping the group's list-cache version: children are not
// list entries, so the list only sees this version.
//
// The children's version bumps are absorbed into childSeen: they are
// the animation, not content, so they must not invalidate the collapsed
// render memo. A change that arrived since the last frame is counted
// before advancing, which keeps a result delivered mid-spin visible.
func (g *ToolGroupMessageItem) Advance() bool {
	if !g.Spinning() {
		return false
	}
	g.syncChildren()
	changed := false
	for i, t := range g.tools {
		s, ok := t.(Animatable)
		if !ok || !s.Spinning() || !s.Advance() {
			continue
		}
		changed = true
		g.childSeen[i] = t.Version()
	}
	if changed {
		g.Bump()
	}
	return changed
}

// Finished implements [list.Item]. The group stays unfrozen while any
// call can still settle.
func (g *ToolGroupMessageItem) Finished() bool {
	for _, t := range g.tools {
		if !t.Finished() {
			return false
		}
	}
	return true
}

// ToggleExpanded implements [Expandable] for the space key and mouse:
// on the group row it toggles between collapsed and the one-liner
// level; per-call expansion is driven by ToggleSelectedChild.
func (g *ToolGroupMessageItem) ToggleExpanded() bool {
	if g.expanded {
		g.collapse()
	} else {
		g.open()
	}
	return g.expanded
}

// ExpansionLevel implements [Expandable]: 1 while the group shows its
// one-liner level. Each call carries its own level.
func (g *ToolGroupMessageItem) ExpansionLevel() uint8 {
	return expansionLevel(g.expanded)
}

// SetExpansionLevel implements [Expandable]. It sets the group's own
// level only: its calls are items with levels of their own, which a
// restore sets by their own IDs, so the group must not second-guess
// them here. The space and escape keys, which do move the calls with
// the group, go through open and collapse.
func (g *ToolGroupMessageItem) SetExpansionLevel(level uint8) {
	if !applyExpansionLevel(&g.expanded, level) {
		return
	}
	if !g.expanded {
		g.selectedChild = -1
	}
	g.invalidate()
}

// SetSelectedChild places the sub-cursor on the given call, or on the
// group row for -1. It only lands where the cursor could have walked
// to: a call of an expanded multi-call group.
func (g *ToolGroupMessageItem) SetSelectedChild(child int) {
	if child < -1 || child >= len(g.tools) || child >= 0 && !g.showsChildRows() {
		return
	}
	if child != g.selectedChild {
		g.selectedChild = child
		g.invalidate()
	}
}

// open opens the one-liner level. A singleton is its own one-liner, so
// opening it goes straight to the call's full view.
func (g *ToolGroupMessageItem) open() {
	g.SetExpansionLevel(1)
	if len(g.tools) == 1 {
		g.tools[0].SetExpansionLevel(1)
	}
	g.invalidate()
}

// ExpandAndDescend opens the one-liner level and drops the sub-cursor
// onto the first call. Called from the group row.
func (g *ToolGroupMessageItem) ExpandAndDescend() {
	if !g.expanded {
		g.open()
	}
	if len(g.tools) > 1 {
		g.selectedChild = 0
	}
	g.invalidate()
}

// DigIn implements the enter key from anywhere inside the group: with
// the sub-cursor already on a call line it opens that call's full view
// (the cursor stays put); from the group row it expands and descends.
func (g *ToolGroupMessageItem) DigIn() {
	if g.selectedChild >= 0 && g.selectedChild < len(g.tools) {
		g.tools[g.selectedChild].SetExpansionLevel(1)
		g.invalidate()
		return
	}
	g.ExpandAndDescend()
}

// Ascend implements the escape key: with the sub-cursor on a call
// showing its full view, that call collapses and the cursor stays put
// (so escape can walk the remaining expanded calls one by one); any
// other escape on an expanded group collapses the group outright.
// Reports whether a level was consumed.
func (g *ToolGroupMessageItem) Ascend() bool {
	switch {
	case g.selectedChild >= 0 && g.selectedChild < len(g.tools) && ShowsFullView(g.tools[g.selectedChild]):
		g.tools[g.selectedChild].SetExpansionLevel(0)
	case g.expanded:
		g.collapse()
	default:
		return false
	}
	g.invalidate()
	return true
}

// collapse closes the group and resets every per-call expansion.
func (g *ToolGroupMessageItem) collapse() {
	g.SetExpansionLevel(0)
	for _, t := range g.tools {
		if ShowsFullView(t) {
			t.SetExpansionLevel(0)
		}
	}
	g.invalidate()
}

// ShowsFullView reports whether a tool call renders its full view
// rather than its one-liner: expanded and not in compact mode. The
// compact axis is the background task strip's rest state for its
// nested calls; transcript calls never carry it.
func ShowsFullView(t ToolMessageItem) bool {
	if c, ok := t.(Compactable); ok && c.IsCompact() {
		return false
	}
	return t.ExpansionLevel() != 0
}

// childAtLine reports the child whose rendered lines cover line y, or
// -1 when the line belongs to the group header or to no child at all.
func (g *ToolGroupMessageItem) childAtLine(y int) int {
	for i, r := range g.childLines {
		if y >= r.start && y <= r.end {
			return i
		}
	}
	return -1
}

// HandleMouseClick implements [MouseClickable]: a left click on a call
// line parks the sub-cursor on that call so the click toggles it, the
// way a click on the bare call did before calls were folded into a run.
// Any other left click falls back to the run's own toggle.
func (g *ToolGroupMessageItem) HandleMouseClick(btn ansi.MouseButton, x, y int) bool {
	if btn != ansi.MouseLeft {
		return false
	}
	if child := g.childAtLine(y); child >= 0 {
		g.SetSelectedChild(child)
	}
	return true
}

// HandleKeyEvent implements [KeyEventHandler]: the copy binding copies
// the sub-cursor's child, or the whole run when the cursor is on the
// group row. See [ToolGroupMessageItem.formatGroupForCopy].
func (g *ToolGroupMessageItem) HandleKeyEvent(msg tea.KeyMsg, keys ItemKeymap) (bool, tea.Cmd) {
	if keys.MatchesCopy(msg) {
		return true, common.CopyToClipboard(g.formatGroupForCopy(), copyToastMessage)
	}
	return false, nil
}

// RawRender implements [MessageItem].
func (g *ToolGroupMessageItem) RawRender(width int) string {
	key := g.renderKey(width)
	lines, _, _ := g.renderLines(key)
	return strings.Join(lines, "\n")
}

// renderKey folds the render's whole input for this width. syncChildren
// first turns any child change since the last frame into a content
// generation, so the key moves on a result but not on a spinner glyph.
// The key carries content only: an expanded run's spinner frames are
// handled by [ToolGroupMessageItem.renderFresh], which re-renders just
// the child whose frame moved.
func (g *ToolGroupMessageItem) renderKey(width int) groupRenderKey {
	g.syncChildren()
	return groupRenderKey{
		width:         width,
		focused:       g.focused,
		hovered:       g.hovered,
		expanded:      g.expanded,
		selectedChild: g.selectedChild,
		children:      foldVersions(g.childGen),
		liveDuration:  g.liveDurationBadge(),
	}
}

// renderFresh reports whether the memoized render's child blocks still
// match the children they were built from. It is the expanded run's
// animation check: content that resets the children fold is already
// caught by the key, so this only has to notice a spinner frame moving
// one child's raw version, which is exactly the child that renders
// again.
func (g *ToolGroupMessageItem) renderFresh(key groupRenderKey) bool {
	if !key.expanded {
		return true
	}
	if len(g.tools) == 1 {
		return g.childCacheAt(0).bodyFresh(g.tools[0].Version(), ToolBodyWidth(key.width, 0), "")
	}
	bodyWidth := ToolBodyWidth(key.width, 1)
	diffWidth := bodyWidth - ansi.StringWidth(toolNestIndentString)
	for i, t := range g.tools {
		c := g.childCacheAt(i)
		if ShowsFullView(t) {
			if !c.bodyFresh(t.Version(), bodyWidth, toolNestIndentString) {
				return false
			}
			continue
		}
		if !c.oneLinerFresh(t.Version(), bodyWidth, key.focused && i == key.selectedChild) {
			return false
		}
		if !c.diffFresh(t.Version(), diffWidth) {
			return false
		}
	}
	return true
}

// syncChildren records a content generation for every child whose
// version moved for a reason other than the spinner. Advance absorbs
// its own animation bumps, so a difference here is a child change.
func (g *ToolGroupMessageItem) syncChildren() {
	for len(g.childGen) < len(g.tools) {
		g.childGen = append(g.childGen, 0)
		g.childSeen = append(g.childSeen, g.tools[len(g.childGen)-1].Version())
	}
	for i, t := range g.tools {
		if v := t.Version(); g.childSeen[i] != v {
			g.childGen[i]++
			g.childSeen[i] = v
		}
	}
}

// foldVersions is the FNV-1a fold of a version slice.
func foldVersions(vs []uint64) uint64 {
	const (
		offset64 = 14695981039346656037
		prime64  = 1099511628211
	)
	h := uint64(offset64)
	for _, v := range vs {
		h ^= v
		h *= prime64
	}
	return h
}

// renderLines builds the group's output lines and reports the inclusive
// line range occupied by the sub-cursor's child (-1s when the cursor
// sits on the group row), so Render can recolor that child's focus
// bar. Children live at the nesting level ToolBodyWidth defines: one
// indent column inside the group's bar, whether their one-liner or
// their full view.
func (g *ToolGroupMessageItem) renderLines(key groupRenderKey) (lines []string, selStart, selEnd int) {
	g.ensureSummary(key.children)
	selStart, selEnd = -1, -1
	g.childLines = g.childLines[:0]

	// A singleton renders as the call itself: the one-liner collapsed,
	// the full view at the chrome of a top-level call expanded - the
	// group's bar is that call's bar. A "Ran (1 tool calls)" header
	// says nothing the one-liner does not, and focus on the group is
	// selection of the call.
	if len(g.tools) == 1 {
		if key.expanded {
			return append([]string(nil), g.childFullLines(0, g.tools[0], ToolBodyWidth(key.width, 0), "")...), -1, -1
		}
		bodyWidth := ToolBodyWidth(key.width, 0)
		lines := []string{g.childOneLiner(0, g.tools[0], bodyWidth, key.focused)}
		return lines, -1, -1
	}

	lines = append(lines, g.header(ToolBodyWidth(key.width, 0), key.focused && key.selectedChild < 0, key.liveDuration))

	if key.expanded {
		// Children live one indent column inside the group's bar.
		bodyWidth := ToolBodyWidth(key.width, 1)
		diffWidth := bodyWidth - ansi.StringWidth(toolNestIndentString)
		for i, t := range g.tools {
			start := len(lines)
			lines = append(lines, g.nestedToolLines(i, t, bodyWidth, key.focused && i == key.selectedChild)...)
			if !ShowsFullView(t) {
				lines = append(lines, g.childDiffLines(i, t, diffWidth)...)
			}
			g.childLines = append(g.childLines, childLineRange{start: start, end: len(lines) - 1})
			if i == key.selectedChild {
				selStart, selEnd = start, len(lines)-1
			}
		}
		return lines, selStart, selEnd
	}

	// Collapsed the header is the whole story: the run's files and
	// diff stat ride in it, and the calls' patches wait for an
	// expansion so a six-file refactor stays one line.
	return lines, -1, -1
}

// nestedToolLines renders one child inside an expanded group, with the
// group's nested indent: its full view, or its memoized one-liner.
func (g *ToolGroupMessageItem) nestedToolLines(i int, t ToolMessageItem, bodyWidth int, selected bool) []string {
	if !ShowsFullView(t) {
		return []string{toolNestIndentString + g.childOneLiner(i, t, bodyWidth, selected)}
	}
	return g.childFullLines(i, t, bodyWidth, toolNestIndentString)
}

// childFullLines memoizes a child's full view split into lines and
// prefixed with indent, by the child's version and body width, so an
// expanded run re-splits only the child whose frame moved.
func (g *ToolGroupMessageItem) childFullLines(i int, t ToolMessageItem, bodyWidth int, indent string) []string {
	c := g.childCacheAt(i)
	if c.bodyFresh(t.Version(), bodyWidth, indent) {
		return c.body
	}
	var lines []string
	for ln := range strings.SplitSeq(t.BodyRender(bodyWidth), "\n") {
		lines = append(lines, indent+ln)
	}
	c.body = lines
	c.bodyVersion = t.Version()
	c.bodyWidth = bodyWidth
	c.bodyIndent = indent
	c.bodyOK = true
	return lines
}

// childOneLiner memoizes a child's one-liner by its version and width.
func (g *ToolGroupMessageItem) childOneLiner(i int, t ToolMessageItem, width int, selected bool) string {
	c := g.childCacheAt(i)
	if c.oneLinerFresh(t.Version(), width, selected) {
		return c.oneLiner
	}
	c.oneLiner = ToolOneLiner(g.sty, t, width, selected)
	c.oneLinerVersion = t.Version()
	c.oneLinerWidth = width
	c.oneLinerSelect = selected
	c.oneLinerOK = true
	return c.oneLiner
}

// childDiffLines memoizes a child's compact diff by its version and
// width, every line prefixed with the group's nested indent.
func (g *ToolGroupMessageItem) childDiffLines(i int, t ToolMessageItem, width int) []string {
	c := g.childCacheAt(i)
	if c.diffFresh(t.Version(), width) {
		return c.diff
	}
	diff := toolChangeDiff(g.sty, t, width)
	var lines []string
	for ln := range strings.SplitSeq(diff, "\n") {
		if diff == "" {
			break
		}
		lines = append(lines, toolNestIndentString+ln)
	}
	c.diff = lines
	c.diffVersion = t.Version()
	c.diffWidth = width
	c.diffOK = true
	return lines
}

// childCacheAt returns child i's render cache, growing the slice to
// match a run that gained a call.
func (g *ToolGroupMessageItem) childCacheAt(i int) *childRenderCache {
	for len(g.childCache) <= i {
		g.childCache = append(g.childCache, childRenderCache{})
	}
	return &g.childCache[i]
}

// Render renders the group with the shared per-line focus prefix. The
// sub-cursor's child gets the same bar in a brighter color instead of a
// text marker, so its lines stay aligned with its siblings'.
func (g *ToolGroupMessageItem) Render(width int) string {
	key := g.renderKey(width)
	if g.render.ok && g.render.key == key && g.renderFresh(key) {
		return g.render.out
	}

	prefix := g.sty.Messages.ToolCallBlurred.Render()
	selectedPrefix := prefix
	if key.focused {
		selectedPrefix = g.sty.Messages.ToolCallFocused.Render()
		// The bar marks one thing at a time. With the sub-cursor down
		// on a child, only that child carries it, in the same color the
		// outermost selection uses; the rest of the group goes bare
		// rather than keeping a second bar in a second color.
		if key.selectedChild < 0 {
			prefix = selectedPrefix
		}
	} else if key.hovered {
		// Hovering a collapsed or expanded group marks every one of its
		// lines, unlike the sub-cursor's child-only bar: the whole run is
		// the click target.
		prefix = g.sty.Messages.ToolCallHovered.Render()
	}
	lines, selStart, selEnd := g.renderLines(key)
	for i, ln := range lines {
		p := prefix
		if i >= selStart && i <= selEnd {
			p = selectedPrefix
		}
		lines[i] = p + ln
	}
	out := strings.Join(lines, "\n")
	g.render = groupRenderCache{key: key, out: out, ok: true}
	return out
}

// runOutcome is how a run went, as the group header and verb color read
// it.
type runOutcome struct {
	running   bool
	cancelled bool
	failed    int
	succeeded int
	// settled counts every call that is no longer running, for the
	// running header's "settled/total" progress.
	settled int
}

// runSummary is the whole run as text and numbers: the outcome that
// picks the verb color, the kinds of call, how many files it touched
// and by how much, and how long it took. One summariser owns them so
// the collapsed header and the render memo cannot count differently.
type runSummary struct {
	outcome      runOutcome
	activeName   string
	activeDetail string
	kinds        []string
	files        int
	additions    int
	removals     int
	duration     time.Duration
}

// summarizeRun walks the calls once and returns the run's summary. Its
// maps and slices are the item's scratch fields, cleared and resliced
// rather than reallocated, so a streamed chunk that forces a recount
// does not allocate just to count.
func (g *ToolGroupMessageItem) summarizeRun() runSummary {
	marks := g.sty.Display.Marks()
	var out runSummary
	counts := g.summaryCounts
	if counts == nil {
		counts = make(map[string]int, len(g.tools))
		g.summaryCounts = counts
	} else {
		clear(counts)
	}
	failed := g.summaryFailed
	if failed == nil {
		failed = make(map[string]int, len(g.tools))
		g.summaryFailed = failed
	} else {
		clear(failed)
	}
	order := g.summaryOrder[:0]
	files := g.summaryFiles
	if files == nil {
		files = make(map[string]struct{}, len(g.tools))
		g.summaryFiles = files
	} else {
		clear(files)
	}
	var total time.Duration
	durationsKnown := true
	activeFound := false
	for _, t := range g.tools {
		status := t.EffectiveStatus()
		switch status {
		case ToolStatusRunning:
			out.outcome.running = true
		case ToolStatusError:
			out.outcome.failed++
			out.outcome.settled++
		case ToolStatusCanceled:
			out.outcome.cancelled = true
			out.outcome.settled++
		case ToolStatusSuccess:
			out.outcome.succeeded++
			out.outcome.settled++
		}

		name := t.DisplayName()
		if status == ToolStatusRunning && !activeFound {
			activeFound = true
			out.activeName = name
			out.activeDetail = ToolCallSummary(t.ToolCall(), t.WorkingDir())
		}
		if _, seen := counts[name]; !seen {
			order = append(order, name)
		}
		counts[name]++
		if status == ToolStatusError {
			failed[name]++
		}

		if added, removed, file, ok := toolChangeStat(t); ok {
			out.additions += added
			out.removals += removed
			if file != "" {
				files[file] = struct{}{}
			}
		}

		// The run's duration is known while every call has a start
		// time; a restored call makes it unknown so a partial sum is
		// never shown. The running header refreshes the live sum per
		// render (see liveDurationBadge).
		if t.StartedAt().IsZero() {
			durationsKnown = false
		} else {
			total += t.Elapsed()
		}
	}
	if durationsKnown {
		out.duration = total
	}
	out.files = len(files)

	out.kinds = g.summaryKinds[:0]
	for _, name := range order {
		part := name
		if n := counts[name]; n > 1 {
			part = fmt.Sprintf("%s %s%d", name, marks.Times, n)
		}
		if failed[name] > 0 {
			part += " " + g.sty.Tool.NameError.Render(marks.Failure)
		}
		out.kinds = append(out.kinds, part)
	}
	g.summaryOrder = order
	g.summaryKinds = out.kinds
	return out
}

// ensureSummary rebuilds the cached run summary when a child's content
// changed, reusing it across width changes and spinner frames.
func (g *ToolGroupMessageItem) ensureSummary(children uint64) {
	if g.summaryOK && g.summaryKey == children {
		return
	}
	g.summary = g.summarizeRun()
	g.summaryKey = children
	g.summaryOK = true
}

// header renders the run's collapsed line: the verb, progress, the
// active step while running or the call count once settled, and as much
// of the run's story as the width allows - failures, kinds of call,
// files and diff stat, and how long it took.
func (g *ToolGroupMessageItem) header(width int, selected bool, liveDuration string) string {
	out := g.summary
	marks := g.sty.Display.Marks()
	// The verb color alone says how the run went: pending while live,
	// normal once settled, error when it did not survive. While the
	// cursor sits on the group row the verb says it in color; once it
	// descends to a call the grey returns and the selected call's own
	// name takes the color instead.
	verb := GroupVerbStyle(g.sty, out.outcome.running, out.outcome.cancelled, out.outcome.failed, out.outcome.succeeded, selected).
		Render(g.groupVerb())

	// A single call never reaches here, so the count is always plural.
	// The failure count rides with it: it is the one detail the header
	// must never drop. "calls" rather than "tool calls": the row is a
	// tool run already, and the saved columns let the kinds fit on
	// narrower terminals.
	var (
		text       string
		details    []headerDetail
		activeStep = -1
	)
	if out.outcome.running {
		// While calls run the header also names the active step and the
		// run's progress, and its elapsed badge ticks as the call runs.
		text = fmt.Sprintf("%d/%d calls", out.outcome.settled, len(g.tools))
		if out.outcome.failed > 0 {
			text += fmt.Sprintf(", %d failed", out.outcome.failed)
		}
		if step := g.activeStepDetail(selected); step.text != "" {
			activeStep = len(details)
			details = append(details, step)
		}
		details = append(details, g.changeDetails(out)...)
		if liveDuration != "" {
			details = append(details, headerDetail{text: liveDuration})
		}
	} else {
		text = fmt.Sprintf("%d calls", len(g.tools))
		if out.outcome.failed > 0 {
			text += fmt.Sprintf(", %d failed", out.outcome.failed)
		}
		details = g.runDetails()
	}

	// Drop the least important clause first as the width shrinks: the
	// file count, then the diff stat, then the duration, and only then
	// the kinds. The count, failure count, active step and live
	// duration are never dropped; only the active step is truncated.
	budget := width - lipgloss.Width(verb) - len(" ()")
	for ansi.StringWidth(joinDetails(text, details, marks.Separator)) > budget {
		drop := -1
		for i, d := range details {
			if d.drop == 0 {
				continue
			}
			if drop == -1 || d.drop < details[drop].drop {
				drop = i
			}
		}
		if drop == -1 {
			break
		}
		details = slices.Delete(details, drop, drop+1)
	}
	if activeStep >= 0 && ansi.StringWidth(joinDetails(text, details, marks.Separator)) > budget {
		inner := joinDetails(text, details, marks.Separator)
		excess := ansi.StringWidth(inner) - budget
		stepWidth := ansi.StringWidth(details[activeStep].text)
		details[activeStep].text = ansi.Truncate(details[activeStep].text, max(stepWidth-excess, 0), marks.Truncation)
	}
	return ansi.Truncate(verb+" "+g.sty.Tool.Body.Render("("+joinDetails(text, details, marks.Separator)+")"), max(width, 1), marks.Truncation)
}

// activeStepDetail renders the running header's active-step clause: the
// first running call's name in the pending color and its argument
// summary in the body style. Its drop is zero so it is never dropped;
// the header truncates its text when nothing else is left to cut.
func (g *ToolGroupMessageItem) activeStepDetail(selected bool) headerDetail {
	out := g.summary
	step := toolNameStyle(g.sty, ToolStatusRunning, false, selected).Render(out.activeName)
	if out.activeDetail != "" {
		step += " " + g.sty.Tool.Body.Render(out.activeDetail)
	}
	return headerDetail{text: step}
}

// liveDurationBadge formats the run's elapsed time while calls are in
// flight, or "" once settled or when any call's start time is unknown.
// It is recomputed on each render so the badge ticks with the calls.
func (g *ToolGroupMessageItem) liveDurationBadge() string {
	if !g.Spinning() {
		return ""
	}
	elapsed, ok := g.liveDuration()
	if !ok {
		return ""
	}
	return ToolDurationBadge(elapsed)
}

// liveDuration sums every call's elapsed time, reporting false when a
// call's start time is unknown (a restored item).
func (g *ToolGroupMessageItem) liveDuration() (time.Duration, bool) {
	var total time.Duration
	for _, t := range g.tools {
		if t.StartedAt().IsZero() {
			return 0, false
		}
		total += t.Elapsed()
	}
	return total, true
}

// Drop priorities for the header's optional clauses. Lower goes first.
const (
	dropFiles = iota + 1
	dropDiffStat
	dropDuration
	dropKinds
)

// headerDetail is one clause of the collapsed header beyond the call
// count; drop is when it is sacrificed to the width.
type headerDetail struct {
	text string
	kind bool
	drop int
}

// joinDetails appends the run's clauses to text, kinds separated by
// commas and every other clause by a middot.
func joinDetails(text string, details []headerDetail, separator string) string {
	prevKind := false
	for _, d := range details {
		sep := " " + separator + " "
		if d.kind && prevKind {
			sep = ", "
		}
		text += sep + d.text
		prevKind = d.kind
	}
	return text
}

// runDetails lists what the settled collapsed header can say beyond the
// count, in the order it says them.
func (g *ToolGroupMessageItem) runDetails() []headerDetail {
	out := g.summary
	details := g.changeDetails(out)
	if badge := ToolDurationBadge(out.duration); badge != "" {
		details = append(details, headerDetail{text: badge, drop: dropDuration})
	}
	return details
}

// changeDetails lists the run's shape clauses - kinds, files and diff
// stat - in the order the collapsed header says them.
func (g *ToolGroupMessageItem) changeDetails(out runSummary) []headerDetail {
	var details []headerDetail
	for _, kind := range out.kinds {
		details = append(details, headerDetail{text: kind, kind: true, drop: dropKinds})
	}
	if out.files > 0 {
		details = append(details, headerDetail{text: common.Plural(out.files, "file"), drop: dropFiles})
	}
	if stat := styleDiffStat(g.sty, out.additions, out.removals); stat != "" {
		details = append(details, headerDetail{text: stat, drop: dropDiffStat})
	}
	return details
}

// groupVerb names the run in the collapsed header and the copy header:
// "Running" while any call is still in flight, "Ran" once it has
// settled.
func (g *ToolGroupMessageItem) groupVerb() string {
	if g.Spinning() {
		return "Running"
	}
	return "Ran"
}

// GroupVerbStyle picks the style for a collapsed group's verb
// from the run's outcome: pending while in flight, error when every
// call failed, partial when some did, cancelled when nothing else
// happened, normal otherwise. A selected group row carries the status
// color; an unselected one stays in the understated grey. Shared with
// the background tasks strip, whose Agent rows use the same treatment.
func GroupVerbStyle(sty *styles.Styles, running, cancelled bool, failed, succeeded int, selected bool) lipgloss.Style {
	var style lipgloss.Style
	switch {
	case cancelled && failed == 0:
		return sty.Tool.NameCancelled
	case failed > 0 && succeeded == 0:
		return sty.Tool.NameError
	case failed > 0:
		return sty.Tool.NamePartial
	case selected:
		style = sty.Tool.NameNormalSelected
	default:
		style = sty.Tool.NameNormal
	}
	if running {
		if selected {
			return sty.Tool.NamePendingSelected
		}
		return sty.Tool.NamePending
	}
	return style
}

// ToolOneLiner renders one tool call as a single line: an error or
// canceled call's status glyph, the tool name, colored by status when
// selected and understated grey otherwise, an argument summary, a diff
// stat when the call changed a file, and the settled call's duration at
// the right edge. A running call uses the running color and carries no
// duration, matching the call's full render, which carries no spinner
// either. The line is truncated to width. Shared by the transcript's
// expanded groups and the background task strip's nested lines.
func ToolOneLiner(sty *styles.Styles, t ToolMessageItem, width int, selected bool) string {
	marks := sty.Display.Marks()
	status := t.EffectiveStatus()
	nameStyle := toolNameStyle(sty, status, false, selected)
	line := nameStyle.Render(t.DisplayName())
	// A failed or canceled call says so with a glyph as well as color,
	// so the one line that needs attention is legible without it.
	if glyph := statusGlyph(marks, status); glyph != "" {
		line = nameStyle.Render(glyph) + " " + line
	}
	if summary := ToolCallSummary(t.ToolCall(), t.WorkingDir()); summary != "" {
		line += " " + sty.Tool.Body.Render(summary)
	}
	if stat := toolDiffStat(sty, t); stat != "" {
		line += " " + stat
	}
	if elapsed := t.Elapsed(); elapsed > 0 && status != ToolStatusRunning {
		if badge := ToolDurationBadge(elapsed); badge != "" {
			return rightAlignSuffix(line, sty.Tool.StateWaiting.Render(badge), width, marks.Truncation)
		}
	}
	return ansi.Truncate(line, max(width, 1), marks.Truncation)
}

// statusGlyph is the one-liner mark for a status that color alone would
// have to carry, or empty for the ordinary ones.
func statusGlyph(marks styles.Icons, status ToolStatus) string {
	switch status {
	case ToolStatusError:
		return marks.Failure
	case ToolStatusCanceled:
		return marks.Cancelled
	default:
		return ""
	}
}

// rightAlignSuffix puts suffix at the line's right edge, reserving its
// width by truncating the line rather than dropping the suffix: a long
// argument summary is worth a cut, not the loss of the duration. The
// suffix is dropped only when what would remain of the line is too
// short to say anything.
func rightAlignSuffix(line, suffix string, width int, truncation string) string {
	width = max(width, 1)
	const (
		minGap  = 2
		minLine = 20
	)
	room := width - lipgloss.Width(suffix) - minGap
	if room < minLine {
		return ansi.Truncate(line, width, truncation)
	}
	line = ansi.Truncate(line, room, truncation)
	gap := width - lipgloss.Width(line) - lipgloss.Width(suffix)
	return line + strings.Repeat(" ", gap) + suffix
}

// toolChangeStat reads the addition/removal counts a call recorded for
// the file it changed, reporting false for any other call. The counts
// and path ride in the result metadata and input the tool already keeps.
func toolChangeStat(t ToolMessageItem) (added, removed int, file string, ok bool) {
	result := t.Result()
	if result == nil || result.Metadata == "" || result.IsError || t.EffectiveStatus() != ToolStatusSuccess {
		return 0, 0, "", false
	}
	switch t.ToolCall().Name {
	case tools.EditToolName, tools.WriteToolName:
	default:
		return 0, 0, "", false
	}
	var meta struct {
		Additions int `json:"additions"`
		Removals  int `json:"removals"`
	}
	if err := json.Unmarshal([]byte(result.Metadata), &meta); err != nil {
		return 0, 0, "", false
	}
	if meta.Additions == 0 && meta.Removals == 0 {
		return 0, 0, "", false
	}
	var params struct {
		FilePath string `json:"file_path"`
	}
	_ = json.Unmarshal([]byte(t.ToolCall().Input), &params)
	return meta.Additions, meta.Removals, params.FilePath, true
}

// styleDiffStat renders a diff stat, each half in its own color token.
func styleDiffStat(sty *styles.Styles, added, removed int) string {
	parts := common.DiffStatParts(added, removed)
	for i, part := range parts {
		if strings.HasPrefix(part, "+") {
			parts[i] = sty.Tool.DiffAdded.Render(part)
		} else {
			parts[i] = sty.Tool.DiffRemoved.Render(part)
		}
	}
	return strings.Join(parts, " ")
}

// toolDiffStat renders the "+A -R" change counts of a call that changed
// a file, or "" for any other call. The counts ride in the result
// metadata the tool recorded, the same numbers its own view reports.
func toolDiffStat(sty *styles.Styles, t ToolMessageItem) string {
	added, removed, _, ok := toolChangeStat(t)
	if !ok {
		return ""
	}
	return styleDiffStat(sty, added, removed)
}

// ToolCallSummary extracts a one-line argument summary from a tool call
// for display inside a collapsed group. workingDir is the workspace root
// paths are displayed relative to; empty applies home-shortening only.
// A tool whose summary does not live in a top-level string parameter
// contributes its own, the same text its expanded header shows.
func ToolCallSummary(tc message.ToolCall, workingDir string) string {
	if spec, ok := toolSpecs[tc.Name]; ok && spec.summary != nil {
		return spec.summary(tc.Input)
	}
	var params map[string]any
	if err := json.Unmarshal([]byte(tc.Input), &params); err != nil || len(params) == 0 {
		return ""
	}
	preferred := []string{"command", "file_path", "path", "pattern", "url", "query", "symbol", "name"}
	for _, key := range preferred {
		if v, ok := params[key].(string); ok && strings.TrimSpace(v) != "" {
			return summaryValue(workingDir, key, v)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(params)) {
		if s, ok := params[key].(string); ok && strings.TrimSpace(s) != "" {
			return summaryValue(workingDir, key, s)
		}
	}
	return ""
}

// summaryValue flattens one argument to a display line, shortening file
// paths the way the call's own header does so the two agree.
func summaryValue(workingDir, key, value string) string {
	value = FirstLine(value)
	if key == "file_path" || key == "path" {
		return common.ShortPath(workingDir, value)
	}
	return value
}

// FirstLine returns the first line of s, collapsed to one
// space-joined line.
func FirstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.Join(strings.Fields(s), " ")
}
