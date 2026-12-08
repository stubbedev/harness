package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/stubbedev/harness/internal/peer"
)

// StartPeerInbox advertises this process to the other agent sessions on
// the machine, so they can message it, and serves the messages they send
// into this workspace. It runs for the life of the app: a process that
// never chats is still addressable, and a message to an idle one starts a
// session and is answered like a typed prompt.
//
// A configuration that turns the advertisement off, or a platform whose
// process identity a peer cannot validate, leaves the feature off and is
// logged; nothing else depends on it.
func (app *App) StartPeerInbox(ctx context.Context) {
	if app.peerInbox != nil {
		return
	}
	inbox, err := peer.Advertise(ctx, &appPeerTarget{app: app}, peer.Options{
		Disabled: app.config.Config().Options.DisablePeerRegistration,
	})
	if err != nil {
		slog.Info("Not advertising this process to agent sessions", "reason", err)
		return
	}
	slog.Info("Advertising this process to agent sessions", "name", inbox.Name(), "socket", inbox.SocketPath())
	app.peerInbox = inbox
}

// stopPeerInbox withdraws the advertisement, so a peer sees this process
// leave instead of delivering into a workspace that is closing.
func (app *App) stopPeerInbox() {
	if app.peerInbox == nil {
		return
	}
	if err := app.peerInbox.Close(); err != nil {
		slog.Debug("Failed to withdraw the peer record", "error", err)
	}
	app.peerInbox = nil
}

// appPeerTarget is where messages other agent sessions send this process
// land: the session the user is viewing, and otherwise a new one.
type appPeerTarget struct {
	app *App
}

func (t *appPeerTarget) Snapshot() peer.Snapshot {
	status := "idle"
	if t.app.AgentCoordinator != nil && t.app.AgentCoordinator.IsBusy() {
		status = "busy"
	}
	cwd := t.app.config.WorkingDir()
	return peer.Snapshot{
		Name:    peer.NameForCWD(cwd),
		CWD:     cwd,
		Session: t.app.CurrentSession(),
		Status:  status,
	}
}

func (t *appPeerTarget) Session(ctx context.Context, sender string) (string, error) {
	if sessionID := t.app.CurrentSession(); sessionID != "" {
		return sessionID, nil
	}
	created, err := t.app.Sessions.Create(ctx, "Peer: "+sender)
	if err != nil {
		return "", fmt.Errorf("failed to create a session for a message from %s: %w", sender, err)
	}
	return created.ID, nil
}

func (t *appPeerTarget) Send(ctx context.Context, sessionID, prompt string) error {
	coordinator := t.app.AgentCoordinator
	if coordinator == nil {
		return errors.New("the agent is not initialized")
	}
	_, err := coordinator.Run(ctx, sessionID, prompt)
	return err
}
