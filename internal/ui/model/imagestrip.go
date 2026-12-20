package model

import (
	"image"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/styles"
)

type stripImage struct {
	token string
	image common.InlineImage
}

type stripHit struct {
	minX, maxX int
	removeX    int
}

type renderedStrip struct {
	view string
	hits []stripHit
}

const stripGap = "  "

func (m *UI) refreshImageStrip() {
	m.strip = m.strip[:0]
	if len(m.inlineAttachments) == 0 {
		return
	}
	for _, reference := range m.presentReferences(m.textarea.Value()) {
		if img := m.inlineAttachments[reference].image; img != nil && img.decoded != nil {
			m.strip = append(m.strip, stripImage{token: reference, image: *img.decoded})
		}
	}
	m.wantStripThumbnails()
}

func (m *UI) decodeDraftImage(src *common.ImageSource) *draftImage {
	img := &draftImage{source: src}
	if m.draftImages == nil {
		m.draftImages = make(map[*common.ImageSource]*draftImage)
	}
	m.draftImages[src] = img
	m.imageDecodes = append(m.imageDecodes, common.DecodeImageCmd(src))
	return img
}

func (m *UI) resolveDraftImage(msg common.ImageDecodedMsg) bool {
	img, ok := m.draftImages[msg.Source]
	if !ok {
		return false
	}
	delete(m.draftImages, msg.Source)
	if msg.Err != nil {
		slog.Debug("Image attachment shows as its token only", "error", msg.Err)
		return true
	}
	decoded := msg.Image
	img.decoded = &decoded
	m.refreshImageStrip()
	return true
}

func (m *UI) wantStripThumbnails() {
	for _, entry := range m.strip {
		m.images.WantThumbnail(entry.image)
	}
}

func (m *UI) stripImages() []common.InlineImage {
	imgs := make([]common.InlineImage, len(m.strip))
	for i, entry := range m.strip {
		imgs[i] = entry.image
	}
	return imgs
}

func (m *UI) stripRows() int {
	if m.activeInline != nil || len(m.strip) == 0 {
		return 0
	}
	if !m.images.Enabled() {
		return 1
	}
	rows := 0
	for _, entry := range m.strip {
		rows = max(rows, m.images.ThumbnailBox(entry.image).Rows)
	}
	return rows + 1
}

// Lines carry their widths: placeholder cells are measured by the box
// they were laid out for, not by a width function guessing at them.
type stripBlock struct {
	lines  []string
	widths []int
	width  int
}

func stripLabel(sty *styles.Styles, entry stripImage, caption bool) (string, int) {
	marks := sty.Display.Marks()
	name := strings.Trim(entry.token, "[]")
	label := sty.Editor.ImageLabel.Render(name)
	if caption {
		label = sty.Editor.ImageStripChip.Render(name) + " " + common.ImageCaption(sty, entry.image)
	}
	text := label + " " + sty.Editor.ImageRemove.Render(marks.Times)
	return text, lipgloss.Width(text)
}

func renderImageStrip(sty *styles.Styles, store *common.ImageStore, entries []stripImage, rows, width int) renderedStrip {
	var blocks []stripBlock
	var hits []stripHit
	x := 0
	for i, entry := range entries {
		block, ok := newStripBlock(sty, store, entry, rows, width)
		if !ok || x+block.width > width {
			blocks = append(blocks, overflowBlock(sty, len(entries)-i, rows))
			break
		}
		hits = append(hits, stripHit{minX: x, maxX: x + block.width, removeX: x + block.widths[rows-1] - 1})
		blocks = append(blocks, block)
		x += block.width + len(stripGap)
	}
	lines := make([]string, rows)
	for row := range rows {
		var b strings.Builder
		for i, block := range blocks {
			if i > 0 {
				b.WriteString(stripGap)
			}
			b.WriteString(block.lines[row])
			if i < len(blocks)-1 {
				b.WriteString(strings.Repeat(" ", block.width-block.widths[row]))
			}
		}
		lines[row] = b.String()
	}
	return renderedStrip{view: strings.Join(lines, "\n"), hits: hits}
}

func newStripBlock(sty *styles.Styles, store *common.ImageStore, entry stripImage, rows, width int) (stripBlock, bool) {
	block := stripBlock{lines: make([]string, rows), widths: make([]int, rows)}
	if rows > 1 {
		cells, ok := store.Thumbnail(entry.image, width)
		if !ok {
			return stripBlock{}, false
		}
		box := store.ThumbnailBox(entry.image)
		thumb := strings.Split(cells, "\n")
		top := rows - 1 - len(thumb)
		for i, line := range thumb {
			block.lines[top+i] = line
			block.widths[top+i] = box.Cols
		}
	}
	label, labelWidth := stripLabel(sty, entry, rows == 1)
	block.lines[rows-1] = label
	block.widths[rows-1] = labelWidth
	block.width = slices.Max(block.widths)
	return block, true
}

func overflowBlock(sty *styles.Styles, remaining, rows int) stripBlock {
	label := sty.Editor.ImageLabel.Render("+" + strconv.Itoa(remaining))
	block := stripBlock{lines: make([]string, rows), widths: make([]int, rows)}
	block.lines[rows-1] = label
	block.widths[rows-1] = lipgloss.Width(label)
	block.width = block.widths[rows-1]
	return block
}

func (m *UI) renderStrip(width int) renderedStrip {
	return renderImageStrip(m.com.Styles, m.images, m.strip, m.stripRows(), width)
}

func (m *UI) stripRect() image.Rectangle {
	top := m.layout.editor.Min.Y + 1
	return image.Rect(m.layout.editor.Min.X, top, m.layout.editor.Max.X, top+m.stripRows())
}

func (m *UI) drawImageStrip(scr uv.Screen, area uv.Rectangle) uv.Rectangle {
	rows := m.stripRows()
	if rows == 0 {
		return area
	}
	strip := area
	strip.Max.Y = min(area.Max.Y, area.Min.Y+rows)
	uv.NewStyledString(m.renderStrip(strip.Dx()).view).Draw(scr, strip)
	area.Min.Y = strip.Max.Y
	return area
}

func (m *UI) clickImageStrip(msg tea.MouseClickMsg) bool {
	rect := m.stripRect()
	if msg.Button != uv.MouseLeft || !image.Pt(msg.X, msg.Y).In(rect) {
		return false
	}
	x := msg.X - rect.Min.X
	for i, hit := range m.renderStrip(rect.Dx()).hits {
		if x < hit.minX || x >= hit.maxX {
			continue
		}
		if x == hit.removeX && msg.Y == rect.Max.Y-1 {
			m.removeStripImage(m.strip[i].token)
			return true
		}
		m.openLightbox(m.stripImages(), m.strip[i].image)
		return true
	}
	return true
}

func (m *UI) removeStripImage(token string) {
	value := m.textarea.Value()
	before, _, ok := strings.Cut(value, token)
	if !ok {
		return
	}
	from := len([]rune(before))
	prevHeight := m.textarea.Height()
	m.deleteAsUnits(from, from+len([]rune(token)))
	m.updateHistoryDraft(value)
	_ = m.handleTextareaHeightChange(prevHeight)
}

// The textarea renders plain text, so chips restyle the cells it drew.
// Rows are read as one stream so a token the textarea soft-wrapped at
// one of its spaces is still found: wrapping keeps that space at the end
// of the row, where the trailing padding is trimmed with it.
func (m *UI) styleEditorChips(scr uv.Screen, area uv.Rectangle) {
	chips := m.chipPattern()
	if chips == nil {
		return
	}
	left := m.textareaContentLeft(area)
	right := min(area.Max.X, left+m.textarea.Width())
	var stream strings.Builder
	var cells []image.Point
	for y := area.Min.Y; y < area.Max.Y; y++ {
		if y > area.Min.Y {
			stream.WriteByte('\n')
			cells = append(cells, image.Pt(-1, -1))
		}
		var row strings.Builder
		var rowCells []image.Point
		for x := left; x < right; x++ {
			cell := scr.CellAt(x, y)
			if cell == nil || cell.Width == 0 {
				continue
			}
			row.WriteString(cell.Content)
			for range len(cell.Content) {
				rowCells = append(rowCells, image.Pt(x, y))
			}
		}
		text := strings.TrimRight(row.String(), " ")
		stream.WriteString(text)
		cells = append(cells, rowCells[:len(text)]...)
	}
	chip := m.com.Styles.Editor.ImageChip
	fg, bg := chip.GetForeground(), chip.GetBackground()
	for _, loc := range chips.FindAllStringIndex(stream.String(), -1) {
		last := image.Pt(-1, -1)
		for _, p := range cells[loc[0]:loc[1]] {
			if p.X < 0 || p == last {
				continue
			}
			last = p
			cell := *scr.CellAt(p.X, p.Y)
			cell.Style.Fg, cell.Style.Bg = fg, bg
			scr.SetCell(p.X, p.Y, &cell)
		}
	}
}

// chipPattern matches every paste token the draft holds, each of its
// spaces also matching the row break a soft wrap put there.
func (m *UI) chipPattern() *regexp.Regexp {
	var alternatives []string
	for reference, entry := range m.inlineAttachments {
		if !entry.strip {
			continue
		}
		words := strings.Split(reference, " ")
		for i, word := range words {
			words[i] = regexp.QuoteMeta(word)
		}
		alternatives = append(alternatives, strings.Join(words, "[ \n]"))
	}
	if len(alternatives) == 0 {
		return nil
	}
	slices.Sort(alternatives)
	return regexp.MustCompile(strings.Join(alternatives, "|"))
}

func (m *UI) textareaContentLeft(area uv.Rectangle) int {
	states := m.textarea.Styles()
	base := states.Blurred.Base
	if m.textarea.Focused() {
		base = states.Focused.Base
	}
	right := base.GetMarginRight() + base.GetPaddingRight() + base.GetBorderRightSize()
	return area.Max.X - right - m.textarea.Width()
}
