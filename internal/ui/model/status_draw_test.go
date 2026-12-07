package model

import (
	"testing"

	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/ui/util"
)

// TestStatusDrawReusesDecodedBlocks pins the shape of a steady status
// frame: the hints, the error lane and the toast are decoded once and then
// blitted, so drawing them again allocates almost nothing. Re-rendering the
// wrapper style and re-parsing the ANSI on every frame was the bulk of the
// status bar's cost.
func TestStatusDrawReusesDecodedBlocks(t *testing.T) {
	// Not parallel: AllocsPerRun measures the whole process.
	u := newFrameTestUI(t)
	s := u.status
	s.SetError(util.InfoMsg{Type: util.InfoTypeSuccess, Msg: "saved"})

	scr := uv.NewScreenBuffer(120, 4)
	area := uv.Rect(0, 0, 120, 4)
	s.Draw(scr, area)

	allocs := testing.AllocsPerRun(10, func() { s.Draw(scr, area) })
	require.Less(t, allocs, 25.0,
		"a steady frame costs %.0f allocations; decoding the blocks again on every frame cost roughly twice that", allocs)
}

// TestStatusDrawIsStableAcrossFrames pins that blitting a decoded block
// leaves the screen exactly as drawing it fresh does, so the cache cannot
// show stale or misplaced text.
func TestStatusDrawIsStableAcrossFrames(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	s := u.status
	s.SetError(util.InfoMsg{Type: util.InfoTypeError, Msg: "the connection dropped"})
	s.SetInfoMsg(util.InfoMsg{Type: util.InfoTypeInfo, Msg: "saved"})

	fresh := uv.NewScreenBuffer(120, 5)
	s.Draw(fresh, uv.Rect(0, 0, 120, 5))

	reused := uv.NewScreenBuffer(120, 5)
	s.Draw(reused, uv.Rect(0, 0, 120, 5))
	s.Draw(reused, uv.Rect(0, 0, 120, 5))

	require.Equal(t, fresh.Render(), reused.Render(), "a reused decode draws the same screen as a fresh one")
}
