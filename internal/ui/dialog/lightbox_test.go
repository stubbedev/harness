package dialog

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/common/imagetest"
	"github.com/stubbedev/harness/internal/ui/styles"
)

func newTestLightbox(t *testing.T, store *common.ImageStore, index int) (*Lightbox, []common.InlineImage) {
	t.Helper()
	s := styles.CharmtonePantera()
	com := &common.Common{Workspace: &stubWorkspace{cfg: &config.Config{}}, Styles: &s}
	images := []common.InlineImage{
		imagetest.Image(t, "one.png", 400, 200),
		imagetest.Image(t, "two.png", 200, 400),
		imagetest.Image(t, "three.png", 300, 300),
	}
	return NewLightbox(com, store, images, index), images
}

func TestLightboxKeys(t *testing.T) {
	t.Parallel()

	press := func(code rune) tea.KeyPressMsg { return tea.KeyPressMsg{Code: code} }
	tests := []struct {
		name   string
		start  int
		keys   []tea.KeyPressMsg
		want   int
		action Action
	}{
		{name: "right steps forward", start: 0, keys: []tea.KeyPressMsg{press(tea.KeyRight)}, want: 1},
		{name: "right wraps to the first", start: 2, keys: []tea.KeyPressMsg{press(tea.KeyRight)}, want: 0},
		{name: "left wraps to the last", start: 0, keys: []tea.KeyPressMsg{press(tea.KeyLeft)}, want: 2},
		{name: "left then right returns", start: 1, keys: []tea.KeyPressMsg{press(tea.KeyLeft), press(tea.KeyRight)}, want: 1},
		{name: "escape closes", start: 1, keys: []tea.KeyPressMsg{press(tea.KeyEscape)}, want: 1, action: ActionClose{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			lightbox, images := newTestLightbox(t, common.NewImageStore(0), tt.start)
			var action Action
			for _, k := range tt.keys {
				action = lightbox.HandleMsg(k)
			}
			require.Equal(t, tt.action, action)
			require.Equal(t, images[tt.want].Key(), lightbox.Image().Key())
		})
	}
}

func TestLightboxEnterOpensTheShownImage(t *testing.T) {
	t.Parallel()

	lightbox, images := newTestLightbox(t, common.NewImageStore(0), 0)
	lightbox.HandleMsg(tea.KeyPressMsg{Code: tea.KeyRight})
	action := lightbox.HandleMsg(tea.KeyPressMsg{Code: tea.KeyEnter})
	open, ok := action.(ActionOpenImage)
	require.True(t, ok, "enter must ask to open the image, got %T", action)
	require.Equal(t, images[1].Key(), open.Image.Key())
}

func drawLightbox(lightbox *Lightbox, width, height int) string {
	scr := uv.NewScreenBuffer(width, height)
	lightbox.Draw(scr, scr.Bounds())
	return ansi.Strip(scr.Render())
}

func TestLightboxDrawsTheImageAtItsPlacement(t *testing.T) {
	t.Parallel()

	store := imagetest.KittyStore()
	lightbox, images := newTestLightbox(t, store, 0)
	const width, height = 100, 40
	img, box := lightbox.Placement(width, height)
	require.Equal(t, images[0].Key(), img.Key())
	store.Want(img, box)
	imagetest.Settle(t, store)

	view := drawLightbox(lightbox, width, height)
	rows := 0
	for line := range strings.SplitSeq(view, "\n") {
		if strings.Contains(line, string(kitty.Placeholder)) {
			rows++
		}
	}
	require.Equal(t, box.Rows, rows, "the image fills the box the placement was sent for")
	require.Contains(t, view, "one.png")
	require.Contains(t, view, "1/3")
	require.Less(t, box.Rows, height, "the chrome keeps its rows")
}

func TestLightboxWithoutGraphicsOffersTheViewer(t *testing.T) {
	t.Parallel()

	lightbox, _ := newTestLightbox(t, common.NewImageStore(0), 2)
	view := drawLightbox(lightbox, 100, 40)
	require.NotContains(t, view, string(kitty.Placeholder))
	require.Contains(t, view, "three.png")
	require.Contains(t, view, "system viewer")
	require.Contains(t, view, "300×300")
}
