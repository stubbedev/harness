package common_test

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/kitty"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/common/imagetest"
)

func TestImageBoxes(t *testing.T) {
	t.Parallel()

	store := imagetest.KittyStore()
	for _, tc := range []struct {
		name          string
		width, height int
		thumbnail     common.CellBox
		fit80x40      common.CellBox
	}{
		{"landscape", 800, 400, common.CellBox{Cols: 24, Rows: 6}, common.CellBox{Cols: 80, Rows: 20}},
		{"portrait", 300, 900, common.CellBox{Cols: 4, Rows: 6}, common.CellBox{Cols: 27, Rows: 40}},
		{"smaller than the cap", 40, 40, common.CellBox{Cols: 4, Rows: 2}, common.CellBox{Cols: 80, Rows: 40}},
		{"panorama", 6000, 400, common.CellBox{Cols: 64, Rows: 2}, common.CellBox{Cols: 80, Rows: 3}},
	} {
		img := imagetest.Image(t, tc.name, tc.width, tc.height)
		require.Equal(t, tc.thumbnail, store.ThumbnailBox(img), tc.name)
		require.Equal(t, tc.fit80x40, store.FitBox(img, 80, 40), tc.name)
	}
}

func TestImageStoreDrawsOnlyWhatTheTerminalHolds(t *testing.T) {
	t.Parallel()

	store := imagetest.KittyStore()
	img := imagetest.Image(t, "shot.png", 80, 40)
	box := store.ThumbnailBox(img)

	_, ok := store.Draw(img, box)
	require.False(t, ok, "an image nobody wanted has no cells")

	store.WantThumbnail(img)
	reserved, ok := store.Draw(img, box)
	require.True(t, ok)
	require.Equal(t, "        \n        ", reserved, "cells are reserved blank until the terminal holds the placement")

	written := imagetest.Settle(t, store)
	require.Len(t, written, 1)
	transmit := strings.Index(written[0], "\x1b_Gf=100,q=2,i=16;iVBORw0KGgo")
	put := strings.Index(written[0], "a=p")
	require.True(t, transmit == 0 && put > transmit, "the placement follows the transmission: %q", written[0])
	require.Contains(t, written[0], "U=1")
	require.Contains(t, written[0], "c=8,r=2")

	cells, ok := store.Draw(img, box)
	require.True(t, ok)
	lines := strings.Split(cells, "\n")
	require.Len(t, lines, box.Rows)
	for _, line := range lines {
		require.Equal(t, box.Cols, ansi.StringWidth(line))
		require.Equal(t, box.Cols, strings.Count(line, string(kitty.Placeholder)))
	}
	require.Contains(t, lines[0], "38;5;16", "the first image ID's low byte is the first extended colour")
}

func TestImageStoreSecondPlacementWaitsForNothing(t *testing.T) {
	t.Parallel()

	store := imagetest.KittyStore()
	img := imagetest.Image(t, "shot.png", 80, 40)
	store.WantThumbnail(img)
	imagetest.Settle(t, store)

	large := store.FitBox(img, 40, 20)
	store.Want(img, large)
	written := imagetest.Settle(t, store)
	require.Len(t, written, 1)
	require.NotContains(t, written[0], "f=100", "an image already in the terminal is not sent again")
	require.Contains(t, written[0], "a=p")
	_, ok := store.Draw(img, large)
	require.True(t, ok)
}

func TestImageStoreTmuxPassthrough(t *testing.T) {
	t.Parallel()

	store := common.NewImageStore(0)
	store.Configure(common.GraphicsConfig{Protocol: common.GraphicsKitty, Cell: common.CellSize{Width: 10, Height: 20}, Rows: 6, Tmux: true})
	store.WantThumbnail(imagetest.Image(t, "shot.png", 80, 40))
	written := imagetest.Settle(t, store)
	require.Len(t, written, 1)
	require.True(t, strings.HasPrefix(written[0], "\x1bPtmux;\x1b\x1b_G"), "%q", written[0][:20])
	require.NotContains(t, strings.ReplaceAll(written[0], "\x1b\x1b", ""), "\x1b_G", "every sequence is wrapped")
}

func TestImageStoreFallsBackWithoutGraphics(t *testing.T) {
	t.Parallel()

	store := common.NewImageStore(0)
	img := imagetest.Image(t, "shot.png", 80, 40)
	store.WantThumbnail(img)
	require.Nil(t, store.Flush())
	_, ok := store.Thumbnail(img, 80)
	require.False(t, ok)
}

func TestImageStoreUndecodableImageFallsBack(t *testing.T) {
	t.Parallel()

	_, err := common.NewInlineImage("x.webp", "image/webp", []byte("RIFF....WEBP"))
	require.Error(t, err)
}
