package model

import (
	"fmt"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/ui/chat"
)

// benchTranscript builds a transcript shaped like a live session: turns of
// user text, assistant prose, a shell call, a fold of tool calls and a
// long shell output. It is what a keystroke frame has to composite.
func benchTranscript(u *UI, turns int) []chat.MessageItem {
	sty := u.com.Styles
	output := strings.Join([]string{
		"drwxr-xr-x  12 user user  4096 Jan  1 12:00 internal",
		"-rw-r--r--   1 user user  1832 Jan  1 12:00 internal/ui/model/chat.go",
		"-rw-r--r--   1 user user  4096 Jan  1 12:00 internal/ui/model/framecache.go",
	}, "\n")
	items := make([]chat.MessageItem, 0, turns*8)
	for i := range turns {
		items = append(items,
			chat.NewUserMessageItem(sty, &message.Message{
				ID:    fmt.Sprintf("u%d", i),
				Role:  message.User,
				Parts: []message.ContentPart{message.TextContent{Text: fmt.Sprintf("list the model package (turn %d)", i)}},
			}),
			chat.NewAssistantMessageItem(sty, &message.Message{
				ID:   fmt.Sprintf("a%d", i),
				Role: message.Assistant,
				Parts: []message.ContentPart{message.TextContent{
					Text: "Here is what the package holds. " + strings.Repeat("It renders the transcript lazily. ", 8),
				}},
			}),
			chat.NewShellItem(sty, "ls -la internal/ui/model", output, 0),
		)
		for j := range 4 {
			items = append(items, chat.NewToolMessageItem(
				sty,
				"msg",
				message.ToolCall{
					ID:       fmt.Sprintf("t%d-%d", i, j),
					Name:     "View",
					Input:    fmt.Sprintf(`{"path":"internal/ui/model/chat%d.go"}`, j),
					Finished: true,
				},
				&message.ToolResult{ToolCallID: fmt.Sprintf("t%d-%d", i, j), Name: "View", Content: "ok"},
				false,
			))
		}
	}
	return items
}

// newKeystrokeUI returns a frame-cached chat UI holding a realistic
// transcript, focused so a key press is an ordinary editor keystroke.
func newKeystrokeUI(b *testing.B, turns int) *UI {
	b.Helper()
	u := newFrameTestUI(b)
	u.chat.SetMessages("", benchTranscript(u, turns)...)
	u.chat.scrollbarMode = config.ScrollbarNever
	u.chat.ScrollToBottom()
	u.focus = uiFocusEditor
	u.updateLayoutAndSize()
	return u
}

// benchKeyPress types one character and renders the frame it produces,
// which is the path every keystroke takes when the frame cache cannot
// serve it.
func benchKeyPress(b *testing.B, u *UI, dialog bool) {
	b.Helper()
	u.View()
	if dialog {
		u.dialog.OpenDialog(newBoxDialog(12))
	}
	u.View()
	b.ResetTimer()
	for b.Loop() {
		// Left and right alternate so the draft does not grow without
		// bound; each one is a real, non-scroll update.
		_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyRight})
		_ = u.View()
		_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
		_ = u.View()
	}
	b.ReportMetric(float64(u.frames.hits), "hits")
	b.ReportMetric(float64(u.frames.misses), "misses")
	b.ReportMetric(float64(u.base.hits), "base-hits")
	b.ReportMetric(float64(u.base.misses), "base-misses")
}

// benchDialogKeyPress sends one key to the open dialog and renders the
// frame it produces. Once ui.go marks a message the dialog consumed as
// scroll-only (see frameContent), that frame comes from the memoized
// regions with only the dialog and the status hints redrawn.
func benchDialogKeyPress(b *testing.B, u *UI, viaFrameContent bool) {
	b.Helper()
	u.dialog.OpenDialog(newBoxDialog(12))
	u.View()
	b.ResetTimer()
	for b.Loop() {
		u.beginFrameUpdate()
		u.dialog.DialogLast().HandleMsg(tea.KeyPressMsg{Code: tea.KeyDown})
		u.markScrollOnly()
		if viaFrameContent {
			u.frameContent()
		} else {
			_ = u.View()
		}
	}
	b.ReportMetric(float64(u.frames.hits), "hits")
	b.ReportMetric(float64(u.frames.misses), "misses")
}

// BenchmarkView_KeyPress measures one key press through Update+View on a
// realistic transcript, with the frame cache enabled. #210: every other
// frame benchmark scrolls, so the path a typed character takes was
// unmeasured.
func BenchmarkView_KeyPress(b *testing.B) {
	benchKeyPress(b, newKeystrokeUI(b, 12), false)
}

// BenchmarkView_KeyPress_DialogOpen measures the same keystroke with a
// dialog open, which is the case #200 reported as never memoized.
func BenchmarkView_KeyPress_DialogOpen(b *testing.B) {
	benchKeyPress(b, newKeystrokeUI(b, 12), true)
}

// BenchmarkFrameContent_KeyPress measures the keystroke frame through
// frameContent, the dialog-aware cache path.
func BenchmarkFrameContent_KeyPress(b *testing.B) {
	benchFrameContentKeyPress(b, newKeystrokeUI(b, 12))
}

func benchFrameContentKeyPress(b *testing.B, u *UI) {
	b.Helper()
	u.frameContent()
	b.ResetTimer()
	for b.Loop() {
		_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyRight})
		u.frameContent()
		_, _ = u.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
		u.frameContent()
	}
	b.ReportMetric(float64(u.frames.hits), "hits")
	b.ReportMetric(float64(u.frames.misses), "misses")
	b.ReportMetric(float64(u.base.hits), "base-hits")
	b.ReportMetric(float64(u.base.misses), "base-misses")
}

// BenchmarkView_DialogKeyPress is the dialog keystroke as it costs today:
// View draws the whole frame, transcript included, every time.
func BenchmarkView_DialogKeyPress(b *testing.B) {
	benchDialogKeyPress(b, newKeystrokeUI(b, 12), false)
}

// BenchmarkFrameContent_DialogKeyPress is the same keystroke through
// frameContent, which rebuilds the frame from the memoized regions.
func BenchmarkFrameContent_DialogKeyPress(b *testing.B) {
	benchDialogKeyPress(b, newKeystrokeUI(b, 12), true)
}

// streamingItem is a chat item whose single line of text changes every frame
// at a constant height, standing in for a streamed token: it bumps its version
// so both the list and the frame cache re-render it. Streaming cannot reuse a
// memoized transcript - the content changed - so this measures that a frame
// which must rebuild does not pay the keystroke path's overhead.
type streamingItem struct {
	id      string
	text    string
	version uint64
}

func (m *streamingItem) ID() string           { return m.id }
func (m *streamingItem) Render(int) string    { return m.text }
func (m *streamingItem) RawRender(int) string { return m.text }
func (m *streamingItem) Version() uint64      { return m.version }
func (m *streamingItem) Finished() bool       { return false }

func (m *streamingItem) token(i int) {
	m.text = strings.Repeat("a", 60) + string(rune('0'+i%10))
	m.version++
}

// BenchmarkView_Streaming measures a frame that appends a token to the last
// transcript item: the content changed, so neither cache can serve it and the
// transcript is re-rendered and re-flattened, unlike a keystroke frame.
func BenchmarkView_Streaming(b *testing.B) {
	u := newKeystrokeUI(b, 12)
	stream := &streamingItem{id: "stream"}
	msgs := append(benchTranscript(u, 12), stream)
	u.chat.SetMessages("", msgs...)
	u.updateLayoutAndSize()
	u.chat.ScrollToBottom()
	u.View()
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		u.beginFrameUpdate()
		stream.token(i)
		u.chat.ScrollToBottom()
		u.endFrameUpdate()
		u.View()
	}
	b.ReportMetric(float64(u.frames.hits), "hits")
	b.ReportMetric(float64(u.frames.misses), "misses")
	b.ReportMetric(float64(u.base.hits), "base-hits")
	b.ReportMetric(float64(u.base.misses), "base-misses")
}

// clamped overscroll at the bottom: the case the PR targets.
func BenchmarkView_ClampedOverscroll_Cached(b *testing.B) {
	u := newFrameTestUI(b)
	u.chat.ScrollToBottom()
	u.View()
	b.ResetTimer()
	for b.Loop() {
		u.beginFrameUpdate()
		u.markScrollOnly()
		_ = u.chat.ScrollBy(5)
		u.View()
	}
	b.ReportMetric(float64(u.frames.hits), "hits")
	b.ReportMetric(float64(u.frames.misses), "misses")
}

func BenchmarkView_ClampedOverscroll_Uncached(b *testing.B) {
	u := newFrameTestUI(b)
	u.frames = nil
	u.chat.ScrollToBottom()
	u.View()
	b.ResetTimer()
	for b.Loop() {
		u.beginFrameUpdate()
		_ = u.chat.ScrollBy(5)
		u.View()
	}
}

// moving scroll: every frame is a new position, so the cache only costs.
func BenchmarkView_MovingScroll_Cached(b *testing.B) {
	u := newFrameTestUI(b)
	u.chat.ScrollToTop()
	u.View()
	b.ResetTimer()
	i := 0
	for b.Loop() {
		u.beginFrameUpdate()
		u.markScrollOnly()
		if i%150 == 149 {
			u.chat.ScrollToTop()
		} else {
			_ = u.chat.ScrollBy(1)
		}
		i++
		u.View()
	}
	b.ReportMetric(float64(u.frames.hits), "hits")
	b.ReportMetric(float64(u.frames.misses), "misses")
}

func BenchmarkView_MovingScroll_Uncached(b *testing.B) {
	u := newFrameTestUI(b)
	u.frames = nil
	u.chat.ScrollToTop()
	u.View()
	b.ResetTimer()
	i := 0
	for b.Loop() {
		u.beginFrameUpdate()
		if i%150 == 149 {
			u.chat.ScrollToTop()
		} else {
			_ = u.chat.ScrollBy(1)
		}
		i++
		u.View()
	}
}

// how much does the 32-entry LRU buy over a single-frame cache?
func benchOscillate(b *testing.B, maxEntries int) {
	u := newFrameTestUI(b)
	u.frames = newFrameCache(frameCacheTTL, maxEntries)
	u.chat.ScrollToTop()
	u.View()
	// wander within a small window, the best case for an LRU
	deltas := []int{1, 1, -1, 2, -2, 1, -1, -1}
	b.ResetTimer()
	for i := 0; b.Loop(); i++ {
		u.beginFrameUpdate()
		u.markScrollOnly()
		_ = u.chat.ScrollBy(deltas[i%len(deltas)])
		u.View()
	}
	b.ReportMetric(float64(u.frames.hits), "hits")
	b.ReportMetric(float64(u.frames.misses), "misses")
}

func BenchmarkView_Oscillate_LRU1(b *testing.B)  { benchOscillate(b, 1) }
func BenchmarkView_Oscillate_LRU32(b *testing.B) { benchOscillate(b, 32) }
