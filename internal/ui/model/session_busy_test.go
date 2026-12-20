package model

import (
	"context"
	"testing"
	"time"

	"charm.land/bubbles/v2/textarea"
	tea "charm.land/bubbletea/v2"
	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/agent/notify"
	"github.com/stubbedev/harness/internal/checkpoints"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/lsp"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/pubsub"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/subagents"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/dialog"
	"github.com/stubbedev/harness/internal/ui/notification"
	"github.com/stubbedev/harness/internal/workspace"
)

// countingWorkspace is a workspace.Workspace stub that counts every probe
// that is a synchronous HTTP round-trip in client/server mode, split per
// method so tests can pin exactly which probes ran. The embedded interface
// panics on anything unimplemented.
type countingWorkspace struct {
	workspace.Workspace

	ready     bool
	agentBusy bool
	// otherSessionBusy marks a session other than the stub's as running:
	// the workspace is busy, the stub's sessions are not.
	otherSessionBusy bool
	queued           []string
	model            workspace.AgentModel
	lspStates        map[string]lsp.ClientInfo
	lspDiags         map[string]lsp.DiagnosticCounts
	runningSubagent  []workspace.RunningSubagentInfo

	// summarizeCalls records every AgentSummarize request (the /compact and
	// summarize entry points) so tests can pin the focus instructions they
	// delivered. Not part of syncProbes: it is a user action, not a
	// per-message probe.
	summarizeCalls []summarizeCall

	readyCalls       int
	agentBusyCalls   int
	sessionBusyCalls int
	queuedCalls      int
	queueListCalls   int
	permCalls        int
	permSetCalls     int
	clearQueueCalls  int
	cancelCalls      int
	modelCalls       int
	lspStateCalls    int
	lspDiagCalls     int
}

func (w *countingWorkspace) AgentIsReady(context.Context) bool { w.readyCalls++; return w.ready }
func (w *countingWorkspace) AgentIsBusy(context.Context) (bool, error) {
	w.agentBusyCalls++
	return w.agentBusy || w.otherSessionBusy, nil
}

// AgentIsSessionBusy reports agentBusy for every session: the stub's
// sessions run together, and otherSessionBusy stands for one that is not
// any of them.
func (w *countingWorkspace) AgentIsSessionBusy(context.Context, string) (bool, error) {
	w.sessionBusyCalls++
	return w.agentBusy, nil
}

// summarizeCall is one recorded AgentSummarize request.
type summarizeCall struct {
	sessionID    string
	instructions string
}

func (w *countingWorkspace) AgentSummarize(_ context.Context, sessionID, instructions string) error {
	w.summarizeCalls = append(w.summarizeCalls, summarizeCall{sessionID: sessionID, instructions: instructions})
	return nil
}

func (w *countingWorkspace) AgentReadyErr(context.Context) error {
	w.readyCalls++
	if w.ready {
		return nil
	}
	return workspace.ErrAgentNotInitialized
}

func (w *countingWorkspace) AgentQueuedPrompts(string) (int, error) {
	w.queuedCalls++
	return len(w.queued), nil
}

func (w *countingWorkspace) AgentQueuedPromptsList(context.Context, string) ([]string, error) {
	w.queueListCalls++
	return w.queued, nil
}

func (w *countingWorkspace) AgentClearQueue(string) error {
	w.clearQueueCalls++
	w.queued = nil
	return nil
}

func (w *countingWorkspace) AgentCancel(string) error { w.cancelCalls++; return nil }

// ListCheckpoints returns none; the rewind picker opens fine without
// working-tree snapshots (turns simply list without the files-only
// mode).
func (w *countingWorkspace) ListCheckpoints(context.Context, string) ([]checkpoints.Checkpoint, error) {
	return nil, nil
}

func (w *countingWorkspace) AgentModel(context.Context) (workspace.AgentModel, error) {
	w.modelCalls++
	return w.model, nil
}

func (w *countingWorkspace) LSPGetStates() (map[string]lsp.ClientInfo, error) {
	w.lspStateCalls++
	return w.lspStates, nil
}

func (w *countingWorkspace) LSPGetDiagnosticCounts(name string) (lsp.DiagnosticCounts, error) {
	w.lspDiagCalls++
	return w.lspDiags[name], nil
}

func (w *countingWorkspace) LSPFileDiagnostics() (map[string]lsp.DiagnosticCounts, error) {
	return nil, nil
}

func (w *countingWorkspace) ListMessages(context.Context, string) ([]message.Message, error) {
	return nil, nil
}

func (w *countingWorkspace) ListUserMessages(context.Context, string) ([]message.Message, error) {
	return nil, nil
}

func (w *countingWorkspace) PromptHistory(context.Context, string) ([]message.PromptHistoryEntry, error) {
	return nil, nil
}

func (w *countingWorkspace) WorkingDir() string { return "" }

func (w *countingWorkspace) LSPStart(context.Context, string) error { return nil }

func (w *countingWorkspace) LSPRestartSingle(context.Context, string) error { return nil }

func (w *countingWorkspace) LSPSetSessionDisabled(context.Context, string, bool) error { return nil }

func (w *countingWorkspace) MCPReconnect(context.Context, string) error { return nil }

func (w *countingWorkspace) MCPDisableForSession(context.Context, string) error { return nil }

func (w *countingWorkspace) RunningSubagents(string) []workspace.RunningSubagentInfo {
	return w.runningSubagent
}

func (w *countingWorkspace) RunningJobs(string) []workspace.RunningJobInfo {
	return nil
}

func (w *countingWorkspace) Config() *config.Config { return nil }

// syncProbes sums every synchronous counter; Update/View must keep this at
// zero — the invariant is that no workspace call ever happens on the Update
// goroutine (which is also the render loop).
func (w *countingWorkspace) syncProbes() int {
	return w.readyCalls + w.agentBusyCalls + w.sessionBusyCalls +
		w.queuedCalls + w.queueListCalls + w.permCalls +
		w.modelCalls + w.lspStateCalls + w.lspDiagCalls
}

func (w *countingWorkspace) resetCounters() {
	w.readyCalls, w.agentBusyCalls, w.sessionBusyCalls = 0, 0, 0
	w.queuedCalls, w.queueListCalls, w.permCalls = 0, 0, 0
	w.permSetCalls, w.clearQueueCalls, w.cancelCalls = 0, 0, 0
	w.modelCalls, w.lspStateCalls, w.lspDiagCalls = 0, 0, 0
}

// newBusyUI builds a UI wired to the stub workspace with an active session
// "s1", enough state for Update to run end to end.
func newBusyUI(ws *countingWorkspace) *UI {
	com := common.DefaultCommon(ws)
	km := DefaultKeyMap()
	return &UI{
		com:      com,
		status:   NewStatus(com, nil),
		chat:     NewChat(com, ChatOptions{Scrollbar: config.ScrollbarDefault}, nil),
		textarea: textarea.New(),
		state:    uiChat,
		focus:    uiFocusEditor,
		width:    140,
		height:   45,
		session:  &session.Session{ID: "s1"},
		keyMap:   km,
		dialog:   dialog.NewOverlay(),
	}
}

// pinTTLs makes the TTL backstop inert for the duration of the test so
// assertions about event-driven refreshes cannot flake by straddling a TTL
// boundary (the tests using it must not call t.Parallel).
func pinTTLs(t *testing.T) {
	t.Helper()
	oldBusy, oldQueue, oldLSP, oldEsc := busyCacheTTL, promptQueueTTL, lspStatesTTL, escPressWindow
	busyCacheTTL = time.Hour
	promptQueueTTL = time.Hour
	lspStatesTTL = time.Hour
	escPressWindow = 0
	t.Cleanup(func() { busyCacheTTL, promptQueueTTL, lspStatesTTL, escPressWindow = oldBusy, oldQueue, oldLSP, oldEsc })
}

// warmCaches marks all memoized workspace state fresh so only explicit
// invalidation (not startup staleness) can trigger refresh dispatches.
func warmCaches(m *UI, busy bool) {
	m.agentBusyCache.set(busy)
	m.agentReady = true
	m.promptQueueCheckedAt = time.Now()
	m.lspCheckedAt = time.Now()
}

// runCmds executes a command tree the way the Bubble Tea runtime would,
// feeding cache-refresh messages back into Update. Other leaf commands are
// executed (for their side effects on the stub) but their messages dropped.
func runCmds(m *UI, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		for _, c := range msg {
			runCmds(m, c)
		}
	case busyStateMsg, promptQueueMsg, agentRunSubmittedMsg, lspStatesMsg, agentModelChangedMsg, runningSubagentsMsg,
		submitCheckedMsg, promptReadyMsg, newSessionCreatedMsg:
		_, next := m.Update(msg)
		runCmds(m, next)
	}
}

// plainMsg is an arbitrary tea.Msg standing in for keystroke/mouse/tick
// traffic through Update.
type plainMsg struct{}

// TestUpdateDoesNotProbeWorkspacePerMessage pins the hot-path fix: Update
// used to call AgentQueuedPrompts (a synchronous HTTP GET in client/server
// mode) at the top of every message while the agent was busy, and the
// placeholder path probed AgentIsReady/AgentIsBusy/PermissionSkipRequests —
// every keystroke blocked the single Update goroutine on network round-
// trips. Now Update performs no synchronous workspace call at all; refreshes
// are dispatched as commands.
func TestUpdateDoesNotProbeWorkspacePerMessage(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)

	for range 25 {
		m.Update(plainMsg{})
	}
	require.Zero(t, ws.queuedCalls,
		"Update must not call AgentQueuedPrompts per message (HTTP per keystroke in client mode)")
	require.Zero(t, ws.syncProbes(),
		"Update must not make any synchronous workspace call")
}

// TestReadsNeverProbeWorkspace pins the read side of the invariant: the
// busy/yolo getters used by render paths serve the memoized value and never
// probe, so View can never block on HTTP.
func TestReadsNeverProbeWorkspace(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, agentBusy: true}
	m := newBusyUI(ws)

	for range 10 {
		m.isAgentBusy()
	}
	require.Zero(t, ws.syncProbes(), "cache reads must never probe the workspace")
}

// TestStreamingUpdatedEventsDoNotProbe pins the streaming path: per-chunk
// message UpdatedEvents arrive once per streamed token and must neither
// probe the workspace synchronously nor schedule busy/queue refreshes —
// only CreatedEvents (run boundaries) do.
func TestStreamingUpdatedEventsDoNotProbe(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, true)
	ws.resetCounters()

	for range 25 {
		m.Update(pubsub.Event[message.Message]{
			Type:    pubsub.UpdatedEvent,
			Payload: message.Message{ID: "m1", SessionID: "s1", Role: message.Assistant},
		})
	}
	require.Zero(t, ws.syncProbes(),
		"per-chunk UpdatedEvents must not probe the workspace")
	require.False(t, m.busyFetchInFlight,
		"per-chunk UpdatedEvents must not schedule a busy refresh")
	require.False(t, m.promptQueueInFlight,
		"per-chunk UpdatedEvents must not schedule a queue refresh")
}

// TestMessageCreatedEventRefreshesBusyAndQueue: a CreatedEvent is a run
// boundary and must invalidate the memoized busy state and fetch fresh
// busy/queue values off-thread.
func TestMessageCreatedEventRefreshesBusyAndQueue(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, agentBusy: true, queued: []string{"queued prompt"}}
	m := newBusyUI(ws)
	warmCaches(m, false)
	ws.resetCounters()

	_, cmd := m.Update(pubsub.Event[message.Message]{
		Type:    pubsub.CreatedEvent,
		Payload: message.Message{ID: "m1", SessionID: "s1", Role: message.User},
	})
	require.Zero(t, ws.syncProbes(), "the event handler itself must not probe synchronously")
	require.True(t, m.busyFetchInFlight, "CreatedEvent must schedule a busy refresh")
	require.True(t, m.promptQueueInFlight, "CreatedEvent must schedule a queue refresh")

	runCmds(m, cmd)
	require.True(t, m.isAgentBusy(), "refreshed busy state must land in the cache")
	require.Equal(t, 1, len(m.promptQueueItems), "refreshed queue count must land in the cache")
	require.False(t, m.busyFetchInFlight)
	require.False(t, m.promptQueueInFlight)
}

// TestAgentTerminalNotificationsRefreshBusy pins the busy→idle edge: the
// agent clears its active request before publishing TypeAgentFinished (and
// TypeAgentError) precisely so observers can re-probe. The handler must
// invalidate the memoized busy state and re-fetch busy + queue.
func TestAgentTerminalNotificationsRefreshBusy(t *testing.T) {
	pinTTLs(t)

	for _, typ := range []notify.Type{notify.TypeAgentFinished, notify.TypeAgentError} {
		t.Run(string(typ), func(t *testing.T) {
			ws := &countingWorkspace{ready: true} // agent now idle
			m := newBusyUI(ws)
			warmCaches(m, true) // stale: still busy
			ws.resetCounters()
			require.True(t, m.isAgentBusy())

			_, cmd := m.Update(pubsub.Event[notify.Notification]{
				Type:    pubsub.CreatedEvent,
				Payload: notify.Notification{Type: typ, SessionID: "s1"},
			})
			require.True(t, m.busyFetchInFlight, "terminal notification must schedule a busy refresh")
			require.True(t, m.promptQueueInFlight, "terminal notification must schedule a queue refresh")

			runCmds(m, cmd)
			require.False(t, m.isAgentBusy(),
				"busy→idle edge must reach the cache without waiting for the TTL")
		})
	}
}

// TestSessionSwitchRefreshesQueueAndBusy: switching sessions must drop the
// previous session's queue pill and memoized busy state and fetch the new
// session's, so esc never offers to clear the wrong queue.
func TestSessionSwitchRefreshesQueueAndBusy(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, queued: []string{"a", "b"}}
	m := newBusyUI(ws)
	warmCaches(m, true)
	m.promptQueueItems = make([]string, 5) // stale queue pill from the previous session
	m.promptQueueItems = []string{"x", "y", "z", "w", "v"}
	ws.resetCounters()

	m.sessionLoadRequested = "s2"
	_, cmd := m.Update(loadSessionMsg{session: &session.Session{ID: "s2"}})
	require.Zero(t, len(m.promptQueueItems), "switching sessions must drop the old session's queue pill")
	require.True(t, m.promptQueueInFlight, "session switch must schedule a queue refresh")
	require.True(t, m.busyFetchInFlight, "session switch must schedule a busy refresh")

	runCmds(m, cmd)
	require.Equal(t, 2, len(m.promptQueueItems), "the new session's queue must be fetched")
	require.Equal(t, []string{"a", "b"}, m.promptQueueItems)
}

// TestSessionSwitchDropsAndRefreshesRunningSubagents is the regression test
// for the sidebar showing a stale "Active subagents" panel after a session
// switch: runningSubagents was otherwise only refreshed by a live
// RuntimeEvent for the current session's parent, never on session load, so
// switching to a session with no subagent activity of its own kept showing
// the previous session's list indefinitely.
func TestSessionSwitchDropsAndRefreshesRunningSubagents(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{
		ready:           true,
		runningSubagent: []workspace.RunningSubagentInfo{{Name: "s2-active-agent"}},
	}
	m := newBusyUI(ws)
	m.runningSubagents = []workspace.RunningSubagentInfo{{Name: "stale-from-s1"}}

	m.sessionLoadRequested = "s2"
	_, cmd := m.Update(loadSessionMsg{session: &session.Session{ID: "s2"}})
	require.Empty(t, m.runningSubagents, "switching sessions must drop the old session's subagent list immediately")

	runCmds(m, cmd)
	require.Equal(t, []workspace.RunningSubagentInfo{{Name: "s2-active-agent"}}, m.runningSubagents,
		"the new session's own running subagents must be fetched and applied")
}

// TestStaleRunningSubagentsFetchDiscarded is the regression test for a
// runningSubagentsMsg racing a session switch: a fetch dispatched for a
// session the user has since navigated away from must not clobber the
// newly-loaded session's list with stale data.
func TestStaleRunningSubagentsFetchDiscarded(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	m.session = &session.Session{ID: "s2"}
	m.runningSubagents = []workspace.RunningSubagentInfo{{Name: "s2-current"}}

	// A fetch dispatched while the user was still on s1, resolving after
	// they've already switched to s2, must be discarded rather than applied.
	stale := runningSubagentsMsg{forSession: "s1", list: []workspace.RunningSubagentInfo{{Name: "s1-stale"}}}
	m.Update(stale)

	require.Equal(t, []workspace.RunningSubagentInfo{{Name: "s2-current"}}, m.runningSubagents,
		"a runningSubagentsMsg scoped to a departed session must not overwrite the current session's list")
}

// TestStaleSessionLoadDiscarded is the regression test for two switches
// racing: the load of a session the user has since switched away from
// resolves after the newer request was made, and must not replace the
// session the user asked for last. The newer load still applies.
func TestStaleSessionLoadDiscarded(t *testing.T) {
	pinTTLs(t)

	m := newBusyUI(&countingWorkspace{ready: true})
	m.session = &session.Session{ID: "s1"}
	_ = m.loadSession("s2")
	_ = m.loadSession("s3")

	m.Update(loadSessionMsg{session: &session.Session{ID: "s2"}})
	require.Equal(t, "s1", m.currentSessionID(), "a load overtaken by a newer switch is discarded")

	m.Update(loadSessionMsg{session: &session.Session{ID: "s3"}})
	require.Equal(t, "s3", m.currentSessionID(), "the latest requested load applies")
}

// TestNewSessionDiscardsInFlightLoad covers starting a fresh session while
// a switch is still loading: the load landing afterwards must not pull the
// user back out of the new session.
func TestNewSessionDiscardsInFlightLoad(t *testing.T) {
	pinTTLs(t)

	m := newBusyUI(&countingWorkspace{ready: true})
	m.session = &session.Session{ID: "s1"}
	_ = m.loadSession("s2")
	m.newSession()

	m.Update(loadSessionMsg{session: &session.Session{ID: "s2"}})
	require.False(t, m.hasSession(), "the fresh session stays open")
	require.Equal(t, uiLanding, m.state)
}

// TestNewSessionClearsSubagentState is the regression test for ctrl+n leaving
// the previous session's subagent state on screen. loadSessionMsg clears
// runningSubagents, parentTitle and subagentColor on a session switch, but
// newSession() cleared only knownChildSessionIDs — so starting a new session
// from a child kept rendering the old parent breadcrumb and Subagents panel.
func TestNewSessionClearsSubagentState(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	m.session = &session.Session{ID: "child-1"}
	m.runningSubagents = []workspace.RunningSubagentInfo{{Name: "still-running"}}
	m.parentTitle = "Parent Session"
	m.subagentColor = "purple"
	m.knownChildSessionIDs = map[string]bool{"child-1": true}

	m.newSession()

	require.Empty(t, m.runningSubagents, "a new session has no running subagents")
	require.Empty(t, m.parentTitle, "a new session has no parent breadcrumb")
	require.Empty(t, m.subagentColor)
	require.Empty(t, m.knownChildSessionIDs)
}

// TestRunningSubagentsFetchSeedsKnownChildren is the regression test for
// subagent file edits vanishing from the Modified Files panel after a session
// switch. loadSessionMsg clears knownChildSessionIDs and refetches the running
// list; if that reply does not re-seed the set, handleFileEvent rejects every
// history.File event from an already-running subagent until it publishes its
// next RuntimeEvent — which for a quiet subagent is only its Finish.
func TestRunningSubagentsFetchSeedsKnownChildren(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	m.session = &session.Session{ID: "s1"}
	m.knownChildSessionIDs = nil

	m.Update(runningSubagentsMsg{
		forSession: "s1",
		list: []workspace.RunningSubagentInfo{
			{Name: "agent-a", ChildSessionID: "child-A"},
			{Name: "agent-b", ChildSessionID: "child-B"},
		},
	})

	require.True(t, m.knownChildSessionIDs["child-A"],
		"a running subagent from the fetch must be recognized as a child session")
	require.True(t, m.knownChildSessionIDs["child-B"])
}

// TestStaleRunningSubagentsFetchDoesNotSeedKnownChildren verifies the seeding
// above stays behind the same stale-session guard as the list itself.
func TestStaleRunningSubagentsFetchDoesNotSeedKnownChildren(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	m.session = &session.Session{ID: "s2"}
	m.knownChildSessionIDs = nil

	m.Update(runningSubagentsMsg{
		forSession: "s1",
		list:       []workspace.RunningSubagentInfo{{Name: "agent-a", ChildSessionID: "child-A"}},
	})

	require.Empty(t, m.knownChildSessionIDs,
		"a fetch scoped to a departed session must not seed the current session's child set")
}

// TestStaleParentTitleFetchDiscarded is the regression test for a
// parentTitleMsg racing a session switch: a fetch dispatched for a child
// session the user has since navigated away from must not overwrite the
// newly-loaded session's breadcrumb with a stale one.
func TestStaleParentTitleFetchDiscarded(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	m.session = &session.Session{ID: "s2"}
	m.parentTitle = "Current Parent"
	m.subagentColor = "green"

	// A fetch dispatched while the user was still viewing s1 (a child
	// session), resolving after they've already switched to s2, must be
	// discarded rather than applied.
	stale := parentTitleMsg{forSession: "s1", title: "Stale Parent", color: "purple"}
	m.Update(stale)

	require.Equal(t, "Current Parent", m.parentTitle,
		"a parentTitleMsg scoped to a departed session must not overwrite the current breadcrumb")
	require.Equal(t, "green", m.subagentColor)
}

// TestLocalYoloToggleSupersedesInFlightProbe pins the generation bump in
// TestBackstopRefreshesStaleCaches: when the memoized state outlives its TTL
// with no event edge, the Update tail schedules exactly one off-thread
// refresh (deduplicated while in flight) and the result lands as a message.
func TestBackstopRefreshesStaleCaches(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, agentBusy: true}
	m := newBusyUI(ws)
	// Caches start at their zero value: stale by definition.

	_, cmd := m.Update(plainMsg{})
	require.True(t, m.busyFetchInFlight, "stale caches must trigger a backstop refresh")
	require.Zero(t, ws.syncProbes(), "the backstop itself must not probe synchronously")

	// A second Update while the fetch is in flight must not stack another.
	before := m.busyFetchInFlight
	m.Update(plainMsg{})
	require.Equal(t, before, m.busyFetchInFlight)
	require.Zero(t, ws.syncProbes())

	runCmds(m, cmd)
	require.False(t, m.busyFetchInFlight)
	require.True(t, m.isAgentBusy(), "the backstop result must land in the cache")
	require.Equal(t, 1, ws.agentBusyCalls, "exactly one probe per backstop refresh")

	// Freshly refreshed caches must not re-dispatch.
	m.Update(plainMsg{})
	require.False(t, m.busyFetchInFlight, "fresh caches must not re-dispatch the backstop")
}

// TestSetSessionMessagesGatesAnimationsOnBusy verifies that reloading a
// session does not run spinner animations when the agent is not busy.
// A session that was killed mid-generation can persist an assistant message
// with no Finish part, which still reports Spinning() even though nothing
// is running. Arming the clock for it would leave a ghost "working"
// spinner after the session is reloaded.
func TestSetSessionMessagesGatesAnimationsOnBusy(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, agentBusy: false}
	m := newBusyUI(ws)
	warmCaches(m, false)

	// A message that looks unfinished: an assistant turn with an
	// unresolved tool call and no Finish part. (A thinking-only tail
	// is dropped outright — a transcript cannot end on a thinking
	// entry — so it would not exercise the spinner gating here.)
	msgs := []message.Message{
		{
			ID:        "m1",
			SessionID: "s1",
			Role:      message.Assistant,
			Parts: []message.ContentPart{
				message.ReasoningContent{Thinking: "thinking..."},
				message.ToolCall{ID: "t1", Name: "shell", Input: `{"command":"make"}`},
			},
		},
	}

	// When the agent is not busy, setSessionMessages must freeze the
	// animation clock so the ghost spinner stays still.
	cmd := m.setSessionMessages(msgs)
	require.Nil(t, cmd, "setSessionMessages must not start animations when agent is idle")
	require.False(t, m.chat.animAllowed, "an idle session reload must freeze the animation clock")
	require.Nil(t, m.chat.EnsureAnimating(), "a frozen clock must not arm while idle")
	require.False(t, m.chat.animRunning)

	// When the agent is busy, the clock may run for the same message.
	warmCaches(m, true)
	cmd = m.setSessionMessages(msgs)
	require.Nil(t, cmd, "setSessionMessages must not arm the clock itself")
	require.True(t, m.chat.animAllowed, "setSessionMessages must allow animations when agent is busy")
	require.NotNil(t, m.chat.EnsureAnimating(), "a visible spinning message must arm the clock")
	require.True(t, m.chat.animRunning)
}

// TestStaleBusyRefreshDiscardedAndReDispatched pins the generation guard for
// busy/permission state: a probe started before a newer state transition
// (here an optimistic busy write) must not overwrite the newer value when it
// lands, and the authoritative refresh must not be lost merely because the
// older probe was in flight — the stale result re-dispatches it.
func TestStaleBusyRefreshDiscardedAndReDispatched(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, false)

	// A busy probe is in flight; capture the generation it was dispatched
	// with, then a newer transition (optimistic send) supersedes it.
	m.busyFetchInFlight = true
	staleGen := m.busyFetchGen
	m.agentBusyCache.set(true) // optimistic busy
	m.busyFetchGen++           // newer state transition

	// The stale probe (agent reported idle) lands with the old generation.
	cmds := m.applyBusyState(busyStateMsg{gen: staleGen, sessionBusy: false})
	require.True(t, m.isAgentBusy(),
		"a stale busy result must not overwrite the newer optimistic busy state")
	require.NotEmpty(t, cmds,
		"a stale busy result must re-dispatch the authoritative refresh")
	require.True(t, m.busyFetchInFlight, "the re-dispatched probe must be in flight")

	// The fresh probe (matching generation) is applied normally.
	freshGen := m.busyFetchGen
	m.applyBusyState(busyStateMsg{gen: freshGen, sessionBusy: false})
	require.False(t, m.isAgentBusy(), "a current-generation result must land in the cache")
}

// TestStalePromptQueueDiscardedAndReDispatched pins the generation guard for
// the queue: a fetch started before a newer transition (here a queue clear)
// must not repopulate the cleared queue, and it must re-dispatch the
// authoritative fetch instead of being applied.
func TestStalePromptQueueDiscardedAndReDispatched(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, queued: []string{"real"}}
	m := newBusyUI(ws)
	warmCaches(m, false)
	m.promptQueueItems = make([]string, 1)
	m.promptQueueItems = []string{"real"}

	// A fetch is in flight; capture its generation, then a newer transition
	// (esc clears the queue) supersedes it.
	m.promptQueueInFlight = true
	staleGen := m.promptQueueGen
	m.invalidatePromptQueue()
	m.promptQueueItems = make([]string, 0)
	m.promptQueueItems = nil

	// The stale fetch (still saw one prompt) lands for the same session.
	cmds := m.applyPromptQueue(promptQueueMsg{
		forSession: "s1",
		gen:        staleGen,
		prompts:    []string{"stale"},
	})
	require.Zero(t, len(m.promptQueueItems),
		"a stale queue result must not repopulate the cleared queue")
	require.Empty(t, m.promptQueueItems)
	require.NotEmpty(t, cmds,
		"a stale queue result must re-dispatch the authoritative fetch")
	require.True(t, m.promptQueueInFlight, "the re-dispatched fetch must be in flight")
}

// TestStalePromptQueuePreservesSessionScoping pins that the generation guard
// does not weaken session scoping: a fetch scoped to a different session is
// still discarded and re-fetched even when its generation would otherwise
// match.
func TestStalePromptQueuePreservesSessionScoping(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws) // active session "s1"
	warmCaches(m, false)
	m.promptQueueInFlight = true
	gen := m.promptQueueGen

	cmds := m.applyPromptQueue(promptQueueMsg{
		forSession: "other",
		gen:        gen,
		prompts:    []string{"from other session"},
	})
	require.Zero(t, len(m.promptQueueItems),
		"a result from a different session must never populate the queue")
	require.NotEmpty(t, cmds, "a session-mismatched result must re-fetch for the current session")
}

// TestRenderHelpersDoNotProbeWorkspace pins the render-path side of the
// invariant for the model and LSP info: selectedLargeModel, lspInfo, and
// lspErrorCount render from memoized state only. They run on every frame
// (landing view, sidebar, compact header), and the probes behind them
// (AgentIsReady, AgentModel, LSPGetStates, LSPGetDiagnosticCounts) are
// synchronous HTTP round-trips in client/server mode.
func TestRenderHelpersDoNotProbeWorkspace(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	m.agentReady = true
	m.lspStates = map[string]lsp.ClientInfo{
		"gopls": {Name: "gopls", State: lsp.StateReady, DiagnosticCount: 3},
	}
	m.lspDiagnostics = map[string]lsp.DiagnosticCounts{
		"gopls": {Error: 2, Warning: 1},
	}

	for range 10 {
		require.NotNil(t, m.selectedLargeModel())
		m.lspInfo(40, 5, true)
		require.Equal(t, lsp.DiagnosticCounts{Error: 2, Warning: 1}, m.lspDiagnosticTotals())
	}

	// modelInfo reaches provider config only through the memoized model;
	// with the agent not ready it renders the empty state.
	m.agentReady = false
	for range 10 {
		m.modelInfo(40)
	}

	require.Zero(t, ws.syncProbes(), "render helpers must never probe the workspace")
}

// TestBusyRefreshCarriesReadyAndModel: the off-thread busy probe must also
// deliver the coordinator's readiness and selected model so the sidebar and
// landing view render them without per-frame probes.
func TestBusyRefreshCarriesReadyAndModel(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{
		ready: true,
		model: workspace.AgentModel{ModelCfg: config.SelectedModel{Model: "test-model", Provider: "prov"}},
	}
	m := newBusyUI(ws)
	require.Nil(t, m.selectedLargeModel(), "before any probe the model is unknown")

	_, cmd := m.Update(plainMsg{}) // stale caches: the backstop dispatches
	runCmds(m, cmd)

	require.True(t, m.agentReady, "the probe must land readiness in the cache")
	sel := m.selectedLargeModel()
	require.NotNil(t, sel)
	require.Equal(t, "test-model", sel.ModelCfg.Model, "the probe must land the model in the cache")
}

// TestAgentModelChangedRefreshesModel: after a model change
// (selection/thinking/reasoning cmds sequence agentModelChangedCmd), the
// handler must re-fetch ready/model off-thread — no synchronous probe — and
// the fresh model must replace the memoized one.
func TestAgentModelChangedRefreshesModel(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{
		ready: true,
		model: workspace.AgentModel{ModelCfg: config.SelectedModel{Model: "new-model"}},
	}
	m := newBusyUI(ws)
	warmCaches(m, false)
	m.agentModel = workspace.AgentModel{ModelCfg: config.SelectedModel{Model: "old-model"}}
	ws.resetCounters()

	_, cmd := m.Update(agentModelChangedMsg{})
	require.Zero(t, ws.syncProbes(), "the model-change handler must not probe synchronously")
	require.True(t, m.busyFetchInFlight, "a model change must schedule a ready/model refresh")

	runCmds(m, cmd)
	require.Equal(t, "new-model", m.agentModel.ModelCfg.Model,
		"the refreshed model must land in the cache")
}

// TestMCPStateChangedRefreshesModel pins the fourth UpdateAgentModel call
// site: an MCP state change rebuilds the agent, which can change the
// effective model, so the memoized ready/model state must be re-fetched
// off-thread afterwards — the edge the updateAgentModelCmd helper exists to
// make unforgettable.
func TestMCPStateChangedRefreshesModel(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{
		ready: true,
		model: workspace.AgentModel{ModelCfg: config.SelectedModel{Model: "post-mcp-model"}},
	}
	m := newBusyUI(ws)
	warmCaches(m, false)
	m.agentModel = workspace.AgentModel{ModelCfg: config.SelectedModel{Model: "pre-mcp-model"}}
	ws.resetCounters()

	// handleStateChanged sequences the rebuild with agentModelChangedCmd;
	// tea.Sequence's wrapper msg is unexported, so drive the two steps the
	// way the runtime would: run the cmd (the stub records the call), then
	// deliver the invalidation message.
	_ = m.handleStateChanged()()
	_, cmd := m.Update(agentModelChangedMsg{})
	require.True(t, m.busyFetchInFlight, "an MCP state change must schedule a ready/model refresh")
	runCmds(m, cmd)

	require.True(t, m.agentReady)
	require.Equal(t, "post-mcp-model", m.agentModel.ModelCfg.Model,
		"an MCP state change must refresh the memoized model")
}

// TestLSPEventRefreshIsOffThreadAndDeduped pins the LSP side of the
// invariant: an LSP event must not fetch states synchronously in Update
// (LSPGetStates + per-server LSPGetDiagnosticCounts are HTTP round-trips in
// client/server mode, and diagnostics events arrive per edited file). It
// schedules one off-thread fetch, dedups while one is in flight, and
// re-dispatches a queued refresh when the in-flight fetch lands.
func TestLSPEventRefreshIsOffThreadAndDeduped(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{
		ready:     true,
		lspStates: map[string]lsp.ClientInfo{"gopls": {Name: "gopls", DiagnosticCount: 3}},
		lspDiags:  map[string]lsp.DiagnosticCounts{"gopls": {Error: 2, Warning: 1}},
	}
	m := newBusyUI(ws)
	warmCaches(m, false)
	ws.resetCounters()

	_, cmd := m.Update(pubsub.Event[lsp.Event]{
		Payload: lsp.Event{Type: lsp.EventDiagnosticsChanged, Name: "gopls"},
	})
	require.Zero(t, ws.syncProbes(), "the LSP event handler must not probe synchronously")
	require.True(t, m.lspFetchInFlight, "an LSP event must schedule an off-thread refresh")

	// A second event while the fetch is in flight queues a re-fetch instead
	// of stacking another dispatch.
	m.Update(pubsub.Event[lsp.Event]{
		Payload: lsp.Event{Type: lsp.EventDiagnosticsChanged, Name: "gopls"},
	})
	require.Zero(t, ws.syncProbes())
	require.True(t, m.lspRefreshQueued, "an event during an in-flight fetch must queue a re-fetch")

	runCmds(m, cmd)
	require.False(t, m.lspFetchInFlight)
	require.False(t, m.lspRefreshQueued, "the queued flag must clear once the re-dispatched fetch lands")
	require.Equal(t, 3, m.lspStates["gopls"].DiagnosticCount, "fetched states must land in the cache")
	require.Equal(t, 2, m.lspDiagnostics["gopls"].Error, "fetched severity counts must land in the cache")
	require.Equal(t, lsp.DiagnosticCounts{Error: 2, Warning: 1}, m.lspDiagnosticTotals())
	require.Equal(t, 2, ws.lspStateCalls, "one fetch plus the queued re-fetch")
}

// TestRemoteYoloToggleUpdatesEditorPrompt pins the second fix: when an
// TestAgentRetryingNotificationIsStatusOnly pins the retry visibility
// contract: a TypeAgentRetrying notification must pin a status-bar
// notice without disturbing the busy/queue caches. The turn is still
// in flight through its backoff; invalidating caches here would let
// ESC observe a phantom idle turn and misroute cancellation. No
// toast fires per attempt: the single toast is reserved for terminal
// failure (TypeAgentError).
func TestAgentRetryingNotificationIsStatusOnly(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, true)
	ws.resetCounters()

	m.handleAgentNotification(notify.Notification{
		SessionID: "s1",
		Type:      notify.TypeAgentRetrying,
		Message:   "overloaded; retrying in 5s (attempt 1)",
	})

	require.True(t, m.isAgentBusy(),
		"a retry notice must not clear the in-flight busy state")
	require.False(t, m.busyFetchInFlight,
		"a retry notice must not schedule a busy refresh")
	require.False(t, m.promptQueueInFlight,
		"a retry notice must not schedule a queue refresh")
	require.Zero(t, ws.readyCalls,
		"a retry notice must not probe the workspace at all")
	require.True(t, m.retryNotice,
		"a retry notice must pin the status-bar flag")
	require.Contains(t, m.status.msg.Msg, "overloaded",
		"a retry notice must surface the failure reason in the status bar")

	// The next message on the session proves the backoff is over and
	// must drop the notice.
	_, cmd := m.Update(pubsub.Event[message.Message]{
		Type:    pubsub.UpdatedEvent,
		Payload: message.Message{ID: "m1", SessionID: "s1", Role: message.Assistant},
	})
	runCmds(m, cmd)
	require.False(t, m.retryNotice,
		"message traffic must clear a lingering retry notice")
	require.True(t, m.status.msg.IsEmpty(),
		"clearing the retry notice must release the status bar")
}

// TestAgentErrorNotificationToastsTerminalFailure pins the toast
// policy: per-attempt retry notices are status-bar only, but the
// terminal failure gets one desktop toast so an away user learns the
// run actually failed.
func TestAgentErrorNotificationToastsTerminalFailure(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, true)
	// Pretend the window is unfocused with a working backend so the
	// toast path (normally policy-gated) executes.
	m.caps.ReportFocusEvents = true
	m.notifyWindowFocused = false
	m.notifyBackend = notification.NoopBackend{}

	cmd := m.handleAgentNotification(notify.Notification{
		SessionID: "s1",
		Type:      notify.TypeAgentError,
		Message:   "failed after 1 retry: overloaded",
	})
	require.NotNil(t, cmd, "a terminal failure must produce a toast command")
	require.True(t, m.isAgentBusy(),
		"the toast path must not disturb the busy cache either")
}

// TestAnotherSessionsRunLeavesThisOneIdle pins that the busy state is
// the current session's: with only another session running, this one
// takes prompts without queueing them and has nothing to stop, while
// what acts on the whole process (suspend, the shared model) still sees
// the run.
func TestAnotherSessionsRunLeavesThisOneIdle(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true, otherSessionBusy: true}
	m := newBusyUI(ws)
	warmCaches(m, false)
	m.invalidateBusyCaches()
	runCmds(m, m.dispatchBusyRefresh())

	require.False(t, m.isAgentBusy(), "another session's run does not make this one busy")
	require.False(t, m.canStop(), "there is nothing in this session to stop")
	require.True(t, m.isAnyAgentBusy(), "the process-wide check still sees the run")

	_ = m.sendReadyMessage("go")
	require.Empty(t, m.promptQueueItems, "a prompt to an idle session is not queued")
}

// TestSessionSwitchTakesTheNewSessionsBusyState pins that a switch does
// not carry the departed session's busy state over: the loaded session's
// own state applies with its transcript.
func TestSessionSwitchTakesTheNewSessionsBusyState(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, true)
	m.sessionLoadRequested = "s2"
	m.Update(loadSessionMsg{session: &session.Session{ID: "s2"}, busy: false})
	require.False(t, m.isAgentBusy())
}

// TestSubagentRetryNoticeClearsOnItsOwnSession pins the fix for a
// sub-agent's retry notice pinning the status bar forever: the notice
// remembers which session is backing off, and only that session's
// progress clears it. Main-session traffic used to be the only clear
// signal, and a child's run produces none of it after the dispatch call
// returned.
func TestSubagentRetryNoticeClearsOnItsOwnSession(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, true)

	m.handleAgentNotification(notify.Notification{
		SessionID: "child",
		Type:      notify.TypeAgentRetrying,
		Message:   "overloaded; retrying in 5s (attempt 1)",
	})
	require.True(t, m.retryNotice, "a sub-agent's retry pins the notice too")
	require.Equal(t, "child", m.retryNoticeSession)

	// Another session's traffic says nothing about this backoff.
	_, cmd := m.Update(pubsub.Event[message.Message]{
		Type:    pubsub.UpdatedEvent,
		Payload: message.Message{ID: "m1", SessionID: "other", Role: message.Assistant},
	})
	runCmds(m, cmd)
	require.True(t, m.retryNotice, "an unrelated session must not clear the notice")

	// The retrying session's own traffic does.
	_, cmd = m.Update(pubsub.Event[message.Message]{
		Type:    pubsub.UpdatedEvent,
		Payload: message.Message{ID: "m2", SessionID: "child", Role: message.Assistant},
	})
	runCmds(m, cmd)
	require.False(t, m.retryNotice, "the retrying session's progress must clear it")
	require.True(t, m.status.msg.IsEmpty())
}

// TestSubagentRetryNoticeClearsWhenItsRunEnds pins the other edge: a
// child that fails or is cancelled while backing off takes the notice
// with it, since no later message of a finished child arrives.
func TestSubagentRetryNoticeClearsWhenItsRunEnds(t *testing.T) {
	pinTTLs(t)

	ws := &countingWorkspace{ready: true}
	m := newBusyUI(ws)
	warmCaches(m, true)

	m.handleAgentNotification(notify.Notification{
		SessionID: "child",
		Type:      notify.TypeAgentRetrying,
		Message:   "overloaded; retrying in 5s (attempt 1)",
	})
	require.True(t, m.retryNotice)

	_, cmd := m.Update(pubsub.Event[subagents.RuntimeEvent]{
		Type: pubsub.UpdatedEvent,
		Payload: subagents.RuntimeEvent{
			ParentSessionID: m.session.ID,
			Finished: &subagents.RunningEntry{
				ChildSessionID:  "child",
				ParentSessionID: m.session.ID,
				Status:          subagents.StatusFailed,
			},
		},
	})
	runCmds(m, cmd)
	require.False(t, m.retryNotice, "a run that ended cannot still be backing off")
}
