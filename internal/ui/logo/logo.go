// Package logo renders a Harness wordmark in a stylized way.
package logo

import (
	"image/color"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// MarksFor returns the mark vocabulary a display draws with: the ASCII
// marks when the icon set asks for printable glyphs, else the Unicode
// wordmark. Both the landing screen and the exit banner read it, so the
// two can never disagree about what a terminal can show.
func MarksFor(display styles.Display) Marks {
	if display.Icons == config.IconSetASCII {
		return ASCIIMarks
	}
	return UnicodeMarks
}

// Marks are the glyphs a logo is drawn from, widest first: the block
// wordmark, the block letter, and a plain-text mark for widths that fit
// neither. A mark set is a value so a caller picks Unicode or ASCII as one
// whole vocabulary instead of the package scattering alternatives.
type Marks struct {
	Wordmark string // the full wordmark, one block-art line per row
	Letter   string // the standalone letter mark
	Text     string // plain text, for widths too narrow for block art
}

var (
	// UnicodeMarks is the default block-art wordmark.
	UnicodeMarks = Marks{
		Wordmark: `██╗  ██╗ █████╗ ██████╗ ███╗   ██╗███████╗███████╗███████╗
██║  ██║██╔══██╗██╔══██╗████╗  ██║██╔════╝██╔════╝██╔════╝
███████║███████║██████╔╝██╔██╗ ██║█████╗  ███████╗███████╗
██╔══██║██╔══██║██╔══██║██║╚██╗██║██╔══╝  ╚════██║╚════██║
██║  ██║██║  ██║██║  ██║██║ ╚████║███████╗███████╗███████║
╚═╝  ╚═╝╚═╝  ╚═╝╚═╝  ╚═╝╚═╝  ╚═══╝╚══════╝╚══════╝╚══════╝`,
		Letter: `██╗  ██╗
██║  ██║
███████║
██╔══██║
██║  ██║
╚═╝  ╚═╝`,
		Text: "Harness",
	}

	// ASCIIMarks is the fallback for terminals that cannot render block
	// art: the wordmark and letter collapse to plain text.
	ASCIIMarks = Marks{
		Wordmark: "Harness",
		Letter:   "H",
		Text:     "H",
	}
)

// Opts are the options for rendering the Harness logo.
type Opts struct {
	TitleColorA  color.Color // left gradient ramp point
	TitleColorB  color.Color // right gradient ramp point
	VersionColor color.Color // version text color
	Width        int         // width of the rendered logo, used for truncation
	Marks        Marks       // glyph vocabulary; the zero value is UnicodeMarks
}

// marks returns the caller's mark set, defaulting to the Unicode wordmark.
func (o Opts) marks() Marks {
	if o.Marks == (Marks{}) {
		return UnicodeMarks
	}
	return o.Marks
}

// Render renders the Harness logo: the wordmark with the version
// right-aligned in the meta row above it. A mark that does not fit Width
// falls back to the next, narrower mark.
func Render(base lipgloss.Style, version string, o Opts) string {
	marks := o.marks()
	// Truncating a wordmark that does not fit slices its block glyphs mid
	// cell, leaving broken half letters, so fall back to the narrower
	// marks instead.
	mark := marks.Wordmark
	if !fits(mark, o.Width) {
		mark = marks.Letter
	}
	if !fits(mark, o.Width) {
		mark = marks.Text
	}
	markWidth := lipgloss.Width(firstLine(mark))
	painted := gradientMark(base, mark, o.TitleColorA, o.TitleColorB)

	// Version, right-aligned in the meta row above the mark.
	version = ansi.Truncate(version, markWidth, "…") // truncate version if too long.
	gap := max(0, markWidth-lipgloss.Width(version))
	metaRow := strings.Repeat(" ", gap) + lipgloss.NewStyle().Foreground(o.VersionColor).Render(version)
	return truncateLines(strings.TrimSpace(metaRow+"\n"+painted), o.Width)
}

// RenderMark renders the block letter mark painted with the title
// gradient - the single source for every surface that shows the
// standalone "H".
func RenderMark(base lipgloss.Style, o Opts) string {
	marks := o.marks()
	mark := marks.Letter
	if !fits(mark, o.Width) {
		mark = marks.Text
	}
	return truncateLines(gradientMark(base, mark, o.TitleColorA, o.TitleColorB), o.Width)
}

// fits reports whether a mark is narrow enough for width; a width of zero
// means no limit.
func fits(mark string, width int) bool {
	return width <= 0 || lipgloss.Width(firstLine(mark)) <= width
}

// firstLine returns the first row of a mark, whose width is the mark's.
func firstLine(mark string) string {
	line, _, _ := strings.Cut(mark, "\n")
	return line
}

// gradientMark paints each line of a block-letter mark with the title
// gradient so the color ramps left to right across the glyphs.
func gradientMark(base lipgloss.Style, mark string, colorA, colorB color.Color) string {
	b := new(strings.Builder)
	for line := range strings.SplitSeq(mark, "\n") {
		b.WriteString(styles.ApplyForegroundGrad(base, line, colorA, colorB))
		b.WriteByte('\n')
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// truncateLines truncates every line of a multi-line string to width.
// A block mark is several rows of art, and ansi.Truncate cuts a single
// line, so each row is cut to keep the mark inside a narrow surface.
func truncateLines(s string, width int) string {
	if width <= 0 {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		lines[i] = ansi.Truncate(line, width, "")
	}
	return strings.Join(lines, "\n")
}
