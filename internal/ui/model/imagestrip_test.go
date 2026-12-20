package model

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi/kitty"
	"github.com/charmbracelet/x/exp/golden"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/chat"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/common/imagetest"
	"github.com/stubbedev/harness/internal/ui/dialog"
	"github.com/stubbedev/harness/internal/ui/styles"
)

func pngPaste(t *testing.T, name string, width, height int) inlineAttachmentMsg {
	t.Helper()
	return inlineAttachmentMsg{
		attachment: message.Attachment{
			FileName: name, FilePath: name, MimeType: "image/png", Content: imagetest.PNG(t, width, height),
		},
	}
}

func newStripUI(t *testing.T, store *common.ImageStore) *UI {
	t.Helper()
	m := newBusyUI(&countingWorkspace{ready: true})
	m.images = store
	m.textarea.Focus()
	m.insertInlineAttachment(pngPaste(t, "paste_1.png", 160, 80))
	m.textarea.InsertString("compare with ")
	m.insertInlineAttachment(pngPaste(t, "paste_2.png", 80, 160))
	runImageDecodes(m)
	m.updateLayoutAndSize()
	if store.Enabled() {
		imagetest.Settle(t, store)
	}
	return m
}

// runImageDecodes runs the queued decodes and hands their results to the
// images, leaving what the store then has to send for the test to settle.
func runImageDecodes(m *UI) {
	decodes := append(m.imageDecodes, m.chat.decodes...)
	m.imageDecodes, m.chat.decodes = nil, nil
	for _, decode := range decodes {
		m.resolveImage(decode().(common.ImageDecodedMsg))
	}
}

func drawEditor(m *UI) *uv.ScreenBuffer {
	scr := uv.NewScreenBuffer(m.width, m.height)
	m.drawEditorArea(scr, m.layout.editor)
	return &scr
}

func editorRows(m *UI, scr *uv.ScreenBuffer) string {
	lines := strings.Split(scr.Render(), "\n")
	return strings.Join(lines[m.layout.editor.Min.Y:m.layout.editor.Max.Y], "\n")
}

func TestEditorImageStripRenders(t *testing.T) {
	t.Parallel()

	for name, store := range map[string]func() *common.ImageStore{
		"no_graphics": func() *common.ImageStore { return common.NewImageStore(0) },
		"kitty":       imagetest.KittyStore,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newStripUI(t, store())
			m.textarea.Blur()
			golden.RequireEqual(t, []byte(editorRows(m, drawEditor(m))))
		})
	}
}

func TestEditorStripReservesItsRows(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		store func() *common.ImageStore
		rows  int
	}{
		{name: "chip line without graphics", store: func() *common.ImageStore { return common.NewImageStore(0) }, rows: 1},
		{name: "tallest thumbnail and its labels", store: imagetest.KittyStore, rows: 7},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newStripUI(t, tt.store())
			require.Equal(t, tt.rows, m.stripRows())
			require.Equal(t, m.layout.editor.Min.Y+1+tt.rows, m.editorContentOrigin().Y,
				"the textarea starts below the strip")
		})
	}
}

func chipCells(m *UI, scr *uv.ScreenBuffer) string {
	bg := m.com.Styles.Editor.ImageChip.GetBackground()
	var b strings.Builder
	area := m.layout.editor
	for y := m.editorContentOrigin().Y; y < area.Max.Y-1; y++ {
		var row strings.Builder
		for x := area.Min.X; x < area.Max.X; x++ {
			if cell := scr.CellAt(x, y); cell.Style.Bg == bg {
				row.WriteString(cell.Content)
			}
		}
		if row.Len() > 0 {
			b.WriteString(row.String() + "|")
		}
	}
	return b.String()
}

func TestEditorChipsAreStyledCells(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		width int
		want  string
	}{
		{name: "one row", width: 140, want: "[Image #1][Image #2]|"},
		{name: "soft wrapped inside a token", width: 38, want: "[Image #1][Image|#2]|"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newStripUI(t, common.NewImageStore(0))
			m.width = tt.width
			m.textarea.Blur()
			m.updateLayoutAndSize()
			require.Equal(t, tt.want, chipCells(m, drawEditor(m)))
		})
	}
}

func TestCursorMovesOverTokenAsUnit(t *testing.T) {
	t.Parallel()

	left := tea.KeyPressMsg{Code: tea.KeyLeft}
	right := tea.KeyPressMsg{Code: tea.KeyRight}
	tests := []struct {
		name string
		col  int
		key  tea.KeyPressMsg
		want int
	}{
		{name: "right at the token start jumps past it", col: 2, key: right, want: 12},
		{name: "left at the token end jumps before it", col: 12, key: left, want: 2},
		{name: "right before the token is a plain step", col: 1, key: right, want: 2},
		{name: "left after the token's space is a plain step", col: 13, key: left, want: 12},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := insertPastes(t, imagePaste("paste_1.png"))
			setEditorText(t, m, "x [Image #1] y", tt.col)
			m.Update(tt.key)
			require.Equal(t, tt.want, m.textarea.Column())
		})
	}
}

func stripClick(t *testing.T, m *UI, index int, remove bool) tea.MouseClickMsg {
	t.Helper()
	rect := m.stripRect()
	hits := m.renderStrip(rect.Dx()).hits
	require.Greater(t, len(hits), index)
	x := hits[index].minX
	if remove {
		x = hits[index].removeX
	}
	return tea.MouseClickMsg{X: rect.Min.X + x, Y: rect.Max.Y - 1, Button: tea.MouseLeft}
}

func TestEditorStripRemoveDropsTokenAndAttachment(t *testing.T) {
	t.Parallel()

	for name, store := range map[string]func() *common.ImageStore{
		"no_graphics": func() *common.ImageStore { return common.NewImageStore(0) },
		"kitty":       imagetest.KittyStore,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := newStripUI(t, store())
			m.Update(stripClick(t, m, 0, true))

			require.Equal(t, "compare with [Image #2] ", m.textarea.Value())
			require.NotContains(t, m.inlineAttachments, "[Image #1]")
			require.Contains(t, m.inlineAttachments, "[Image #2]")
			require.Len(t, m.strip, 1)
			require.Equal(t, "[Image #2]", m.strip[0].token)
			require.False(t, m.dialog.HasDialogs())
		})
	}
}

func TestEditorStripClickOpensLightbox(t *testing.T) {
	t.Parallel()

	m := newStripUI(t, common.NewImageStore(0))
	m.Update(stripClick(t, m, 1, false))

	lightbox, ok := m.dialog.DialogLast().(*dialog.Lightbox)
	require.True(t, ok, "a click on an image opens the lightbox")
	require.Equal(t, m.strip[1].image.Key(), lightbox.Image().Key())

	m.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	require.Equal(t, m.strip[0].image.Key(), lightbox.Image().Key(), "the lightbox steps through the draft's images")

	m.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	require.False(t, m.dialog.HasDialogs())
	require.Equal(t, "[Image #1] compare with [Image #2] ", m.textarea.Value(), "viewing leaves the draft alone")
}

func TestEnterOnTranscriptImageOpensLightbox(t *testing.T) {
	t.Parallel()

	m := newBusyUI(&countingWorkspace{ready: true})
	m.images = common.NewImageStore(0)
	m.chat = NewChat(m.com, ChatOptions{}, m.images)
	sty := styles.CharmtonePantera()
	img := imagetest.PNG(t, 40, 40)
	m.chat.SetMessages("s1",
		chat.NewUserMessageItem(&sty, &message.Message{ID: "u1", Role: message.User, Parts: []message.ContentPart{
			message.TextContent{Text: "this one"},
			message.BinaryContent{Path: "paste_1.png", MIMEType: "image/png", Data: img},
		}}),
	)
	runImageDecodes(m)
	m.updateLayoutAndSize()
	m.focus = uiFocusMain
	m.chat.Focus()
	m.chat.SetSelected(0)

	m.Update(tea.KeyPressMsg{Code: tea.KeyEnter})

	lightbox, ok := m.dialog.DialogLast().(*dialog.Lightbox)
	require.True(t, ok, "enter on a message with an image opens the lightbox")
	want, err := common.NewInlineImage("paste_1.png", "image/png", img)
	require.NoError(t, err)
	require.Equal(t, want.Key(), lightbox.Image().Key())
}

func kittyTerminal() []tea.Msg {
	return []tea.Msg{
		tea.EnvMsg{"TERM=xterm-kitty"},
		tea.ColorProfileMsg{Profile: colorprofile.TrueColor},
		uv.KittyGraphicsEvent{Options: kitty.Options{ID: common.KittyQueryID}, Payload: []byte("OK")},
	}
}

func TestTerminalRepliesTurnImagesOn(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		opts    ImageOptions
		enabled bool
	}{
		{name: "kitty draws images", opts: ImageOptions{Inline: true, Rows: 6}, enabled: true},
		{name: "inline_images off keeps the fallback", opts: ImageOptions{Inline: false, Rows: 6}, enabled: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newStripUI(t, common.NewImageStore(0))
			m.chat = NewChat(m.com, ChatOptions{Images: tt.opts}, m.images)
			require.Equal(t, 1, m.stripRows(), "the chip line until the terminal answers")

			for _, msg := range kittyTerminal() {
				m.Update(msg)
			}

			require.Equal(t, tt.enabled, m.images.Enabled())
			if tt.enabled {
				require.Equal(t, 7, m.stripRows(), "the strip grows to the thumbnails once they can be drawn")
				require.Equal(t, m.stripRows()+m.textarea.Height(), m.editorContentHeight())
			} else {
				require.Equal(t, 1, m.stripRows())
			}
		})
	}
}

func TestDraftImageDecodesInACommand(t *testing.T) {
	t.Parallel()

	m := newBusyUI(&countingWorkspace{ready: true})
	m.textarea.Focus()
	m.insertInlineAttachment(pngPaste(t, "paste_1.png", 160, 80))
	m.refreshImageStrip()
	require.Empty(t, m.strip, "pasting decodes nothing on the update loop")
	require.Len(t, m.imageDecodes, 1, "the decode is queued as a command")

	runImageDecodes(m)
	require.Len(t, m.strip, 1)
	require.Equal(t, 160, m.strip[0].image.Width)
}

func TestParkedDraftReceivesItsDecodedImage(t *testing.T) {
	t.Parallel()

	m := newBusyUI(&countingWorkspace{ready: true})
	m.textarea.Focus()
	m.insertInlineAttachment(pngPaste(t, "paste_1.png", 160, 80))
	parked := m.captureDraft()
	m.applyDraft(editorDraft{})

	runImageDecodes(m)
	m.applyDraft(parked)
	m.refreshImageStrip()
	require.Len(t, m.strip, 1, "the image decoded while its draft was parked")
}

func TestEditorImagesKeyOpensLightbox(t *testing.T) {
	t.Parallel()

	m := newStripUI(t, common.NewImageStore(0))
	m.Update(tea.KeyPressMsg{Code: 'i', Mod: tea.ModCtrl | tea.ModShift})

	lightbox, ok := m.dialog.DialogLast().(*dialog.Lightbox)
	require.True(t, ok, "the images key opens the lightbox over the draft's images")
	require.Equal(t, m.strip[0].image.Key(), lightbox.Image().Key())
	require.Equal(t, "[Image #1] compare with [Image #2] ", m.textarea.Value(), "the key types nothing")
}
