package dialog

import (
	"image"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// Every question form shares one layout grid, so a title, an option
// label, its description and an inline editor all start in the same
// column whatever the question type:
//
//	? Which database should the service use?
//
//	   1  PostgreSQL
//	      Relational, mature, what the rest of the stack uses.
//
//	   2  SQLite
//	   3  Redis
//
//	┃ ❯ Something else?
const (
	// questionMaxWidth caps the content so prose does not stretch
	// across a wide terminal.
	questionMaxWidth = 100
	// questionGutterCells is the width of the cursor bar column: "┃ "
	// on the rows of the option under the cursor, two cells everywhere
	// else.
	questionGutterCells = 2
	// questionMarkerCells is the width of an option's marker column,
	// which holds a quick-select digit, a radio, or a key hint.
	questionMarkerCells = 3
	// questionEditorPrompt is the prompt drawn before an inline
	// textarea's text.
	questionEditorPrompt = "❯ "
	// questionTextColumn is the column every line of prose shares: the
	// title, a description, an option's label and its description.
	questionTextColumn = questionGutterCells + questionMarkerCells
)

// The prompt's glyph is multi-byte, so its width is measured in cells
// rather than assumed: its byte length is not the room it takes.
var (
	questionPromptCells = ansi.StringWidth(questionEditorPrompt)
	// questionEditorTextCells is where a textarea's text starts: the
	// bar column, one space, and the editor's prompt.
	questionEditorTextCells = questionGutterCells + 1 + questionPromptCells
)

// questionRow is one visual row of a question. A row never contains a
// newline: the builders split their output into rows themselves.
type questionRow struct {
	text string
	// item is the option the row belongs to, or -1 for the header, the
	// fill-in and everything that is not part of an option. Clicks and
	// hover resolve through it.
	item int
}

// questionBodyBuilder renders the body at a width together with the
// hardware cursor of whichever inline editor is focused, in body-row
// coordinates. Components hand it to questionViewport.draw so height
// and drawing share a single layout.
type questionBodyBuilder func(width int) ([]questionRow, *tea.Cursor)

// questionLines accumulates rows for a component.
type questionLines struct {
	sty   *styles.Styles
	width int
	rows  []questionRow
}

func newQuestionLines(sty *styles.Styles, width int) *questionLines {
	return &questionLines{sty: sty, width: max(width, questionGutterCells+1)}
}

// add appends one row.
func (l *questionLines) add(text string, item int) {
	l.rows = append(l.rows, questionRow{text: text, item: item})
}

// blank appends an empty row.
func (l *questionLines) blank() {
	l.add("", -1)
}

// header appends the title and, when present, the description. The
// question glyph hangs in the gutter so that every line of prose
// starts in the same column as the option labels below it.
func (l *questionLines) header(title, description string, focused bool) {
	glyph := l.sty.Editor.PromptQuestionIconBlurred.Render("?")
	if focused {
		glyph = l.sty.Editor.PromptQuestionIconFocused.Render("?")
	}
	indent := strings.Repeat(" ", questionTextColumn)
	textWidth := l.contentWidth(questionTextColumn)

	for i, ln := range strings.Split(wrapIndent(title, textWidth, indent), "\n") {
		text := indent + l.sty.Editor.QuestionTitle.Render(ln)
		if i == 0 {
			text = glyph + strings.Repeat(" ", questionTextColumn-1) + l.sty.Editor.QuestionTitle.Render(ln)
		}
		l.add(text, -1)
	}
	l.blank()

	if description != "" {
		for ln := range strings.SplitSeq(renderQuestionDescription(l.sty, description, textWidth), "\n") {
			l.add(indent+ln, -1)
		}
		l.blank()
	}
}

// item appends an option: the marker and label on the first row, then
// the description indented under the label. active lights the cursor
// bar; the labelStyle styles the label.
func (l *questionLines) item(idx int, marker string, labelStyle lipgloss.Style, label, description string, active bool) {
	bar := l.bar(active)
	indent := strings.Repeat(" ", questionMarkerCells)
	textWidth := l.contentWidth(questionGutterCells + questionMarkerCells)

	for i, ln := range strings.Split(wrapIndent(label, textWidth, indent), "\n") {
		text := bar + indent + labelStyle.Render(ln)
		if i == 0 {
			text = bar + marker + strings.Repeat(" ", questionMarkerCells-1) + labelStyle.Render(ln)
		}
		l.add(text, idx)
	}

	if description != "" {
		for ln := range strings.SplitSeq(wrapIndent(description, textWidth, ""), "\n") {
			l.add(bar+indent+l.sty.Editor.QuestionBody.Render(ln), idx)
		}
	}
}

// editor appends an inline textarea's rows under the cursor bar and
// returns the body row its first line landed on. lines are the
// textarea's own rows; the prompt and the continuation indent are
// added here so every editor aligns the same way.
func (l *questionLines) editor(lines []string, item int, active bool) int {
	bar := l.bar(active)
	first := len(l.rows)
	indent := strings.Repeat(" ", questionPromptCells)
	for j, ln := range lines {
		prefix := questionEditorPrompt
		if j > 0 {
			prefix = indent
		}
		l.add(bar+" "+prefix+ln, item)
	}
	return first
}

// note appends an editing note's rows flush with the left edge, so the
// note reads as a remark on the form rather than as an option.
func (l *questionLines) note(lines []string) int {
	first := len(l.rows)
	indent := strings.Repeat(" ", questionPromptCells)
	for j, ln := range lines {
		prefix := questionEditorPrompt
		if j > 0 {
			prefix = indent
		}
		l.add(prefix+ln, -1)
	}
	return first
}

// result returns the accumulated rows.
func (l *questionLines) result() []questionRow { return l.rows }

// bar returns the cursor bar column for the rows of an option.
func (l *questionLines) bar(active bool) string {
	if active {
		return l.sty.Editor.QuestionCursorBar.Render("┃") + " "
	}
	return strings.Repeat(" ", questionGutterCells)
}

// contentWidth is the room left on a row that starts after gutter
// cells.
func (l *questionLines) contentWidth(gutter int) int {
	return max(l.width-gutter, 1)
}

// questionViewport holds the scroll state of one question body.
type questionViewport struct {
	sty    *styles.Styles
	offset int
	width  int
	rows   []questionRow
	area   uv.Rectangle
}

// draw builds the body at the area's width, scrolls to keep the row
// carrying its cursor in view, and blits the window. The returned
// cursor is relative to area, as the inline editor contract requires.
func (v *questionViewport) draw(scr uv.Screen, area uv.Rectangle, build questionBodyBuilder) *tea.Cursor {
	v.area = area
	v.width = min(area.Dx(), questionMaxWidth)
	viewport := area.Dy()

	rows, cursor := build(v.width)
	showScrollbar := viewport > 0 && len(rows) > viewport
	if showScrollbar && v.width > questionGutterCells+1 {
		v.width--
		rows, cursor = build(v.width)
	}
	v.rows = rows

	v.offset = ClampScroll(v.offset, len(rows), viewport)
	if cursor != nil {
		if cursor.Y < v.offset {
			v.offset = cursor.Y
		} else if cursor.Y >= v.offset+viewport {
			v.offset = cursor.Y - viewport + 1
		}
		v.offset = ClampScroll(v.offset, len(rows), viewport)
	}

	for screenRow := range viewport {
		idx := v.offset + screenRow
		if idx >= len(rows) {
			break
		}
		if text := rows[idx].text; text != "" {
			y := area.Min.Y + screenRow
			uv.NewStyledString(text).Draw(scr, image.Rect(area.Min.X, y, area.Min.X+v.width, y+1))
		}
	}

	if showScrollbar {
		if sb := common.Scrollbar(v.sty, viewport, len(rows), viewport, v.offset); sb != "" {
			x := area.Max.X - 1
			uv.NewStyledString(sb).Draw(scr, image.Rect(x, area.Min.Y, x+1, area.Min.Y+viewport))
		}
	}

	if cursor == nil {
		return nil
	}
	out := common.OffsetCursor(cursor, 0, -v.offset, 0, 0)
	if out.Y < 0 || out.Y >= viewport || out.X >= v.width {
		return nil
	}
	return out
}

// hit resolves a screen point to the option it landed on, or -1. It
// answers from the last drawn frame, so a click always lands on what
// the user saw.
func (v *questionViewport) hit(x, y int) int {
	if v.width == 0 || y < v.area.Min.Y || y >= v.area.Max.Y {
		return -1
	}
	if x < v.area.Min.X || x >= v.area.Min.X+v.width {
		return -1
	}
	idx := v.offset + (y - v.area.Min.Y)
	if idx < 0 || idx >= len(v.rows) {
		return -1
	}
	return v.rows[idx].item
}

// questionHeightAt reports how many rows the body occupies at width.
func questionHeightAt(build questionBodyBuilder, width int) int {
	rows, _ := build(min(width, questionMaxWidth))
	return len(rows)
}

// wrapIndent wraps text at width and prefixes every continuation line
// with indent so multi-line content aligns under the first line's
// content rather than flush left.
func wrapIndent(text string, width int, indent string) string {
	wrapped := ansi.Wrap(text, max(width, 1), "")
	lines := strings.Split(wrapped, "\n")
	for i := 1; i < len(lines); i++ {
		lines[i] = indent + lines[i]
	}
	return strings.Join(lines, "\n")
}
