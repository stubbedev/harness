package model

import (
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/ui/chat"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/dialog"
	"github.com/stubbedev/harness/internal/ui/list"
)

func newTestFrameCache(ttl time.Duration, maxEntries int) (*frameCache, *time.Time) {
	now := time.Unix(1_000_000, 0)
	c := newFrameCache(ttl, maxEntries)
	c.now = func() time.Time { return now }
	return c, &now
}

func TestFrameCache_PutGet(t *testing.T) {
	t.Parallel()
	c, _ := newTestFrameCache(time.Second, 4)
	key := frameKey{width: 80, height: 24, chat: RenderState{OffsetIdx: 1}}

	_, _, ok := c.get(key)
	require.False(t, ok)

	c.put(key, "frame", &tea.Cursor{X: 1, Y: 2})
	content, cursor, ok := c.get(key)
	require.True(t, ok)
	require.Equal(t, "frame", content)
	require.NotNil(t, cursor)
	require.Equal(t, 1, cursor.X)
	require.Equal(t, 2, cursor.Y)
	require.Equal(t, 1, c.hits)
	require.Equal(t, 1, c.misses)
}

func TestFrameCache_CursorIsCopied(t *testing.T) {
	t.Parallel()
	c, _ := newTestFrameCache(time.Second, 4)
	key := frameKey{width: 80, height: 24}
	orig := &tea.Cursor{X: 1}
	c.put(key, "frame", orig)
	orig.X = 99

	_, cursor, ok := c.get(key)
	require.True(t, ok)
	require.Equal(t, 1, cursor.X)
	cursor.X = 42

	_, again, _ := c.get(key)
	require.Equal(t, 1, again.X)
}

func TestFrameCache_TTLExpiry(t *testing.T) {
	t.Parallel()
	c, now := newTestFrameCache(time.Second, 4)
	key := frameKey{width: 80, height: 24}
	c.put(key, "frame", nil)

	*now = now.Add(time.Second)
	_, _, ok := c.get(key)
	require.True(t, ok, "entry at exactly TTL should still be served")

	*now = now.Add(time.Millisecond)
	_, _, ok = c.get(key)
	require.False(t, ok, "entry past TTL must not be served")
	require.Equal(t, 0, c.Len(), "expired entry must be dropped on read")
}

func TestFrameCache_GCSweepsExpired(t *testing.T) {
	t.Parallel()
	c, now := newTestFrameCache(time.Second, 8)
	for i := range 4 {
		c.put(frameKey{chat: RenderState{OffsetIdx: i}}, "old", nil)
	}
	*now = now.Add(2 * time.Second)
	for i := range 2 {
		c.put(frameKey{chat: RenderState{OffsetIdx: 10 + i}}, "new", nil)
	}
	require.Equal(t, 2, c.Len(), "put must sweep expired entries")

	*now = now.Add(2 * time.Second)
	c.gc(*now)
	require.Equal(t, 0, c.Len())
}

func TestFrameCache_EvictsLeastRecentlyUsedWhenFull(t *testing.T) {
	t.Parallel()
	c, now := newTestFrameCache(time.Minute, 3)
	for i := range 3 {
		c.put(frameKey{chat: RenderState{OffsetIdx: i}}, "frame", nil)
		*now = now.Add(time.Millisecond)
	}
	require.Equal(t, 3, c.Len())

	// Touch the oldest entry so it becomes the most recently used.
	_, _, ok := c.get(frameKey{chat: RenderState{OffsetIdx: 0}})
	require.True(t, ok)
	*now = now.Add(time.Millisecond)

	c.put(frameKey{chat: RenderState{OffsetIdx: 3}}, "frame", nil)
	require.Equal(t, 3, c.Len())
	_, _, ok = c.get(frameKey{chat: RenderState{OffsetIdx: 1}})
	require.False(t, ok, "least recently used entry must be evicted")
	for _, idx := range []int{0, 2, 3} {
		_, _, ok := c.get(frameKey{chat: RenderState{OffsetIdx: idx}})
		require.True(t, ok, "entry %d must survive", idx)
	}
}

func TestFrameCache_HitDoesNotExtendTTL(t *testing.T) {
	t.Parallel()
	c, now := newTestFrameCache(time.Second, 4)
	key := frameKey{chat: RenderState{OffsetIdx: 0}}
	c.put(key, "frame", nil)
	for range 5 {
		*now = now.Add(150 * time.Millisecond)
		_, _, ok := c.get(key)
		require.True(t, ok)
	}
	*now = now.Add(300 * time.Millisecond)
	_, _, ok := c.get(key)
	require.False(t, ok, "repeated hits must not keep a frame alive past its TTL")
}

func TestFrameCache_OverwriteDoesNotEvict(t *testing.T) {
	t.Parallel()
	c, _ := newTestFrameCache(time.Minute, 2)
	c.put(frameKey{chat: RenderState{OffsetIdx: 0}}, "a", nil)
	c.put(frameKey{chat: RenderState{OffsetIdx: 1}}, "b", nil)
	c.put(frameKey{chat: RenderState{OffsetIdx: 1}}, "b2", nil)
	require.Equal(t, 2, c.Len())
	content, _, ok := c.get(frameKey{chat: RenderState{OffsetIdx: 0}})
	require.True(t, ok)
	require.Equal(t, "a", content)
}

func TestFrameCache_Reset(t *testing.T) {
	t.Parallel()
	c, _ := newTestFrameCache(time.Minute, 4)
	c.put(frameKey{chat: RenderState{OffsetIdx: 0}}, "a", nil)
	c.reset()
	require.Equal(t, 0, c.Len())
	c.reset()
}

// stubDialog is an empty dialog used to exercise the dialog-open path.
type stubDialog struct{ id dialog.ID }

func (d stubDialog) ID() dialog.ID {
	if d.id == "" {
		return "stub"
	}
	return d.id
}
func (stubDialog) HandleMsg(tea.Msg) dialog.Action          { return nil }
func (stubDialog) Draw(uv.Screen, uv.Rectangle) *tea.Cursor { return nil }

// boxDialog is a dialog shaped like the real ones: an opaque bordered panel
// that moves its cursor and grows on keystrokes, and whose keys show up in
// the status bar's hint row. A test can tell two of its frames apart, which
// is what a dialog keystroke has to produce.
type boxDialog struct {
	lines []string
	sel   int
}

func newBoxDialog(rows int) *boxDialog {
	d := &boxDialog{}
	for i := range rows {
		d.lines = append(d.lines, fmt.Sprintf("row %d", i))
	}
	return d
}

func (d *boxDialog) ID() dialog.ID { return "box" }

func (d *boxDialog) HandleMsg(msg tea.Msg) dialog.Action {
	key, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return nil
	}
	switch key.Code {
	case tea.KeyDown:
		d.sel = min(d.sel+1, len(d.lines)-1)
	case tea.KeyUp:
		d.sel = max(d.sel-1, 0)
	default:
		d.lines = append(d.lines, "typed")
	}
	return nil
}

func (d *boxDialog) ShortHelp() []key.Binding {
	return []key.Binding{
		key.NewBinding(key.WithKeys("esc"), key.WithHelp("esc", "close")),
		key.NewBinding(key.WithKeys("enter"), key.WithHelp("enter", "pick")),
	}
}

const boxDialogWidth = 24

func (d *boxDialog) Draw(scr uv.Screen, area uv.Rectangle) *tea.Cursor {
	inner := boxDialogWidth - 2
	lines := make([]string, 0, len(d.lines)+2)
	lines = append(lines, "┌"+strings.Repeat("─", inner)+"┐")
	for i, line := range d.lines {
		marker := "  "
		if i == d.sel {
			marker = "> "
		}
		text := marker + line
		lines = append(lines, "│"+text+strings.Repeat(" ", max(inner-len(text), 0))+"│")
	}
	lines = append(lines, "└"+strings.Repeat("─", inner)+"┘")

	rect := dialog.AnchorRect(area, boxDialogWidth, len(lines))
	uv.NewStyledString(strings.Join(lines, "\n")).Draw(scr, rect)
	return nil
}

// focusableTestItem is a testMessageItem that participates in selection so
// the chat scroll handlers behave as they do with real message items.
type focusableTestItem struct {
	testMessageItem
	focused bool
}

func (m *focusableTestItem) SetFocused(focused bool) { m.focused = focused }

var _ list.Focusable = (*focusableTestItem)(nil)

// newFrameTestUI returns a chat UI with a frame cache and enough items to
// scroll, sized so layout is stable across Views.
func newFrameTestUI(t testing.TB) *UI {
	t.Helper()
	u := newTestUI()
	u.com.Workspace = &testWorkspace{cfg: &config.Config{}}
	u.frames = newFrameCache(time.Minute, 8)
	u.dialog = dialog.NewOverlay()
	u.keyMap = DefaultKeyMap()
	u.focus = uiFocusMain
	u.status = NewStatus(u.com, u)
	u.chat.scrollbarMode = config.ScrollbarAlways
	u.chat.SetMessages("", frameTestItems("line")...)
	u.updateLayoutAndSize()
	return u
}

func frameTestItems(prefix string) []chat.MessageItem {
	items := make([]chat.MessageItem, 0, 200)
	for i := range 200 {
		items = append(items, &focusableTestItem{
			id: strconv.Itoa(i), text: prefix + " " + strconv.Itoa(i),
		})
	}
	return items
}

// scrollOnlyUpdate simulates a scroll-only Update followed by View.
func scrollOnlyUpdate(u *UI, lines int) tea.View {
	u.beginFrameUpdate()
	u.markScrollOnly()
	_ = u.chat.ScrollBy(lines)
	u.endFrameUpdate()
	return u.View()
}

func TestView_ScrollOnlyUpdateHitsCache(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)

	first := u.View()
	require.Equal(t, 0, u.frames.hits)
	require.Equal(t, 1, u.frames.Len(), "fresh frame must be memoized")

	// A non-scroll update resets the cache and renders again.
	second := u.View()
	require.Equal(t, 0, u.frames.hits)
	require.Equal(t, 2, u.frames.misses)
	require.Equal(t, first.Content, second.Content)

	// A scroll-only update at the same position is served from cache.
	u.markScrollOnly()
	third := u.View()
	require.Equal(t, 1, u.frames.hits)
	require.Equal(t, first.Content, third.Content)
	require.False(t, u.scrollOnlyUpdate, "flag must be consumed by View")
}

func TestView_ScrollAwayAndBackHitsCache(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.chat.ScrollToTop()

	top := u.View()
	down := scrollOnlyUpdate(u, 4)
	require.NotEqual(t, top.Content, down.Content, "scrolling must change the frame")
	require.Equal(t, 0, u.frames.hits)
	require.Equal(t, 2, u.frames.Len())

	back := scrollOnlyUpdate(u, -4)
	require.Equal(t, 1, u.frames.hits, "returning to a rendered position must hit")
	require.Equal(t, top.Content, back.Content)

	again := scrollOnlyUpdate(u, 4)
	require.Equal(t, 2, u.frames.hits)
	require.Equal(t, down.Content, again.Content)
}

func TestView_ClampedOverscrollHitsCache(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.chat.ScrollToBottom()
	bottom := u.View()

	for range 5 {
		v := scrollOnlyUpdate(u, 5)
		require.Equal(t, bottom.Content, v.Content)
	}
	require.Equal(t, 5, u.frames.hits, "overscroll at the bottom must be served from cache")
	require.Equal(t, 1, u.frames.Len())
}

func TestView_ContentChangeBetweenScrollsIsNotStale(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.chat.ScrollToTop()
	before := u.View()

	// A message update is not scroll-only: the cache must reset.
	u.beginFrameUpdate()
	u.chat.SetMessages("", frameTestItems("changed")...)
	u.chat.ScrollToTop()
	u.endFrameUpdate()
	after := u.View()
	require.NotEqual(t, before.Content, after.Content)
	require.Equal(t, 0, u.frames.hits)

	// A following scroll-only View at the same key serves the new content.
	u.markScrollOnly()
	v := u.View()
	require.Equal(t, 1, u.frames.hits)
	require.Equal(t, after.Content, v.Content)
}

func TestView_LayoutChangeOverridesScrollOnly(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)

	u.View()
	require.Equal(t, 1, u.frames.Len())

	u.markScrollOnly()
	u.updateSize()
	u.View()
	require.Equal(t, 0, u.frames.hits, "layout change must not serve a memoized frame")
	require.False(t, u.frameDirty)
}

func TestView_LayoutChangeDuringDrawIsNotStoredUnderStaleKey(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.View()
	require.Equal(t, 1, u.frames.Len())

	// Resize without recomputing layout: Draw detects the drift, calls
	// updateSize, and sets frameDirty after the key was computed.
	u.markScrollOnly()
	u.width += 10
	u.View()
	require.Equal(t, 0, u.frames.hits)
	require.Equal(t, 0, u.frames.Len(), "frame drawn under a changed layout must not be memoized")
	require.False(t, u.frameDirty, "dirty flag must not leak into the next update")

	u.View()
	require.Equal(t, 1, u.frames.Len())
}

// TestView_MemoizesTheFrameItComposes pins that View goes through
// frameContent: opening a dialog drops the frame rendered without it, the
// dialog frame is memoized on its own, and a scroll-only update serves it.
func TestView_MemoizesTheFrameItComposes(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.View()
	require.Equal(t, 1, u.frames.Len())

	u.dialog.OpenDialog(newBoxDialog(4))
	view := u.View()
	require.Contains(t, view.Content, "row 0")
	require.Equal(t, 1, u.frames.Len(), "the dialog frame replaces the one drawn without it")
	hits := u.frames.hits

	u.markScrollOnly()
	view = u.View()
	require.Equal(t, hits+1, u.frames.hits, "a dialog frame is served while the stack is unchanged")
	require.Contains(t, view.Content, "row 0")
}

// TestFrameContent_DialogFramesAreMemoized pins #200: a dialog no longer
// turns the frame cache off. Opening one drops the frames rendered without
// it, and the frames rendered with it are memoized.
func TestFrameContent_DialogFramesAreMemoized(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.frameContent()
	require.Equal(t, 1, u.frames.Len())

	u.dialog.OpenDialog(newBoxDialog(4))
	u.frameContent()
	require.Equal(t, 1, u.frames.Len(), "the dialog frame is memoized on its own")
	require.Equal(t, 0, u.frames.hits)

	u.markScrollOnly()
	u.frameContent()
	require.Equal(t, 1, u.frames.hits, "a frame with a dialog is served from the cache")

	u.dialog.CloseFrontDialog()
	u.frameContent()
	require.Equal(t, 1, u.frames.Len(), "closing the dialog must drop its frames")
	require.Equal(t, 1, u.frames.hits)
}

// TestFrameContent_DialogKeystrokeDoesNotRerenderTranscript pins the point
// of memoizing the regions under a dialog: a keystroke that changes the
// dialog redraws the dialog and the status hints, and touches nothing else.
func TestFrameContent_DialogKeystrokeDoesNotRerenderTranscript(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.chat.SetMessages("", benchTranscript(u, 4)...)
	u.updateLayoutAndSize()
	u.chat.ScrollToBottom()
	u.dialog.OpenDialog(newBoxDialog(5))

	first := viewCheckedContent(t, u, "dialog frame")
	require.Contains(t, first, "row 0")

	// The chat records its last drawn output. Dropping it turns "did Draw
	// run?" into a check the next frame answers; the oracle frame below
	// is drawn only after that check.
	u.chat.drawCache = nil
	u.beginFrameUpdate()
	u.dialog.DialogLast().HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
	// A message the dialog consumed changes nothing under it. ui.go marks
	// such an update scroll-only so the memoized regions are reused; this
	// stands in for that hook until View is wired to frameContent.
	u.markScrollOnly()
	sec, _ := u.frameContent()
	require.Nil(t, u.chat.drawCache, "a dialog keystroke must not redraw the transcript")
	require.Equal(t, 1, u.frames.hits, "the keystroke frame comes from the cache")
	require.Equal(t, oracleFrame(u), sec, "the composited frame must match a plain draw")
	require.NotEqual(t, first, sec, "the dialog itself must be redrawn")
	require.Contains(t, sec, "row 1")
}

// TestFrameContent_DialogMatchesUncachedFrame is the oracle for the
// composited path: whatever the cache does, the frame it serves must be
// the frame a plain draw produces, dialog and status hints included.
func TestFrameContent_DialogMatchesUncachedFrame(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.chat.SetMessages("", benchTranscript(u, 3)...)
	u.updateLayoutAndSize()
	u.chat.ScrollToBottom()
	u.dialog.OpenDialog(newBoxDialog(6))

	views := func(u *UI) (string, string) {
		cached, _ := u.frameContent()
		return cached, oracleFrame(u)
	}

	cached, plain := views(u)
	require.Equal(t, plain, cached)

	// Every keystroke and every status change must still match: the
	// cached path rebuilds from the memoized regions each time.
	for _, msg := range []tea.KeyPressMsg{
		{Code: tea.KeyDown},
		{Code: tea.KeyDown},
		{Code: 'x', Text: "x"},
		{Code: tea.KeyUp},
	} {
		u.beginFrameUpdate()
		u.dialog.DialogLast().HandleMsg(msg)
		u.markScrollOnly()
		cached, plain = views(u)
		require.Equal(t, plain, cached)
		require.Positive(t, u.frames.hits, "the dialog frames are memoized")
	}
}

// viewCheckedContent renders a frame through the cache and requires it to
// agree with the same frame drawn without the cache.
func viewCheckedContent(t *testing.T, u *UI, what string) string {
	t.Helper()
	got, _ := u.frameContent()
	require.Equal(t, oracleFrame(u), got, "memoized frame differs from a plain draw after %s", what)
	return got
}

// TestFrameContent_DialogResizeLeavesNoStaleCells pins the composited path
// when the stack's rectangle changes: rows the previous dialog painted come
// back from the memoized regions, and rows the new one paints are rebuilt.
func TestFrameContent_DialogResizeLeavesNoStaleCells(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.chat.SetMessages("", benchTranscript(u, 2)...)
	u.updateLayoutAndSize()

	u.dialog.OpenDialog(newBoxDialog(14))
	big := viewCheckedContent(t, u, "large dialog")
	u.dialog.CloseFrontDialog()
	u.dialog.OpenDialog(newBoxDialog(2))
	small := viewCheckedContent(t, u, "small dialog")

	require.NotEqual(t, big, small)
	require.Contains(t, small, "row 1")
	require.NotContains(t, small, "row 13", "the old dialog's rows must not survive")
}

// TestFrameContent_DialogWithoutHints pins the status row when the front
// dialog offers no hints of its own: the plain view's hint row must not
// survive under it.
func TestFrameContent_DialogWithoutHints(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.chat.SetMessages("", benchTranscript(u, 2)...)
	u.updateLayoutAndSize()
	u.dialog.OpenDialog(stubDialog{})
	viewCheckedContent(t, u, "dialog with no hints")
}

// oracleFrame renders the current state with memoization off.
func oracleFrame(u *UI) string {
	frames := u.frames
	u.frames = nil
	content, _ := u.frameContent()
	u.frames = frames
	return content
}

func TestFrameGC_ArmsOnceAndDrainsWhenIdle(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)

	u.beginFrameUpdate()
	require.Nil(t, u.endFrameUpdate(), "non-scroll update must not arm the GC timer")

	u.markScrollOnly()
	require.NotNil(t, u.endFrameUpdate(), "first scroll-only update must arm the GC timer")
	require.True(t, u.frameGCArmed)
	require.Nil(t, u.endFrameUpdate(), "must not double-arm")
	u.View()
	require.Equal(t, 1, u.frames.Len())

	// GC while frames are still fresh: nothing swept, frame served, re-armed.
	u.beginFrameUpdate()
	u.handleFrameGC()
	require.True(t, u.scrollOnlyUpdate, "GC must not invalidate frames")
	require.NotNil(t, u.endFrameUpdate(), "GC must re-arm while frames remain")
	u.View()
	require.Equal(t, 1, u.frames.hits)

	// GC after everything expired: cache drains and the render is not stored.
	now := time.Now()
	u.frames.now = func() time.Time { return now.Add(2 * time.Minute) }
	u.beginFrameUpdate()
	u.handleFrameGC()
	require.False(t, u.scrollOnlyUpdate)
	require.True(t, u.frameSkipPut)
	require.Nil(t, u.endFrameUpdate(), "GC must stop once the cache is empty")
	u.View()
	require.Equal(t, 0, u.frames.Len(), "post-drain render must not be memoized")
	require.False(t, u.frameSkipPut)
	require.False(t, u.frameGCArmed)
}

func TestKeyScroll_DoesNotSequenceGCTick(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.chat.Focus()
	u.chat.ScrollToBottom()

	u.beginFrameUpdate()
	cmd := u.handleKeyPressMsg(tea.KeyPressMsg{Code: tea.KeyPgUp})
	require.True(t, u.scrollOnlyUpdate)
	require.False(t, u.frameGCArmed, "key handler must not arm the GC timer itself")
	require.Nil(t, cmd, "scroll key with no animations must produce no sequenced cmds")
	require.NotNil(t, u.endFrameUpdate())
}

func TestUpdate_WheelScrollThroughUpdateHitsCache(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.chat.ScrollToBottom()
	u.chat.SetSelected(u.chat.Len() - 1)
	bottom := u.View()

	wheel := common.CoalescedWheelMsg{
		Mouse:  tea.Mouse{X: u.layout.main.Min.X + 1, Y: u.layout.main.Min.Y + 1},
		DeltaY: 1,
	}
	_, cmd := u.Update(wheel)
	require.NotNil(t, cmd, "first scroll-only update must return the GC arm")
	require.True(t, u.frameGCArmed)
	v := u.View()
	require.Equal(t, 1, u.frames.hits, "clamped wheel scroll must be served from cache")
	require.Equal(t, bottom.Content, v.Content)

	_, _ = u.Update(wheel)
	u.View()
	require.Equal(t, 2, u.frames.hits)

	// Scrolling up moves to a new position (and may move the selection):
	// a miss. Scrolling back down and then overscrolling again must hit
	// the frame rendered on the way back.
	up := wheel
	up.DeltaY = -1
	_, _ = u.Update(up)
	moved := u.View()
	require.NotEqual(t, bottom.Content, moved.Content)
	require.Equal(t, 2, u.frames.hits)
	_, _ = u.Update(wheel)
	back := u.View()
	_, _ = u.Update(wheel)
	again := u.View()
	require.Equal(t, 3, u.frames.hits)
	require.Equal(t, back.Content, again.Content)
	require.True(t, u.chat.AtBottom())
}

func TestUpdate_FrameGCMsgReArmsThroughUpdate(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.View()

	u.markScrollOnly()
	require.NotNil(t, u.endFrameUpdate())
	u.View()
	require.Equal(t, 1, u.frames.Len())

	_, cmd := u.Update(frameGCMsg{})
	require.NotNil(t, cmd, "GC through Update must re-arm while frames remain")
	require.True(t, u.frameGCArmed)
	u.View()
	require.Equal(t, 2, u.frames.hits, "GC must not discard fresh frames")

	now := time.Now()
	u.frames.now = func() time.Time { return now.Add(2 * time.Minute) }
	_, cmd = u.Update(frameGCMsg{})
	require.Nil(t, cmd, "GC through Update must disarm once drained")
	require.False(t, u.frameGCArmed)
	u.View()
	require.Equal(t, 0, u.frames.Len())
}

func TestUpdate_DirtyFromNonCacheableViewResetsNextScrollOnlyView(t *testing.T) {
	t.Parallel()
	u := newFrameTestUI(t)
	u.View()
	require.Equal(t, 1, u.frames.Len())

	// A layout change inside a scroll-only update while a dialog is open
	// leaves frameDirty behind; the next scroll-only view after the dialog
	// closes must not serve the pre-change frame.
	u.dialog.OpenDialog(stubDialog{})
	u.markScrollOnly()
	u.updateSize()
	u.View()
	hits := u.frames.hits

	u.dialog.CloseFrontDialog()
	u.markScrollOnly()
	u.View()
	require.Equal(t, hits, u.frames.hits, "the dialog's frame must not be served once it is gone")
}
