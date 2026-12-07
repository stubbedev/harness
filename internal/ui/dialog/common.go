package dialog

import (
	"image"
	"image/color"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/list"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// filterableList is the filtering surface every filterable dialog
// list satisfies; list.FilterableList and the models list both route
// ClampScroll bounds a scroll offset to [0, max(0, totalLines-viewport)].
// Single source for the question dialogs, which re-derive the same
// arithmetic per dialog type before their own keep-visible extras.
func ClampScroll(offset, totalLines, viewport int) int {
	return min(max(0, offset), max(0, totalLines-viewport))
}

// dialogInputTextWidth returns the text-area width for a dialog input so
// that the input frame, its prompt (e.g. "❯ "), the text, and a trailing
// cursor cell all fit within contentWidth. The prompt is rendered outside
// the text area, so it must be subtracted or long values wrap past the
// dialog border.
func dialogInputTextWidth(t *styles.Styles, input textinput.Model, contentWidth int) int {
	const cursorPadding = 1
	return max(0, contentWidth-
		t.Dialog.InputPrompt.GetHorizontalFrameSize()-
		lipgloss.Width(input.Prompt)-
		cursorPadding)
}

// resizer is satisfied by any list type that accepts a viewport size. Both
// *list.List and *list.FilterableList (and wrappers embedding them)
// implement this. Callers report the content height themselves so a
// picker can pass a bounded height while typing instead of paying for the
// exact one on every keystroke.
type resizer interface {
	SetSize(width, height int)
}

// dialogChromeHeight returns the rendered height of an input dialog's
// chrome: the title, the input row, the separator rule between input
// and content, the placement frame, and any extra sections (e.g. the
// help row). The single source for every dialog that sizes its list
// against the available height, so adding a chrome row resizes them
// all together instead of drifting.
func dialogChromeHeight(t *styles.Styles, extra ...lipgloss.Style) int {
	height := dialogTitleHeight(t) + dialogInputHeight(t) +
		ActiveFrame(t).GetVerticalFrameSize()
	for _, section := range extra {
		height += section.GetVerticalFrameSize()
	}
	return height
}

// dialogTitleHeight returns the rendered height of the title row.
func dialogTitleHeight(t *styles.Styles) int {
	return t.Dialog.Title.GetVerticalFrameSize() + titleContentHeight
}

// dialogInputHeight returns the rendered height of the input row and
// the separator rule RenderContext.Render draws beneath (or above) it.
// Input-less dialogs render neither and must not reserve them.
func dialogInputHeight(t *styles.Styles) int {
	return ActiveInput(t).GetVerticalFrameSize() + inputContentHeight +
		separatorContentHeight
}

// sizeDialogList computes the list dimensions within a dialog and calls
// l.SetSize. It accounts for the title, the input row and its rule
// (withInput, exactly what RenderContext renders for dialogs with a
// filter input), the view frame and the list margin, so callers don't have to repeat
// the arithmetic. The scrollbar column is reserved only when content
// overflows the viewport.
//
// Returns listHeight, listTotalHeight, and listWidth for callers that need
// them (e.g. to pass to joinScrollbar or applyInfoColumnVisibility).
//
// Parameters:
//   - t: styles for frame/border measurements.
//   - l: the list to size.
//   - innerWidth: dialog content width (total minus View horizontal frame).
//   - dialogHeight: total dialog content height (already clamped).
//   - totalHeight: the list's content height the caller has measured. The
//     exact TotalHeight gives a correct scrollbar thumb; a bounded height
//     (see list.HeightAtMost) is enough to hug the content and reserve the
//     scrollbar column, which is what a picker passes while a filter is
//     still being typed.
//
// Every list dialog renders an input row, so its height is always part
// of the chrome.
func sizeDialogList(t *styles.Styles, l resizer, innerWidth, dialogHeight, totalHeight int) (listHeight, listTotalHeight, listWidth int) {
	chrome := dialogChromeHeight(t, t.Dialog.List)
	listHeight = max(0, dialogHeight-chrome)
	listTotalHeight = totalHeight
	// Hug the content: a short list shrinks its viewport — and with it the
	// panel — instead of padding blank rows out to the height cap.
	listHeight = min(listHeight, listTotalHeight)

	// Reserve one column for the scrollbar only when it will actually
	// show, so the list otherwise spans the full content width.
	scrollbarWidth := 0
	if listTotalHeight > listHeight {
		scrollbarWidth = 1
	}
	listWidth = max(0, innerWidth-scrollbarWidth)
	l.SetSize(listWidth, listHeight)
	return listHeight, listTotalHeight, listWidth
}

// pickerBodyArea returns the screen rectangle a list body occupies in a
// dialog frame just drawn: the body's row comes from the RenderContext
// that laid it out, and it is inset by the frames around it. Pointer
// events resolve rows through this, so a click lands on the row under it
// in every placement instead of on one derived from the chrome.
func pickerBodyArea(area uv.Rectangle, view string, rc *RenderContext, part int, l pickerRows) image.Rectangle {
	bodyStyle := rc.Styles.Dialog.List
	top := rc.PartTop(part)
	if top < 0 || l.Height() <= 0 || l.Width() <= 0 {
		return image.Rectangle{}
	}
	width, height := lipgloss.Size(view)
	anchor := AnchorRect(area, min(width, area.Dx()), min(height, area.Dy()))
	minX := anchor.Min.X +
		rc.ViewStyle.GetMarginLeft() + rc.ViewStyle.GetBorderLeftSize() + rc.ViewStyle.GetPaddingLeft() +
		bodyStyle.GetMarginLeft() + bodyStyle.GetBorderLeftSize() + bodyStyle.GetPaddingLeft()
	minY := anchor.Min.Y + top +
		bodyStyle.GetMarginTop() + bodyStyle.GetBorderTopSize() + bodyStyle.GetPaddingTop()
	return image.Rect(minX, minY, minX+l.Width(), minY+l.Height()).Intersect(anchor).Intersect(area)
}

// joinScrollbar appends a vertical scrollbar to the right of view when the
// content overflows its viewport, and returns view unchanged otherwise.
// contentSize is the total content height, viewportSize the visible height,
// and offset the current scroll position.
func joinScrollbar(t *styles.Styles, view string, height, contentSize, viewportSize, offset int) string {
	if sb := common.Scrollbar(t, height, contentSize, viewportSize, offset); sb != "" {
		return lipgloss.JoinHorizontal(lipgloss.Top, view, sb)
	}
	return view
}

// Maximum share of a list row width the secondary info column may take
// before it is hidden entirely, so it never crowds out the item name.
// Command shortcuts are small and non-essential, so they yield sooner
// than the larger, more useful session timestamps.
const (
	sessionInfoMaxPercent = 35
	commandInfoMaxPercent = 25
)

// infoColumnItem is a list item with a secondary info column (a session
// timestamp, a command shortcut) that can be hidden when space is tight.
type infoColumnItem interface {
	// InfoText returns the raw info string, or "" when there is none.
	InfoText() string
	// SetHideInfo toggles whether the info column is rendered.
	SetHideInfo(bool)
}

// applyInfoColumnVisibility hides the secondary info column across every
// item uniformly when its widest entry would take more than maxPercent of
// rowWidth, so item names keep their room. It returns once rowWidth grows
// enough for the widest entry to fit within the budget again.
func applyInfoColumnVisibility(items []list.Item, rowWidth, maxPercent int) {
	widest := 0
	for _, it := range items {
		if ic, ok := it.(infoColumnItem); ok {
			if info := ic.InfoText(); info != "" {
				widest = max(widest, lipgloss.Width(" "+info+" "))
			}
		}
	}
	hide := rowWidth > 0 && widest*100 > rowWidth*maxPercent
	for _, it := range items {
		if ic, ok := it.(infoColumnItem); ok {
			ic.SetHideInfo(hide)
		}
	}
}

// inputCursorIn positions a text-input cursor that sits under a one-line
// title and rowsAbove additional rendered rows, inside the given dialog
// and input frames. All dialog inputs place their cursor through here so
// the frame arithmetic lives in one place.
func inputCursorIn(cur *tea.Cursor, titleStyle, inputStyle, dialogStyle lipgloss.Style, rowsAbove int) *tea.Cursor {
	if cur == nil {
		return nil
	}
	const titleRows = 1
	return common.OffsetCursor(cur, 0, 0,
		inputStyle.GetBorderLeftSize()+
			inputStyle.GetMarginLeft()+
			inputStyle.GetPaddingLeft()+
			dialogStyle.GetBorderLeftSize()+
			dialogStyle.GetPaddingLeft()+
			dialogStyle.GetMarginLeft(),
		titleRows+
			titleStyle.GetVerticalFrameSize()+
			inputStyle.GetMarginTop()+
			inputStyle.GetBorderTopSize()+
			inputStyle.GetPaddingTop()+
			dialogStyle.GetPaddingTop()+
			dialogStyle.GetMarginTop()+
			dialogStyle.GetBorderTopSize()+
			rowsAbove)
}

// ActiveFrame returns the frame style dialogs wrap their content in for
// the active placement: the rounded floating box, or the full-width
// top-border-only panel of the bottom-anchored (which-key) mode.
func ActiveFrame(t *styles.Styles) lipgloss.Style {
	if placementTop() {
		return t.Dialog.View
	}
	return t.Dialog.ViewBottom
}

// ActiveInput returns the input-row style for the active placement. The
// bottom-anchored variant drops the bottom margin so the input is the
// panel's last line.
func ActiveInput(t *styles.Styles) lipgloss.Style {
	if placementTop() {
		return t.Dialog.InputPrompt
	}
	return t.Dialog.InputBottom
}

// DialogWidth returns a dialog's total width for area under the active
// placement: full width when bottom-anchored, otherwise clamped to
// defaultDialogMaxWidth inside the floating frame's borders.
func DialogWidth(t *styles.Styles, area uv.Rectangle) int {
	if placementTop() {
		return max(0, min(defaultDialogMaxWidth, area.Dx()-t.Dialog.View.GetHorizontalBorderSize()))
	}
	return max(0, area.Dx())
}

// DialogInnerWidth returns the content width inside a dialog of the given
// total width, for the active placement's frame.
func DialogInnerWidth(t *styles.Styles, width int) int {
	return max(0, width-ActiveFrame(t).GetHorizontalFrameSize())
}

// DialogHeightCeiling clamps a dialog's height to maxHeight within area
// for the active placement's frame.
func DialogHeightCeiling(t *styles.Styles, area uv.Rectangle, maxHeight int) int {
	if placementTop() {
		return max(0, min(maxHeight, area.Dy()-t.Dialog.View.GetVerticalBorderSize()))
	}
	return max(0, min(maxHeight, area.Dy()-t.Dialog.ViewBottom.GetVerticalBorderSize()))
}

func pickerHeight(t *styles.Styles, area uv.Rectangle, minHeight, maxHeight, contentHeight int) int {
	desired := dialogChromeHeight(t, t.Dialog.List) + contentHeight
	return min(max(minHeight, min(maxHeight, desired)), DialogHeightCeiling(t, area, maxHeight))
}

// closesWithRule reports whether a rendered dialog view closes with a
// rule line beneath the input row: bottom-anchored dialogs frame the
// input between two rules; floating dialogs close with the rounded
// border instead. Render draws it and DialogCursor counts it, so the
// cursor row can never drift off the input.
func closesWithRule() bool {
	return anchoredAtBottom()
}

// DialogCursor positions a text-input cursor for the active placement.
// Floating: the input sits under the title, and inputCursorIn's frame
// arithmetic applies. Bottom-anchored: the input row is self-spaced in
// the hand-assembled panel - it carries its own gutter, the frame's
// padding does not wrap it - so the offset reads the input style alone,
// and the input sits on the row above the closing rule.
func DialogCursor(t *styles.Styles, view string, cur *tea.Cursor) *tea.Cursor {
	if cur == nil {
		return nil
	}
	if placementTop() {
		return inputCursorIn(cur, t.Dialog.Title, t.Dialog.InputPrompt, t.Dialog.View, 0)
	}
	input := t.Dialog.InputBottom
	cur.Y = lipgloss.Height(view) - 1
	if closesWithRule() {
		cur.Y--
	}
	return common.OffsetCursor(cur, 0, 0,
		input.GetMarginLeft()+input.GetPaddingLeft()+input.GetBorderLeftSize(),
		0)
}

// RenderContext is a dialog rendering context that can be used to render
// common dialog layouts.
type RenderContext struct {
	// Styles is the styles to use for rendering.
	Styles *styles.Styles
	// TitleStyle is the style of the dialog title by default it uses Styles.Dialog.Title
	TitleStyle lipgloss.Style
	// ViewStyle is the style of the dialog title by default it uses Styles.Dialog.View
	ViewStyle lipgloss.Style
	// TitleGradientFromColor is the color the title gradient starts by default
	// its Styles.Dialog.TitleGradFromColor
	TitleGradientFromColor color.Color
	// TitleGradientToColor is the color the title gradient ends by default its
	// Styles.Dialog.TitleGradToColor
	TitleGradientToColor color.Color
	// Width is the total width of the dialog including any margins, borders,
	// and paddings.
	Width int
	// Gap is the gap between content parts. Zero means no gap.
	Gap int
	// Title is the title of the dialog. This will be styled using the default
	// dialog title style and prepended to the content parts slice.
	Title string
	// TitleInfo is additional information to display next to the title. This
	// part is displayed as is, any styling must be applied before setting this
	// field.
	TitleInfo string
	// Parts are the rendered parts of the dialog.
	Parts []string
	// Input is the raw input-row view. Render styles it with the active
	// input style and places it first among the content (floating) or as
	// the panel's last line (bottom-anchored). Set it with AddInput.
	Input string

	// partTops is where each part landed in the last rendered view, by
	// part index. Render sets it; read it with PartTop.
	partTops map[int]int
}

// NewRenderContext creates a new RenderContext with the provided styles and width.
func NewRenderContext(t *styles.Styles, width int) *RenderContext {
	return &RenderContext{
		Styles:                 t,
		TitleStyle:             t.Dialog.Title,
		ViewStyle:              ActiveFrame(t),
		TitleGradientFromColor: t.Dialog.TitleGradFromColor,
		TitleGradientToColor:   t.Dialog.TitleGradToColor,
		Width:                  width,
		Parts:                  []string{},
	}
}

// AddInput sets the dialog's input row from the raw input view (e.g.
// input.View()). Render applies the placement-appropriate prompt style.
func (rc *RenderContext) AddInput(inputView string) {
	rc.Input = inputView
}

// AddPart adds a rendered part to the dialog.
func (rc *RenderContext) AddPart(part string) {
	if len(part) > 0 {
		rc.Parts = append(rc.Parts, part)
	}
}

// PartTop returns the row within the view Render just returned where the
// part with the given index starts, or -1 when that part did not render.
// A dialog that answers pointer events in one of its parts reads the row
// from the frame it drew, so the hit test uses the geometry the user
// sees instead of re-deriving the chrome arithmetic.
func (rc *RenderContext) PartTop(index int) int {
	if top, ok := rc.partTops[index]; ok {
		return top
	}
	return -1
}

// Render renders the dialog using the provided context.
//
// Rows come in two kinds: gutter rows (title, content parts), which
// the active frame wraps with the content gutter, and self-spaced rows
// (the separator rules and the input row, whose style carries its own
// margins). In the bottom-anchored panel the rules run edge to edge
// and the panel opens with the border row rendered by the frame style
// itself, so the hand assembly cannot drift from it; the floating box
// wraps everything in its rounded border instead.
func (rc *RenderContext) Render() string {
	titleStyle := rc.TitleStyle
	dialogStyle := rc.ViewStyle.Width(rc.Width)

	type row struct {
		text   string
		gutter bool
		// part is the Parts index the row renders, or -1 for the
		// title, the gaps and the self-spaced rows.
		part int
	}
	var rows []row
	addGutter := func(texts ...string) {
		for _, text := range texts {
			rows = append(rows, row{text: text, gutter: true, part: -1})
		}
	}
	addPart := func(index int, text string) {
		rows = append(rows, row{text: text, gutter: true, part: index})
	}
	addSpaced := func(text string) {
		if text != "" {
			rows = append(rows, row{text: text, part: -1})
		}
	}

	if len(rc.Title) > 0 {
		contentWidth := rc.Width - dialogStyle.GetHorizontalFrameSize() -
			titleStyle.GetHorizontalFrameSize()
		titleInfo := rc.TitleInfo
		titleInfoWidth := lipgloss.Width(titleInfo)
		// Drop the title info entirely when it can't sit beside the title
		// text with at least a one-cell gap. Title info is often styled
		// (e.g. radio toggles with backgrounds and padding); truncating it
		// mid-segment leaves broken colored fragments, so hide it instead.
		if titleInfoWidth > 0 && lipgloss.Width(rc.Title)+1+titleInfoWidth > contentWidth {
			titleInfo = ""
			titleInfoWidth = 0
		}
		title := common.DialogTitle(rc.Styles, rc.Title,
			max(0, contentWidth-titleInfoWidth), rc.TitleGradientFromColor, rc.TitleGradientToColor)
		if len(titleInfo) > 0 {
			title += titleInfo
		}
		addGutter(titleStyle.Render(title))
		if rc.Gap > 0 {
			addGutter(make([]string, rc.Gap)...)
		}
	}

	// Input placement follows the anchoring: floating dialogs put the
	// input directly under the title; the bottom-anchored panel puts it on
	// the last line, below the options and help, framed by the rules.
	inputStyle := ActiveInput(rc.Styles)
	inputLast := anchoredAtBottom()
	// The separator rule sits between the input row and the content,
	// whichever side of the panel the placement puts them on. When it
	// renders it also replaces the input's breathing-room margin, so the
	// input is framed flush against the rules. Panel rules run edge to
	// edge; the floating box insets them to its content width.
	rule := ""
	if rc.Input != "" && len(rc.Parts) > 0 {
		ruleWidth := max(0, rc.Width-dialogStyle.GetHorizontalFrameSize())
		if inputLast {
			ruleWidth = rc.Width
		}
		rule = rc.Styles.Dialog.Rule.Render(strings.Repeat("─", ruleWidth))
		inputStyle = inputStyle.MarginBottom(0)
	}
	inputRow := ""
	if rc.Input != "" {
		inputRow = inputStyle.Render(rc.Input)
	}

	if inputRow != "" && !inputLast {
		addSpaced(inputRow)
		addSpaced(rule)
	}

	for i, p := range rc.Parts {
		if len(p) > 0 {
			addPart(i, p)
		}
		if rc.Gap > 0 && i < len(rc.Parts)-1 {
			addGutter(make([]string, rc.Gap)...)
		}
	}

	if inputRow != "" && inputLast {
		addSpaced(rule)
		addSpaced(inputRow)
		// The bottom-anchored panel closes with a rule beneath the
		// input; the floating box closes with its rounded border.
		if closesWithRule() {
			addSpaced(rule)
		}
	}

	// Record where each part starts. The rows flatten into view lines
	// one for one, offset by the border the frame style itself renders:
	// the panel's top border row when bottom-anchored, the floating
	// box's top border otherwise.
	rc.partTops = make(map[int]int, len(rc.Parts))
	top := 1
	if placementTop() {
		top = dialogStyle.GetBorderTopSize() + dialogStyle.GetPaddingTop()
	}
	for _, r := range rows {
		if r.part >= 0 {
			rc.partTops[r.part] = top
		}
		top += lipgloss.Height(r.text)
	}

	// Flatten: gutter runs are wrapped by the frame style in one go;
	// self-spaced rows pass through untouched.
	var lines []string
	var run []string
	flush := func() {
		if len(run) == 0 {
			return
		}
		if placementTop() {
			lines = append(lines, run...)
		} else {
			padded := dialogStyle.Border(lipgloss.Border{}, false, false, false, false)
			lines = append(lines, strings.Split(padded.Render(strings.Join(run, "\n")), "\n")...)
		}
		run = nil
	}
	for _, r := range rows {
		if r.gutter {
			run = append(run, r.text)
			continue
		}
		flush()
		lines = append(lines, r.text)
	}
	flush()

	switch {
	case placementTop():
		return dialogStyle.Render(strings.Join(lines, "\n"))
	default:
		return topBorderRow(rc.Styles, rc.Width) + "\n" + strings.Join(lines, "\n")
	}
}

// topBorderRow renders the bottom-anchored panel's top border row from
// the frame style itself, so hand-assembled panels cannot drift from
// the style that defines the border.
func topBorderRow(t *styles.Styles, width int) string {
	line, _, _ := strings.Cut(t.Dialog.ViewBottom.Width(width).Render(" "), "\n")
	return line
}

// wrapNavigable is a dialog list that circular selection can walk.
type wrapNavigable interface {
	IsSelectedFirst() bool
	IsSelectedLast() bool
	SelectFirst() bool
	SelectLast() bool
	SelectPrev() bool
	SelectNext() bool
	ScrollToTop()
	ScrollToBottom()
	ScrollToSelected()
}

// selectPrevWrap moves the selection up one item, wrapping from the first
// item to the last.
func selectPrevWrap(l wrapNavigable) {
	if l.IsSelectedFirst() {
		l.SelectLast()
		l.ScrollToBottom()
		return
	}
	l.SelectPrev()
	l.ScrollToSelected()
}

// selectNextWrap moves the selection down one item, wrapping from the last
// item to the first.
func selectNextWrap(l wrapNavigable) {
	if l.IsSelectedLast() {
		l.SelectFirst()
		l.ScrollToTop()
		return
	}
	l.SelectNext()
	l.ScrollToSelected()
}
