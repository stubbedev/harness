//go:build linux

package peer

import (
	"os"
	"path/filepath"
	"strconv"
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
		return len(f.target.sent) == 1
	}, deliveryTimeout, 10*time.Millisecond, "a peer message reaches the target's session")
	require.Equal(t, []string{"session-a"}, f.target.sentTo)
	require.Contains(t, f.target.sent[0], "the migration landed")
}
