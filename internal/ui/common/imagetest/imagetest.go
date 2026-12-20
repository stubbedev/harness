// Package imagetest builds inline images and drives an image store to
// the state a terminal round trip leaves it in, for tests of the
// surfaces that draw images.
package imagetest

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"reflect"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/ui/common"
)

func PNG(t testing.TB, width, height int) []byte {
	t.Helper()
	m := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := range height {
		for x := range width {
			m.SetNRGBA(x, y, color.NRGBA{R: uint8(x), G: uint8(y), B: 128, A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, m))
	return buf.Bytes()
}

func Image(t testing.TB, name string, width, height int) common.InlineImage {
	t.Helper()
	img, err := common.NewInlineImage(name, "image/png", PNG(t, width, height))
	require.NoError(t, err)
	return img
}

func KittyStore() *common.ImageStore {
	store := common.NewImageStore(0)
	store.Configure(common.GraphicsConfig{
		Protocol: common.GraphicsKitty,
		Cell:     common.CellSize{Width: 10, Height: 20},
		Rows:     config.DefaultInlineImageRows,
	})
	return store
}

// Settle runs the store's commands and feeds their messages back until
// it has nothing left to send, as the update loop would, and returns
// what it wrote to the terminal.
func Settle(t testing.TB, store *common.ImageStore) []string {
	t.Helper()
	var written []string
	for range 10 {
		cmd := store.Flush()
		if cmd == nil {
			return written
		}
		for _, msg := range run(cmd) {
			if raw, ok := msg.(tea.RawMsg); ok {
				written = append(written, fmt.Sprint(raw.Msg))
				continue
			}
			store.Update(msg)
		}
	}
	t.Fatal("image store kept producing commands")
	return nil
}

var cmdSlice = reflect.TypeFor[[]tea.Cmd]()

// run executes cmd and every command it batches or sequences, in order.
func run(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	msg := cmd()
	v := reflect.ValueOf(msg)
	if v.Kind() != reflect.Slice || !v.Type().ConvertibleTo(cmdSlice) {
		return []tea.Msg{msg}
	}
	var msgs []tea.Msg
	for _, c := range v.Convert(cmdSlice).Interface().([]tea.Cmd) {
		msgs = append(msgs, run(c)...)
	}
	return msgs
}

type imageHolder interface {
	PendingImages() []*common.ImageSource
	ResolveImage(msg common.ImageDecodedMsg) bool
}

// Decode runs the holder's pending decodes and hands each result back, as
// the update loop would.
func Decode(t testing.TB, holder imageHolder) {
	t.Helper()
	for _, src := range holder.PendingImages() {
		msg, ok := common.DecodeImageCmd(src)().(common.ImageDecodedMsg)
		require.True(t, ok)
		require.True(t, holder.ResolveImage(msg), "the holder claims its own image")
	}
}
