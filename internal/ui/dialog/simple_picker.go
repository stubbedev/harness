package dialog

import (
	"image"
	"reflect"
	"time"

	"charm.land/bubbles/v2/key"
	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/list"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// pickerOption is one choice in a [simplePicker].
type pickerOption struct {
	value string
	title string
}

// pickerDoubleClickThreshold is how close together two clicks on the
// same row must be to count as choosing it, matching the transcript.
const pickerDoubleClickThreshold = 400 * time.Millisecond

// pickerLayout is what a picker shows around its list.
type pickerLayout struct {
	title     string
	titleInfo string
	header    string
	minHeight int
	maxHeight int
}

// pickerRows is the list a picker's pointer gestures act on. Both
// [list.FilterableList] and the model list answer these, so the gestures
// live in one place instead of a copy per picker.
type pickerRows interface {
	Width() int
	Height() int
	ItemAt(index int) list.Item
	ItemIndexAtPosition(x, y int) (itemIdx, itemY int)
	SetSelected(index int)
	ScrollBy(lines int)
	ScrollToSelected()
}

// pickerState is the state every picker keeps for the behaviour they
// share: where the list last drew, so pointer events resolve to the row
// under them, whether the opening scroll to the selection has happened,
// and the click sequence behind double-click.
type pickerState struct {
	// area is the list's screen rectangle in the frame last drawn.
	area image.Rectangle

	// scrolledToSelection is set once the list has scrolled to its
	// selection, so a wheel scroll is not yanked back on the next frame.
	scrolledToSelection bool

	lastClickTime time.Time
	lastClickItem list.Item

	// settleSeq counts filter keystrokes; settling is true from a
	// keystroke until the matching pickerSettleMsg arrives. While
	// settling the picker sizes and draws from bounded work — a
	// viewport's worth of rows — and defers the exact content height
	// (and so the scrollbar) to the settled frame, so a filter
	// keystroke never re-renders the whole list.
	settleSeq int
	settling  bool
}

// beginFilterTyping marks the list as being filtered by a keystroke and
// returns a command that ends the settle once typing stops. Each keystroke
// supersedes the previous timer.
func (p *pickerState) beginFilterTyping() tea.Cmd {
	p.settling = true
	p.settleSeq++
	return pickerSettleCmd(p.settleSeq)
}

// settleFilterTyping ends the settle for msg's keystroke, reporting whether
// it was the current one. A stale message (an earlier keystroke's timer)
// leaves the picker settling and reports false.
func (p *pickerState) settleFilterTyping(msg pickerSettleMsg) bool {
	if msg.seq != p.settleSeq {
		return false
	}
	p.settling = false
	return true
}

// pickerSettleDuration is how long after the last filter keystroke the
// picker waits before it recomputes the exact content height (and with it
// the scrollbar). Typing stays bounded; the one O(list) pass runs once the
// keystrokes stop.
const pickerSettleDuration = 100 * time.Millisecond

// pickerSettleMsg asks a picker to finish the settle a filter keystroke
// began. seq guards against a timer from a superseded keystroke.
type pickerSettleMsg struct{ seq int }

// pickerSettleCmd schedules the settle that ends a filter keystroke.
func pickerSettleCmd(seq int) tea.Cmd {
	return tea.Tick(pickerSettleDuration, func(time.Time) tea.Msg {
		return pickerSettleMsg{seq: seq}
	})
}

// scrollToSelection scrolls the list to the selected row once, on the
// first draw, so a dialog opens showing where the keyboard is. After
// that the view follows the user: the wheel scrolls the list away from
// the selection without dragging it back.
func (p *pickerState) scrollToSelection(l pickerRows) {
	if p.scrolledToSelection {
		return
	}
	p.scrolledToSelection = true
	l.ScrollToSelected()
}

// listArea is the list's screen rectangle in the last drawn frame.
func (p *pickerState) listArea() image.Rectangle {
	return p.area
}

// revealSelection asks the next draw to scroll the list to its selection.
// A picker that swaps the rows under the user calls this, so the
// restored selection is on screen instead of wherever the old offset
// points.
func (p *pickerState) revealSelection() {
	p.scrolledToSelection = false
}

// handleMouse applies the pointer gestures every picker accepts: the
// wheel scrolls the list under the pointer, moving the pointer marks the
// row under it by selecting it (so a click target is visible before the
// click lands), a click selects the row it hits and a second click on
// the same row acts on it exactly as enter does.
func (p *pickerState) handleMouse(msg tea.Msg, l pickerRows, confirm func() Action) Action {
	switch msg := msg.(type) {
	case common.CoalescedWheelMsg:
		if image.Pt(msg.Mouse.X, msg.Mouse.Y).In(p.area) {
			l.ScrollBy(int(msg.DeltaY))
		}
	case tea.MouseMotionMsg:
		// A drag is not a hover: moving with a button held is scrolling
		// or selecting text elsewhere.
		if msg.Button != 0 {
			return nil
		}
		if idx := p.rowAt(msg.X, msg.Y, l); idx >= 0 {
			l.SetSelected(idx)
		}
	case tea.MouseClickMsg:
		return p.click(msg, l, confirm)
	}
	return nil
}

// click selects the row under the pointer and, on a second click on the
// same row, chooses it.
func (p *pickerState) click(msg tea.MouseClickMsg, l pickerRows, confirm func() Action) Action {
	idx := p.rowAt(msg.X, msg.Y, l)
	if msg.Button != tea.MouseLeft || idx < 0 || confirm == nil {
		p.lastClickItem, p.lastClickTime = nil, time.Time{}
		return nil
	}
	l.SetSelected(idx)
	item := l.ItemAt(idx)
	now := time.Now()
	if now.Sub(p.lastClickTime) <= pickerDoubleClickThreshold && sameClickTarget(item, p.lastClickItem) {
		p.lastClickItem, p.lastClickTime = nil, time.Time{}
		return confirm()
	}
	p.lastClickItem, p.lastClickTime = item, now
	return nil
}

// rowAt returns the index of the row under the given screen point, or -1
// when the point is outside the list.
func (p *pickerState) rowAt(x, y int, l pickerRows) int {
	if !image.Pt(x, y).In(p.area) {
		return -1
	}
	// The list resolves the row itself, so the answer holds however the
	// picker groups or filters its items.
	idx, _ := l.ItemIndexAtPosition(x-p.area.Min.X, y-p.area.Min.Y)
	if idx < 0 || l.ItemAt(idx) == nil {
		return -1
	}
	return idx
}

// sameClickTarget reports whether two rows are the same click target.
// Rows are pointers, rebuilt by every refresh, so identity is the
// pointer itself; a row without one has no identity to compare.
func sameClickTarget(a, b list.Item) bool {
	if a == nil || b == nil {
		return false
	}
	av, bv := reflect.ValueOf(a), reflect.ValueOf(b)
	return av.Kind() == reflect.Pointer && bv.Kind() == reflect.Pointer && av.Pointer() == bv.Pointer()
}

// drawPicker draws the filter input dialog every picker shares: a title,
// the filter input, an optional header explaining the list, and the list
// itself - or the empty-state row when there is nothing to list. It
// records where the list landed, so the picker's pointer gestures can
// resolve rows.
func drawPicker(scr uv.Screen, area uv.Rectangle, t *styles.Styles, input *textinput.Model, l *list.FilterableList, layout pickerLayout, state *pickerState) *tea.Cursor {
	width := DialogWidth(t, area)
	innerWidth := DialogInnerWidth(t, width)

	input.SetWidth(dialogInputTextWidth(t, *input, innerWidth))

	headerHeight := 0
	if layout.header != "" {
		headerHeight = lipgloss.Height(layout.header)
	}
	// The panel never grows past the layout's max height, so measuring
	// only up to that cap keeps sizing proportional to the viewport
	// rather than the whole (possibly long) list: a filter keystroke
	// renders a viewport's worth of rows, not every row.
	rowCap := max(layout.maxHeight, 1)
	listRows := l.HeightAtMost(rowCap)
	emptyRows := pickerEmptyStateRows(listRows, layout.header)
	height := pickerHeight(t, area, layout.minHeight, layout.maxHeight, max(listRows, emptyRows)+headerHeight)
	listHeight, _, _ := sizeDialogList(t, l, innerWidth, height-headerHeight, listRows)

	rc := NewRenderContext(t, width)
	rc.Title = layout.title
	rc.TitleInfo = layout.titleInfo
	rc.AddInput(input.View())
	rc.AddPart(layout.header)

	bodyPart := -1
	switch {
	case emptyRows > 0:
		rc.AddPart(t.Dialog.SecondaryText.Width(innerWidth).Render(pickerEmptyText))
	case listHeight > 0:
		overflow := l.Overflows(listHeight)
		if !overflow {
			// Everything fits: open at the top rather than scrolled to
			// wherever the selection happens to be.
			l.ScrollToTop()
		} else {
			state.scrollToSelection(l)
		}
		bodyPart = len(rc.Parts)
		listView := t.Dialog.List.Height(listHeight).Render(l.Render())
		// The scrollbar thumb needs the exact content height, which is
		// O(list length). Compute it only on a settled frame; while a
		// filter is still being typed the bounded overflow check above
		// already knows the list scrolls, so the thumb waits for typing
		// to stop rather than re-rendering every row per keystroke.
		if overflow && !state.settling {
			listView = joinScrollbar(t, listView, listHeight, l.TotalHeight(), listHeight, l.Offset())
		}
		rc.AddPart(listView)
	}

	view := rc.Render()
	state.area = pickerBodyArea(area, view, rc, bodyPart, l)
	cur := DialogCursor(t, view, input.Cursor())
	DrawCenterCursor(scr, area, view, cur)
	return cur
}

// pickerEmptyText is what a picker says when the filter leaves it with
// nothing to show.
const pickerEmptyText = "No matches."

// pickerEmptyStateRows is how many rows a picker's empty state takes: one
// when the list has nothing to show and no header explaining it, none
// otherwise.
func pickerEmptyStateRows(listRows int, header string) int {
	if listRows == 0 && header == "" {
		return 1
	}
	return 0
}

type simplePicker[T any] struct {
	pickerState

	com   *common.Common
	list  *list.FilterableList
	input textinput.Model

	id        ID
	title     string
	minHeight int
	maxHeight int
	onSelect  func(value T) Action
	onMove    func(cmd tea.Cmd) Action

	keyMap struct {
		Select   key.Binding
		Next     key.Binding
		Previous key.Binding
		Close    key.Binding
	}
}

var _ Dialog = (*simplePicker[string])(nil)

func newSimplePicker[T any](
	com *common.Common,
	id ID,
	title string,
	minHeight, maxHeight int,
	onSelect func(value T) Action,
	onMove func(cmd tea.Cmd) Action,
) *simplePicker[T] {
	p := &simplePicker[T]{
		com:       com,
		id:        id,
		title:     title,
		minHeight: minHeight,
		maxHeight: maxHeight,
		onSelect:  onSelect,
		onMove:    onMove,
	}

	p.list = list.NewFilterableList()
	p.list.Focus()

	p.input = textinput.New()
	p.input.SetVirtualCursor(false)
	p.input.Placeholder = "Type to filter"
	p.input.SetStyles(com.Styles.TextInput)
	p.input.Focus()

	km := dialogKeys()
	p.keyMap.Select = km.Select
	p.keyMap.Next = km.Next
	p.keyMap.Previous = km.Previous
	p.keyMap.Close = km.Close
	return p
}

func carryCmd(cmd tea.Cmd) Action {
	return ActionCmd{cmd}
}

func newOptionPicker(
	com *common.Common,
	id ID,
	title string,
	minHeight, maxHeight int,
	options []pickerOption,
	current string,
	onSelect func(value string) Action,
) *simplePicker[string] {
	p := newSimplePicker(com, id, title, minHeight, maxHeight, onSelect, carryCmd)
	items := make([]list.FilterableItem, 0, len(options))
	selected := 0
	for i, opt := range options {
		items = append(items, NewPickerItem(com.Styles, opt.value, opt.title, ""))
		if opt.value == current {
			selected = i
		}
	}
	p.list.SetItems(items...)
	p.list.SetSelected(selected)
	p.list.ScrollToSelected()
	return p
}

// ID implements [Dialog].
func (p *simplePicker[T]) ID() ID {
	return p.id
}

func (p *simplePicker[T]) selected() (T, bool) {
	var zero T
	item, ok := p.list.SelectedItem().(PickerItem)
	if !ok || item == nil {
		return zero, false
	}
	value, ok := item.Value().(T)
	return value, ok
}

// confirmSelection chooses the selected row, the way enter does.
func (p *simplePicker[T]) confirmSelection() Action {
	if value, ok := p.selected(); ok {
		return p.onSelect(value)
	}
	return nil
}

// HandleMsg implements [Dialog].
func (p *simplePicker[T]) HandleMsg(msg tea.Msg) Action {
	switch msg := msg.(type) {
	case tea.KeyPressMsg:
		switch {
		case key.Matches(msg, p.keyMap.Close):
			return ActionClose{}
		case key.Matches(msg, p.keyMap.Previous):
			p.list.Focus()
			selectPrevWrap(p.list)
			return p.onMove(nil)
		case key.Matches(msg, p.keyMap.Next):
			p.list.Focus()
			selectNextWrap(p.list)
			return p.onMove(nil)
		case key.Matches(msg, p.keyMap.Select):
			if action := p.confirmSelection(); action != nil {
				return action
			}
		default:
			cmd, changed := filterInput(&p.input, msg, applyListFilter(p.list))
			if changed {
				return p.onMove(tea.Batch(cmd, p.beginFilterTyping()))
			}
			return ActionCmd{cmd}
		}
	case pickerSettleMsg:
		p.settleFilterTyping(msg)
		return nil
	case common.CoalescedWheelMsg, tea.MouseMotionMsg, tea.MouseClickMsg:
		return p.handleMouse(msg, p.list, p.confirmSelection)
	}
	return nil
}

// Draw implements [Dialog].
func (p *simplePicker[T]) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	return drawPicker(scr, area, p.com.Styles, &p.input, p.list, pickerLayout{
		title:     p.title,
		minHeight: p.minHeight,
		maxHeight: p.maxHeight,
	}, &p.pickerState)
}

// ShortHelp implements [help.KeyMap].
func (p *simplePicker[T]) ShortHelp() []key.Binding {
	return []key.Binding{
		p.keyMap.Next,
		p.keyMap.Previous,
		p.keyMap.Select,
		p.keyMap.Close,
	}
}

// FullHelp implements [help.KeyMap].
func (p *simplePicker[T]) FullHelp() [][]key.Binding {
	return [][]key.Binding{p.ShortHelp()}
}
