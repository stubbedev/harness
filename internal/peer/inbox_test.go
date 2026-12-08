package peer

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/claudesession"
)

// fakeTarget records what an inbound message produced without needing a
// workspace or an agent. Delivery happens on the inbox's own goroutine, so
// every field is read and written under the lock and the accessors hand back
// copies.
type fakeTarget struct {
	mu         sync.Mutex
	snapshot   Snapshot
	session    string
	sessionErr error
	sendErr    error
	askedFor   []string
	sentTo     []string
	sent       []string
}

func (f *fakeTarget) Snapshot() Snapshot { return f.snapshot }

func (f *fakeTarget) Session(_ context.Context, sender string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sessionErr != nil {
		return "", f.sessionErr
	}
	f.askedFor = append(f.askedFor, sender)
	return f.session, nil
}

func (f *fakeTarget) Send(_ context.Context, sessionID, prompt string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return f.sendErr
	}
	f.sentTo = append(f.sentTo, sessionID)
	f.sent = append(f.sent, prompt)
	return nil
}

// delivered is a copy of the prompts the target was sent, in order.
func (f *fakeTarget) delivered() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sent)
}

// sessions is a copy of the sessions the deliveries landed in.
func (f *fakeTarget) sessions() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.sentTo)
}

// senders is a copy of the senders a session was resolved for.
func (f *fakeTarget) senders() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.askedFor)
}

func inboundFixture() claudesession.Inbound {
	return claudesession.Inbound{
		From:  "uds:/run/user/1000/cc-socks/4016384.sock",
		Name:  "api-worker",
		Text:  "The schema migration finished.",
		MsgID: "11111111-1111-4111-8111-111111111111",
	}
}

func TestInboxDeliversIntoTheSessionTheTargetNames(t *testing.T) {
	t.Parallel()
	target := &fakeTarget{session: "session-a"}
	inbox := &Inbox{target: target}

	inbox.handle(t.Context(), inboundFixture())

	require.Equal(t, []string{"api-worker"}, target.senders(), "a session is resolved for the sender")
	require.Equal(t, []string{"session-a"}, target.sessions())
	delivered := target.delivered()
	require.Len(t, delivered, 1)
	require.Contains(t, delivered[0], `<cross-session-message from-name="api-worker"`)
	require.Contains(t, delivered[0], "The schema migration finished.")
	require.Contains(t, delivered[0], "harness peers send")
}

func TestInboxSendsNothingWhenNoSessionCanBeResolved(t *testing.T) {
	t.Parallel()
	target := &fakeTarget{sessionErr: errors.New("no session service")}
	inbox := &Inbox{target: target}

	inbox.handle(t.Context(), inboundFixture())

	require.Empty(t, target.sessions(), "a message with nowhere to land is not dispatched")
}

func TestInboxSendsNothingWhenTheDispatchFails(t *testing.T) {
	t.Parallel()
	target := &fakeTarget{session: "session-a", sendErr: errors.New("workspace closing")}
	inbox := &Inbox{target: target}

	inbox.handle(t.Context(), inboundFixture())

	require.Empty(t, target.delivered(), "a failed dispatch is reported, never retried into another session")
}

func TestNameForCWD(t *testing.T) {
	t.Parallel()
	require.Equal(t, "harness-api", NameForCWD("/home/you/git/api"))
	require.Equal(t, "harness", NameForCWD(""), "a process with no workspace is still addressable")
}
