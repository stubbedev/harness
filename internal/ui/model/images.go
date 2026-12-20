package model

import (
	"fmt"
	"net/url"
	"os"
	"path/filepath"

	tea "charm.land/bubbletea/v2"

	"github.com/stubbedev/harness/internal/browser"
	"github.com/stubbedev/harness/internal/fsext"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/dialog"
	"github.com/stubbedev/harness/internal/ui/util"
)

func (m *UI) graphicsConfig() common.GraphicsConfig {
	opts := m.chat.opts
	protocol := m.caps.Graphics
	if !opts.Images.Inline || opts.Display.Plain {
		protocol = common.GraphicsNone
	}
	return common.GraphicsConfig{
		Protocol: protocol,
		Cell:     m.caps.CellSize(),
		Rows:     opts.Images.Rows,
		Tmux:     m.caps.Tmux(),
	}
}

func (m *UI) syncImages(msg tea.Msg) {
	if decoded, ok := msg.(common.ImageDecodedMsg); ok {
		m.resolveImage(decoded)
	}
	configured := m.images.Configure(m.graphicsConfig())
	changed := m.images.Update(msg)
	if !configured && !changed {
		return
	}
	m.chat.RefreshImages()
	m.wantStripThumbnails()
	m.invalidateFrames()
}

func (m *UI) imageWork() tea.Cmd {
	decodes := m.imageDecodes
	m.imageDecodes = nil
	return tea.Batch(m.chat.TakeImageDecodes(), tea.Batch(decodes...), m.flushImages())
}

func (m *UI) resolveImage(msg common.ImageDecodedMsg) {
	if m.chat.ResolveImage(msg) || m.resolveDraftImage(msg) {
		m.invalidateFrames()
	}
}

func (m *UI) flushImages() tea.Cmd {
	if !m.images.Enabled() {
		return nil
	}
	if lightbox, ok := m.dialog.DialogLast().(*dialog.Lightbox); ok {
		m.images.Want(lightbox.Placement(m.width, m.height))
	}
	return m.images.Flush()
}

func (m *UI) openLightbox(images []common.InlineImage, img common.InlineImage) {
	index := 0
	for i, candidate := range images {
		if candidate.Key() == img.Key() {
			index = i
			break
		}
	}
	m.dialog.OpenDialog(dialog.NewLightbox(m.com, m.images, images, index))
}

var imageCacheDir = filepath.Join(os.TempDir(), "harness-images")

func openImageExternally(img common.InlineImage) tea.Cmd {
	return func() tea.Msg {
		if err := os.MkdirAll(imageCacheDir, 0o700); err != nil {
			return util.NewErrorMsg(fmt.Errorf("create %s for the image viewer: %w", imageCacheDir, err))
		}
		path := filepath.Join(imageCacheDir, fmt.Sprintf("%016x.%s", img.Key(), img.Format()))
		if err := fsext.WriteFileAtomic(path, img.Data, 0o600); err != nil {
			return util.NewErrorMsg(fmt.Errorf("write %s for the image viewer: %w", img.Name, err))
		}
		if err := browser.OpenURL((&url.URL{Scheme: "file", Path: path}).String()); err != nil {
			return util.NewErrorMsg(fmt.Errorf("open %s in the system viewer: %w", img.Name, err))
		}
		return nil
	}
}
