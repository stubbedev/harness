package server

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/stubbedev/harness/internal/claudesession"
	"github.com/stubbedev/harness/internal/proto"
)

// peerDeliveryTimeout bounds how long an inbound message may take to be
// accepted by a workspace.
const peerDeliveryTimeout = 10 * time.Second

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

// peerInbox routes messages other agent sessions send this process into a
// harness session, as the prompt a user would have typed.
type peerInbox struct {
	deliver peerDeliverer
}

// startPeers advertises this server as a peer of the Claude Code sessions
// on this machine, and serves the messages they send it. A platform
// without the process identity a peer validates, or a machine where the
// record cannot be published, leaves the feature off: it must never stop
// the server from serving.
func (s *Server) startPeers(ctx context.Context) {
	if reason := s.peerOffReason(); reason != "" {
		slog.Info("Not advertising this process to Claude Code sessions", "reason", reason)
		return
	}

	inbox := &peerInbox{deliver: s.backend}
	registry, err := claudesession.Register(ctx, claudesession.RegisterOptions{
		Name:        inbox.name(),
		Snapshot:    inbox.snapshot,
		SessionsDir: s.peerOptions.SessionsDir,
		SocketDir:   s.peerOptions.SocketDir,
	})
	if err != nil {
		slog.Debug("Not advertising this process to Claude Code sessions", "error", err)
		return
	}
	slog.Info("Advertising this process to Claude Code sessions", "name", inbox.name(), "socket", registry.SocketPath())

	go func() {
		if err := registry.Accept(ctx, inbox.handle); err != nil {
			slog.Debug("Peer inbox stopped", "error", err)
		}
	}()

	s.peersMu.Lock()
	s.peers = registry
	s.peersMu.Unlock()
}

// peerOffReason reports why this process does not advertise itself, and is
// empty when it does.
func (s *Server) peerOffReason() string {
	if s.peerOptions.Disabled {
		return "peer registration is disabled in the configuration"
	}
	if reason := claudesession.SupportReason(); reason != "" {
		return reason
	}
	return ""
}

// stopPeers withdraws the advertisement and releases the inbox socket. A
// peer that finds the record gone treats this process as departed.
func (s *Server) stopPeers() {
	s.peersMu.Lock()
	registry := s.peers
	s.peers = nil
	s.peersMu.Unlock()

	if registry == nil {
		return
	}
	if err := registry.Close(); err != nil {
		slog.Debug("Failed to withdraw the peer record", "error", err)
	}
}

// name is the session name peers see. It carries the workspace directory
// because a machine usually runs several harness workspaces, and a peer
// needs to tell them apart.
func (p *peerInbox) name() string {
	return p.nameOf(p.target())
}

func (p *peerInbox) nameOf(ws proto.Workspace) string {
	if ws.Path != "" {
		return "harness-" + filepath.Base(ws.Path)
	}
	return "harness"
}

// target picks the workspace a peer message lands in: the one a client is
// viewing a session in, and otherwise the first by path so the choice
// does not depend on map iteration order.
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

// snapshot reports the state written to the record on every heartbeat.
func (p *peerInbox) snapshot() claudesession.Snapshot {
	ws := p.target()
	if ws.ID == "" {
		return claudesession.Snapshot{}
	}
	sessionID, err := p.deliver.CurrentSession(ws.ID)
	if err != nil {
		sessionID = ""
	}
	status := "idle"
	if busy, err := p.deliver.AgentBusy(ws.ID); err == nil && busy {
		status = "busy"
	}
	return claudesession.Snapshot{
		Name:    p.nameOf(ws),
		CWD:     ws.Path,
		Session: sessionID,
		Status:  status,
	}
}

// handle delivers one peer message. The target is resolved at delivery
// time, so a message arriving after the user switched workspaces lands
// where the record says this process is.
func (p *peerInbox) handle(ctx context.Context, in claudesession.Inbound) {
	ctx, cancel := context.WithTimeout(ctx, peerDeliveryTimeout)
	defer cancel()

	if err := p.deliverMessage(ctx, in); err != nil {
		slog.Warn("Failed to deliver a peer message", "from", in.Name, "error", err)
	}
}

func (p *peerInbox) deliverMessage(ctx context.Context, in claudesession.Inbound) error {
	ws := p.target()
	if ws.ID == "" {
		return fmt.Errorf("no workspace is running to receive a message from %s", in.Name)
	}

	sessionID, err := p.deliver.PeerSession(ctx, ws.ID, "Peer: "+in.Name)
	if err != nil {
		return err
	}

	// Dispatch is asynchronous and owned by the workspace, so a message
	// arriving mid-turn joins the run's queue the way a typed prompt does.
	return p.deliver.SendMessage(ws.ID, proto.AgentMessage{
		SessionID: sessionID,
		RunID:     uuid.NewString(),
		Prompt:    claudesession.RenderInbound(in),
	})
}
