package model

import (
	"image"
	"strconv"
	"strings"
	"testing"

	"charm.land/bubbles/v2/textarea"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/envvars"
	"github.com/stubbedev/harness/internal/ui/chat"
	"github.com/stubbedev/harness/internal/ui/common"
)

// testMessageItem is a minimal chat item used to populate the chat list
// without pulling in full message rendering machinery.
type testMessageItem struct {
	id   string
	text string
}

func (m testMessageItem) ID() string           { return m.id }
func (m testMessageItem) Render(int) string    { return m.text }
func (m testMessageItem) RawRender(int) string { return m.text }
func (m testMessageItem) Version() uint64      { return 0 }
func (m testMessageItem) Finished() bool       { return true }

var _ chat.MessageItem = testMessageItem{}

// mutableMessageItem is a test message item whose rendered height can grow
// over time, simulating streaming content that increases the item's height.
type mutableMessageItem struct {
	id      string
	lines   int
	version uint64
}

func (m *mutableMessageItem) ID() string { return m.id }
func (m *mutableMessageItem) Render(width int) string {
	lines := make([]string, m.lines)
	for i := range lines {
		lines[i] = "line"
	}
	return strings.Join(lines, "\n")
}
func (m *mutableMessageItem) RawRender(width int) string { return m.Render(width) }
func (m *mutableMessageItem) Version() uint64            { return m.version }
func (m *mutableMessageItem) Finished() bool             { return false }

var _ chat.MessageItem = (*mutableMessageItem)(nil)

// newTestUI builds a focused uiChat model with dynamic textarea sizing enabled.
// It intentionally keeps dependencies minimal so layout behavior can be tested
// in isolation.
func newTestUI() *UI {
	com := common.DefaultCommon(nil)

	ta := textarea.New()
	ta.SetStyles(com.Styles.Editor.Textarea)
	ta.ShowLineNumbers = false
	ta.CharLimit = -1
	ta.SetVirtualCursor(true)
	ta.DynamicHeight = true
	ta.MinHeight = TextareaMinHeight
	ta.MaxHeight = TextareaMaxHeight
	bindEditorKeys(&ta, DefaultKeyMap())
	ta.Focus()

	u := &UI{
		com:      com,
		status:   NewStatus(com, nil),
		chat:     NewChat(com, ChatOptions{Scrollbar: config.ScrollbarDefault}, nil),
		textarea: ta,
		state:    uiChat,
		focus:    uiFocusEditor,
		width:    140,
		height:   45,
	}
	return u
}

func TestUpdateLayoutAndSize_EditorGrowthShrinksChat(t *testing.T) {
	t.Parallel()

	// Baseline layout at min textarea height.
	u := newTestUI()
	u.updateLayoutAndSize()

	initialEditorHeight := u.layout.editor.Dy()
	initialChatHeight := u.layout.main.Dy()

	// Increase textarea content enough to trigger growth, then run the
	// same resize hook used in the real update path.
	prevHeight := u.textarea.Height()
	u.textarea.SetValue(strings.Repeat("line\n", 8))
	u.textarea.MoveToEnd()
	_ = u.handleTextareaHeightChange(prevHeight)

	if got := u.layout.editor.Dy(); got <= initialEditorHeight {
		t.Fatalf("expected editor to grow: got %d, want > %d", got, initialEditorHeight)
	}

	if got := u.layout.main.Dy(); got >= initialChatHeight {
		t.Fatalf("expected chat to shrink: got %d, want < %d", got, initialChatHeight)
	}
}

// TestEditorRectRunsFlushInEveryState pins that the editor region reaches
// the screen edges the same way in every state that has one. uiLanding
// applies an extra cell of side padding to appRect that uiChat does not;
// the editor rect must cancel exactly its ancestor's padding, not a
// hardcoded guess, or the two states silently drift apart (this regressed
// once already: uiLanding's editor kept one uncancelled cell of padding
// while uiChat's did not).
func TestEditorRectRunsFlushInEveryState(t *testing.T) {
	t.Parallel()

	const w, h = 140, 45
	for _, state := range []uiState{uiLanding, uiChat} {
		u := newTestUI()
		u.state = state
		layout := u.generateLayout(w, h)
		if layout.editor.Min.X != 0 || layout.editor.Max.X != w {
			t.Errorf("state %v: editor = [%d, %d), want [0, %d) - flush with the screen edges",
				state, layout.editor.Min.X, layout.editor.Max.X, w)
		}
	}
}

// TestStatusLineSitsAboveEditorInEveryState pins the block order
// [...main][status line][editor] in every state that has an editor: the
// status line row is carved together with the editor rect by
// splitOffEditor, so it must sit directly above it with identical
// horizontal extent - the two can never drift apart.
func TestStatusLineSitsAboveEditorInEveryState(t *testing.T) {
	t.Parallel()

	const w, h = 140, 45
	for _, state := range []uiState{uiLanding, uiChat} {
		u := newTestUI()
		u.state = state
		layout := u.generateLayout(w, h)
		require.Equal(t, 1, layout.header.Dy(), "state %v: status line is one row", state)
		require.Equal(t, layout.editor.Min.Y, layout.header.Max.Y,
			"state %v: status line must sit directly above the editor", state)
		require.Equal(t, layout.editor.Min.X, layout.header.Min.X,
			"state %v: status line must share the editor's left edge", state)
		require.Equal(t, layout.editor.Max.X, layout.header.Max.X,
			"state %v: status line must share the editor's right edge", state)
		require.LessOrEqual(t, layout.main.Max.Y, layout.header.Min.Y,
			"state %v: transcript must end above the status line", state)
	}
}

func TestHandleTextareaHeightChange_FollowModeStaysAtBottom(t *testing.T) {
	t.Parallel()

	// Use enough messages to make the chat scrollable so AtBottom/Follow
	// assertions are meaningful.
	u := newTestUI()

	msgs := make([]chat.MessageItem, 0, 60)
	for i := range 60 {
		msgs = append(msgs, testMessageItem{
			id:   "m-" + strconv.Itoa(i),
			text: "message " + strconv.Itoa(i),
		})
	}
	u.chat.SetMessages("", msgs...)
	u.updateLayoutAndSize()

	// Enter follow mode and verify we're anchored at the bottom first.
	u.chat.ScrollToBottom()
	if !u.chat.AtBottom() {
		t.Fatal("expected chat to start at bottom")
	}

	// Grow the editor; follow mode should keep the chat pinned to the end
	// even as the chat viewport shrinks.
	prevHeight := u.textarea.Height()
	u.textarea.SetValue(strings.Repeat("line\n", 10))
	u.textarea.MoveToEnd()
	_ = u.handleTextareaHeightChange(prevHeight)

	if !u.chat.Follow() {
		t.Fatal("expected follow mode to remain enabled")
	}
	if !u.chat.AtBottom() {
		t.Fatal("expected chat to remain at bottom after editor resize in follow mode")
	}
}

func TestScrollByDown_EnablesFollowAtBottom(t *testing.T) {
	t.Parallel()

	// Use enough messages to make the chat scrollable so AtBottom/Follow
	// assertions are meaningful.
	u := newTestUI()

	msgs := make([]chat.MessageItem, 0, 60)
	for i := range 60 {
		msgs = append(msgs, testMessageItem{
			id:   "m-" + strconv.Itoa(i),
			text: "message " + strconv.Itoa(i),
		})
	}
	u.chat.SetMessages("", msgs...)
	u.updateLayoutAndSize()

	// Start at the top with follow disabled, simulating a user that
	// scrolled up to read earlier messages.
	u.chat.ScrollToTop()
	if u.chat.Follow() {
		t.Fatal("expected follow mode to be disabled after scrolling to top")
	}

	// Scroll down in small increments (like mouse wheel ticks) until we
	// reach the bottom. Follow mode should re-enable once the bottom is
	// reached so the view sticks to new content.
	for range 200 {
		if u.chat.AtBottom() {
			break
		}
		u.chat.ScrollBy(3)
	}

	if !u.chat.AtBottom() {
		t.Fatal("expected chat to be at bottom after scrolling down")
	}
	if !u.chat.Follow() {
		t.Fatal("expected follow mode to be enabled after scrolling to bottom")
	}
}

func TestFollowStaysAtBottomWhenContentGrows(t *testing.T) {
	t.Parallel()

	u := newTestUI()

	// Create enough static messages to make the chat scrollable, plus one
	// mutable item at the end that will grow (simulating streaming).
	msgs := make([]chat.MessageItem, 0, 60)
	for i := range 59 {
		msgs = append(msgs, testMessageItem{
			id:   "m-" + strconv.Itoa(i),
			text: "message " + strconv.Itoa(i),
		})
	}
	streaming := &mutableMessageItem{id: "streaming", lines: 1, version: 1}
	msgs = append(msgs, streaming)
	u.chat.SetMessages("", msgs...)
	u.updateLayoutAndSize()

	// Start at the bottom in follow mode.
	u.chat.ScrollToBottom()
	if !u.chat.AtBottom() {
		t.Fatal("expected chat to start at bottom")
	}

	// Simulate streaming: grow the last item's height.
	streaming.lines = 20
	streaming.version++

	// Trigger a draw (which renders the list and updates cached heights).
	// The follow re-anchor in Draw should keep us pinned to the bottom.
	scr := uv.NewScreenBuffer(u.width, u.height)
	u.chat.Draw(scr, u.layout.main)

	if !u.chat.AtBottom() {
		t.Fatal("expected chat to remain at bottom after streaming content grew while following")
	}
}

// TestLayoutStaysValidOnSmallTerminals pins the layout's validity
// invariant: no band may have a negative size, and the transcript keeps
// at least one row on every terminal big enough to hold one. The editor
// used to reserve its own height without consulting the terminal, so a
// six-line draft at 40x10 left the chat -1 rows tall and 20x5 started
// there.
func TestLayoutStaysValidOnSmallTerminals(t *testing.T) {
	t.Parallel()

	tests := []struct {
		width, height int
		// chartAllowed is whether the terminal is tall enough to show a
		// transcript row at all (header, status and the help row are
		// fixed costs).
		chatAllowed bool
	}{
		{80, 24, true},
		{40, 10, true},
		{20, 5, true},
		{10, 3, false},
	}
	for _, tt := range tests {
		size := strconv.Itoa(tt.width) + "x" + strconv.Itoa(tt.height)
		for _, draft := range []string{"empty", "long draft"} {
			t.Run(size+"/"+draft, func(t *testing.T) {
				t.Parallel()
				u := newTestUI()
				u.width, u.height = tt.width, tt.height
				if draft == "long draft" {
					u.textarea.SetValue(strings.Repeat("line\n", 10))
					u.textarea.MoveToEnd()
				}
				u.updateLayoutAndSize()

				for name, rect := range u.layout.rects() {
					require.GreaterOrEqual(t, rect.Dx(), 0, "%s: %s has negative width", size, name)
					require.GreaterOrEqual(t, rect.Dy(), 0, "%s: %s has negative height", size, name)
				}
				if tt.chatAllowed {
					require.GreaterOrEqual(t, u.layout.main.Dy(), 1,
						"%s: the transcript keeps a row", size)
				}
			})
		}
	}
}

// rects names every band of the layout, so a validity test cannot miss
// one that is added later.
func (l uiLayout) rects() map[string]uv.Rectangle {
	return map[string]uv.Rectangle{
		"area":   l.area,
		"header": l.header,
		"main":   l.main,
		"editor": l.editor,
		"tasks":  l.tasks,
		"status": l.status,
	}
}

// TestGenerateLayoutMemoized pins that a frame solves the layout once:
// Update settles it and the Draw that follows reuses the result, while a
// real change still recomputes. The layout used to be generated in
// Update, again in Draw and up to twice more per frame.
func TestGenerateLayoutMemoized(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	builds := u.layoutMemo.builds
	require.NotZero(t, builds, "the settled layout was built")

	u.syncLayout()
	require.Equal(t, builds, u.layoutMemo.builds, "an unchanged layout is not rebuilt")

	scr := uv.NewScreenBuffer(u.width, u.height)
	u.Draw(scr, image.Rect(0, 0, u.width, u.height))
	require.Equal(t, builds, u.layoutMemo.builds, "Draw reuses the layout Update settled")

	// A resize is new input and must recompute.
	u.width, u.height = 100, 30
	u.updateLayoutAndSize()
	require.Greater(t, u.layoutMemo.builds, builds, "a resize rebuilds the layout")
}

// TestDrawReadsDebugFlagFromModel pins that the debug swatch is decided
// by the flag read once at construction, not by an environment lookup on
// every frame.
func TestDrawReadsDebugFlagFromModel(t *testing.T) {
	u := newFrameTestUI(t)

	render := func() string {
		scr := uv.NewScreenBuffer(u.width, u.height)
		u.Draw(scr, image.Rect(0, 0, u.width, u.height))
		return scr.String()
	}

	withoutSwatch := render()
	t.Setenv(envvars.UIDebug, "true")
	require.Equal(t, withoutSwatch, render(), "Draw must not read the debug env per frame")

	u.debugFrame = true
	require.NotEqual(t, withoutSwatch, render(), "the cached flag still draws the swatch")
}
