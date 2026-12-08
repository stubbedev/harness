package server

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/stubbedev/harness/internal/peer"
	"github.com/stubbedev/harness/internal/proto"
)

// peerDeliverer is the part of the backend a peer message needs: which
// workspaces exist, which session is being viewed, whether the agent is
// running, and the same dispatch a typed prompt takes.
type peerDeliverer interface {
	ListWorkspaces() []proto.Workspace
	CurrentSession(workspaceID string) (string, error)
	PeerSession(ctx context.Context, workspaceID, title string) (string, error)
	AgentBusy(workspaceID string) (bool, error)
	SendMessage(workspaceID string, msg proto.AgentMessage) error
}

// peerInbox delivers the messages other agent sessions send this server
// into the workspace it serves: the one a client is viewing, and otherwise
// the first by path.
type peerInbox struct {
	deliver peerDeliverer
}

// startPeers advertises this server as a peer of the agent sessions on
// this machine, and serves the messages they send it. A platform without
// the process identity a peer validates, a machine where the record cannot
// be published, or a configuration that turns the advertisement off leaves
// the feature off: it must never stop the server from serving.
func (s *Server) startPeers(ctx context.Context) {
	inbox, err := peer.Advertise(ctx, &peerInbox{deliver: s.backend}, peer.Options{
		Disabled:    s.peerOptions.Disabled,
		SessionsDir: s.peerOptions.SessionsDir,
		SocketDir:   s.peerOptions.SocketDir,
	})
	if err != nil {
		slog.Info("Not advertising this process to agent sessions", "reason", err)
		return
	}
	slog.Info("Advertising this process to agent sessions", "name", inbox.Name(), "socket", inbox.SocketPath())

	s.peersMu.Lock()
	s.peers = inbox
	s.peersMu.Unlock()
}

// stopPeers withdraws the advertisement and releases the inbox socket. A
// peer that finds the record gone treats this process as departed.
func (s *Server) stopPeers() {
	s.peersMu.Lock()
	inbox := s.peers
	s.peers = nil
	s.peersMu.Unlock()

	if inbox == nil {
		return
	}
	if err := inbox.Close(); err != nil {
		slog.Debug("Failed to withdraw the peer record", "error", err)
	}
}

// Snapshot reports the state written to the record on every heartbeat.
func (p *peerInbox) Snapshot() peer.Snapshot {
	ws := p.target()
	if ws.ID == "" {
		return peer.Snapshot{}
	}
	sessionID, err := p.deliver.CurrentSession(ws.ID)
	if err != nil {
		sessionID = ""
	}
	status := "idle"
	if busy, err := p.deliver.AgentBusy(ws.ID); err == nil && busy {
		status = "busy"
	}
	return peer.Snapshot{
		Name:    peer.NameForCWD(ws.Path),
		CWD:     ws.Path,
		Session: sessionID,
		Status:  status,
	}
}

// Session resolves the workspace at delivery time, so a message arriving
// after the user switched workspaces lands where the record says this
// process is.
func (p *peerInbox) Session(ctx context.Context, sender string) (string, error) {
	ws := p.target()
	if ws.ID == "" {
		return "", fmt.Errorf("no workspace is running to receive a message from %s", sender)
	}
	return p.deliver.PeerSession(ctx, ws.ID, "Peer: "+sender)
}

// Send dispatches the message into the workspace the target names.
// Dispatch is asynchronous and owned by the workspace, so a message
// arriving mid-turn joins the run's queue the way a typed prompt does.
func (p *peerInbox) Send(_ context.Context, sessionID, prompt string) error {
	ws := p.target()
	if ws.ID == "" {
		return fmt.Errorf("no workspace is running to receive the message")
	}
	return p.deliver.SendMessage(ws.ID, proto.AgentMessage{
		SessionID: sessionID,
		RunID:     uuid.NewString(),
		Prompt:    prompt,
	})
}

// target picks the workspace a peer message lands in: the one a client is
// viewing a session in, and otherwise the first by path so the choice does
// not depend on map iteration order.
func (p *peerInbox) target() proto.Workspace {
	workspaces := p.deliver.ListWorkspaces()
	slices.SortFunc(workspaces, func(a, b proto.Workspace) int {
		return strings.Compare(a.Path, b.Path)
	})
	for _, ws := range workspaces {
		if sid, err := p.deliver.CurrentSession(ws.ID); err == nil && sid != "" {
			return ws
		}
	}
	if len(workspaces) > 0 {
		return workspaces[0]
	}
	return proto.Workspace{}
}
