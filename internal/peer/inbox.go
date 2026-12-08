// Package peer advertises this process to the other agent sessions on the
// machine and delivers the messages they send it into a workspace, as the
// prompt a user would have typed.
//
// The transport is the one the peers command already speaks: a record in
// the machine-wide session directory names an inbox socket, and one JSON
// line carries a message. A harness instance publishes the same pair, so it
// is reachable by anything that speaks that protocol, and a harness
// instance reaches another the same way.
package peer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/stubbedev/harness/internal/claudesession"
)

// deliveryTimeout bounds how long one inbound message may take to be
// accepted by a workspace.
const deliveryTimeout = 10 * time.Second

// Snapshot is the state this process writes to its peer record, and the
// name and directory it is listed under. It is a type alias rather than a
// second definition: the record is what a peer reads, so there is one
// shape for it.
type Snapshot = claudesession.Snapshot

// Target is where inbound peer messages land: one workspace, its sessions
// and its agent. An interactive process passes its single workspace; a
// server passes the workspace a client is viewing.
type Target interface {
	// Snapshot reports the state written to the record on every
	// heartbeat, including the name this process is addressed by.
	Snapshot() Snapshot

	// Session returns the session a message from sender joins: the one
	// being viewed, or a new one titled after the sender when nobody is
	// attached, which keeps an idle instance reachable.
	Session(ctx context.Context, sender string) (string, error)

	// Send dispatches prompt into sessionID the way a typed prompt is
	// dispatched. A message arriving mid-turn joins the run's queue.
	Send(ctx context.Context, sessionID, prompt string) error
}

// Options configures an [Inbox].
type Options struct {
	// Disabled turns the advertisement off: this process publishes no
	// record and binds no inbox, so no peer can message it, while the
	// peers command keeps working outwards.
	Disabled bool

	// SessionsDir overrides the directory holding peer records.
	SessionsDir string

	// SocketDir overrides the directory holding inbox sockets.
	SocketDir string
}

// Inbox is a live advertisement: the record peers find and the socket the
// messages they send arrive on. A nil *Inbox is a no-op, so a process that
// does not advertise never branches on it.
type Inbox struct {
	target   Target
	registry *claudesession.Registry
}

// Advertise publishes this process as a peer and serves the messages sent
// to it until ctx is done or the inbox is closed. The returned error says
// why the process is not reachable; a caller that must keep serving logs
// it and carries on.
func Advertise(ctx context.Context, target Target, opts Options) (*Inbox, error) {
	if opts.Disabled {
		return nil, errors.New("peer registration is disabled in the configuration")
	}
	if reason := claudesession.SupportReason(); reason != "" {
		return nil, errors.New(reason)
	}

	snapshot := target.Snapshot()
	registry, err := claudesession.Register(ctx, claudesession.RegisterOptions{
		Name:        snapshot.Name,
		Snapshot:    target.Snapshot,
		SessionsDir: opts.SessionsDir,
		SocketDir:   opts.SocketDir,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to publish the peer record: %w", err)
	}

	inbox := &Inbox{target: target, registry: registry}
	go func() {
		if err := registry.Accept(ctx, inbox.handle); err != nil {
			slog.Debug("Peer inbox stopped", "error", err)
		}
	}()
	return inbox, nil
}

// Name is the peer name this process is listed under.
func (i *Inbox) Name() string { return i.registry.Name() }

// SocketPath is the inbox socket this process is addressable at.
func (i *Inbox) SocketPath() string { return i.registry.SocketPath() }

// Close withdraws the advertisement and releases the inbox socket. A peer
// that finds the record gone treats this process as departed.
func (i *Inbox) Close() error {
	if i == nil {
		return nil
	}
	return i.registry.Close()
}

// NameForCWD is the peer name a process working in cwd is listed under. A
// machine usually runs several workspaces, so the directory is part of the
// name a peer addresses.
func NameForCWD(cwd string) string {
	if cwd != "" {
		return "harness-" + filepath.Base(cwd)
	}
	return "harness"
}

func (i *Inbox) handle(ctx context.Context, in claudesession.Inbound) {
	ctx, cancel := context.WithTimeout(ctx, deliveryTimeout)
	defer cancel()

	if err := i.deliver(ctx, in); err != nil {
		slog.Warn("Failed to deliver a peer message", "from", in.Name, "error", err)
	}
}

func (i *Inbox) deliver(ctx context.Context, in claudesession.Inbound) error {
	sessionID, err := i.target.Session(ctx, in.Name)
	if err != nil {
		return err
	}
	return i.target.Send(ctx, sessionID, claudesession.RenderInbound(in))
}
