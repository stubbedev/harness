package diffview

import (
	"image/color"
	"math"

	"charm.land/lipgloss/v2"
)

// WCAGAA is the WCAG contrast ratio for normal text against its
// background. Every diff foreground must clear it, and it is the single
// threshold both the palette builder and its tests measure against.
const WCAGAA = 4.5

// ContrastRatio returns the WCAG contrast ratio between two colors.
func ContrastRatio(a, b color.Color) float64 {
	la, lb := relativeLuminance(a), relativeLuminance(b)
	return (max(la, lb) + 0.05) / (min(la, lb) + 0.05)
}

// relativeLuminance returns the WCAG relative luminance of a color.
func relativeLuminance(c color.Color) float64 {
	r, g, b, _ := c.RGBA()
	linear := func(v uint32) float64 {
		s := float64(v) / math.MaxUint16
		if s <= 0.04045 {
			return s / 12.92
		}
		return math.Pow((s+0.055)/1.055, 2.4)
	}
	return 0.2126*linear(r) + 0.7152*linear(g) + 0.0722*linear(b)
}

// LineStyle defines the styles for a given line type in the diff view.
type LineStyle struct {
	LineNumber lipgloss.Style
	Symbol     lipgloss.Style
	Code       lipgloss.Style
}

// Style defines the overall style for the diff view, including styles for
// different line types such as divider, missing, equal, insert, and delete
// lines.
type Style struct {
	DividerLine LineStyle
	MissingLine LineStyle
	EqualLine   LineStyle
	InsertLine  LineStyle
	DeleteLine  LineStyle
	Filename    LineStyle
}

// Palette holds the semantic colors a diff [Style] is built from. The fields
// are a theme's own tokens - its success and error colors, foregrounds and
// backgrounds - rather than diff-specific literals, so every diff surface
// follows the theme it was handed.
type Palette struct {
	DividerFg, DividerBg         color.Color // Hunk and file-name gutter.
	DividerCodeFg, DividerCodeBg color.Color // Hunk header text.
	GutterFg, GutterBg           color.Color // Line numbers of unchanged lines.
	MissingFg                    color.Color // Line numbers of missing lines.
	Text, TextBg                 color.Color // Code of unchanged lines.
	InsertFg, InsertNumBg        color.Color // Inserted gutter and line numbers.
	InsertBg                     color.Color // Inserted code.
	DeleteFg, DeleteNumBg        color.Color // Deleted gutter and line numbers.
	DeleteBg                     color.Color // Deleted code.
}

// Style builds the diff styles for the palette.
func (p Palette) Style() Style {
	s := lipgloss.NewStyle
	return Style{
		DividerLine: LineStyle{
			LineNumber: s().Foreground(p.DividerFg).Background(p.DividerBg),
			Code:       s().Foreground(p.DividerCodeFg).Background(p.DividerCodeBg),
		},
		MissingLine: LineStyle{
			LineNumber: s().Foreground(p.MissingFg).Background(p.GutterBg),
			Code:       s().Foreground(p.MissingFg).Background(p.GutterBg),
		},
		EqualLine: LineStyle{
			LineNumber: s().Foreground(p.GutterFg).Background(p.GutterBg),
			Code:       s().Foreground(p.Text).Background(p.TextBg),
		},
		InsertLine: LineStyle{
			LineNumber: s().Foreground(p.InsertFg).Background(p.InsertNumBg),
			Symbol:     s().Foreground(p.InsertFg).Background(p.InsertBg),
			Code:       s().Foreground(p.Text).Background(p.InsertBg),
		},
		DeleteLine: LineStyle{
			LineNumber: s().Foreground(p.DeleteFg).Background(p.DeleteNumBg),
			Symbol:     s().Foreground(p.DeleteFg).Background(p.DeleteBg),
			Code:       s().Foreground(p.Text).Background(p.DeleteBg),
		},
		Filename: LineStyle{
			LineNumber: s().Foreground(p.DividerFg).Background(p.DividerBg),
			Code:       s().Foreground(p.DividerFg).Background(p.DividerBg),
		},
	}
}

// DefaultLightStyle provides a default light theme style for the diff view.
//
// The defaults are the zero-configuration fallback: this package cannot
// import the theme palette (the styles package builds its Diff from here), so
// a themed surface passes [Palette] instead. Their foregrounds are dark enough
// to read on the light backgrounds they sit on.
func DefaultLightStyle() Style {
	return Palette{
		DividerFg:     lipgloss.Color("#2B2B36"),
		DividerBg:     lipgloss.Color("#CFE0FF"),
		DividerCodeFg: lipgloss.Color("#2B2B36"),
		DividerCodeBg: lipgloss.Color("#DCE8FF"),
		GutterFg:      lipgloss.Color("#4D4C57"),
		GutterBg:      lipgloss.Color("#ECEBF0"),
		MissingFg:     lipgloss.Color("#4D4C57"),
		Text:          lipgloss.Color("#201F26"),
		TextBg:        lipgloss.Color("#F7F6FB"),
		InsertFg:      lipgloss.Color("#1B5E20"),
		InsertNumBg:   lipgloss.Color("#C8E6C9"),
		InsertBg:      lipgloss.Color("#E8F5E9"),
		DeleteFg:      lipgloss.Color("#7F1D1D"),
		DeleteNumBg:   lipgloss.Color("#FFCDD2"),
		DeleteBg:      lipgloss.Color("#FFEBEE"),
	}.Style()
}

// DefaultDarkStyle provides a default dark theme style for the diff view.
func DefaultDarkStyle() Style {
	return Palette{
		DividerFg:     lipgloss.Color("#BFBCC8"),
		DividerBg:     lipgloss.Color("#2D2C36"),
		DividerCodeFg: lipgloss.Color("#BFBCC8"),
		DividerCodeBg: lipgloss.Color("#3331B2"),
		GutterFg:      lipgloss.Color("#ECEBF0"),
		GutterBg:      lipgloss.Color("#3A3943"),
		MissingFg:     lipgloss.Color("#BFBCC8"),
		Text:          lipgloss.Color("#F7F6FB"),
		TextBg:        lipgloss.Color("#201F26"),
		InsertFg:      lipgloss.Color("#0ADCD9"),
		InsertNumBg:   lipgloss.Color("#293229"),
		InsertBg:      lipgloss.Color("#303A30"),
		DeleteFg:      lipgloss.Color("#FF6BA3"),
		DeleteNumBg:   lipgloss.Color("#332929"),
		DeleteBg:      lipgloss.Color("#3A3030"),
	}.Style()
}
