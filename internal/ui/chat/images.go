package chat

import (
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// ImageHolder is a transcript item that carries inline images. The
// store reaches it on the install path, like the compact mode, so an
// item is never drawn against a store it was not given.
type ImageHolder interface {
	SetImageStore(store *common.ImageStore)
	// InlineImages are the item's decoded images.
	InlineImages() []common.InlineImage
	// PendingImages are the images still to decode; ResolveImage hands
	// one back decoded and reports whether it was the item's.
	PendingImages() []*common.ImageSource
	ResolveImage(msg common.ImageDecodedMsg) bool
}

type ImageTarget interface {
	ImageAt(line int) (common.InlineImage, bool)
	SelectedImage() (common.InlineImage, bool)
}

// imageSlots carries an item's images from their source to decoded. A
// source that fails to decode stays resolved without an image, so the
// item keeps its alt text.
type imageSlots []imageSlot

type imageSlot struct {
	source   *common.ImageSource
	image    *common.InlineImage
	resolved bool
}

func (s imageSlots) pending() []*common.ImageSource {
	var sources []*common.ImageSource
	for _, slot := range s {
		if slot.source != nil && !slot.resolved {
			sources = append(sources, slot.source)
		}
	}
	return sources
}

func (s imageSlots) resolve(msg common.ImageDecodedMsg) bool {
	for i, slot := range s {
		if slot.source != msg.Source {
			continue
		}
		s[i].resolved = true
		if msg.Err == nil {
			img := msg.Image
			s[i].image = &img
		}
		return true
	}
	return false
}

func (s imageSlots) images() []common.InlineImage {
	var imgs []common.InlineImage
	for _, slot := range s {
		if slot.image != nil {
			imgs = append(imgs, *slot.image)
		}
	}
	return imgs
}

func wantThumbnails(store *common.ImageStore, imgs []common.InlineImage) {
	for _, img := range imgs {
		store.WantThumbnail(img)
	}
}

func renderThumbnail(sty *styles.Styles, store *common.ImageStore, img common.InlineImage, width int) (string, bool) {
	cells, ok := store.Thumbnail(img, width)
	if !ok {
		return "", false
	}
	return cells + "\n" + common.ImageCaption(sty, img), true
}
