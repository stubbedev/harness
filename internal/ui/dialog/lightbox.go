package dialog

import (
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"

	"github.com/stubbedev/harness/internal/ui/common"
)

const LightboxID ID = "lightbox"

type ActionOpenImage struct {
	Image common.InlineImage
}

func (ActionOpenImage) isAction() {}

type Lightbox struct {
	com    *common.Common
	store  *common.ImageStore
	images []common.InlineImage
	index  int
}

var _ Dialog = (*Lightbox)(nil)

func NewLightbox(com *common.Common, store *common.ImageStore, images []common.InlineImage, index int) *Lightbox {
	return &Lightbox{com: com, store: store, images: images, index: index}
}

func (l *Lightbox) ID() ID {
	return LightboxID
}

func (l *Lightbox) Image() common.InlineImage {
	return l.images[l.index]
}

func (l *Lightbox) HandleMsg(msg tea.Msg) Action {
	keyMsg, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	keys := dialogKeys()
	switch {
	case key.Matches(keyMsg, keys.Close):
		return ActionClose{}
	case key.Matches(keyMsg, keys.Lightbox.Open):
		return ActionOpenImage{Image: l.Image()}
	case key.Matches(keyMsg, keys.Lightbox.Previous):
		l.index = (l.index + len(l.images) - 1) % len(l.images)
	case key.Matches(keyMsg, keys.Lightbox.Next):
		l.index = (l.index + 1) % len(l.images)
	}
	return nil
}

func (l *Lightbox) ShortHelp() []key.Binding {
	keys := dialogKeys()
	bindings := []key.Binding{keys.Lightbox.Open, keys.Close}
	if len(l.images) > 1 {
		bindings = append([]key.Binding{keys.Lightbox.Previous, keys.Lightbox.Next}, bindings...)
	}
	return bindings
}

func (l *Lightbox) FullHelp() [][]key.Binding {
	return [][]key.Binding{l.ShortHelp()}
}

func (l *Lightbox) Placement(width, height int) (common.InlineImage, common.CellBox) {
	img := l.Image()
	return img, l.box(img, uv.Rect(0, 0, width, height))
}

func (l *Lightbox) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	img := l.Image()
	box := l.box(img, area)
	body, ok := l.store.Draw(img, box)
	if ok {
		body = centerBlock(body, box.Cols, l.innerWidth(area))
	} else {
		body = l.com.Styles.Dialog.SecondaryText.Render("This terminal cannot draw images; open it in the system viewer.")
	}
	DrawCenter(scr, area, l.view(img, area, body))
	return nil
}

func (l *Lightbox) view(img common.InlineImage, area uv.Rectangle, body string) string {
	rc := NewRenderContext(l.com.Styles, area.Dx())
	rc.Title = img.Name
	rc.TitleInfo = l.position()
	rc.Gap = 1
	rc.AddPart(l.com.Styles.Dialog.SecondaryText.Render(common.ImageCaption(l.com.Styles, img)))
	rc.AddPart(body)
	return rc.Render()
}

func (l *Lightbox) position() string {
	if len(l.images) < 2 {
		return ""
	}
	return l.com.Styles.Dialog.SecondaryText.Render(fmt.Sprintf("%d/%d", l.index+1, len(l.images)))
}

// box sizes the image to the rows the dialog's chrome leaves: the chrome
// is measured from the view rendered around a one-row body, so the
// layout cannot drift from what Draw renders.
func (l *Lightbox) box(img common.InlineImage, area uv.Rectangle) common.CellBox {
	chrome := lipgloss.Height(l.view(img, area, " ")) - 1
	rows := area.Dy() - chrome - 1
	return l.store.FitBox(img, l.innerWidth(area), rows)
}

func (l *Lightbox) innerWidth(area uv.Rectangle) int {
	return DialogInnerWidth(l.com.Styles, area.Dx())
}

func centerBlock(block string, blockWidth, width int) string {
	pad := strings.Repeat(" ", max(0, (width-blockWidth)/2))
	lines := strings.Split(block, "\n")
	for i, line := range lines {
		lines[i] = pad + line
	}
	return strings.Join(lines, "\n")
}
