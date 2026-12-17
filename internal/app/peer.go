package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"charm.land/fantasy"
	"github.com/stubbedev/harness/internal/agent/notify"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/peer"
	"github.com/stubbedev/harness/internal/pubsub"
)

// promptRunner is the part of the agent coordinator a peer message needs:
// whether a turn is running, and the same dispatch a typed prompt takes.
// agent.Coordinator satisfies it; a test supplies its own.
type promptRunner interface {
	IsBusy() bool
	Run(ctx context.Context, sessionID, prompt string, attachments ...message.Attachment) (*fantasy.AgentResult, error)
}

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
	inbox, err := peer.Advertise(ctx, newPeerTarget(ctx, app, app.AgentCoordinator), peer.Options{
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

// newPeerTarget is where messages other agent sessions send this process
// land: the session the user is viewing, and otherwise a new one. The
// runner is passed rather than read off the app so a test can drive the
// delivery without a provider. Turns a message starts run under runCtx,
// which lives as long as the app, not under the delivery that started
// them.
func newPeerTarget(runCtx context.Context, app *App, runner promptRunner) peer.Target {
	return &appPeerTarget{runCtx: runCtx, app: app, runner: runner}
}

// appPeerTarget is the peer.Target of one workspace.
type appPeerTarget struct {
	runCtx context.Context
	app    *App
	runner promptRunner
}

func (t *appPeerTarget) Snapshot() peer.Snapshot {
	status := "idle"
	if t.runner != nil && t.runner.IsBusy() {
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
	t.app.agentNotifications.Publish(pubsub.CreatedEvent, notify.PeerSessionStarted(created.ID, created.Title))
	return created.ID, nil
}

// Send starts the turn and returns once it is dispatched: the coordinator's
// Run blocks for the whole turn, which outlives the bounded delivery.
func (t *appPeerTarget) Send(_ context.Context, sessionID, prompt string) error {
	if t.runner == nil {
		return errors.New("the agent is not initialized")
	}
	go func() {
		if _, err := t.runner.Run(t.runCtx, sessionID, prompt); err != nil && !errors.Is(err, context.Canceled) {
			slog.Warn("Failed to run a peer message", "session_id", sessionID, "error", err)
		}
	}()
	return nil
}
