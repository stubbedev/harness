//go:build linux

package peer

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/claudesession"
)

// peerDirs returns the record and socket directories of a fixture: short
// ones, since a unix socket path is bounded by the platform.
func peerDirs(t *testing.T) (sessions, sockets string) {
	t.Helper()
	dir, err := os.MkdirTemp("", "peer")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "sessions"), filepath.Join(dir, "cc-socks")
}

// advertised is a live advertisement over a fake target, so a test never
// touches the machine's own peer state.
type advertised struct {
	inbox    *Inbox
	target   *fakeTarget
	sessions string
}

func advertiseFixture(t *testing.T, opts Options) advertised {
	t.Helper()
	sessions, sockets := peerDirs(t)
	opts.SessionsDir = sessions
	opts.SocketDir = sockets
	target := &fakeTarget{
		snapshot: Snapshot{Name: "harness-api", CWD: "/work/api", Status: "idle"},
		session:  "session-a",
	}
	inbox, err := Advertise(t.Context(), target, opts)
	require.NoError(t, err)
	t.Cleanup(func() { _ = inbox.Close() })
	return advertised{inbox: inbox, target: target, sessions: sessions}
}

func (a advertised) record() string {
	return filepath.Join(a.sessions, strconv.Itoa(os.Getpid())+".json")
}

func TestAdvertisePublishesTheRecordAndTheInbox(t *testing.T) {
	t.Parallel()
	f := advertiseFixture(t, Options{})

	require.Equal(t, "harness-api", f.inbox.Name(), "the name is the one the snapshot reports")
	require.FileExists(t, f.inbox.SocketPath())
	require.FileExists(t, f.record())
}

func TestAdvertisePublishesARecordAPeerCanFind(t *testing.T) {
	t.Parallel()
	f := advertiseFixture(t, Options{})

	sessions, err := claudesession.DiscoverIn(f.sessions)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.Equal(t, "harness-api", sessions[0].Name)
	require.Equal(t, f.inbox.SocketPath(), sessions[0].Socket)
	require.Equal(t, "/work/api", sessions[0].CWD)
}

func TestCloseWithdrawsTheAdvertisement(t *testing.T) {
	t.Parallel()
	f := advertiseFixture(t, Options{})
	socket := f.inbox.SocketPath()

	require.NoError(t, f.inbox.Close())
	require.NoFileExists(t, socket)
	require.NoFileExists(t, f.record())
	require.NoError(t, f.inbox.Close(), "closing twice is safe")
}

func TestAdvertisePublishesNothingWhenDisabled(t *testing.T) {
	t.Parallel()
	sessions, sockets := peerDirs(t)

	inbox, err := Advertise(t.Context(), &fakeTarget{}, Options{
		Disabled:    true,
		SessionsDir: sessions,
		SocketDir:   sockets,
	})
	require.ErrorContains(t, err, "disabled in the configuration")
	require.Nil(t, inbox)
	require.NoDirExists(t, sessions, "a disabled advertisement publishes nothing, not even a directory")
	require.NoDirExists(t, sockets, "no socket directory is created either")
}

func TestAdvertiseDeliversAMessageFromAPeer(t *testing.T) {
	t.Parallel()
	f := advertiseFixture(t, Options{})

	require.NoError(t, claudesession.Send(t.Context(), f.inbox.SocketPath(), claudesession.Message{
		From: "uds:/run/user/1000/cc-socks/4016384.sock",
		Text: "the migration landed",
	}))

	require.Eventually(t, func() bool {
		return len(f.target.delivered()) == 1
	}, deliveryTimeout, 10*time.Millisecond, "a peer message reaches the target's session")
	require.Equal(t, []string{"session-a"}, f.target.sessions())
	require.Contains(t, f.target.delivered()[0], "the migration landed")
}

// registerPeer advertises a peer in a directory of its own and serves what
// arrives on it, the way two processes on one machine would. handle runs on
// the inbox's own goroutine, so it hands what it saw to the test rather than
// asserting there: a failing assertion there would stop a goroutine the test
// does not own.
func registerPeer(
	t *testing.T,
	ctx context.Context,
	name string,
	handle func(*claudesession.Registry, claudesession.Inbound) error,
) *claudesession.Registry {
	t.Helper()
	sessions, sockets := peerDirs(t)
	registry, err := claudesession.Register(ctx, claudesession.RegisterOptions{
		Name:        name,
		SessionsDir: sessions,
		SocketDir:   sockets,
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = registry.Close() })

	go func() {
		_ = registry.Accept(ctx, func(_ context.Context, in claudesession.Inbound) {
			if handle == nil {
				return
			}
			if err := handle(registry, in); err != nil {
				slog.Debug("Failed to answer a peer message", "error", err)
			}
		})
	}()
	return registry
}

// TestPeerMessageRoundTrip pins the reply path: a sender names its own inbox
// as the address of its message, the receiver answers at that address, and the
// answer arrives framed like any other peer message. That is what makes a
// reply one call rather than a search through a listing.
func TestPeerMessageRoundTrip(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)

	type exchange struct {
		in  claudesession.Inbound
		err error
	}
	asked := make(chan claudesession.Inbound, 1)
	answers := make(chan exchange, 1)

	asker := registerPeer(t, ctx, "harness-asker", func(_ *claudesession.Registry, in claudesession.Inbound) error {
		answers <- exchange{in: in}
		return nil
	})

	replier := registerPeer(t, ctx, "harness-replier", func(own *claudesession.Registry, in claudesession.Inbound) error {
		asked <- in
		return claudesession.Send(ctx, strings.TrimPrefix(in.From, "uds:"), claudesession.Message{
			From: "uds:" + own.SocketPath(),
			Text: "got it",
		})
	})

	require.NoError(t, claudesession.Send(ctx, replier.SocketPath(), claudesession.Message{
		From: "uds:" + asker.SocketPath(),
		Text: "did the migration land?",
	}))

	select {
	case in := <-asked:
		require.Equal(t, "uds:"+asker.SocketPath(), in.From, "the sender is named by its own inbox")
		require.Contains(t, in.Text, "did the migration land?")
	case <-time.After(3 * deliveryTimeout):
		t.Fatal("the question never reached the replier")
	}

	select {
	case reply := <-answers:
		require.NoError(t, reply.err)
		require.Contains(t, reply.in.Text, "got it")
		require.Equal(t, "uds:"+replier.SocketPath(), reply.in.From,
			"the answer carries the replier's own address, so it can be answered in turn")
	case <-time.After(3 * deliveryTimeout):
		t.Fatal("the answer never came back")
	}
}
