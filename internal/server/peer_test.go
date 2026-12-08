package server

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/claudesession"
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

func inboundFixture() claudesession.Inbound {
	return claudesession.Inbound{
		From:  "uds:/run/user/1000/cc-socks/4016384.sock",
		Name:  "api-worker",
		Text:  "The schema migration finished.",
		MsgID: "11111111-1111-4111-8111-111111111111",
	}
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
	require.Equal(t, "harness-b", inbox.name())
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
	require.Equal(t, "harness", inbox.name())
}

func TestPeerInboxSnapshot(t *testing.T) {
	t.Parallel()
	f := &fakePeerDeliverer{
		workspaces: []proto.Workspace{{ID: "a", Path: "/work/a"}},
		current:    map[string]string{"a": "session-a"},
		busy:       map[string]bool{"a": true},
	}
	inbox := &peerInbox{deliver: f}

	require.Equal(t, claudesession.Snapshot{
		Name:    "harness-a",
		CWD:     "/work/a",
		Session: "session-a",
		Status:  "busy",
	}, inbox.snapshot())
}

func TestPeerInboxSnapshotWithoutWorkspaces(t *testing.T) {
	t.Parallel()
	inbox := &peerInbox{deliver: &fakePeerDeliverer{current: map[string]string{}}}

	require.Equal(t, claudesession.Snapshot{}, inbox.snapshot())
}

func TestPeerInboxDeliversIntoTheCurrentSession(t *testing.T) {
	t.Parallel()
	f := &fakePeerDeliverer{
		workspaces: []proto.Workspace{{ID: "a", Path: "/work/a"}},
		current:    map[string]string{"a": "session-a"},
	}
	inbox := &peerInbox{deliver: f}

	inbox.handle(t.Context(), inboundFixture())

	require.Equal(t, []string{"a"}, f.sentTo)
	require.Len(t, f.sent, 1)
	require.Equal(t, "session-a", f.sent[0].SessionID)
	require.NotEmpty(t, f.sent[0].RunID, "the dispatch carries a run id like a typed prompt")
	require.Contains(t, f.sent[0].Prompt, `<cross-session-message from-name="api-worker"`)
	require.Contains(t, f.sent[0].Prompt, "The schema migration finished.")
	require.Contains(t, f.sent[0].Prompt, "harness peers send")
}

func TestPeerInboxCreatesASessionWhenNoneIsViewed(t *testing.T) {
	t.Parallel()
	f := &fakePeerDeliverer{
		workspaces: []proto.Workspace{{ID: "a", Path: "/work/a"}},
		current:    map[string]string{},
	}
	inbox := &peerInbox{deliver: f}

	inbox.handle(t.Context(), inboundFixture())

	require.Equal(t, []string{"Peer: api-worker"}, f.created)
	require.Equal(t, "created-a", f.sent[0].SessionID)
}

func TestPeerInboxReportsFailuresWithoutSending(t *testing.T) {
	t.Parallel()
	f := &fakePeerDeliverer{
		workspaces: []proto.Workspace{{ID: "a", Path: "/work/a"}},
		current:    map[string]string{"a": "session-a"},
		sendErr:    errors.New("workspace closing"),
	}
	inbox := &peerInbox{deliver: f}

	inbox.handle(t.Context(), inboundFixture())
	require.Empty(t, f.sent)

	sessionErr := &fakePeerDeliverer{
		workspaces: []proto.Workspace{{ID: "a", Path: "/work/a"}},
		current:    map[string]string{},
		sessionErr: errors.New("no session service"),
	}
	inbox = &peerInbox{deliver: sessionErr}
	inbox.handle(t.Context(), inboundFixture())
	require.Empty(t, sessionErr.sent)
}

func TestPeerInboxWithoutWorkspaceReportsRatherThanDropping(t *testing.T) {
	t.Parallel()
	inbox := &peerInbox{deliver: &fakePeerDeliverer{current: map[string]string{}}}

	err := inbox.deliverMessage(t.Context(), inboundFixture())
	require.ErrorContains(t, err, "no workspace is running to receive a message from api-worker")
}
