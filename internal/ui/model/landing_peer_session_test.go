package model

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/agent/notify"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/pubsub"
	"github.com/stubbedev/harness/internal/session"
)

// sessionLister is a workspace that lists a fixed set of sessions, for the
// landing list's refresh path.
type sessionLister struct {
	*testWorkspace
	sessions []session.Session
	listed   int
}

func (w *sessionLister) ListSessions(context.Context) ([]session.Session, error) {
	w.listed++
	return w.sessions, nil
}

func newSessionListerUI(sessions ...session.Session) (*UI, *sessionLister) {
	u := newSelectionTestUI()
	u.state = uiLanding
	lister := &sessionLister{testWorkspace: &testWorkspace{cfg: &config.Config{}}, sessions: sessions}
	u.com.Workspace = lister
	return u, lister
}

// reloadFrom runs the command the handler queued first, which is the landing
// list's reload, and returns the list it fetched.
func reloadFrom(t *testing.T, u *UI, msg pubsub.Event[session.Session]) []session.Session {
	t.Helper()
	cmds := u.handleSessionMsg(msg)
	require.NotEmpty(t, cmds, "the session event asks the landing list to reload")

	reload, ok := cmds[0]().(recentSessionsMsg)
	require.True(t, ok, "the first thing queued is the reload")
	require.NoError(t, reload.err)
	return reload.sessions
}

// TestLandingRecentRefreshesOnASessionCreatedElsewhere pins that a session
// started by something other than the user - an inbound peer message, which
// creates one titled after its sender - is fetched for the landing screen
// without a restart.
func TestLandingRecentRefreshesOnASessionCreatedElsewhere(t *testing.T) {
	t.Parallel()
	created := session.Session{ID: "peer-session", Title: "Peer: api-worker"}
	u, lister := newSessionListerUI(created)

	sessions := reloadFrom(t, u, pubsub.Event[session.Session]{Type: pubsub.CreatedEvent, Payload: created})
	require.Equal(t, 1, lister.listed)
	require.Equal(t, []session.Session{created}, sessions)

	_, _ = u.Update(recentSessionsMsg{sessions: sessions})
	selected, ok := u.landingRecent.Selected()
	require.True(t, ok)
	require.Equal(t, "peer-session", selected.ID)
}

// TestLandingRecentRefreshesOnASessionDeletedElsewhere is the same path for
// a session that went away.
func TestLandingRecentRefreshesOnASessionDeletedElsewhere(t *testing.T) {
	t.Parallel()
	u, _ := newSessionListerUI()

	sessions := reloadFrom(t, u, pubsub.Event[session.Session]{
		Type:    pubsub.DeletedEvent,
		Payload: session.Session{ID: "gone"},
	})

	require.Empty(t, sessions)
	_, _ = u.Update(recentSessionsMsg{sessions: sessions})
	require.Zero(t, u.landingRecent.Len())
}

// TestLandingRecentIgnoresAnUpdateEvent keeps the reload off the traffic that
// already has a handler: a session's generated title arrives as an update,
// and refetching the list for it would query per token.
func TestLandingRecentIgnoresAnUpdateEvent(t *testing.T) {
	t.Parallel()
	u, lister := newSessionListerUI()

	cmds := u.handleSessionMsg(pubsub.Event[session.Session]{
		Type:    pubsub.UpdatedEvent,
		Payload: session.Session{ID: "s1", Title: "A new title"},
	})

	require.Empty(t, cmds, "an update queues nothing for the landing list")
	require.Zero(t, lister.listed)
}

// openRequestedBy runs the command a peer-session notification queues and
// feeds its message back, returning the session load it requested.
func openRequestedBy(u *UI, sessionID string) string {
	cmd := u.handleAgentNotification(notify.PeerSessionStarted(sessionID, "Peer: api-worker"))
	if cmd == nil {
		return ""
	}
	u.handleSessionMsg(cmd())
	return u.sessionLoadRequested
}

func TestLandingOpensASessionAPeerMessageStarted(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		prepare func(*UI)
		want    string
	}{
		{name: "landing screen", prepare: func(*UI) {}, want: "peer-session"},
		{name: "a session is open", prepare: func(u *UI) { u.state = uiChat }},
		{name: "a session is loading", prepare: func(u *UI) { u.sessionLoadRequested = "mine" }, want: "mine"},
		{name: "the user's new session is being created", prepare: func(u *UI) {
			u.newSessionStarts = []sessionStart{promptStart{content: "hi"}}
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			u, _ := newSessionListerUI()
			tt.prepare(u)
			require.Equal(t, tt.want, openRequestedBy(u, "peer-session"))
		})
	}
}
