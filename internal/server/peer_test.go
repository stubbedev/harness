package server

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/peer"
	"github.com/stubbedev/harness/internal/proto"
)

// fakePeerDeliverer records what a peer message produced without needing a
// live workspace.
type fakePeerDeliverer struct {
	workspaces []proto.Workspace
	current    map[string]string
	busy       map[string]bool
	sessionErr error
	created    []string
	sent       []proto.AgentMessage
	sentTo     []string
	sendErr    error
}

func (f *fakePeerDeliverer) ListWorkspaces() []proto.Workspace { return f.workspaces }

func (f *fakePeerDeliverer) CurrentSession(workspaceID string) (string, error) {
	return f.current[workspaceID], nil
}

func (f *fakePeerDeliverer) PeerSession(_ context.Context, workspaceID, title string) (string, error) {
	if f.sessionErr != nil {
		return "", f.sessionErr
	}
	if sid := f.current[workspaceID]; sid != "" {
		return sid, nil
	}
	f.created = append(f.created, title)
	return "created-" + workspaceID, nil
}

func (f *fakePeerDeliverer) AgentBusy(workspaceID string) (bool, error) {
	return f.busy[workspaceID], nil
}

func (f *fakePeerDeliverer) SendMessage(workspaceID string, msg proto.AgentMessage) error {
	if f.sendErr != nil {
		return f.sendErr
	}
	f.sentTo = append(f.sentTo, workspaceID)
	f.sent = append(f.sent, msg)
	return nil
}

func TestPeerInboxTargetPrefersTheWorkspaceWithASession(t *testing.T) {
	t.Parallel()
	f := &fakePeerDeliverer{
		workspaces: []proto.Workspace{
			{ID: "b", Path: "/work/b"},
			{ID: "a", Path: "/work/a"},
		},
		current: map[string]string{"b": "session-b"},
	}
	inbox := &peerInbox{deliver: f}

	require.Equal(t, "b", inbox.target().ID)
	require.Equal(t, "harness-b", inbox.Snapshot().Name)
}

func TestPeerInboxTargetFallsBackToTheFirstPath(t *testing.T) {
	t.Parallel()
	f := &fakePeerDeliverer{
		workspaces: []proto.Workspace{
			{ID: "z", Path: "/work/z"},
			{ID: "a", Path: "/work/a"},
		},
		current: map[string]string{},
	}
	inbox := &peerInbox{deliver: f}

	require.Equal(t, "a", inbox.target().ID, "the pick must not depend on map order")
}

func TestPeerInboxTargetWithoutWorkspaces(t *testing.T) {
	t.Parallel()
	inbox := &peerInbox{deliver: &fakePeerDeliverer{current: map[string]string{}}}

	require.Empty(t, inbox.target().ID)
	require.Equal(t, peer.Snapshot{}, inbox.Snapshot(), "a server with no workspace publishes nothing until one arrives")
}

func TestPeerInboxSnapshot(t *testing.T) {
	t.Parallel()
	f := &fakePeerDeliverer{
		workspaces: []proto.Workspace{{ID: "a", Path: "/work/a"}},
		current:    map[string]string{"a": "session-a"},
		busy:       map[string]bool{"a": true},
	}
	inbox := &peerInbox{deliver: f}

	require.Equal(t, peer.Snapshot{
		Name:    "harness-a",
		CWD:     "/work/a",
		Session: "session-a",
		Status:  "busy",
	}, inbox.Snapshot())
}

func TestPeerInboxSnapshotWithoutWorkspaces(t *testing.T) {
	t.Parallel()
	inbox := &peerInbox{deliver: &fakePeerDeliverer{current: map[string]string{}}}

	require.Equal(t, peer.Snapshot{}, inbox.Snapshot())
}

func TestPeerInboxSessionJoinsTheViewedSession(t *testing.T) {
	t.Parallel()
	f := &fakePeerDeliverer{
		workspaces: []proto.Workspace{{ID: "a", Path: "/work/a"}},
		current:    map[string]string{"a": "session-a"},
	}
	inbox := &peerInbox{deliver: f}

	sessionID, err := inbox.Session(t.Context(), "api-worker")
	require.NoError(t, err)
	require.Equal(t, "session-a", sessionID)
	require.Empty(t, f.created)
}

func TestPeerInboxSessionCreatesOneTitledAfterTheSender(t *testing.T) {
	t.Parallel()
	f := &fakePeerDeliverer{
		workspaces: []proto.Workspace{{ID: "a", Path: "/work/a"}},
		current:    map[string]string{},
	}
	inbox := &peerInbox{deliver: f}

	sessionID, err := inbox.Session(t.Context(), "api-worker")
	require.NoError(t, err)
	require.Equal(t, "created-a", sessionID)
	require.Equal(t, []string{"Peer: api-worker"}, f.created)
}

func TestPeerInboxSendDispatchesIntoTheTargetWorkspace(t *testing.T) {
	t.Parallel()
	f := &fakePeerDeliverer{
		workspaces: []proto.Workspace{{ID: "a", Path: "/work/a"}},
		current:    map[string]string{"a": "session-a"},
	}
	inbox := &peerInbox{deliver: f}

	require.NoError(t, inbox.Send(t.Context(), "session-a", "the migration landed"))

	require.Equal(t, []string{"a"}, f.sentTo)
	require.Len(t, f.sent, 1)
	require.Equal(t, "session-a", f.sent[0].SessionID)
	require.Equal(t, "the migration landed", f.sent[0].Prompt)
	require.NotEmpty(t, f.sent[0].RunID, "the dispatch carries a run id like a typed prompt")
}

func TestPeerInboxSendReportsFailures(t *testing.T) {
	t.Parallel()
	inbox := &peerInbox{deliver: &fakePeerDeliverer{
		workspaces: []proto.Workspace{{ID: "a", Path: "/work/a"}},
		current:    map[string]string{"a": "session-a"},
		sendErr:    errors.New("workspace closing"),
	}}

	err := inbox.Send(t.Context(), "session-a", "hello")
	require.ErrorContains(t, err, "workspace closing")
}

func TestPeerInboxWithoutWorkspaceReportsRatherThanDropping(t *testing.T) {
	t.Parallel()
	inbox := &peerInbox{deliver: &fakePeerDeliverer{current: map[string]string{}}}

	_, err := inbox.Session(t.Context(), "api-worker")
	require.ErrorContains(t, err, "no workspace is running to receive a message from api-worker")

	err = inbox.Send(t.Context(), "session-a", "hello")
	require.ErrorContains(t, err, "no workspace is running to receive the message")
}
