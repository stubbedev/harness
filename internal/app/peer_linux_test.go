//go:build linux

package app

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"charm.land/fantasy"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/agent/notify"
	"github.com/stubbedev/harness/internal/claudesession"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/db"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/peer"
	"github.com/stubbedev/harness/internal/pubsub"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/sockettest"
)

// peerApp is one running instance in a two-instance test: a workspace with
// real sessions, a scripted prompt runner in place of the agent, and its own
// advertisement.
type peerApp struct {
	app   *App
	run   *fakePromptRunner
	inbox *peer.Inbox
	name  string
}

func (p *peerApp) socket() string { return p.inbox.SocketPath() }

// fakePromptRunner stands in for the agent coordinator: it records what it
// was asked to run, and reports itself busy on demand. Queueing a prompt that
// arrives mid-turn is the coordinator's own behaviour, covered by
// TestRun_QueuedPromptsJoinIntoSingleUserMessage in internal/agent; what is
// covered here is that the delivery reaches it at all, in the right session.
type fakePromptRunner struct {
	mu   sync.Mutex
	busy bool
	runs []promptRun
	err  error
}

type promptRun struct {
	sessionID string
	prompt    string
}

func (f *fakePromptRunner) IsBusy() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.busy
}

func (f *fakePromptRunner) setBusy(busy bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.busy = busy
}

func (f *fakePromptRunner) Run(_ context.Context, sessionID, prompt string, _ ...message.Attachment) (*fantasy.AgentResult, error) {
	f.mu.Lock()
	f.runs = append(f.runs, promptRun{sessionID: sessionID, prompt: prompt})
	err := f.err
	f.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return &fantasy.AgentResult{}, nil
}

func (f *fakePromptRunner) prompts() []promptRun {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.runs)
}

// newPeerApp starts one instance: its own database, workspace directory,
// record directory and inbox socket, all short enough for a unix socket.
func newPeerApp(t *testing.T, ctx context.Context, dir, name string) *peerApp {
	t.Helper()

	dataDir := filepath.Join(dir, name, "data")
	require.NoError(t, os.MkdirAll(dataDir, 0o755))
	conn, err := db.Connect(ctx, dataDir)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, db.Release(dataDir))
		db.ResetPool()
	})

	workDir := filepath.Join(dir, name, "work")
	require.NoError(t, os.MkdirAll(workDir, 0o755))

	a := &App{
		Sessions:           session.NewService(db.New(conn), conn),
		config:             config.NewTestStoreWithWorkingDir(&config.Config{}, workDir),
		agentNotifications: pubsub.NewBroker[notify.Notification](),
	}
	runner := &fakePromptRunner{}
	// Each instance keeps its own record and socket directories: a peer's
	// record is keyed by process id, and two instances of one test binary
	// share it. Real instances have a pid each, which is what makes the two
	// addressable separately.
	inbox, err := peer.Advertise(ctx, newPeerTarget(ctx, a, runner), peer.Options{
		SessionsDir: filepath.Join(dir, name, "sessions"),
		SocketDir:   filepath.Join(dir, name, "sockets"),
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = inbox.Close() })

	return &peerApp{app: a, run: runner, inbox: inbox, name: name}
}

// twoInstances starts a sender and a receiver in the same workspace root but
// separate record directories, the way two shells on one machine would.
func twoInstances(t *testing.T) (*peerApp, *peerApp) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	dir := sockettest.Dir(t)
	return newPeerApp(t, ctx, dir, "asker"), newPeerApp(t, ctx, dir, "replier")
}

// deliver is one message from one instance to another, over the same socket a
// peer writes to, and waits for it to be dispatched.
func deliver(t *testing.T, from, to *peerApp, text string) claudesession.Inbound {
	t.Helper()
	require.NoError(t, claudesession.Send(t.Context(), to.socket(), claudesession.Message{
		From: "uds:" + from.socket(),
		Text: text,
	}))
	require.Eventually(t, func() bool {
		return len(to.run.prompts()) > 0
	}, 10*time.Second, 10*time.Millisecond, "the message reached the instance's agent")
	return claudesession.Inbound{From: "uds:" + from.socket(), Name: from.inbox.Name(), Text: text}
}

// TestPeerDeliveryStartsASessionOnAnIdleInstance is the acceptance case: an
// instance nobody is looking at is messaged, and it answers in a session it
// started for the sender rather than dropping the message.
func TestPeerDeliveryStartsASessionOnAnIdleInstance(t *testing.T) {
	asker, replier := twoInstances(t)

	deliver(t, asker, replier, "did the migration land?")

	runs := replier.run.prompts()
	require.Len(t, runs, 1)
	require.Contains(t, runs[0].prompt, "did the migration land?")
	// Two instances of one test binary share a process id, and a peer record
	// is keyed by one, so neither can resolve the other's name here. What the
	// frame carries either way is the address to answer at, which is what the
	// reply path needs (name resolution from the machine-wide record
	// directory is covered by TestMatch in internal/claudesession).
	require.Contains(t, runs[0].prompt, `from-name="uds:`+asker.socket()+`"`,
		"the prompt names the sender by the address it can be answered at")
	require.Contains(t, runs[0].prompt, "uds:"+asker.socket(),
		"and tells the agent how to reply")

	created, err := replier.app.Sessions.Get(t.Context(), runs[0].sessionID)
	require.NoError(t, err)
	require.Contains(t, created.Title, "Peer: ", "the session is titled after the sender")
}

// TestPeerDeliveryJoinsTheSessionBeingViewed pins that a message lands in the
// session the user is working in rather than starting another.
func TestPeerDeliveryJoinsTheSessionBeingViewed(t *testing.T) {
	asker, replier := twoInstances(t)

	viewing, err := replier.app.Sessions.Create(t.Context(), "the session I am working in")
	require.NoError(t, err)
	replier.app.ReportCurrentSession(viewing.ID)

	deliver(t, asker, replier, "the migration landed")

	runs := replier.run.prompts()
	require.Len(t, runs, 1)
	require.Equal(t, viewing.ID, runs[0].sessionID)

	sessions, err := replier.app.Sessions.List(t.Context())
	require.NoError(t, err)
	require.Len(t, sessions, 1, "no second session was created")
}

// TestPeerDeliveryWhileBusyStillDispatches pins the mid-turn case at this
// layer: the instance reports itself busy and the message is still handed to
// the agent, which queues it behind the turn in progress.
func TestPeerDeliveryWhileBusyStillDispatches(t *testing.T) {
	asker, replier := twoInstances(t)
	replier.run.setBusy(true)

	deliver(t, asker, replier, "are you still on the migration?")

	require.Equal(t, "busy", replierSnapshotStatus(t, replier),
		"the record says the instance is mid-turn")
	require.Len(t, replier.run.prompts(), 1, "the message is delivered to the running agent, not dropped")
}

// replierSnapshotStatus reads the status the target publishes.
func replierSnapshotStatus(t *testing.T, p *peerApp) string {
	t.Helper()
	return newPeerTarget(t.Context(), p.app, p.run).Snapshot().Status
}

// TestPeerAnswerComesBack is the round trip a two-instance conversation needs:
// the message names the sender's inbox, so an answer addressed to it arrives
// at the instance that asked.
func TestPeerAnswerComesBack(t *testing.T) {
	asker, replier := twoInstances(t)

	deliver(t, asker, replier, "did the migration land?")
	question := replier.run.prompts()[0]
	require.Contains(t, question.prompt, "uds:"+asker.socket())

	// The replier answers at the address its prompt carried, which is what
	// the prompt tells it to do.
	require.NoError(t, claudesession.Send(t.Context(), asker.socket(), claudesession.Message{
		From: "uds:" + replier.socket(),
		Text: "it landed",
	}))
	require.Eventually(t, func() bool {
		return len(asker.run.prompts()) == 1
	}, 10*time.Second, 10*time.Millisecond, "the answer reached the instance that asked")

	answer := asker.run.prompts()[0]
	require.Contains(t, answer.prompt, "it landed")
	require.Contains(t, answer.prompt, `from-name="uds:`+replier.socket()+`"`,
		"the answer names the instance that sent it")
}
