package model

import (
	"context"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/csync"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/workspace"
)

func TestCurrentModelSupportsImages(t *testing.T) {
	t.Parallel()

	t.Run("returns false when config is nil", func(t *testing.T) {
		t.Parallel()

		ui := newTestUIWithConfig(t, nil)
		require.False(t, ui.currentModelSupportsImages())
	})

	t.Run("returns false when coder agent is missing", func(t *testing.T) {
		t.Parallel()

		cfg := &config.Config{
			Providers: csync.NewMap[catalog.InferenceProvider, config.ProviderConfig](),
			Agents:    map[string]config.Agent{},
		}
		ui := newTestUIWithConfig(t, cfg)
		require.False(t, ui.currentModelSupportsImages())
	})

	t.Run("returns false when model is not found", func(t *testing.T) {
		t.Parallel()

		cfg := &config.Config{
			Providers: csync.NewMap[catalog.InferenceProvider, config.ProviderConfig](),
			Agents: map[string]config.Agent{
				config.AgentCoder: {Model: config.SelectedModelTypeLarge},
			},
		}
		ui := newTestUIWithConfig(t, cfg)
		require.False(t, ui.currentModelSupportsImages())
	})

	t.Run("returns true when current model supports images", func(t *testing.T) {
		t.Parallel()

		providers := csync.NewMap[catalog.InferenceProvider, config.ProviderConfig]()
		providers.Set("test-provider", config.ProviderConfig{
			ID: "test-provider",
			Models: []catalog.Model{
				{ID: "test-model", SupportsImages: true},
			},
		})

		cfg := &config.Config{
			Models: map[config.SelectedModelType]config.SelectedModel{
				config.SelectedModelTypeLarge: {
					Provider: "test-provider",
					Model:    "test-model",
				},
			},
			Providers: providers,
			Agents: map[string]config.Agent{
				config.AgentCoder: {Model: config.SelectedModelTypeLarge},
			},
		}

		ui := newTestUIWithConfig(t, cfg)
		require.True(t, ui.currentModelSupportsImages())
	})
}

// TestItemEnvCarriesWorkingDir pins the source of the paths a
// transcript row shows: the workspace the session belongs to, not the
// process directory, so client/server mode labels the server's files
// correctly. A UI without a workspace falls back to home-shortening.
func TestItemEnvCarriesWorkingDir(t *testing.T) {
	t.Parallel()

	u := newFrameTestUI(t)
	require.Equal(t, u.com.Workspace.WorkingDir(), u.itemEnv().WorkingDir)

	require.Empty(t, newTestUI().itemEnv().WorkingDir)
}

func TestMouseMode(t *testing.T) {
	t.Parallel()

	t.Run("returns no mouse mode when disabled", func(t *testing.T) {
		t.Parallel()

		require.Equal(t, tea.MouseModeNone, mouseMode(false))
	})

	t.Run("returns all motion when enabled", func(t *testing.T) {
		t.Parallel()

		// Hover affordances need motion with no button pressed, so the
		// cell-motion mode is not enough.
		require.Equal(t, tea.MouseModeAllMotion, mouseMode(true))
	})
}

// TestDraftFollowsItsSession is #147: the editor's text belongs to the
// session it was typed in, so a switch neither carries it across nor
// loses it.
func TestDraftFollowsItsSession(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, false)

	m.textarea.InsertString("for session one")

	m.sessionLoadRequested = "s2"
	m.Update(loadSessionMsg{session: &session.Session{ID: "s2"}})
	require.Empty(t, m.textarea.Value(), "session two opens on its own (empty) draft")

	m.textarea.InsertString("for session two")

	m.sessionLoadRequested = "s1"
	m.Update(loadSessionMsg{session: &session.Session{ID: "s1"}})
	require.Equal(t, "for session one", m.textarea.Value(), "session one's draft comes back with it")

	m.sessionLoadRequested = "s2"
	m.Update(loadSessionMsg{session: &session.Session{ID: "s2"}})
	require.Equal(t, "for session two", m.textarea.Value())
}

// TestDraftRestoresWithItsAttachmentsAndMode is the other half of #147: a
// restored draft is the prompt that was left, its inline attachments and
// shell mode included, not just its text.
func TestDraftRestoresWithItsAttachmentsAndMode(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, false)

	token := "[Pasted text #1 +2 lines]"
	m.storeInlineAttachment(token, inlineEntry{
		attachment: message.Attachment{FilePath: "notes.txt", Content: []byte("a\nb")},
		strip:      true,
	})
	m.textarea.InsertString(token + " explain")

	m.sessionLoadRequested = "s2"
	m.Update(loadSessionMsg{session: &session.Session{ID: "s2"}})
	require.Empty(t, m.inlineAttachments, "the attachment stays with its session")

	m.sessionLoadRequested = "s1"
	m.Update(loadSessionMsg{session: &session.Session{ID: "s1"}})
	require.Equal(t, token+" explain", m.textarea.Value())
	require.Contains(t, m.inlineAttachments, token, "the attachment comes back with the token that names it")
}

// TestClampedEditorSkipsTheRelayout is #228: an editor whose band the
// layout clamps changes its own height without moving anything on screen,
// and that must not cost a relayout and a frame invalidation.
func TestClampedEditorSkipsTheRelayout(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	m.height = 10
	m.width = 140
	m.updateLayoutAndSize()
	band := m.layout.editor.Dy()

	// The textarea's own limit is looser than the band's, so its height
	// can move while the band stays where it is.
	m.textarea.MaxHeight = band
	m.textarea.SetHeight(band)
	m.frameDirty = false
	prev := m.textarea.Height()
	m.textarea.SetHeight(prev + 1)
	m.handleTextareaHeightChange(prev)

	require.Equal(t, band, m.layout.editor.Dy(), "the band cannot grow past the frame")
	require.False(t, m.frameDirty, "nothing moved, so no relayout and no frame invalidation")

	// A height the band does follow still relayouts.
	m.frameDirty = false
	prev = m.textarea.Height()
	m.textarea.SetHeight(2)
	m.handleTextareaHeightChange(prev)
	require.NotEqual(t, band, m.layout.editor.Dy(), "a height inside the band moves the layout")
	require.True(t, m.frameDirty)
}

// TestSessionsHintOnTheShortRow is #176: ctrl+s routes from the chat and
// from the landing screen, so it appears on the short hint row there.
func TestSessionsHintOnTheShortRow(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, false)

	require.Equal(t, "ctrl+s", helpKey(t, m.ShortHelp(), "sessions"))

	m.focus = uiFocusMain
	require.Equal(t, "ctrl+s", helpKey(t, m.ShortHelp(), "sessions"), "where it routes from the transcript too")

	m.session = nil
	m.state = uiLanding
	require.Equal(t, "ctrl+s", helpKey(t, m.ShortHelp(), "sessions"), "and from the landing screen")
}

// TestQuitRefusedWhileARunIsInFlight is #177: quitting mid-run drops the
// queue and the draft, so the press reports what to stop first instead of
// quitting.
func TestQuitRefusedWhileARunIsInFlight(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, agentBusy: true, queued: []string{"queued"}}
	m := newBusyUI(ws)
	warmCaches(m, true)
	m.promptQueueItems = []string{"queued"}

	require.Equal(t, "stop the run first", m.quitHint().Help().Desc, "the row names what the press does")
	_, cmd := m.Update(ctrlC())
	require.False(t, isQuitCmd(cmd), "a run in flight is not quit away")
	require.False(t, m.quitArm.state, "no quit window opens over it")
	_, cmd = m.Update(ctrlC())
	require.False(t, isQuitCmd(cmd), "and a second press does not quit with work queued")
	require.Len(t, m.promptQueueItems, 1, "the queued prompt is still there")
}

// TestQuitWindowDoesNotCompleteOverARun: a window opened while idle closes
// rather than quitting once a run starts inside it.
func TestQuitWindowDoesNotCompleteOverARun(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, false)

	_, cmd := m.Update(ctrlC())
	require.True(t, m.quitArm.state, "an idle press arms the window")
	require.False(t, isQuitCmd(cmd))

	ws.agentBusy = true
	warmCaches(m, true)
	_, cmd = m.Update(ctrlC())
	require.False(t, isQuitCmd(cmd), "the armed window does not quit over a run")
	require.False(t, m.quitArm.state, "and closes instead of staying armed")
}

// TestDraftPressIsNotQuit is the other half of #177: with a draft the
// press discards it, is labelled as such, and never quits.
func TestDraftPressIsNotQuit(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, false)

	require.Equal(t, "quit", m.quitHint().Help().Desc)
	m.textarea.InsertString("draft")
	require.Equal(t, "discard draft", m.quitHint().Help().Desc, "the row does not read as quit while it discards")

	_, cmd := m.Update(ctrlC())
	require.False(t, isQuitCmd(cmd))
	require.False(t, m.quitArm.state, "discarding arms nothing")
	require.Empty(t, m.textarea.Value())
}

func newTestUIWithConfig(t *testing.T, cfg *config.Config) *UI {
	t.Helper()

	ws := &testWorkspace{cfg: cfg}
	styles := common.ThemeStylesForWorkspace(ws)
	return &UI{
		com: &common.Common{
			Workspace: ws,
			Styles:    &styles,
		},
	}
}

// testWorkspace is a minimal [workspace.Workspace] stub for unit tests.
type testWorkspace struct {
	workspace.Workspace
	cfg *config.Config
	// messages backs ListMessages, keyed by session ID; listed records
	// the IDs ListMessages was asked for.
	messages map[string][]message.Message
	listed   []string
	// steeredSession/steeredText record the last SteerAgent call.
	steeredSession string
	steeredText    string
	// resumedSession records the last ResumeAgent call.
	resumedSession string
	// jobs backs RunningJobs for the tasks strip's job rows.
	jobs []workspace.RunningJobInfo
}

func (w *testWorkspace) Config() *config.Config {
	return w.cfg
}

func (w *testWorkspace) WorkingDir() string {
	return "/tmp/harness-test"
}

func (w *testWorkspace) AgentIsReady(context.Context) bool {
	return false
}

func (w *testWorkspace) AgentReadyErr(context.Context) error {
	return workspace.ErrAgentNotInitialized
}

func (w *testWorkspace) AgentCancel(string) error { return nil }

func (w *testWorkspace) ListMessages(_ context.Context, sessionID string) ([]message.Message, error) {
	w.listed = append(w.listed, sessionID)
	return w.messages[sessionID], nil
}

// SteerAgent records the steering request so tests can assert on it.
func (w *testWorkspace) SteerAgent(_ context.Context, childSessionID, text string) error {
	w.steeredSession = childSessionID
	w.steeredText = text
	return nil
}

// ResumeAgent records the resume request so tests can assert on it.
func (w *testWorkspace) ResumeAgent(_ context.Context, childSessionID string) error {
	w.resumedSession = childSessionID
	return nil
}

func (w *testWorkspace) RunningJobs(string) []workspace.RunningJobInfo {
	return w.jobs
}
