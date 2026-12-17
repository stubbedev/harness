package app

import (
	"context"
	"testing"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/agent/notify"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/db"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/peer"
	"github.com/stubbedev/harness/internal/pubsub"
	"github.com/stubbedev/harness/internal/session"
)

// newTestAppWithPeers wires a real session service and config store so the
// peer target reads the same state a running instance would.
func newTestAppWithPeers(t *testing.T) *App {
	t.Helper()

	dataDir := t.TempDir()
	t.Cleanup(func() {
		require.NoError(t, db.Release(dataDir))
		db.ResetPool()
	})

	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)

	return &App{
		Sessions:           session.NewService(db.New(conn), conn),
		config:             config.NewTestStoreWithWorkingDir(&config.Config{}, "/work/api"),
		agentNotifications: pubsub.NewBroker[notify.Notification](),
	}
}

func TestCurrentSessionFollowsTheReportedOne(t *testing.T) {
	app := &App{}
	require.Empty(t, app.CurrentSession(), "a process that has shown no session reports none")

	app.ReportCurrentSession("session-a")
	require.Equal(t, "session-a", app.CurrentSession())
}

func TestPeerTargetSnapshotDescribesTheWorkspace(t *testing.T) {
	app := newTestAppWithPeers(t)
	app.ReportCurrentSession("session-a")

	require.Equal(t, peer.Snapshot{
		Name:    "harness-api",
		CWD:     "/work/api",
		Session: "session-a",
		Status:  "idle",
	}, (&appPeerTarget{app: app}).Snapshot())
}

func TestPeerTargetJoinsTheSessionBeingViewed(t *testing.T) {
	app := newTestAppWithPeers(t)
	app.ReportCurrentSession("session-a")

	sessionID, err := (&appPeerTarget{app: app}).Session(t.Context(), "api-worker")
	require.NoError(t, err)
	require.Equal(t, "session-a", sessionID)

	sessions, err := app.Sessions.List(t.Context())
	require.NoError(t, err)
	require.Empty(t, sessions, "no session is created while one is being viewed")
}

func TestPeerTargetStartsASessionTitledAfterTheSender(t *testing.T) {
	app := newTestAppWithPeers(t)
	events := app.agentNotifications.Subscribe(t.Context())

	sessionID, err := (&appPeerTarget{app: app}).Session(t.Context(), "api-worker")
	require.NoError(t, err)
	require.NotEmpty(t, sessionID)

	created, err := app.Sessions.Get(t.Context(), sessionID)
	require.NoError(t, err)
	require.Equal(t, "Peer: api-worker", created.Title)

	event := <-events
	require.Equal(t, notify.PeerSessionStarted(sessionID, "Peer: api-worker"), event.Payload,
		"a client on its landing screen is told which session to open")
}

func TestPeerTargetSendNeedsAnAgent(t *testing.T) {
	app := newTestAppWithPeers(t)

	err := (&appPeerTarget{app: app}).Send(t.Context(), "session-a", "hello")
	require.ErrorContains(t, err, "the agent is not initialized")
}

// blockingPromptRunner runs a turn until its context ends, the way the
// coordinator's Run holds for the whole turn.
type blockingPromptRunner struct {
	started chan context.Context
}

func (b *blockingPromptRunner) IsBusy() bool { return false }

func (b *blockingPromptRunner) Run(ctx context.Context, _, _ string, _ ...message.Attachment) (*fantasy.AgentResult, error) {
	b.started <- ctx
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestPeerTargetTurnOutlivesTheDelivery(t *testing.T) {
	app := newTestAppWithPeers(t)
	runner := &blockingPromptRunner{started: make(chan context.Context, 1)}
	target := newPeerTarget(t.Context(), app, runner)

	delivery, cancel := context.WithCancel(t.Context())
	require.NoError(t, target.Send(delivery, "session-a", "hello"), "Send returns while the turn runs")
	cancel()

	runCtx := <-runner.started
	require.NoError(t, runCtx.Err(), "ending the delivery must not cancel the turn it started")
}
