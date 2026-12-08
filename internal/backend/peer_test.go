package backend

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/proto"
)

func TestCurrentSessionPrefersTheLowestAttachedClient(t *testing.T) {
	t.Parallel()
	b, _ := newTestBackend(t)
	ws := insertAgentWorkspace(t, b, nil)

	ws.clients[proto.ClientID("b-client")] = &clientState{streams: 1, currentSessionID: "session-b"}
	ws.clients[proto.ClientID("a-client")] = &clientState{streams: 1, currentSessionID: "session-a"}
	// A hold-only client never contributes, and neither does one on the
	// landing screen.
	ws.clients[proto.ClientID("0-hold")] = &clientState{streams: 0, currentSessionID: "session-hold"}
	ws.clients[proto.ClientID("0-landing")] = &clientState{streams: 1}

	got, err := b.CurrentSession(ws.ID)
	require.NoError(t, err)
	require.Equal(t, "session-a", got)
}

func TestCurrentSessionEmptyWithoutAttachedClients(t *testing.T) {
	t.Parallel()
	b, _ := newTestBackend(t)
	ws := insertAgentWorkspace(t, b, nil)

	got, err := b.CurrentSession(ws.ID)
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestCurrentSessionUnknownWorkspace(t *testing.T) {
	t.Parallel()
	b, _ := newTestBackend(t)

	_, err := b.CurrentSession("nope")
	require.ErrorIs(t, err, ErrWorkspaceNotFound)
}

func TestAgentBusyReadsTheCoordinator(t *testing.T) {
	t.Parallel()
	b, _ := newTestBackend(t)
	ws := insertAgentWorkspace(t, b, nil)

	busy, err := b.AgentBusy(ws.ID)
	require.NoError(t, err)
	require.False(t, busy, "a workspace without a coordinator reads as idle")

	ws.AgentCoordinator = &blockingCoordinator{}
	busy, err = b.AgentBusy(ws.ID)
	require.NoError(t, err)
	require.False(t, busy)
}

func TestAgentBusyUnknownWorkspace(t *testing.T) {
	t.Parallel()
	b, _ := newTestBackend(t)

	_, err := b.AgentBusy("nope")
	require.ErrorIs(t, err, ErrWorkspaceNotFound)
}

func TestPeerSessionWithoutASessionServiceFails(t *testing.T) {
	t.Parallel()
	b, _ := newTestBackend(t)
	ws := insertAgentWorkspace(t, b, nil)

	_, err := b.PeerSession(t.Context(), ws.ID, "Peer: x")
	require.ErrorContains(t, err, "has no session service")
}
