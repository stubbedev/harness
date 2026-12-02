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

	// digest memoizes the file changes a collapsed group shows, keyed
	// by the width it was built at and the group's version. Formatting
	// a diff is not free, and a running group re-renders on every
	// spinner frame while the earlier calls' patches do not change.
	digest        []string
	digestWidth   int
	digestVersion uint64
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
)

// ToolGroupContainer is implemented by tool group items so the chat can
// resolve child tool calls through the group.
type ToolGroupContainer interface {
	ChildTool(id string) ToolMessageItem
	ToolChildren() []ToolMessageItem
}

// advanceNested advances every spinning animatable tool in tools and
// reports whether any of them changed. Moved here from the retired
// agent-item renderer; the group drives its children the same way.
func advanceNested(tools []ToolMessageItem) bool {
	changed := false
	for _, nestedTool := range tools {
		if s, ok := nestedTool.(Animatable); ok && s.Spinning() && s.Advance() {
			changed = true
		}
	}
	return changed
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
		g.clearCache()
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
	_, start, end = g.renderLines(width)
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
	g.invalidate()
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
func (g *ToolGroupMessageItem) Advance() bool {
	if !g.Spinning() {
		return false
	}
	changed := advanceNested(g.tools)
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

// NestedToolLines renders one nested tool call's lines under indent:
// its full view when it shows one, its one-liner otherwise, both at
// the body width the nesting level gives. Shared by the transcript's
// expanded groups and the background task strip's detail block.
func NestedToolLines(sty *styles.Styles, t ToolMessageItem, bodyWidth int, indent string, selected bool) []string {
	if !ShowsFullView(t) {
		return []string{indent + ToolOneLiner(sty, t, bodyWidth, selected)}
	}
	var lines []string
	for ln := range strings.SplitSeq(t.BodyRender(bodyWidth), "\n") {
		lines = append(lines, indent+ln)
	}
	return lines
}

// HandleMouseClick implements [MouseClickable]: any left click cycles
// the expansion levels, matching the space key.
func (g *ToolGroupMessageItem) HandleMouseClick(btn ansi.MouseButton, x, y int) bool {
	return btn == ansi.MouseLeft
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
	lines, _, _ := g.renderLines(width)
	return strings.Join(lines, "\n")
}

// renderLines builds the group's output lines and reports the inclusive
// line range occupied by the sub-cursor's child (-1s when the cursor
// sits on the group row), so Render can recolor that child's focus
// bar. Children live at the nesting level ToolBodyWidth defines: one
// indent column inside the group's bar, whether their one-liner or
// their full view.
func (g *ToolGroupMessageItem) renderLines(width int) (lines []string, selStart, selEnd int) {
	selStart, selEnd = -1, -1

	// A singleton renders as the call itself: the one-liner collapsed,
	// the full view at the chrome of a top-level call expanded - the
	// group's bar is that call's bar. A "Ran (1 tool calls)" header
	// says nothing the one-liner does not, and focus on the group is
	// selection of the call.
	if len(g.tools) == 1 {
		if g.expanded {
			return strings.Split(g.tools[0].RawRender(width), "\n"), -1, -1
		}
		bodyWidth := ToolBodyWidth(width, 0)
		lines := []string{g.oneLiner(g.tools[0], bodyWidth, g.focused)}
		return append(lines, g.changeDigest(bodyWidth, toolNestIndentString)...), -1, -1
	}

	lines = append(lines, g.header(ToolBodyWidth(width, 0)))

	if g.expanded {
		// Children live one indent column inside the group's bar.
		bodyWidth := ToolBodyWidth(width, 1)
		diffWidth := bodyWidth - ansi.StringWidth(toolNestIndentString)
		for i, t := range g.tools {
			start := len(lines)
			lines = append(lines, NestedToolLines(g.sty, t, bodyWidth, toolNestIndentString, g.focused && i == g.selectedChild)...)
			if !ShowsFullView(t) {
				lines = append(lines, g.changeLines(t, diffWidth, toolNestIndentString)...)
			}
			if i == g.selectedChild {
				selStart, selEnd = start, len(lines)-1
			}
		}
		return lines, selStart, selEnd
	}

	// Collapsed: the header names the run, and every call that changed
	// a file keeps its patch visible below it. A run of edits is often
	// long and stays folded while it happens, so hiding the changes
	// until the user expands would leave the transcript unreadable.
	return append(lines, g.changeDigest(ToolBodyWidth(width, 1), toolNestIndentString)...), -1, -1
}

// changeLines renders a call's compact diff under its one-liner, every
// line prefixed with indent. Empty for a call that changed no file.
func (g *ToolGroupMessageItem) changeLines(t ToolMessageItem, width int, indent string) []string {
	diff := toolChangeDiff(g.sty, t, width)
	if diff == "" {
		return nil
	}
	var lines []string
	for ln := range strings.SplitSeq(diff, "\n") {
		lines = append(lines, indent+ln)
	}
	return lines
}

// changeDigest renders, for every call in the run that settled having
// changed a file, its one-liner followed by its compact diff, each
// line prefixed with indent. The result is memoized per width and
// version: a spinning group re-renders every frame, and a settled
// call's patch never changes under it.
func (g *ToolGroupMessageItem) changeDigest(width int, indent string) []string {
	version := g.Version()
	if g.digest != nil && g.digestWidth == width && g.digestVersion == version {
		return g.digest
	}

	diffWidth := max(width-ansi.StringWidth(indent), 1)
	var lines []string
	for _, t := range g.tools {
		if toolChangeDiff(g.sty, t, diffWidth) == "" {
			continue
		}
		if len(lines) > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, indent+g.oneLiner(t, width, false))
		lines = append(lines, g.changeLines(t, diffWidth, indent)...)
	}

	g.digest = lines
	g.digestWidth = width
	g.digestVersion = version
	return lines
}

// Render renders the group with the shared per-line focus prefix. The
// sub-cursor's child gets the same bar in a brighter color instead of a
// text marker, so its lines stay aligned with its siblings'.
func (g *ToolGroupMessageItem) Render(width int) string {
	useCache := !g.Spinning()
	if useCache {
		if cached, ok := g.getCachedPrefixedRender(width, g.prefixKey()); ok {
			return cached
		}
	}
	prefix := g.sty.Messages.ToolCallBlurred.Render()
	selectedPrefix := prefix
	if g.focused {
		selectedPrefix = g.sty.Messages.ToolCallFocused.Render()
		// The bar marks one thing at a time. With the sub-cursor down
		// on a child, only that child carries it, in the same color the
		// outermost selection uses; the rest of the group goes bare
		// rather than keeping a second bar in a second color.
		if g.selectedChild < 0 {
			prefix = selectedPrefix
		}
	} else if g.hovered {
		// Hovering a collapsed or expanded group marks every one of its
		// lines, unlike the sub-cursor's child-only bar: the whole run is
		// the click target.
		prefix = g.sty.Messages.ToolCallHovered.Render()
	}
	lines, selStart, selEnd := g.renderLines(width)
	for i, ln := range lines {
		p := prefix
		if i >= selStart && i <= selEnd {
			p = selectedPrefix
		}
		lines[i] = p + ln
	}
	out := strings.Join(lines, "\n")
	if useCache {
		g.setCachedPrefixedRender(out, width, g.prefixKey())
	}
	return out
}

// prefixKey keys the cached render on the prefix variant in the low bits
// and the group's version in the upper bits. The group's own fields are
// not the whole of its render: a child mutated in place (a result, a live
// diagnostics push) only announces itself by the group's version bump, so
// a render cached before that bump must miss.
func (g *ToolGroupMessageItem) prefixKey() uint64 {
	var variant uint64
	switch {
	case g.focused:
		variant = 1
	case g.hovered:
		variant = 2
	}
	return g.Version()<<2 | variant
}

// runOutcome is how a run went, as the group header and verb color read
// it.
type runOutcome struct {
	running   bool
	cancelled bool
	failed    int
	succeeded int
}

// summarizeRun counts the calls' statuses.
func summarizeRun(tools []ToolMessageItem) runOutcome {
	var out runOutcome
	for _, t := range tools {
		switch t.EffectiveStatus() {
		case ToolStatusRunning:
			out.running = true
		case ToolStatusError:
			out.failed++
		case ToolStatusCanceled:
			out.cancelled = true
		case ToolStatusSuccess:
			out.succeeded++
		}
	}
	return out
}

// header renders the run's collapsed line: the verb, the call count,
// and as much of the run's story as the width allows - failures, how
// long it took, and what kinds of call it made.
func (g *ToolGroupMessageItem) header(width int) string {
	out := summarizeRun(g.tools)
	// The verb color alone says how the run went: pending while live,
	// normal once settled, error when it did not survive. While the
	// cursor sits on the group row the verb says it in color; once it
	// descends to a call the grey returns and the selected call's own
	// name takes the color instead.
	verb := GroupVerbStyle(g.sty, out.running, out.cancelled, out.failed, out.succeeded, g.focused && g.selectedChild < 0).
		Render(g.groupVerb())

	// A single call never reaches here, so the count is always plural.
	// The failure count rides with it: it is the one detail the header
	// must never drop. "calls" rather than "tool calls": the row is a
	// tool run already, and the saved columns let the kinds fit on
	// narrower terminals.
	text := fmt.Sprintf("%d calls", len(g.tools))
	if out.failed > 0 {
		text += fmt.Sprintf(", %d failed", out.failed)
	}
	budget := width - lipgloss.Width(verb) - len(" ()")
	for _, detail := range g.runDetails() {
		candidate := text + detail.sep + detail.text
		if ansi.StringWidth(candidate) > budget {
			break
		}
		text = candidate
	}
	return ansi.Truncate(verb+" "+g.sty.Tool.Body.Render("("+text+")"), max(width, 1), "…")
}

// headerDetail is one clause of the collapsed header beyond the call
// count, with the separator joining it to the text before it.
type headerDetail struct {
	text string
	sep  string
}

// runDetails lists what the collapsed header can say beyond the count,
// most important first: which kinds of call the run made, then how long
// it took. Each entry is budgeted on its own, so a narrow header keeps
// the kinds that fit instead of falling back to a bare count.
func (g *ToolGroupMessageItem) runDetails() []headerDetail {
	var details []headerDetail
	for i, kind := range g.kindParts() {
		sep := ", "
		if i == 0 {
			sep = " · "
		}
		details = append(details, headerDetail{text: kind, sep: sep})
	}
	if badge := ToolDurationBadge(g.elapsed()); badge != "" {
		details = append(details, headerDetail{text: badge, sep: " · "})
	}
	return details
}

// elapsed is how long the run took: the sum of its calls' durations.
// Zero until every call has settled, and zero as soon as any call's
// start time is unknown (a transcript rebuilt from history). A partial
// sum would understate the run and would tick while calls finish, so
// the header says nothing rather than something wrong.
func (g *ToolGroupMessageItem) elapsed() time.Duration {
	var total time.Duration
	for _, t := range g.tools {
		if t.EffectiveStatus() == ToolStatusRunning {
			return 0
		}
		elapsed := t.Elapsed()
		if elapsed <= 0 {
			return 0
		}
		total += elapsed
	}
	return total
}

// kindParts names the kinds of call in the run, in first-seen order,
// counting the ones that repeat: ["Shell ×3", "View"]. A kind that had
// a failure carries the failure glyph, so the collapsed header says
// which calls went wrong without expanding the run.
func (g *ToolGroupMessageItem) kindParts() []string {
	counts := make(map[string]int, len(g.tools))
	failed := make(map[string]int, len(g.tools))
	order := make([]string, 0, len(g.tools))
	for _, t := range g.tools {
		name := t.DisplayName()
		if _, seen := counts[name]; !seen {
			order = append(order, name)
		}
		counts[name]++
		if t.EffectiveStatus() == ToolStatusError {
			failed[name]++
		}
	}
	parts := make([]string, 0, len(order))
	for _, name := range order {
		part := name
		if n := counts[name]; n > 1 {
			part = fmt.Sprintf("%s ×%d", name, n)
		}
		if failed[name] > 0 {
			part += " " + g.sty.Tool.NameError.Render(styles.ToolFailure)
		}
		parts = append(parts, part)
	}
	return parts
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
	status := t.EffectiveStatus()
	nameStyle := toolNameStyle(sty, status, false, selected)
	line := nameStyle.Render(t.DisplayName())
	// A failed or canceled call says so with a glyph as well as color,
	// so the one line that needs attention is legible without it.
	if glyph := statusGlyph(status); glyph != "" {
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
			return rightAlignSuffix(line, sty.Tool.StateWaiting.Render(badge), width)
		}
	}
	return ansi.Truncate(line, max(width, 1), "…")
}

// statusGlyph is the one-liner mark for a status that color alone would
// have to carry, or empty for the ordinary ones.
func statusGlyph(status ToolStatus) string {
	switch status {
	case ToolStatusError:
		return styles.ToolFailure
	case ToolStatusCanceled:
		return styles.ToolCancelled
	default:
		return ""
	}
}

// rightAlignSuffix puts suffix at the line's right edge, reserving its
// width by truncating the line rather than dropping the suffix: a long
// argument summary is worth a cut, not the loss of the duration. The
// suffix is dropped only when what would remain of the line is too
// short to say anything.
func rightAlignSuffix(line, suffix string, width int) string {
	width = max(width, 1)
	const (
		minGap  = 2
		minLine = 20
	)
	room := width - lipgloss.Width(suffix) - minGap
	if room < minLine {
		return ansi.Truncate(line, width, "…")
	}
	line = ansi.Truncate(line, room, "…")
	gap := width - lipgloss.Width(line) - lipgloss.Width(suffix)
	return line + strings.Repeat(" ", gap) + suffix
}

// toolDiffStat renders the "+A -R" change counts of a call that changed
// a file, or "" for any other call. The counts ride in the result
// metadata the tool recorded, the same numbers its own view reports.
func toolDiffStat(sty *styles.Styles, t ToolMessageItem) string {
	result := t.Result()
	if result == nil || result.Metadata == "" {
		return ""
	}
	switch t.ToolCall().Name {
	case tools.EditToolName, tools.WriteToolName:
	default:
		return ""
	}
	var meta struct {
		Additions int `json:"additions"`
		Removals  int `json:"removals"`
	}
	if err := json.Unmarshal([]byte(result.Metadata), &meta); err != nil {
		return ""
	}
	var parts []string
	if meta.Additions > 0 {
		parts = append(parts, sty.Tool.DiffAdded.Render(fmt.Sprintf("+%d", meta.Additions)))
	}
	if meta.Removals > 0 {
		parts = append(parts, sty.Tool.DiffRemoved.Render(fmt.Sprintf("-%d", meta.Removals)))
	}
	return strings.Join(parts, " ")
}

// oneLiner renders one tool call as a single line.
func (g *ToolGroupMessageItem) oneLiner(t ToolMessageItem, width int, selected bool) string {
	return ToolOneLiner(g.sty, t, width, selected)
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
