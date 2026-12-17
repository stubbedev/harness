package backend

import (
	"context"
	"fmt"
	"slices"

	"github.com/stubbedev/harness/internal/agent/notify"
	"github.com/stubbedev/harness/internal/proto"
	"github.com/stubbedev/harness/internal/pubsub"
)

// CurrentSession returns the session an attached client is currently
// showing in the workspace, or "" when every attached client sits on the
// landing screen. Several clients can sit on different sessions; the
// lowest client ID wins so the answer is stable across calls.
func (b *Backend) CurrentSession(workspaceID string) (string, error) {
	ws, err := b.GetWorkspace(workspaceID)
	if err != nil {
		return "", err
	}

	// Snapshot the client IDs under the lock, then take the
	// current-session values in the same critical section: a client can
	// detach at any point and its entry is dropped with it.
	ws.clientsMu.Lock()
	defer ws.clientsMu.Unlock()

	ids := make([]string, 0, len(ws.clients))
	for id, cs := range ws.clients {
		if cs.streams > 0 && cs.currentSessionID != "" {
			ids = append(ids, string(id))
		}
	}
	if len(ids) == 0 {
		return "", nil
	}
	slices.Sort(ids)
	return ws.clients[proto.ClientID(ids[0])].currentSessionID, nil
}

// AgentBusy reports whether the workspace's agent is running a turn. A
// workspace whose coordinator has not been created reads as idle.
func (b *Backend) AgentBusy(workspaceID string) (bool, error) {
	ws, err := b.GetWorkspace(workspaceID)
	if err != nil {
		return false, err
	}
	if ws.AgentCoordinator == nil {
		return false, nil
	}
	return ws.AgentCoordinator.IsBusy(), nil
}

// PeerSession returns the session a message from another agent should
// join: the workspace's current session when a client is viewing one,
// and a new session titled after the sender otherwise. Creating one
// keeps an unattended server reachable, where no client is attached to
// name a session for the peer.
func (b *Backend) PeerSession(ctx context.Context, workspaceID, title string) (string, error) {
	current, err := b.CurrentSession(workspaceID)
	if err != nil {
		return "", err
	}
	if current != "" {
		return current, nil
	}

	ws, err := b.GetWorkspace(workspaceID)
	if err != nil {
		return "", err
	}
	if ws.Sessions == nil {
		return "", fmt.Errorf("workspace %s has no session service", workspaceID)
	}
	created, err := ws.Sessions.Create(ctx, title)
	if err != nil {
		return "", fmt.Errorf("failed to create a session for an inbound peer message: %w", err)
	}
	ws.AgentNotifications().Publish(pubsub.CreatedEvent, notify.PeerSessionStarted(created.ID, created.Title))
	return created.ID, nil
}
