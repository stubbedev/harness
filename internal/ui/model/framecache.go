package model

import (
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/ultraviolet/screen"
	"github.com/stubbedev/harness/internal/ui/dialog"
)

const (
	// frameCacheTTL bounds how long a memoized frame may be served after it
	// was rendered. It is a safety valve: even if a state change slips past
	// invalidation, a stale frame is replaced within one TTL of the next
	// update, and by the idle GC within two TTLs when there is none.
	frameCacheTTL = 3 * time.Second

	// frameCacheMaxEntries caps the number of memoized frames. A frame is
	// the full styled screen as text; at a large terminal with heavily
	// styled chat content this can reach several hundred KB each, so the
	// cap bounds worst-case memory to roughly 10-20 MB.
	frameCacheMaxEntries = 32
)

// frameGCMsg is sent on a timer to sweep expired frames when the UI is
// otherwise idle, so a burst of scrolling does not pin memory indefinitely.
type frameGCMsg struct{}

// frameKey identifies a rendered frame for a given chat scroll position.
// Everything else that affects the frame (layout, items, sidebar content,
// textarea) invalidates the whole cache via reset, so the key only needs to
// capture what a scroll-only update is allowed to change. State that is
// read live at render time rather than delivered by a message (e.g. the
// agent busy flag) can lag for at most one TTL within a scroll burst; the
// TTL is the safety valve for that.
//
// dialog records which of the two shapes the entry has: a frame with no
// dialog stack memoizes its whole content, while one with a dialog memoizes
// the regions under the stack and redraws the stack on every hit, so its
// content is only valid while the stack is open.
type frameKey struct {
	width, height int
	dialog        bool
	// layout is the geometry the frame was composed at. It moves with the
	// editor's height and the tasks strip's rows, not only with the terminal
	// size, so a frame whose transcript area changed is never served for the
	// geometry it was not drawn at.
	layout uiLayout
	// theme and resizing are read by Chat.Draw but not carried by RenderState:
	// a theme switch re-renders every item at the same versions, and the
	// scrollbar is suppressed mid-resize, so both change the transcript at an
	// unchanged RenderState.
	theme    string
	resizing bool
	chat     RenderState
}

type frameEntry struct {
	content string
	cursor  *tea.Cursor
	// base and baseLines hold a dialog frame's regions drawn with the stack
	// out of the way: its cells and its flattened lines, one per screen row. A
	// hit blits the cells back, draws the stack over them and re-flattens only
	// the rows the stack touched, so a dialog keystroke never re-renders the
	// transcript and a stack that covers part of a row cannot drop the cells
	// beside it. Both are nil for frames without a dialog, which are served
	// whole.
	base      *uv.ScreenBuffer
	baseLines []string
	// at is the render time and drives TTL expiry; lastUsed is the last hit
	// and drives eviction, so a hot frame (e.g. the clamped bottom during
	// overscroll) is kept while still expiring on schedule.
	at       time.Time
	lastUsed time.Time
}

// frameCache memoizes fully rendered frames keyed by chat scroll position.
//
// Bubble Tea calls View after every Update, so a flood of wheel events pays
// for a full redraw per event even when the scroll offset did not move
// (clamped at the top or bottom) or moved back to a position rendered a
// moment ago. Serving those frames from memory keeps the event loop
// draining instead of blocking input behind redraw work.
type frameCache struct {
	entries map[frameKey]*frameEntry
	ttl     time.Duration
	max     int
	now     func() time.Time

	hits, misses int
	// putSkips counts frames dropped because the state moved while Draw
	// was rendering them.
	putSkips int
}

func newFrameCache(ttl time.Duration, maxEntries int) *frameCache {
	return &frameCache{
		entries: make(map[frameKey]*frameEntry, maxEntries),
		ttl:     ttl,
		max:     maxEntries,
		now:     time.Now,
	}
}

// Len returns the number of memoized frames, including expired ones that
// have not yet been swept.
func (c *frameCache) Len() int {
	return len(c.entries)
}

func (c *frameCache) expired(e *frameEntry, now time.Time) bool {
	return now.Sub(e.at) > c.ttl
}

// lookup returns the live entry for key, or nil when it is absent or past
// its TTL. A hit counts as a use; the TTL itself is not extended.
func (c *frameCache) lookup(key frameKey) *frameEntry {
	e, ok := c.entries[key]
	if !ok {
		return nil
	}
	now := c.now()
	if c.expired(e, now) {
		delete(c.entries, key)
		return nil
	}
	e.lastUsed = now
	return e
}

// get returns the memoized frame for key if present and within TTL.
func (c *frameCache) get(key frameKey) (string, *tea.Cursor, bool) {
	e := c.lookup(key)
	if e == nil {
		c.misses++
		return "", nil, false
	}
	c.hits++
	if e.cursor == nil {
		return e.content, nil, true
	}
	cur := *e.cursor
	return e.content, &cur, true
}

// put memoizes a frame, sweeping expired entries first and evicting the
// least recently used entry when the cache is full.
func (c *frameCache) put(key frameKey, content string, cursor *tea.Cursor) {
	c.store(key, content, cursor, nil, nil)
}

// putBase memoizes a dialog frame whose regions under the stack were drawn
// separately, keeping both the cells and the lines so every later hit can
// redraw the stack over them instead of re-rendering the transcript.
func (c *frameCache) putBase(key frameKey, content string, cursor *tea.Cursor, base *uv.ScreenBuffer, lines []string) {
	c.store(key, content, cursor, base, lines)
}

func (c *frameCache) store(key frameKey, content string, cursor *tea.Cursor, base *uv.ScreenBuffer, lines []string) {
	now := c.now()
	c.gc(now)
	if _, ok := c.entries[key]; !ok && len(c.entries) >= c.max {
		c.evictLRU()
	}
	var cur *tea.Cursor
	if cursor != nil {
		copied := *cursor
		cur = &copied
	}
	c.entries[key] = &frameEntry{content: content, cursor: cur, base: base, baseLines: lines, at: now, lastUsed: now}
}

// gc removes every entry older than the TTL.
func (c *frameCache) gc(now time.Time) {
	for key, e := range c.entries {
		if c.expired(e, now) {
			delete(c.entries, key)
		}
	}
}

func (c *frameCache) evictLRU() {
	var (
		victimKey frameKey
		victim    *frameEntry
	)
	for key, e := range c.entries {
		if victim == nil || e.lastUsed.Before(victim.lastUsed) {
			victimKey, victim = key, e
		}
	}
	if victim != nil {
		delete(c.entries, victimKey)
	}
}

// reset drops every memoized frame. Called whenever an update may have
// changed anything other than the chat scroll position.
func (c *frameCache) reset() {
	if len(c.entries) == 0 {
		return
	}
	clear(c.entries)
}

// markScrollOnly flags the current update as having changed nothing but the
// chat scroll position or selection, which lets View serve a memoized frame
// for that position. Update arms the idle GC timer when the flag is set; it
// is not returned here so callers that sequence their commands do not put a
// blocking tick ahead of real work.
func (m *UI) markScrollOnly() {
	m.scrollOnlyUpdate = true
}

// invalidateFrames forces the next View to drop all memoized frames, even if
// the current update was marked scroll-only.
func (m *UI) invalidateFrames() {
	m.frameDirty = true
}

// beginFrameUpdate clears the per-update memoization flag so a flag left
// over from an update whose View never consumed it cannot leak into this
// one.
func (m *UI) beginFrameUpdate() {
	m.scrollOnlyUpdate = false
	m.frameSkipPut = false
}

// endFrameUpdate returns the command that arms the idle GC timer when this
// update was scroll-only, the coming View can actually memoize a frame, and
// no timer is pending.
func (m *UI) endFrameUpdate() tea.Cmd {
	if !m.scrollOnlyUpdate || !m.frameCacheable() {
		return nil
	}
	return m.armFrameGC()
}

// frameCacheable reports whether the current UI state renders frames that
// may be memoized. The dialog stack is not part of the test: a frame drawn
// with one is memoized as the regions under the stack plus the stack drawn
// over them (see frameContent).
func (m *UI) frameCacheable() bool {
	return m.frames != nil && m.state == uiChat
}

func (m *UI) armFrameGC() tea.Cmd {
	if m.frames == nil || m.frameGCArmed {
		return nil
	}
	m.frameGCArmed = true
	return tea.Tick(m.frames.ttl, func(time.Time) tea.Msg { return frameGCMsg{} })
}

// handleFrameGC sweeps expired frames. The sweep itself changes nothing
// visible, so the update is marked scroll-only to avoid discarding
// still-valid frames; Update re-arms the timer through endFrameUpdate while
// frames remain. When the sweep empties the cache the UI has been idle for a
// full TTL: the frame rendered by the following View is not memoized so
// nothing stays pinned and the timer is left disarmed until the next scroll.
func (m *UI) handleFrameGC() {
	m.frameGCArmed = false
	if m.frames == nil {
		return
	}
	m.frames.gc(m.frames.now())
	if m.frames.Len() == 0 {
		m.frameSkipPut = true
		return
	}
	m.scrollOnlyUpdate = true
}

// frameKeyFor builds the key for the current state. When allowDialog is
// set a frame with a dialog stack is keyed too: its regions under the stack
// are memoized and the stack is redrawn on top of them, so it stays correct
// across dialog keystrokes. View's own path leaves it off, since a frame it
// renders has the stack composited in and cannot be re-keyed to a different
// dialog state.
func (m *UI) frameKeyFor(allowDialog bool) (frameKey, bool) {
	if m.frames == nil || m.state != uiChat {
		return frameKey{}, false
	}
	dialogOpen := m.dialog.HasDialogs()
	if dialogOpen && !allowDialog {
		return frameKey{}, false
	}
	return frameKey{
		width:    m.width,
		height:   m.height,
		dialog:   dialogOpen,
		layout:   m.generateLayout(m.width, m.height),
		theme:    m.themeKey,
		resizing: m.chat.resizing,
		chat:     m.chat.RenderState(),
	}, true
}

// beginFrame consumes the per-update memoization flags and returns the key
// for the frame about to be rendered, resetting the cache when the update
// was not scroll-only.
func (m *UI) beginFrame(allowDialog bool) (key frameKey, ok bool) {
	scrollOnly := m.scrollOnlyUpdate && !m.frameDirty
	m.scrollOnlyUpdate = false
	m.frameDirty = false
	if m.frames == nil {
		return frameKey{}, false
	}
	if !scrollOnly {
		m.frames.reset()
	}
	return m.frameKeyFor(allowDialog)
}

// storeFrame memoizes a freshly rendered frame under key. If Draw changed
// the layout while rendering (frameDirty set after currentFrameKey consumed
// it) the frame no longer matches the key and every earlier frame is stale,
// so the cache is reset instead. GC-triggered renders are not stored so the
// cache drains fully when idle.
func (m *UI) storeFrame(key frameKey, content string, cursor *tea.Cursor) {
	m.storeRendered(key, content, cursor, nil, nil)
}

// storeComposite memoizes a dialog frame built under the stack, keeping the
// cells and lines so a later hit can rebuild the frame from them.
func (m *UI) storeComposite(key frameKey, content string, cursor *tea.Cursor, base *uv.ScreenBuffer, lines []string) {
	m.storeRendered(key, content, cursor, base, lines)
}

func (m *UI) storeRendered(key frameKey, content string, cursor *tea.Cursor, base *uv.ScreenBuffer, lines []string) {
	if m.frameDirty {
		m.frameDirty = false
		m.frames.reset()
		return
	}
	if m.frameSkipPut {
		m.frameSkipPut = false
		return
	}
	// Re-read the key after Draw. Rendering an item may bump its version
	// (the list does the same re-read for the same reason), and Draw may
	// re-anchor the list in follow mode. Either way the frame no longer
	// depicts the state key describes, so storing it would serve a frame
	// under a position it does not match.
	if now, ok := m.frameKeyFor(base != nil || key.dialog); !ok || now != key {
		m.frames.putSkips++
		return
	}
	if base != nil {
		m.frames.putBase(key, content, cursor, base, lines)
		return
	}
	m.frames.put(key, content, cursor)
}

// frameContent renders the frame for the current state, serving it from the
// frame cache when it can, and returns its content and cursor. It owns the
// whole of View's frame work: the memoized lookup, the draw, the flatten and
// the store.
//
// A frame with a dialog stack is cached too: its stable region (the
// transcript) is memoized and the stack is composited over it, so a dialog
// keystroke never re-renders the transcript. A frame that misses the cache but
// whose transcript did not change - a keystroke, a status change - is rebuilt
// the same way from the base cache (see renderFrame), so it does not re-render
// the transcript either.
func (m *UI) frameContent() (string, *tea.Cursor) {
	key, cacheable := m.beginFrame(true)
	if cacheable {
		if e := m.frames.lookup(key); e != nil {
			if !key.dialog {
				m.frames.hits++
				return e.content, copyCursor(e.cursor)
			}
			if e.base != nil && len(e.baseLines) == m.height {
				m.frames.hits++
				return m.composeDialogFrame(e)
			}
		}
		m.frames.misses++
	}

	if !cacheable {
		resizeScreenBuffer(&m.canvas, m.width, m.height)
		cursor := m.Draw(m.canvas, m.canvas.Bounds())
		content := m.flattenCanvas()
		return content, cursor
	}

	if key.dialog {
		return m.renderDialogFrame(key)
	}
	return m.renderPlainFrame(key)
}

// renderPlainFrame renders a cacheable frame with no dialog stack. Its
// overlays (header, tasks strip, editor, command picker, status) occupy whole
// row bands of their own and never overlap the transcript, so when the memoized
// transcript still matches the base key the frame is rebuilt from those rows and
// only the overlay rows are re-flattened; otherwise the transcript is drawn
// once and memoized.
func (m *UI) renderPlainFrame(key frameKey) (string, *tea.Cursor) {
	resizeScreenBuffer(&m.canvas, m.width, m.height)
	m.syncFrameLayout(m.canvas.Bounds())

	baseKey, _ := m.baseKeyFor()
	lines, hit := m.base.lookup(baseKey)
	var content string
	if hit {
		// No overlay band overlaps the transcript, and each repaints its whole
		// row, so the transcript rows come from the memoized lines and only the
		// overlay rows are re-flattened from the canvas.
		touched := make(rowSet, 16)
		scr := recordingScreen{Screen: m.canvas, rows: touched}
		_, _ = m.drawOverlays(scr, time.Now())
		content = composeLines(lines, touched, m.canvas)
	} else {
		screen.Clear(&m.canvas)
		m.drawStable(&m.canvas)
		_, _ = m.drawOverlays(m.canvas, time.Now())
		lines = m.flattenCanvasLines()
		content = strings.Join(lines, "\n")
		m.storeBase(lines)
	}
	cursor := m.frameCursor()
	m.storeFrame(key, content, cursor)
	return content, cursor
}

// renderDialogFrame renders a cacheable frame with a dialog stack. The regions
// under the stack are drawn with the stack out of the way and memoized, then the
// stack is drawn over them and only the rows it and the status bar touch are
// re-flattened, so the transcript under it is never re-rendered and a stack that
// covers part of a row keeps the cells beside it.
func (m *UI) renderDialogFrame(key frameKey) (string, *tea.Cursor) {
	resizeScreenBuffer(&m.canvas, m.width, m.height)
	m.syncFrameLayout(m.canvas.Bounds())
	m.drawBase()
	base := cloneScreenBuffer(&m.canvas)
	baseLines := m.flattenCanvasLines()
	cursor, touched := m.drawStackOverlays(m.canvas)
	content := composeLines(baseLines, touched, m.canvas)
	m.storeComposite(key, content, cursor, base, baseLines)
	return content, cursor
}

// drawBase draws the regions under the dialog stack with the stack out of the
// way, so they can be memoized on their own; drawOverlays corrects the rows that
// depend on the stack.
func (m *UI) drawBase() {
	dialogs := m.dialog
	defer func() { m.dialog = dialogs }()
	m.dialog = emptyDialogs
	_ = m.Draw(m.canvas, m.canvas.Bounds())
}

// storeBase memoizes the transcript just drawn under the state it actually
// rendered, unless the layout moved under the draw, in which case it no longer
// matches the state it was keyed on.
func (m *UI) storeBase(lines []string) {
	if m.frameDirty {
		return
	}
	if rendered, ok := m.baseKeyFor(); ok {
		m.base.store(rendered, lines)
	}
}

// composeDialogFrame rebuilds a dialog frame from the cells and rows memoized
// under the stack and the stack as it is now.
func (m *UI) composeDialogFrame(e *frameEntry) (string, *tea.Cursor) {
	resizeScreenBuffer(&m.canvas, m.width, m.height)
	copyScreenBuffer(&m.canvas, e.base)
	cursor, touched := m.drawStackOverlays(m.canvas)
	return composeLines(e.baseLines, touched, m.canvas), cursor
}

// drawStackOverlays draws what a dialog changes over the memoized regions: the
// status bar, whose hint row follows the front dialog, and then the stack
// itself, which paints over everything. Only those rows are re-flattened, so a
// dialog keystroke leaves the transcript, header and editor untouched. It
// returns the cursor the stack asks for and the rows it wrote.
func (m *UI) drawStackOverlays(scr uv.Screen) (*tea.Cursor, rowSet) {
	touched := make(rowSet, 8)
	rec := recordingScreen{Screen: scr, rows: touched}
	m.status.Draw(rec, m.layout.status)
	return m.dialog.Draw(rec, rec.Bounds()), touched
}

// baseKey identifies a memoized transcript: every input that can change a
// rendered transcript row and nothing that cannot, so it can be reused for any
// frame it matches.
//
// layout carries the transcript's rectangle (which moves with the editor's
// height and the tasks strip, not just the terminal size); theme and resizing
// change the transcript at an unchanged RenderState; chat folds the scroll
// position, selection, focus, scrollbar and every item version.
type baseKey struct {
	width, height int
	layout        uiLayout
	theme         string
	resizing      bool
	chat          RenderState
}

// frameBase memoizes the flattened transcript of the last rendered frame. The
// whole-frame cache is dropped on every non-scroll update, so without it a
// single keystroke would re-render and re-flatten the transcript; with it the
// keystroke reuses these rows and re-flattens only the rows around them. One
// entry is enough: a keystroke leaves the key unchanged, while scrolling and
// streaming move it, and those frames are served or rebuilt by the whole-frame
// cache.
type frameBase struct {
	key   baseKey
	lines []string
	valid bool

	hits, misses int
}

// lookup returns the memoized transcript when key matches it.
func (b *frameBase) lookup(key baseKey) ([]string, bool) {
	if b.valid && b.key == key {
		b.hits++
		return b.lines, true
	}
	b.misses++
	return nil, false
}

// store replaces the memoized transcript.
func (b *frameBase) store(key baseKey, lines []string) {
	b.key = key
	b.lines = lines
	b.valid = true
}

// baseKeyFor builds the key for the current transcript. It is valid only while
// a chat is on screen, which is the only state that memoizes a transcript.
func (m *UI) baseKeyFor() (baseKey, bool) {
	if m.state != uiChat {
		return baseKey{}, false
	}
	return baseKey{
		width:    m.width,
		height:   m.height,
		layout:   m.generateLayout(m.width, m.height),
		theme:    m.themeKey,
		resizing: m.chat.resizing,
		chat:     m.chat.RenderState(),
	}, true
}

// composeLines joins the memoized base lines, re-rendering the rows the
// overlays touched from the live canvas. Every other row keeps its memoized
// text, which is what a keystroke or a dialog keystroke saves.
func composeLines(baseLines []string, touched rowSet, canvas uv.ScreenBuffer) string {
	lines := make([]string, len(baseLines))
	for y := range baseLines {
		if _, ok := touched[y]; ok && y < len(canvas.Lines) {
			lines[y] = flattenLine(canvas.Lines[y].Render())
			continue
		}
		lines[y] = baseLines[y]
	}
	return strings.Join(lines, "\n")
}

// emptyDialogs stands in for the dialog stack while a frame's regions under it
// are drawn, so they can be memoized on their own.
var emptyDialogs = dialog.NewOverlay()

// rowSet records the screen rows a draw wrote into.
type rowSet map[int]struct{}

// recordingScreen forwards draws to a screen and records the rows they land
// on. The overlays draw through it, so a composed frame knows which rows to
// re-flatten.
type recordingScreen struct {
	uv.Screen
	rows rowSet
}

func (s recordingScreen) SetCell(x, y int, c *uv.Cell) {
	if _, seen := s.rows[y]; !seen {
		s.rows[y] = struct{}{}
	}
	s.Screen.SetCell(x, y, c)
}

// flattenCanvas flattens the canvas into the frame's content string.
func (m *UI) flattenCanvas() string {
	return strings.Join(m.flattenCanvasLines(), "\n")
}

// flattenCanvasLines flattens the canvas into one string per screen row,
// normalizing newlines and trimming trailing spaces in one pass: splitting
// first makes the global "\r\n" -> "\n" rewrite a per-line suffix trim,
// which saves two full-frame copies per uncached frame.
func (m *UI) flattenCanvasLines() []string {
	rendered := m.canvas.Render()
	lines := make([]string, 0, m.height)
	for line := range strings.SplitSeq(rendered, "\n") {
		lines = append(lines, flattenLine(line))
	}
	return lines
}

func flattenLine(line string) string {
	return strings.TrimRight(strings.TrimSuffix(line, "\r"), " ")
}

// copyCursor returns a copy of cursor the caller can hand out, so a hit
// cannot mutate the memoized entry.
func copyCursor(cursor *tea.Cursor) *tea.Cursor {
	if cursor == nil {
		return nil
	}
	copied := *cursor
	return &copied
}

// cloneScreenBuffer deep-copies buf's cells, so later draws into buf cannot
// reach the copy.
func cloneScreenBuffer(buf *uv.ScreenBuffer) *uv.ScreenBuffer {
	if buf == nil || buf.RenderBuffer == nil {
		return nil
	}
	clone := uv.NewScreenBuffer(buf.Bounds().Dx(), buf.Bounds().Dy())
	clone.Method = buf.Method
	copyScreenBuffer(&clone, buf)
	return &clone
}

// copyScreenBuffer replaces dst's cells with src's, leaving dst's size alone.
func copyScreenBuffer(dst, src *uv.ScreenBuffer) {
	for y := range dst.Lines {
		var line uv.Line
		if y < len(src.Lines) {
			line = src.Lines[y]
		}
		target := dst.Lines[y]
		n := copy(target, line)
		for i := n; i < len(target); i++ {
			target[i] = uv.EmptyCell
		}
	}
}
