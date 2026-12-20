package common

import (
	"bytes"
	"fmt"
	"image"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"

	"github.com/stubbedev/harness/internal/config"
)

// thumbnailMaxCols bounds a thumbnail's width independently of the
// space it is drawn in, so its placement is known before it renders.
const thumbnailMaxCols = 64

// Placeholder cells address an image through their 256-colour
// foreground and a third diacritic for the ID's top byte. Indices below
// 16 are written as basic SGR colours, which kitty does not read as an
// ID, so the low byte runs over the 240 extended indices.
const (
	imageIDLowFirst = 16
	imageIDLowCount = 256 - imageIDLowFirst
	placementIDMax  = 255
)

type GraphicsConfig struct {
	Protocol GraphicsProtocol
	Cell     CellSize
	Rows     int
	Tmux     bool
}

// ImageStore draws inline images; a nil store draws none, so a surface
// built without one shows alt text.
type ImageStore struct {
	cfg    GraphicsConfig
	seq    uint32
	images map[uint64]*storedImage
	jobs   []encodeJob
	outbox strings.Builder
	queued []placementRef
}

type imageState uint8

const (
	imageEncoding imageState = iota
	imageEncoded
	imageSending
	imageTransmitted
	imageFailed
)

type storedImage struct {
	id            uint32
	state         imageState
	placements    map[CellBox]*placement
	nextPlacement uint8
}

type placement struct {
	id     uint8
	queued bool
	live   bool
}

type placementRef struct {
	key uint64
	box CellBox
}

type encodeJob struct {
	img  InlineImage
	id   uint32
	tmux bool
}

type imageEncodedMsg struct {
	key uint64
	seq string
	err error
}

type imagesWrittenMsg struct {
	transmitted []uint64
	placed      []placementRef
}

// NewImageStore takes the top byte image IDs start from, so two
// processes drawing into one terminal (tmux panes) do not overwrite each
// other's images.
func NewImageStore(firstIDHigh uint8) *ImageStore {
	return &ImageStore{
		seq:    uint32(firstIDHigh) * imageIDLowCount,
		images: make(map[uint64]*storedImage),
		cfg:    GraphicsConfig{Cell: defaultCellSize, Rows: config.DefaultInlineImageRows},
	}
}

// Configure reports whether the settings changed what is drawn. Images
// already sent stay in the terminal and are placed again when wanted.
func (s *ImageStore) Configure(cfg GraphicsConfig) bool {
	if s == nil || s.cfg == cfg {
		return false
	}
	s.cfg = cfg
	return true
}

func (s *ImageStore) Enabled() bool {
	return s != nil && s.cfg.Protocol == GraphicsKitty
}

func (s *ImageStore) ThumbnailBox(img InlineImage) CellBox {
	natural := img.naturalBox(s.cfg.Cell)
	return img.fit(s.cfg.Cell, min(thumbnailMaxCols, natural.Cols), min(s.cfg.Rows, natural.Rows))
}

func (s *ImageStore) FitBox(img InlineImage, maxCols, maxRows int) CellBox {
	return img.fit(s.cfg.Cell, maxCols, maxRows)
}

func (s *ImageStore) WantThumbnail(img InlineImage) {
	if !s.Enabled() {
		return
	}
	s.Want(img, s.ThumbnailBox(img))
}

// Want asks for img to be drawable at box. The image is encoded once off
// the update loop; its placements are sent only after its transmission
// was written, so a placement never reaches the terminal before the
// image it places.
func (s *ImageStore) Want(img InlineImage, box CellBox) {
	if !s.Enabled() || box.Cols < 1 || box.Rows < 1 {
		return
	}
	entry, ok := s.images[img.key]
	if !ok {
		entry = &storedImage{id: s.allocateID(), placements: make(map[CellBox]*placement)}
		s.images[img.key] = entry
		s.jobs = append(s.jobs, encodeJob{img: img, id: entry.id, tmux: s.cfg.Tmux})
	}
	if _, ok := entry.placements[box]; ok {
		return
	}
	entry.placements[box] = &placement{id: entry.claimPlacementID()}
	if entry.state == imageTransmitted {
		s.queuePlacement(img.key, entry, box)
	}
}

func (s *ImageStore) allocateID() uint32 {
	n := s.seq
	s.seq++
	low := imageIDLowFirst + n%imageIDLowCount
	high := (n / imageIDLowCount) % 256
	return high<<24 | low
}

func (e *storedImage) claimPlacementID() uint8 {
	e.nextPlacement = e.nextPlacement%placementIDMax + 1
	for box, p := range e.placements {
		if p.id == e.nextPlacement {
			delete(e.placements, box)
		}
	}
	return e.nextPlacement
}

func (s *ImageStore) queuePlacement(key uint64, entry *storedImage, box CellBox) {
	p := entry.placements[box]
	p.queued = true
	s.outbox.WriteString(wrapForTmux(s.cfg.Tmux, kittyPutSequence(entry.id, p.id, box)))
	s.queued = append(s.queued, placementRef{key: key, box: box})
}

func (s *ImageStore) Update(msg tea.Msg) bool {
	if s == nil {
		return false
	}
	switch msg := msg.(type) {
	case imageEncodedMsg:
		entry := s.images[msg.key]
		if msg.err != nil {
			entry.state = imageFailed
			return true
		}
		entry.state = imageEncoded
		s.outbox.WriteString(msg.seq)
		for box := range entry.placements {
			s.queuePlacement(msg.key, entry, box)
		}
		return false
	case imagesWrittenMsg:
		for _, key := range msg.transmitted {
			entry := s.images[key]
			entry.state = imageTransmitted
			for box, p := range entry.placements {
				if !p.queued {
					s.queuePlacement(key, entry, box)
				}
			}
		}
		for _, ref := range msg.placed {
			if p, ok := s.images[ref.key].placements[ref.box]; ok {
				p.live = true
			}
		}
		return len(msg.placed) > 0
	}
	return false
}

func (s *ImageStore) Flush() tea.Cmd {
	if s == nil {
		return nil
	}
	var cmds []tea.Cmd
	for _, job := range s.jobs {
		cmds = append(cmds, job.run)
	}
	s.jobs = nil
	if s.outbox.Len() > 0 {
		written := imagesWrittenMsg{placed: s.queued}
		for key, entry := range s.images {
			if entry.state == imageEncoded {
				entry.state = imageSending
				written.transmitted = append(written.transmitted, key)
			}
		}
		out := s.outbox.String()
		cmds = append(cmds, tea.Sequence(tea.Raw(out), func() tea.Msg { return written }))
		s.outbox.Reset()
		s.queued = nil
	}
	return tea.Batch(cmds...)
}

func (j encodeJob) run() tea.Msg {
	seq, err := kittyTransmitSequence(j.img, j.id, j.tmux)
	return imageEncodedMsg{key: j.img.key, seq: seq, err: err}
}

// Draw reserves blank cells until the terminal holds the placement, so
// placeholder cells never address an image the terminal lacks.
func (s *ImageStore) Draw(img InlineImage, box CellBox) (string, bool) {
	if !s.Enabled() {
		return "", false
	}
	entry, ok := s.images[img.key]
	if !ok || entry.state == imageFailed {
		return "", false
	}
	p, ok := entry.placements[box]
	if !ok {
		return "", false
	}
	if !p.live {
		return blankBox(box), true
	}
	return kittyPlaceholders(entry.id, p.id, box), true
}

func (s *ImageStore) Thumbnail(img InlineImage, width int) (string, bool) {
	if !s.Enabled() {
		return "", false
	}
	box := s.ThumbnailBox(img)
	if box.Cols > width {
		return "", false
	}
	return s.Draw(img, box)
}

func blankBox(box CellBox) string {
	row := strings.Repeat(" ", box.Cols)
	return strings.TrimSuffix(strings.Repeat(row+"\n", box.Rows), "\n")
}

func kittyPlaceholders(id uint32, placementID uint8, box CellBox) string {
	style := lipgloss.NewStyle().
		Foreground(lipgloss.ANSIColor(id & 0xff)).
		UnderlineColor(lipgloss.ANSIColor(placementID))
	high := string(kitty.Diacritic(int(id >> 24)))
	rows := make([]string, box.Rows)
	var row strings.Builder
	for r := range box.Rows {
		row.Reset()
		rowMark := string(kitty.Diacritic(r))
		for c := range box.Cols {
			row.WriteRune(kitty.Placeholder)
			row.WriteString(rowMark)
			row.WriteRune(kitty.Diacritic(c))
			row.WriteString(high)
		}
		rows[r] = style.Render(row.String())
	}
	return strings.Join(rows, "\n")
}

func kittyPutSequence(id uint32, placementID uint8, box CellBox) string {
	return ansi.KittyGraphics(nil, (&kitty.Options{
		Action:           kitty.Put,
		ID:               int(id),
		PlacementID:      int(placementID),
		VirtualPlacement: true,
		Columns:          box.Cols,
		Rows:             box.Rows,
		Quiet:            2,
	}).Options()...)
}

func kittyTransmitSequence(img InlineImage, id uint32, tmux bool) (string, error) {
	m, _, err := image.Decode(bytes.NewReader(img.Data))
	if err != nil {
		return "", fmt.Errorf("decode %s image %q: %w", img.MediaType, img.Name, err)
	}
	var out strings.Builder
	opts := kitty.Options{
		Action:         kitty.Transmit,
		ID:             int(id),
		Format:         kitty.PNG,
		Transmission:   kitty.Direct,
		Quiet:          2,
		Chunk:          true,
		ChunkFormatter: func(chunk string) string { return wrapForTmux(tmux, chunk) },
	}
	if err := kitty.EncodeGraphics(&out, downscale(m, maxTransmitSide), &opts); err != nil {
		return "", fmt.Errorf("encode %s image %q for kitty: %w", img.MediaType, img.Name, err)
	}
	return out.String(), nil
}
