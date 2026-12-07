package list

import (
	"slices"
	"strings"
)

// List represents a list of items that can be lazily rendered. A list is
// always rendered like a chat conversation where items are stacked vertically
// from top to bottom.
type List struct {
	// Viewport size
	width, height int

	// Items in the list
	items []Item

	// Gap between items (0 or less means no gap)
	gap int

	// show list in reverse order
	reverse bool

	// Focus and selection state
	focused     bool
	selectedIdx int // The current selected index -1 means no selection

	// offsetIdx is the index of the first visible item in the viewport.
	offsetIdx int
	// offsetLine is the number of lines of the item at offsetIdx that are
	// scrolled out of view (above the viewport).
	// It must always be >= 0.
	offsetLine int

	// renderCallbacks is a list of callbacks to apply when rendering items.
	renderCallbacks []func(idx, selectedIdx int, item Item) Item

	// sums holds prefix sums of the rendered item heights: sums[i] is
	// the total height of items[0:i] counting one gap between adjacent
	// items, so sums[len(items)] is TotalHeight and sums[offsetIdx] is
	// the line offset of the viewport top. Entries below sumsFrom are
	// valid; renderItemEntry re-bases the sums whenever a re-render
	// changes an item's height, so a streaming or animating item only
	// invalidates the suffix above it — in a chat, the few items at
	// the bottom — and both sums are O(1) once built. A width change
	// (SetSize) or an item-set change re-bases from zero, since every
	// item can reflow.
	sums     []int
	sumsFrom int

	// cache is the F6 list-level render memo, keyed by item pointer.
	// Each entry stores the rendered content, a pre-split slice of
	// lines (so AtBottom / Render / VisibleItemIndices /
	// findItemAtY all share one render per frame), the height, and
	// the keys that govern invalidation (width and version). The
	// frozen flag mirrors §4.5.1: once a Finished() item is
	// rendered, subsequent draws return the stored output verbatim
	// without calling back into Render.
	cache map[Item]*listCacheEntry

	// freezeSuppressed marks items the list must not freeze on the
	// next render even when their Finished() reports true. This is
	// the §4.5.1 selection-drag escape hatch (option (a)): items
	// inside an active selection range render as live items so that
	// per-line highlight overlays land on the latest content. Cleared
	// on EndSelectionDrag.
	freezeSuppressed map[Item]struct{}

	// generation advances whenever an installed item bumps its version
	// or the item set changes. Installed items report their bumps
	// through the observer set up by install, so ItemsVersion reads
	// this one field instead of walking every item each frame (#206).
	generation uint64

	// unobserved holds installed items whose Version does not come
	// from [Versioned] and so cannot notify on a bump. ItemsVersion
	// still folds them the per-item way, so an item that cannot
	// report its own mutation is correct rather than silently
	// stale. It is empty for every item the UI builds.
	unobserved []Item
}

// listCacheEntry is the per-item entry in the list-level render memo.
type listCacheEntry struct {
	width   int
	version uint64
	frozen  bool
	content string
	lines   []string
	height  int
}

// renderedItem is the legacy view of a cached entry returned by getItem.
// Internal callers that don't need the line slice keep using this
// shape; functions that walk lines (Render) take the slice off the
// cache entry directly.
type renderedItem struct {
	content string
	height  int
}

// NewList creates a new lazy-loaded list.
func NewList(items ...Item) *List {
	l := new(List)
	l.selectedIdx = -1
	l.cache = make(map[Item]*listCacheEntry)
	l.freezeSuppressed = make(map[Item]struct{})
	l.items = items
	l.install(items)
	return l
}

// install makes the list hear every version bump of items it now holds
// and advances the generation so the item set itself reads as a change.
// Every path that puts items into the list goes through here, which is
// what makes a missed observation impossible.
func (l *List) install(items []Item) {
	for _, item := range items {
		if obs, ok := item.(VersionObserver); ok {
			obs.Observe(l.itemChanged)
			l.untrackUnobserved(item)
			continue
		}
		l.trackUnobserved(item)
	}
	l.generation++
}

// itemChanged is the observer installed on every held item. One pointer
// increment per bump is all ItemsVersion needs to stay sound.
func (l *List) itemChanged() {
	l.generation++
}

// trackUnobserved records an installed item that cannot notify on its
// own bumps so ItemsVersion keeps folding it.
func (l *List) trackUnobserved(item Item) {
	if slices.Contains(l.unobserved, item) {
		return
	}
	l.unobserved = append(l.unobserved, item)
}

// untrackUnobserved drops an item from the fallback fold once it can
// notify again (it is reinstalled as a [VersionObserver]) or leaves.
func (l *List) untrackUnobserved(item Item) {
	l.unobserved = slices.DeleteFunc(l.unobserved, func(it Item) bool { return it == item })
}

// uninstall clears the observer from items in previous that the list no
// longer holds, so a removed item neither keeps this list alive nor
// notifies it. An item in both sets keeps the registration install just
// renewed; call install first.
func (l *List) uninstall(previous []Item) {
	if len(previous) == 0 {
		return
	}
	held := make(map[Item]struct{}, len(l.items))
	for _, item := range l.items {
		held[item] = struct{}{}
	}
	for _, item := range previous {
		if _, ok := held[item]; ok {
			continue
		}
		if obs, ok := item.(VersionObserver); ok {
			obs.Observe(nil)
		}
		l.untrackUnobserved(item)
	}
}

// RenderCallback defines a function that can modify an item before it is
// rendered.
type RenderCallback func(idx, selectedIdx int, item Item) Item

// RegisterRenderCallback registers a callback to be called when rendering
// items. This can be used to modify items before they are rendered.
func (l *List) RegisterRenderCallback(cb RenderCallback) {
	l.renderCallbacks = append(l.renderCallbacks, cb)
}

// SetSize sets the size of the list viewport. A width change drops the
// entire render cache because every entry's wrapped output depends on
// width; a height-only change is a no-op for the cache.
func (l *List) SetSize(width, height int) {
	if l.width != width {
		l.invalidateAll()
	}
	l.width = width
	l.height = height
}

// SetGap sets the gap between items. A gap change alters every
// inter-item boundary, so the prefix sums re-base from zero.
func (l *List) SetGap(gap int) {
	if l.gap == gap {
		return
	}
	l.gap = gap
	l.sumsFrom = 0
}

// Gap returns the gap between items.
func (l *List) Gap() int {
	return l.gap
}

// AtBottom returns whether the list is showing the last item at the bottom.
func (l *List) AtBottom() bool {
	if len(l.items) == 0 {
		return true
	}

	// Calculate the height from offsetIdx to the end. The comparison is
	// against the visible height (totalHeight minus the lines of the first
	// item that are scrolled out of view), otherwise a first item taller
	// than the viewport reports "not at bottom" while it is in fact
	// pinned there.
	var totalHeight int
	for idx := l.offsetIdx; idx < len(l.items); idx++ {
		if totalHeight-l.offsetLine > l.height {
			// No need to calculate further, we're already past the viewport height
			return false
		}
		item := l.getItem(idx)
		itemHeight := item.height
		if l.gap > 0 && idx > l.offsetIdx {
			itemHeight += l.gap
		}
		totalHeight += itemHeight
	}

	return totalHeight-l.offsetLine <= l.height
}

// SetReverse shows the list in reverse order.
func (l *List) SetReverse(reverse bool) {
	l.reverse = reverse
}

// Width returns the width of the list viewport.
func (l *List) Width() int {
	return l.width
}

// Height returns the height of the list viewport.
func (l *List) Height() int {
	return l.height
}

// Len returns the number of items in the list.
func (l *List) Len() int {
	return len(l.items)
}

// TotalHeight returns the total height of all items in the list.
// The total is a prefix sum over the per-item render cache (see
// List.sums), built once and maintained incrementally: rendering that
// does not change any item's height makes this a pointer read.
func (l *List) TotalHeight() int {
	l.extendSums(len(l.items))
	if len(l.sums) == 0 {
		return 0
	}
	return l.sums[len(l.items)]
}

// extendSums builds the prefix sums through index to, rendering the
// items the sums have not covered yet. Entries at or above sumsFrom
// are (re)computed from their item's cached render.
func (l *List) extendSums(to int) {
	if to < l.sumsFrom {
		return
	}
	for len(l.sums) < to+1 {
		l.sums = append(l.sums, 0)
	}
	for i := l.sumsFrom; i <= to; i++ {
		l.sums[i] = l.sumAt(i)
	}
	l.sumsFrom = to + 1
}

// sumAt computes sums[i] from the previous prefix and item i-1's
// cached height, matching the way TotalHeight and Offset used to walk:
// one gap between adjacent items, none after the last.
func (l *List) sumAt(i int) int {
	if i == 0 {
		return 0
	}
	total := l.sums[i-1]
	entry := l.renderItemEntry(i - 1)
	if entry == nil {
		return total
	}
	total += entry.height
	if l.gap > 0 && i-1 < len(l.items)-1 {
		total += l.gap
	}
	return total
}

// Prewarm renders items in the range [from, from+batch) into the width
// cache and returns the next index to warm (len(items) when done). It lets
// a caller populate the per-item render cache incrementally across frames
// so a later TotalHeight is instant instead of rendering everything at
// once. Rendering is otherwise identical to what TotalHeight would do.
func (l *List) Prewarm(from, batch int) int {
	if from < 0 {
		from = 0
	}
	end := min(from+batch, len(l.items))
	for idx := from; idx < end; idx++ {
		l.renderItemEntry(idx)
	}
	return end
}

// Overflows reports whether the items' total height exceeds the given
// viewport height. It walks from the bottom and stops as soon as the
// threshold is crossed, so for content taller than the viewport (the
// common case) it renders only a viewport's worth of items rather than
// all of them — much cheaper than TotalHeight when only the boolean is
// needed (e.g. deciding whether a scrollbar is required).
func (l *List) Overflows(height int) bool {
	total := 0
	for idx := range slices.Backward(l.items) {
		total += l.getItem(idx).height
		if l.gap > 0 && idx < len(l.items)-1 {
			total += l.gap
		}
		if total > height {
			return true
		}
	}
	return false
}

// HeightAtMost returns min(TotalHeight, cap) without rendering the whole
// list: it walks from the bottom and stops as soon as the accumulated
// height reaches cap. Content that fits (total <= cap) is summed exactly
// like TotalHeight, so a short list still hugs its content; content taller
// than cap answers cap after rendering only a viewport's worth of items.
// It is the bounded sibling of Overflows, giving the caller a height rather
// than a boolean, for sizing a viewport-capped panel.
func (l *List) HeightAtMost(cap int) int {
	if cap <= 0 {
		return 0
	}
	total := 0
	for idx := range slices.Backward(l.items) {
		total += l.getItem(idx).height
		if l.gap > 0 && idx < len(l.items)-1 {
			total += l.gap
		}
		if total >= cap {
			return cap
		}
	}
	return total
}

// ItemsVersion returns a counter that changes whenever any installed
// item mutates in a way that affects its rendered output, since that is
// exactly the contract [Versioned.Bump] carries.
//
// It is a single field read: every item the list holds announces its
// bumps through [VersionObserver] (see install), so no walk over the
// items is needed (#206). The walk remains only for an item that cannot
// announce, so no mutation is ever missed. Callers that memoize a whole
// rendered frame fold it into their cache key to pick up item mutations
// they do not otherwise know about.
func (l *List) ItemsVersion() uint64 {
	v := l.generation
	for _, item := range l.unobserved {
		v = v*31 + item.Version()
	}
	return v
}

// ScrollPosition returns the index of the first visible item and the line
// offset into it. Unlike Offset it is O(1) and does not render items.
func (l *List) ScrollPosition() (offsetIdx, offsetLine int) {
	return l.offsetIdx, l.offsetLine
}

// Offset returns the current scroll offset in lines from the top.
// The offset is a prefix sum over the items above the viewport (see
// List.sums), so a steady frame answers in O(1) instead of re-walking
// every item above it.
func (l *List) Offset() int {
	if l.offsetIdx < 0 {
		// An empty list reports a negative offset index (SetItems
		// clamps to len-1); there is nothing above the viewport.
		return l.offsetLine
	}
	l.extendSums(l.offsetIdx)
	if len(l.sums) == 0 {
		return l.offsetLine
	}
	return l.sums[l.offsetIdx] + l.offsetLine
}

// lastOffsetItem returns the index and line offsets of the last item that can
// be partially visible in the viewport.
func (l *List) lastOffsetItem() (int, int) {
	var totalHeight int
	var idx int
	for idx = len(l.items) - 1; idx >= 0; idx-- {
		item := l.getItem(idx)
		itemHeight := item.height
		if l.gap > 0 && idx < len(l.items)-1 {
			itemHeight += l.gap
		}
		totalHeight += itemHeight
		if totalHeight > l.height {
			break
		}
	}

	// Calculate line offset within the item
	lineOffset := max(totalHeight-l.height, 0)
	idx = max(idx, 0)

	return idx, lineOffset
}

// getItem renders (if needed) and returns the item at the given index.
// The result is served from the F6 cache when possible — see
// renderItemEntry for the cache-key semantics.
func (l *List) getItem(idx int) renderedItem {
	if idx < 0 || idx >= len(l.items) {
		return renderedItem{}
	}
	entry := l.renderItemEntry(idx)
	if entry == nil {
		return renderedItem{}
	}
	return renderedItem{content: entry.content, height: entry.height}
}

// renderItemEntry returns the cache entry for the given index, populating
// the cache on miss. The result must not be retained past the next
// invalidation (SetSize width change, SetItems, etc.).
//
// Render callbacks always run, even for frozen entries: callbacks
// are how the list discovers per-frame state changes (selection,
// highlight range) and they bump the item's version when those
// changes affect the rendered output. A frozen item whose callback
// run is a no-op (same focus, same highlight) keeps its stored
// version and the cache hit is preserved on the post-callback
// version check.
func (l *List) renderItemEntry(idx int) *listCacheEntry {
	if idx < 0 || idx >= len(l.items) {
		return nil
	}

	rawItem := l.items[idx]
	entry := l.cache[rawItem]

	// Run render callbacks. Callbacks may mutate the item (focus,
	// highlight) which in turn bumps its version when state actually
	// changes. We capture the post-callback version below.
	item := rawItem
	if len(l.renderCallbacks) > 0 {
		for _, cb := range l.renderCallbacks {
			if it := cb(idx, l.selectedIdx, item); it != nil {
				item = it
			}
		}
	}

	version := rawItem.Version()
	if entry != nil && entry.width == l.width && entry.version == version {
		// Cache hit — frozen or unfrozen, the entry content is
		// still correct because no version bump landed since the
		// last render. Selection-drag suppression turns this into
		// a miss only if the entry is frozen.
		if !entry.frozen {
			return entry
		}
		if _, suppressed := l.freezeSuppressed[rawItem]; !suppressed {
			return entry
		}
	}

	rendered := item.Render(l.width)
	rendered = strings.TrimRight(rendered, "\n")
	lines := strings.Split(rendered, "\n")
	height := len(lines)

	// Re-read the version after Render so that any version bumps
	// caused by Render itself (e.g. an item that mutates internal
	// state during rendering) are captured. Without this we would
	// freeze a stale entry under the post-render version.
	finalVersion := rawItem.Version()

	frozen := false
	if rawItem.Finished() {
		if _, suppressed := l.freezeSuppressed[rawItem]; !suppressed {
			frozen = true
		}
	}

	if entry == nil {
		entry = &listCacheEntry{}
		l.cache[rawItem] = entry
	}
	// If the item's rendered height changed, every prefix sum that
	// includes this item is stale and is recomputed from here on the
	// next TotalHeight/Offset call. Markdown reflow on a resize walks
	// this path for every item; steady-state renders skip it.
	if entry.height != height {
		l.sumsFrom = min(l.sumsFrom, idx+1)
	}
	entry.width = l.width
	entry.version = finalVersion
	entry.frozen = frozen
	entry.content = rendered
	entry.lines = lines
	entry.height = height
	return entry
}

// invalidateAll drops every cache entry. Called on width changes: a
// re-render at a new width can reflow every item, so the prefix sums
// re-base from zero.
func (l *List) invalidateAll() {
	for k := range l.cache {
		delete(l.cache, k)
	}
	l.sumsFrom = 0
}

// Invalidate drops the cache entry for the given item, forcing a
// re-render on the next getItem call. No-op if the item is not in
// the cache.
func (l *List) Invalidate(item Item) {
	delete(l.cache, item)
}

// InvalidateFrozen drops the frozen flag (and stored content) for the
// given item. Equivalent to Invalidate but exposed under the F6
// frozen-items vocabulary so external callers can express intent.
func (l *List) InvalidateFrozen(item Item) {
	delete(l.cache, item)
}

// retainCacheFor drops every cache entry whose key is not in the given
// item set. Used by SetItems to keep entries for stable items while
// dropping entries for removed ones.
func (l *List) retainCacheFor(items []Item) {
	if len(l.cache) == 0 {
		return
	}
	keep := make(map[Item]struct{}, len(items))
	for _, it := range items {
		keep[it] = struct{}{}
	}
	for k := range l.cache {
		if _, ok := keep[k]; !ok {
			delete(l.cache, k)
		}
	}
}

// BeginSelectionDrag marks the items in the inclusive [startIdx, endIdx]
// range as un-freezable for the duration of an active selection drag.
// Frozen entries inside the range are dropped so the next render
// reflects live selection-overlay output. The corresponding
// EndSelectionDrag clears the suppression set and lets items
// re-freeze on their next render. Indices outside the items slice
// are clipped silently.
func (l *List) BeginSelectionDrag(startIdx, endIdx int) {
	if len(l.items) == 0 {
		return
	}
	if startIdx > endIdx {
		startIdx, endIdx = endIdx, startIdx
	}
	startIdx = max(startIdx, 0)
	endIdx = min(endIdx, len(l.items)-1)
	for i := startIdx; i <= endIdx; i++ {
		it := l.items[i]
		l.freezeSuppressed[it] = struct{}{}
		// Drop any cached frozen entry so the next render rebuilds
		// it as a live (un-frozen) entry that picks up the
		// selection overlay.
		if entry, ok := l.cache[it]; ok && entry.frozen {
			delete(l.cache, it)
		}
	}
}

// EndSelectionDrag clears the selection-drag freeze suppression. Items
// inside the previous range will re-freeze on their next render once
// their Finished() reports true again.
func (l *List) EndSelectionDrag() {
	for k := range l.freezeSuppressed {
		delete(l.freezeSuppressed, k)
		// Drop the cache entry so the next render produces a clean
		// (un-highlighted) frozen entry.
		delete(l.cache, k)
	}
}

// ScrollToIndex scrolls the list to the given item index.
func (l *List) ScrollToIndex(index int) {
	if index < 0 {
		index = 0
	}
	if index >= len(l.items) {
		index = len(l.items) - 1
	}
	l.offsetIdx = index
	l.offsetLine = 0
}

// ScrollBy scrolls the list by the given number of lines.
func (l *List) ScrollBy(lines int) {
	if len(l.items) == 0 || lines == 0 {
		return
	}

	if l.reverse {
		lines = -lines
	}

	if lines > 0 {
		if l.AtBottom() {
			// Already at bottom
			return
		}

		// Scroll down
		l.offsetLine += lines
		currentItem := l.getItem(l.offsetIdx)
		for l.offsetLine >= currentItem.height {
			l.offsetLine -= currentItem.height
			if l.gap > 0 {
				l.offsetLine = max(0, l.offsetLine-l.gap)
			}

			// Move to next item
			l.offsetIdx++
			if l.offsetIdx > len(l.items)-1 {
				// Reached bottom
				l.ScrollToBottom()
				return
			}
			currentItem = l.getItem(l.offsetIdx)
		}

		lastOffsetIdx, lastOffsetLine := l.lastOffsetItem()
		if l.offsetIdx > lastOffsetIdx || (l.offsetIdx == lastOffsetIdx && l.offsetLine > lastOffsetLine) {
			// Clamp to bottom
			l.offsetIdx = lastOffsetIdx
			l.offsetLine = lastOffsetLine
		}
	} else if lines < 0 {
		// Scroll up
		l.offsetLine += lines // lines is negative
		for l.offsetLine < 0 {
			// Move to previous item
			l.offsetIdx--
			if l.offsetIdx < 0 {
				// Reached top
				l.ScrollToTop()
				break
			}
			prevItem := l.getItem(l.offsetIdx)
			totalHeight := prevItem.height
			if l.gap > 0 {
				totalHeight += l.gap
			}
			l.offsetLine += totalHeight
		}
	}
}

// VisibleItemIndices finds the range of items that are visible in the viewport.
// This is used for checking if selected item is in view.
func (l *List) VisibleItemIndices() (startIdx, endIdx int) {
	if len(l.items) == 0 {
		return 0, 0
	}

	startIdx = l.offsetIdx
	currentIdx := startIdx
	visibleHeight := -l.offsetLine

	for currentIdx < len(l.items) {
		item := l.getItem(currentIdx)
		visibleHeight += item.height
		if l.gap > 0 {
			visibleHeight += l.gap
		}

		if visibleHeight >= l.height {
			break
		}
		currentIdx++
	}

	endIdx = currentIdx
	if endIdx >= len(l.items) {
		endIdx = len(l.items) - 1
	}

	return startIdx, endIdx
}

// Render renders the list and returns the visible lines.
//
// F7: per-item slicing is bounded by the remaining viewport budget so
// per-frame work is O(viewport) rather than O(total item heights).
// We never append beyond l.height lines to the output buffer; the
// final trim is therefore unnecessary. Reverse mode applies the same
// final reversal as before, which is byte-identical because the
// pre-F7 trim happened at the tail of the joined buffer (the same
// lines we now drop implicitly per item).
func (l *List) Render() string {
	if len(l.items) == 0 {
		return ""
	}

	budget := max(l.height, 0)
	lines := make([]string, 0, budget)
	currentIdx := l.offsetIdx
	currentOffset := l.offsetLine

	for currentIdx < len(l.items) {
		remaining := budget - len(lines)
		if remaining <= 0 {
			break
		}

		entry := l.renderItemEntry(currentIdx)
		if entry == nil {
			break
		}
		itemLines := entry.lines
		itemHeight := len(itemLines)

		if currentOffset >= 0 && currentOffset < itemHeight {
			// Append only the visible slice that fits in the
			// remaining viewport budget. Anything past the
			// budget would be discarded by the pre-F7 tail
			// trim, so skipping the append here is
			// byte-identical and bounded.
			visible := itemLines[currentOffset:]
			if len(visible) > remaining {
				visible = visible[:remaining]
			}
			lines = append(lines, visible...)

			// Gap rows after the item, capped to the
			// remaining budget so a 30k-line item with a
			// trailing gap can't push past the viewport.
			if l.gap > 0 {
				gapBudget := min(budget-len(lines), l.gap)
				for range gapBudget {
					lines = append(lines, "")
				}
			}
		} else {
			// offsetLine starts inside the gap.
			gapOffset := currentOffset - itemHeight
			gapRemaining := l.gap - gapOffset
			if gapRemaining > 0 {
				gapBudget := min(budget-len(lines), gapRemaining)
				for range gapBudget {
					lines = append(lines, "")
				}
			}
		}

		currentIdx++
		currentOffset = 0 // Reset offset for subsequent items.
	}

	l.height = budget

	if l.reverse {
		// Reverse the lines so the list renders bottom-to-top.
		for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
			lines[i], lines[j] = lines[j], lines[i]
		}
	}

	return strings.Join(lines, "\n")
}

// PrependItems prepends items to the list.
func (l *List) PrependItems(items ...Item) {
	l.items = append(items, l.items...)
	l.install(items)

	// Keep view position relative to the content that was visible
	l.offsetIdx += len(items)

	// Update selection index if valid
	if l.selectedIdx != -1 {
		l.selectedIdx += len(items)
	}
	l.sumsFrom = 0
}

// SetItems sets the items in the list. Cache entries for items that
// remain after the swap are preserved; entries for removed items are
// dropped.
func (l *List) SetItems(items ...Item) {
	previous := l.items
	l.items = items
	l.selectedIdx = min(l.selectedIdx, len(l.items)-1)
	l.offsetIdx = min(l.offsetIdx, len(l.items)-1)
	// -1 is the empty-list sentinel (see Offset); it must not leak
	// into a list that just gained items, or Render starts at
	// renderItemEntry(-1) and draws nothing.
	if len(l.items) > 0 && l.offsetIdx < 0 {
		l.offsetIdx = 0
	}
	l.offsetLine = 0
	l.retainCacheFor(items)
	l.install(items)
	l.uninstall(previous)
	l.sumsFrom = 0
}

// AppendItems appends items to the list. Prefix sums over the items
// already in the list stay valid except for the old total's entry:
// sums[oldLen] carried no gap after what was then the last item, so it
// is re-based along with the new tail, which is summed on demand.
func (l *List) AppendItems(items ...Item) {
	if len(items) == 0 {
		return
	}
	prev := len(l.items)
	l.items = append(l.items, items...)
	l.install(items)
	l.sumsFrom = min(l.sumsFrom, prev)
}

// RemoveItem removes the item at the given index from the list.
func (l *List) RemoveItem(idx int) {
	if idx < 0 || idx >= len(l.items) {
		return
	}

	removed := l.items[idx]

	// Remove the item
	l.items = append(l.items[:idx], l.items[idx+1:]...)
	l.uninstall([]Item{removed})
	l.generation++

	// Drop the cache entry for the removed item; entries for stable
	// items stay valid because they are keyed by pointer, not index.
	delete(l.cache, removed)
	delete(l.freezeSuppressed, removed)

	// Adjust selection if needed
	if l.selectedIdx == idx {
		l.selectedIdx = -1
	} else if l.selectedIdx > idx {
		l.selectedIdx--
	}

	// Adjust offset if needed
	if l.offsetIdx > idx {
		l.offsetIdx--
	} else if l.offsetIdx == idx && l.offsetIdx >= len(l.items) {
		l.offsetIdx = max(0, len(l.items)-1)
		l.offsetLine = 0
	}
	// Items above idx keep their heights, but every index at or after
	// the removal now names a different item, so the sums re-base.
	l.sumsFrom = min(l.sumsFrom, idx)
}

// Focused returns whether the list is focused.
func (l *List) Focused() bool {
	return l.focused
}

// Focus sets the focus state of the list.
func (l *List) Focus() {
	l.focused = true
}

// Blur removes the focus state from the list.
func (l *List) Blur() {
	l.focused = false
}

// ScrollToTop scrolls the list to the top.
func (l *List) ScrollToTop() {
	l.offsetIdx = 0
	l.offsetLine = 0
}

// ScrollToBottom scrolls the list to the bottom.
func (l *List) ScrollToBottom() {
	if len(l.items) == 0 {
		return
	}

	lastOffsetIdx, lastOffsetLine := l.lastOffsetItem()
	l.offsetIdx = lastOffsetIdx
	l.offsetLine = lastOffsetLine
}

// ScrollItemIntoView scrolls the minimum distance needed to make the
// item at the given index fully visible. An item taller than the viewport
// is top-aligned rather than bottom-aligned, so its start stays where the
// user invoked the expansion. No-op when the item is already fully
// visible. An item carrying a sub-selection scrolls to the
// sub-selection's lines instead, which may sit deep inside an item
// taller than the viewport.
func (l *List) ScrollItemIntoView(idx int) {
	if idx < 0 || idx >= len(l.items) || l.height <= 0 {
		return
	}
	if l.scrollSubSelectionIntoView(idx) {
		return
	}

	if idx < l.offsetIdx {
		l.offsetIdx = idx
		l.offsetLine = 0
		return
	}

	top := l.itemTop(idx)
	if top < 0 {
		l.offsetIdx = idx
		l.offsetLine = 0
		return
	}

	height := l.getItem(idx).height
	overhang := top + height - l.height
	if overhang <= 0 {
		return
	}
	if height >= l.height {
		l.offsetIdx = idx
		l.offsetLine = 0
		return
	}
	l.ScrollBy(overhang)
}

// itemTop returns the distance from the viewport's top to the top of
// the item at idx, counting the partially scrolled first item as
// negative. Only valid for idx at or after the viewport's first item;
// callers handle items entirely above the viewport themselves.
func (l *List) itemTop(idx int) int {
	top := -l.offsetLine
	for i := l.offsetIdx; i < idx; i++ {
		top += l.getItem(i).height
		if l.gap > 0 {
			top += l.gap
		}
	}
	return top
}

// scrollSubSelectionIntoView scrolls the item's internal sub-selection
// into view when it carries one, reporting whether it did. Without a
// sub-selection the item as a whole is the selection and the caller
// falls back to its item-level scroll.
func (l *List) scrollSubSelectionIntoView(idx int) bool {
	if idx < 0 || idx >= len(l.items) {
		return false
	}
	ss, ok := l.items[idx].(SubSelectable)
	if !ok {
		return false
	}
	start, end, has := ss.SelectedLineRange(l.width)
	if !has {
		return false
	}
	l.scrollLineRangeIntoView(idx, start, end)
	return true
}

// scrollLineRangeIntoView scrolls the minimum distance needed to bring
// the item's inclusive [start, end] line range into view. A range taller
// than the viewport top-aligns, matching ScrollItemIntoView.
func (l *List) scrollLineRangeIntoView(idx, start, end int) {
	if idx < 0 || idx >= len(l.items) || l.height <= 0 {
		return
	}
	height := l.getItem(idx).height
	start = max(start, 0)
	end = min(max(end, start), height-1)

	if idx < l.offsetIdx {
		l.offsetIdx = idx
		l.offsetLine = start
		return
	}

	top := l.itemTop(idx)
	switch {
	case top+start >= 0 && top+end < l.height:
		// Already in view.
	case top+start < 0 || end-start+1 >= l.height:
		// The range hides above the viewport or cannot fit: align its
		// top with the viewport's top.
		l.offsetIdx = idx
		l.offsetLine = start
	default:
		// The range spills below the viewport: uncover its bottom.
		l.ScrollBy(top + end - l.height + 1)
	}
}

// ScrollToSelected scrolls the list to the selected item, or to the
// selected item's sub-selection lines when it carries one, which may
// sit deep inside an item taller than the viewport.
func (l *List) ScrollToSelected() {
	if l.selectedIdx < 0 || l.selectedIdx >= len(l.items) {
		return
	}

	// The list may not have been sized yet when the caller sets up its
	// selection, e.g. a dialog constructor that runs before the first
	// Draw. With no viewport height there is no visibility window to fit
	// the selection into, so pin the selected item to the top of the
	// viewport; the first render then shows it instead of computing a
	// bogus offset that skips past it entirely.
	if l.height <= 0 {
		l.offsetIdx = l.selectedIdx
		l.offsetLine = 0
		return
	}

	if l.scrollSubSelectionIntoView(l.selectedIdx) {
		return
	}

	startIdx, endIdx := l.VisibleItemIndices()
	if l.selectedIdx < startIdx {
		// Selected item is above the visible range
		l.offsetIdx = l.selectedIdx
		l.offsetLine = 0
	} else if l.selectedIdx > endIdx {
		// Selected item is below the visible range
		// Scroll so that the selected item is at the bottom
		var totalHeight int
		for i := l.selectedIdx; i >= 0; i-- {
			item := l.getItem(i)
			totalHeight += item.height
			if l.gap > 0 && i < l.selectedIdx {
				totalHeight += l.gap
			}
			if totalHeight >= l.height {
				l.offsetIdx = i
				l.offsetLine = totalHeight - l.height
				break
			}
		}
		if totalHeight < l.height {
			// All items fit in the viewport
			l.ScrollToTop()
		}
	}
}

// SelectedItemInView returns whether the selected item is currently in view.
func (l *List) SelectedItemInView() bool {
	if l.selectedIdx < 0 || l.selectedIdx >= len(l.items) {
		return false
	}
	startIdx, endIdx := l.VisibleItemIndices()
	return l.selectedIdx >= startIdx && l.selectedIdx <= endIdx
}

// SetSelected sets the selected item index in the list.
// It returns -1 if the index is out of bounds.
func (l *List) SetSelected(index int) {
	if index < 0 || index >= len(l.items) {
		l.selectedIdx = -1
	} else {
		l.selectedIdx = index
	}
}

// Selected returns the index of the currently selected item. It returns -1 if
// no item is selected.
func (l *List) Selected() int {
	return l.selectedIdx
}

// IsSelectedFirst returns whether the first item is selected.
func (l *List) IsSelectedFirst() bool {
	return l.selectedIdx == 0
}

// IsSelectedLast returns whether the last item is selected.
func (l *List) IsSelectedLast() bool {
	return l.selectedIdx == len(l.items)-1
}

// IndexAfter returns the index of the item visually after start, or
// -1 when none follows it. start may be -1 (no selection), whose
// successor is the visually first item.
func (l *List) IndexAfter(start int) int {
	if len(l.items) == 0 {
		return -1
	}
	if l.reverse {
		// In reverse, visual down = lower index.
		switch {
		case start < 0:
			return len(l.items) - 1
		case start > 0:
			return start - 1
		}
		return -1
	}
	switch {
	case start < 0:
		return 0
	case start < len(l.items)-1:
		return start + 1
	}
	return -1
}

// IndexBefore returns the index of the item visually before start, or
// -1 when none precedes it. start may be len(l.items), whose
// predecessor is the visually last item.
func (l *List) IndexBefore(start int) int {
	if len(l.items) == 0 {
		return -1
	}
	if l.reverse {
		// In reverse, visual up = higher index.
		switch {
		case start >= len(l.items):
			return 0
		case start < len(l.items)-1:
			return start + 1
		}
		return -1
	}
	switch {
	case start > 0 && start <= len(l.items):
		return start - 1
	}
	return -1
}

// SelectPrev selects the visually previous item (moves toward visual top).
// It returns whether the selection changed.
func (l *List) SelectPrev() bool {
	idx := l.IndexBefore(l.selectedIdx)
	if idx < 0 {
		return false
	}
	l.selectedIdx = idx
	return true
}

// SelectNext selects the next item in the list.
// It returns whether the selection changed.
func (l *List) SelectNext() bool {
	idx := l.IndexAfter(l.selectedIdx)
	if idx < 0 {
		return false
	}
	l.selectedIdx = idx
	return true
}

// SelectFirst selects the first item in the list.
// It returns whether the selection changed.
func (l *List) SelectFirst() bool {
	if len(l.items) == 0 {
		return false
	}
	l.selectedIdx = 0
	return true
}

// SelectLast selects the last item in the list (highest index).
// It returns whether the selection changed.
func (l *List) SelectLast() bool {
	if len(l.items) == 0 {
		return false
	}
	l.selectedIdx = len(l.items) - 1
	return true
}

// WrapToStart wraps selection to the visual start (for circular navigation).
// In normal mode, this is index 0. In reverse mode, this is the highest index.
func (l *List) WrapToStart() bool {
	if len(l.items) == 0 {
		return false
	}
	if l.reverse {
		l.selectedIdx = len(l.items) - 1
	} else {
		l.selectedIdx = 0
	}
	return true
}

// WrapToEnd wraps selection to the visual end (for circular navigation).
// In normal mode, this is the highest index. In reverse mode, this is index 0.
func (l *List) WrapToEnd() bool {
	if len(l.items) == 0 {
		return false
	}
	if l.reverse {
		l.selectedIdx = 0
	} else {
		l.selectedIdx = len(l.items) - 1
	}
	return true
}

// SelectedItem returns the currently selected item. It may be nil if no item
// is selected.
func (l *List) SelectedItem() Item {
	if l.selectedIdx < 0 || l.selectedIdx >= len(l.items) {
		return nil
	}
	return l.items[l.selectedIdx]
}

// SelectFirstInView selects the first item currently in view.
func (l *List) SelectFirstInView() {
	startIdx, _ := l.VisibleItemIndices()
	l.selectedIdx = startIdx
}

// SelectLastInView selects the last item currently in view.
func (l *List) SelectLastInView() {
	_, endIdx := l.VisibleItemIndices()
	l.selectedIdx = endIdx
}

// ItemAt returns the item at the given index.
func (l *List) ItemAt(index int) Item {
	if index < 0 || index >= len(l.items) {
		return nil
	}
	return l.items[index]
}

// ItemIndexAtPosition returns the item at the given viewport-relative
// position. Returns the item index and the line offset within that item. It
// returns -1, -1 if the position holds no item: outside the viewport's
// height, or outside its width, which is where the scrollbar gutter and
// any trailing blank space of the terminal live.
func (l *List) ItemIndexAtPosition(x, y int) (itemIdx int, itemY int) {
	return l.findItemAtY(x, y)
}

// renderedLineCount returns how many lines Render draws, which is the
// viewport height when the content fills it and the content's own height
// otherwise. The hit test needs it to invert Render's reversal.
func (l *List) renderedLineCount() int {
	lines := -l.offsetLine
	for idx := l.offsetIdx; idx < len(l.items) && lines < l.height; idx++ {
		lines += l.getItem(idx).height
		if l.gap > 0 {
			lines += l.gap
		}
	}
	return min(max(lines, 0), max(l.height, 0))
}

// findItemAtY finds the item at the given viewport position. Returns the
// item index and the line offset within that item. It returns -1, -1 if no
// item is found.
func (l *List) findItemAtY(x, y int) (itemIdx int, itemY int) {
	// The list owns only the columns it was sized to: a click past the
	// content, on the scrollbar gutter or the terminal's trailing space,
	// belongs to no item.
	if x < 0 || x >= l.width || y < 0 || y >= l.height {
		return -1, -1
	}

	// Render flips the drawn lines in reverse mode, so the row the
	// pointer is on holds the line at lines-1-y of the buffer below.
	// Mapping it back is what makes a click resolve to the item the
	// user sees rather than its mirror image (#234).
	if l.reverse {
		y = l.renderedLineCount() - 1 - y
		if y < 0 {
			return -1, -1
		}
	}

	// Walk through visible items to find which one contains this y
	currentIdx := l.offsetIdx
	currentLine := -l.offsetLine // Negative because offsetLine is how many lines are hidden

	for currentIdx < len(l.items) && currentLine < l.height {
		item := l.getItem(currentIdx)
		itemEndLine := currentLine + item.height

		// Check if y is within this item's visible range
		if y >= currentLine && y < itemEndLine {
			// Found the item, calculate itemY (offset within the item)
			itemY = y - currentLine
			return currentIdx, itemY
		}

		// Move to next item
		currentLine = itemEndLine
		if l.gap > 0 {
			gapEnd := itemEndLine + l.gap
			if y >= itemEndLine && y < gapEnd {
				// A gap row holds no line of its own. It snaps to the
				// nearer neighbour - the row above's last line, or the
				// row below's first - so a gesture landing there stays
				// anchored to an item instead of being dropped.
				if currentIdx+1 < len(l.items) && gapEnd-y < y-itemEndLine+1 {
					return currentIdx + 1, 0
				}
				return currentIdx, max(item.height-1, 0)
			}
			currentLine = gapEnd
		}
		currentIdx++
	}

	return -1, -1
}
