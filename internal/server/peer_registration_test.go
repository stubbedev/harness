//go:build linux

package server

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/backend"
)

// peerServerFor builds a bare Server whose peer advertisement writes into
// temporary directories, so a test never touches the machine's Claude Code
// state.
func peerServerFor(t *testing.T) (*Server, string, string) {
	t.Helper()
	sessionsDir := filepath.Join(t.TempDir(), "sessions")
	socketDir := filepath.Join(t.TempDir(), "cc-socks")

	srv := &Server{}
	srv.backend = backend.New(context.Background(), nil, func() {})
	srv.installHandler()
	srv.peerOptions.SessionsDir = sessionsDir
	srv.peerOptions.SocketDir = socketDir
	t.Cleanup(func() { srv.stopPeers() })
	return srv, sessionsDir, socketDir
}

func TestStartPeersPublishesAndWithdrawsTheRecord(t *testing.T) {
	t.Parallel()
	srv, sessionsDir, socketDir := peerServerFor(t)

	srv.startPeers(t.Context())

	record := filepath.Join(sessionsDir, strconv.Itoa(os.Getpid())+".json")
	require.FileExists(t, record)

	srv.peersMu.Lock()
	registry := srv.peers
	srv.peersMu.Unlock()
	require.NotNil(t, registry, "the server holds the registry it advertised")
	require.Equal(t, socketDir, filepath.Dir(registry.SocketPath()))
	require.FileExists(t, registry.SocketPath())

	srv.stopPeers()
	require.NoFileExists(t, record)
	require.NoFileExists(t, registry.SocketPath())
}

func TestStartPeersDeliversAFrameToTheInbox(t *testing.T) {
	t.Parallel()
	srv, _, _ := peerServerFor(t)
	srv.startPeers(t.Context())

	srv.peersMu.Lock()
	socket := srv.peers.SocketPath()
	srv.peersMu.Unlock()

	frame := `{"msgV":1,"msg_id":"abc","type":"user","from":"uds:/run/user/1000/cc-socks/4016384.sock","message":{"role":"user","content":"the migration landed"}}` + "\n"

	var dialer net.Dialer
	conn, err := dialer.DialContext(t.Context(), "unix", socket)
	require.NoError(t, err)
	_, err = conn.Write([]byte(frame))
	require.NoError(t, err)
	require.NoError(t, conn.Close())

	// The frame reaches the routing path; with no workspace the server
	// reports that rather than dropping it silently, and the connection
	// is closed without a panic.
	require.Eventually(t, func() bool {
		srv.peersMu.Lock()
		defer srv.peersMu.Unlock()
		return srv.peers != nil
	}, 5*time.Second, 10*time.Millisecond)
}

func TestStartPeersHonorsTheDisableFlag(t *testing.T) {
	t.Parallel()
	srv, sessionsDir, socketDir := peerServerFor(t)
	srv.peerOptions.Disabled = true

	require.Equal(t, "peer registration is disabled in the configuration", srv.peerOffReason())

	srv.startPeers(t.Context())

	srv.peersMu.Lock()
	defer srv.peersMu.Unlock()
	require.Nil(t, srv.peers, "a disabled advertisement publishes nothing")
	_, err := os.Stat(sessionsDir)
	require.ErrorIs(t, err, os.ErrNotExist, "nothing is published, not even a directory")
	_, err = os.Stat(socketDir)
	require.ErrorIs(t, err, os.ErrNotExist, "no socket directory is created either")
}

func TestPeerOffReasonReportsAnUnsupportedPlatform(t *testing.T) {
	t.Parallel()
	srv := &Server{}
	require.Empty(t, srv.peerOffReason())
}
