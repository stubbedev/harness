package app

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/db"
	"github.com/stubbedev/harness/internal/peer"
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
		Sessions: session.NewService(db.New(conn), conn),
		config:   config.NewTestStoreWithWorkingDir(&config.Config{}, "/work/api"),
	}
}

func TestCurrentSessionFollowsTheReportedOne(t *testing.T) {
	t.Parallel()
	app := &App{}
	require.Empty(t, app.CurrentSession(), "a process that has shown no session reports none")

	app.ReportCurrentSession("session-a")
	require.Equal(t, "session-a", app.CurrentSession())
}

func TestPeerTargetSnapshotDescribesTheWorkspace(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
	app := newTestAppWithPeers(t)

	sessionID, err := (&appPeerTarget{app: app}).Session(t.Context(), "api-worker")
	require.NoError(t, err)
	require.NotEmpty(t, sessionID)

	created, err := app.Sessions.Get(t.Context(), sessionID)
	require.NoError(t, err)
	require.Equal(t, "Peer: api-worker", created.Title)
}

func TestPeerTargetSendNeedsAnAgent(t *testing.T) {
	t.Parallel()
	app := newTestAppWithPeers(t)

	err := (&appPeerTarget{app: app}).Send(t.Context(), "session-a", "hello")
	require.ErrorContains(t, err, "the agent is not initialized")
}
