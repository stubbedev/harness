package model

import (
	"fmt"
	"image"
	"strings"

	"charm.land/bubbles/v2/key"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/ultraviolet/layout"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/ui/dialog"
	"github.com/stubbedev/harness/internal/ui/logo"
	"github.com/stubbedev/harness/internal/ui/styles"
	"github.com/stubbedev/harness/internal/workspace"
)

// logoMarks picks the logo vocabulary for the configured glyph set: a
// terminal that cannot draw the block-art wordmark gets the plain-text
// marks instead of half letters.
// landingRecentRows caps the recent-session list so the empty state stays
// compact however long the history is.
const landingRecentRows = 5

// landingRecentSessions is the landing empty state's list of recent
// sessions. It draws the rows through the shared session-list renderer
// rather than a second copy of that layout, in the order the workspace
// lists them (newest first), so the first row is also the session
// "continue last" would open.
type landingRecentSessions struct {
	sessions []session.Session
	selected int
}

// landingViewKey is exactly the set of inputs landingView assembles the
// block from. Two frames with equal keys produce byte-identical output,
// so the memo can hand back the previous render.
type landingViewKey struct {
	width  int
	height int
	info   string
	recent string
	mark   string
}

// landingViewMemo is the last assembled landing block and the key it was
// built from. Invalidation is a key comparison, not a counter bumped at
// the call sites: the block is recomputed if and only if an input that
// feeds it changed.
type landingViewMemo struct {
	key   landingViewKey
	view  string
	valid bool
}

// Set replaces the list with the workspace's sessions. A reload keeps the
// cursor on the same session when it is still there and otherwise falls
// back to the head, so a refresh never moves the selection under the
// user.
func (r *landingRecentSessions) Set(sessions []session.Session) {
	selectedID := ""
	if sess, ok := r.Selected(); ok {
		selectedID = sess.ID
	}
	r.sessions = sessions
	r.selected = 0
	for i, sess := range sessions {
		if sess.ID == selectedID {
			r.selected = i
			break
		}
	}
}

// Len reports how many sessions the list holds.
func (r *landingRecentSessions) Len() int { return len(r.sessions) }

// Move moves the cursor by delta rows within the list.
func (r *landingRecentSessions) Move(delta int) {
	if len(r.sessions) == 0 {
		return
	}
	r.selected = max(0, min(len(r.sessions)-1, r.selected+delta))
}

// Selected returns the session under the cursor.
func (r *landingRecentSessions) Selected() (session.Session, bool) {
	if r.selected < 0 || r.selected >= len(r.sessions) {
		return session.Session{}, false
	}
	return r.sessions[r.selected], true
}

// View renders the list and the hint naming the keys that act on it, or
// nothing at all before any history exists: a first run must not claim
// that there are sessions to go back to.
func (r *landingRecentSessions) View(t *styles.Styles, width int, upDown, resume, all key.Binding) string {
	if len(r.sessions) == 0 || width <= 0 {
		return ""
	}

	// A fixed-size window keeps the cursor in view without letting the
	// list push taller as the history grows.
	start := max(0, r.selected-landingRecentRows+1)
	end := min(len(r.sessions), start+landingRecentRows)

	lines := make([]string, 0, end-start+2)
	lines = append(lines, t.Resource.Heading.Render("Recent sessions"))
	for i := start; i < end; i++ {
		item := dialog.NewSessionItem(t, r.sessions[i])
		item.SetFocused(i == r.selected)
		lines = append(lines, item.Render(width))
	}
	lines = append(lines, t.Status.Help.Render(fmt.Sprintf("%s select · %s resume · %s all sessions",
		upDown.Help().Key, resume.Help().Key, all.Help().Key)))
	return strings.Join(lines, "\n")
}

// selectedLargeModel returns the currently selected large language model as
// memoized by the off-thread busy/agent probe (see workspace_cache.go), or
// nil when the agent isn't ready. It must never probe the workspace: it is
// called on every frame and AgentIsReady/AgentModel are synchronous HTTP
// round-trips in client/server mode.
func (m *UI) selectedLargeModel() *workspace.AgentModel {
	if m.agentReady {
		model := m.agentModel
		return &model
	}
	return nil
}

// landingView renders the landing page: the model information at the
// top and the gradient block-letter mark centered in the space between
// it and the editor. The working directory and git state are not here:
// the compact status line above the editor is their single home, in
// every state.
//
// The mark's placement is cached against the terminal size: typing
// grows the editor and shrinks the main area, and the mark must not
// re-center on every keystroke - only a resize recomputes it.
//
// The assembled block is memoized too, keyed by the inputs it is built
// from (see landingViewKey), so a repaint that changes nothing visible
// on the landing screen reuses the previous render rather than paying
// lipgloss's per-line re-measurement again.
func (m *UI) landingView() string {
	t := m.com.Styles
	width := m.layout.main.Dx()

	infoSection := m.modelInfo(width)
	if m.needsSetup() {
		infoSection = m.setupCallToAction(width)
	}
	recent := m.landingRecent.View(t, width, m.keyMap.Chat.UpDown, m.keyMap.Dialog.Select, m.keyMap.Sessions)
	recentHeight := 0
	if recent != "" {
		recentHeight = lipgloss.Height(recent) + 1
	}

	if size := image.Pt(m.width, m.height-recentHeight); m.landingMarkSize != size {
		m.landingMarkSize = size
		var remainingHeightArea image.Rectangle
		layout.Vertical(
			layout.Len(lipgloss.Height(infoSection)+1+recentHeight),
			layout.Fill(1),
		).Split(m.layout.main).Assign(new(image.Rectangle), &remainingHeightArea)

		mark := logo.RenderMark(t.Logo.GradCanvas, logo.Opts{
			TitleColorA: t.Logo.TitleColorA,
			TitleColorB: t.Logo.TitleColorB,
			Width:       width,
			Marks:       logo.MarksFor(m.chat.opts.Display),
		})
		m.landingMarkView = lipgloss.Place(width, max(0, remainingHeightArea.Dy()), lipgloss.Center, lipgloss.Center, mark)
	}
	memo := &m.landingViewMemo
	key := landingViewKey{
		width:  width,
		height: m.layout.main.Dy() - 1,
		info:   infoSection,
		recent: recent,
		mark:   m.landingMarkView,
	}
	if memo.valid && memo.key == key {
		return memo.view
	}

	sections := []string{infoSection}
	if recent != "" {
		sections = append(sections, recent)
	}
	sections = append(sections, m.landingMarkView)

	view := lipgloss.NewStyle().
		Width(width).
		Height(m.layout.main.Dy() - 1).
		PaddingTop(1).
		Render(
			lipgloss.JoinVertical(lipgloss.Left, sections...),
		)

	memo.key = key
	memo.view = view
	memo.valid = true
	return view
}
