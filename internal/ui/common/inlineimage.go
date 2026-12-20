package common

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"hash/fnv"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"strings"

	"github.com/stubbedev/harness/internal/ui/styles"
)

type InlineImage struct {
	Name      string
	MediaType string
	Data      []byte
	Width     int
	Height    int
	key       uint64
}

func NewInlineImage(name, mediaType string, data []byte) (InlineImage, error) {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return InlineImage{}, fmt.Errorf("read %s header of %q: %w", mediaType, name, err)
	}
	h := fnv.New64a()
	_, _ = h.Write(data)
	return InlineImage{
		Name:      name,
		MediaType: mediaType,
		Data:      data,
		Width:     cfg.Width,
		Height:    cfg.Height,
		key:       h.Sum64(),
	}, nil
}

func NewInlineImageBase64(name, mediaType, encoded string) (InlineImage, error) {
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return InlineImage{}, fmt.Errorf("decode base64 %s data of %q: %w", mediaType, name, err)
	}
	return NewInlineImage(name, mediaType, data)
}

func (i InlineImage) Key() uint64 {
	return i.key
}

func (i InlineImage) Size() int64 {
	return int64(len(i.Data))
}

func (i InlineImage) Format() string {
	_, sub, ok := strings.Cut(i.MediaType, "/")
	if !ok {
		return i.MediaType
	}
	return sub
}

func ImageCaption(sty *styles.Styles, img InlineImage) string {
	marks := sty.Display.Marks()
	sep := " " + marks.Separator + " "
	return sty.Tool.MediaType.Render(img.Format()) + sep +
		sty.Tool.ResourceSize.Render(FormatBytes(img.Size())) + sep +
		sty.Tool.ResourceSize.Render(fmt.Sprintf("%d%s%d", img.Width, marks.Times, img.Height))
}

type CellBox struct {
	Cols, Rows int
}

// kittyMaxCells keeps a placement within the placeholder diacritics
// table, which encodes row and column indices up to 296.
const kittyMaxCells = 256

func (i InlineImage) naturalBox(cell CellSize) CellBox {
	return CellBox{Cols: ceilDiv(i.Width, cell.Width), Rows: ceilDiv(i.Height, cell.Height)}
}

func (i InlineImage) fit(cell CellSize, maxCols, maxRows int) CellBox {
	maxCols = min(maxCols, kittyMaxCells)
	maxRows = min(maxRows, kittyMaxCells)
	if maxCols < 1 || maxRows < 1 {
		return CellBox{}
	}
	pxPerCol := float64(cell.Width)
	pxPerRow := float64(cell.Height)
	aspect := float64(i.Width) / float64(i.Height)
	rows := maxRows
	cols := roundAtLeastOne(float64(rows) * pxPerRow * aspect / pxPerCol)
	if cols > maxCols {
		cols = maxCols
		rows = roundAtLeastOne(float64(cols) * pxPerCol / aspect / pxPerRow)
	}
	return CellBox{Cols: cols, Rows: rows}
}

func ceilDiv(a, b int) int {
	return (a + b - 1) / b
}

func roundAtLeastOne(v float64) int {
	return max(1, int(v+0.5))
}

// maxTransmitSide bounds the pixels sent to the terminal: the image is
// shown at most at terminal size, and the terminal holds every image in
// memory for the session.
const maxTransmitSide = 2048

func downscale(m image.Image, limit int) image.Image {
	b := m.Bounds()
	factor := ceilDiv(max(b.Dx(), b.Dy()), limit)
	if factor <= 1 {
		return m
	}
	out := image.NewNRGBA(image.Rect(0, 0, ceilDiv(b.Dx(), factor), ceilDiv(b.Dy(), factor)))
	for y := range out.Rect.Dy() {
		for x := range out.Rect.Dx() {
			var r, g, bl, a, n uint32
			for sy := b.Min.Y + y*factor; sy < min(b.Min.Y+(y+1)*factor, b.Max.Y); sy++ {
				for sx := b.Min.X + x*factor; sx < min(b.Min.X+(x+1)*factor, b.Max.X); sx++ {
					c := color.NRGBAModel.Convert(m.At(sx, sy)).(color.NRGBA)
					r += uint32(c.R)
					g += uint32(c.G)
					bl += uint32(c.B)
					a += uint32(c.A)
					n++
				}
			}
			out.SetNRGBA(x, y, color.NRGBA{R: uint8(r / n), G: uint8(g / n), B: uint8(bl / n), A: uint8(a / n)})
		}
	}
	return out
}
