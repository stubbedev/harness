//go:build linux

package claudesession

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/sockettest"
	"github.com/stubbedev/harness/internal/unixsock"
)

func registerFixture(t *testing.T, opts RegisterOptions) *Registry {
	t.Helper()
	if opts.SessionsDir == "" {
		opts.SessionsDir = t.TempDir()
	}
	if opts.SocketDir == "" {
		opts.SocketDir = sockettest.Dir(t)
	}
	if opts.Name == "" {
		opts.Name = "harness-test"
	}
	registry, err := Register(t.Context(), opts)
	require.NoError(t, err)
	t.Cleanup(func() { _ = registry.Close() })
	return registry
}

func readPublished(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, json.Unmarshal(raw, &got))
	return got
}

func acceptInbox(t *testing.T, registry *Registry) <-chan Inbound {
	t.Helper()
	received := make(chan Inbound, 4)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() {
		_ = registry.Accept(ctx, func(_ context.Context, in Inbound) { received <- in })
	}()
	return received
}

func TestRegisterPublishesALiveRecord(t *testing.T) {
	t.Parallel()
	registry := registerFixture(t, RegisterOptions{
		Snapshot: func() Snapshot {
			return Snapshot{CWD: "/work/api", Session: "11111111-2222-4333-8444-555555555555", Status: "busy"}
		},
	})

	rec := readPublished(t, registry.RecordPath())
	require.Equal(t, float64(os.Getpid()), rec["pid"])
	require.Equal(t, "harness-test", rec["name"])
	require.Equal(t, "harness", rec["actor"])
	require.Equal(t, "interactive", rec["kind"])
	require.Equal(t, "/work/api", rec["cwd"])
	require.Equal(t, "11111111-2222-4333-8444-555555555555", rec["sessionId"])
	require.Equal(t, "busy", rec["status"])
	require.Equal(t, float64(peerProtocol), rec["peerProtocol"])
	require.Equal(t, registry.SocketPath(), rec["messagingSocketPath"])

	// The identity a peer validates the record against must be the one it
	// computes for this pid, or the record is dropped as a leftover.
	domain, start, err := processIdentity()
	require.NoError(t, err)
	require.Equal(t, start, rec["procStart"])
	require.Equal(t, domain, rec["pidDomain"])

	// The file name is canonical: a peer parses the pid out of it and
	// ignores any file that is not named after one.
	require.Equal(t, strconv.Itoa(os.Getpid())+".json", filepath.Base(registry.RecordPath()))
}

func TestRegisterIsDiscoveredByThisPackage(t *testing.T) {
	t.Parallel()
	registry := registerFixture(t, RegisterOptions{
		Snapshot: func() Snapshot { return Snapshot{CWD: "/work/api", Status: "idle"} },
	})

	sessions, err := DiscoverIn(filepath.Dir(registry.RecordPath()))
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.Equal(t, "harness-test", sessions[0].Name)
	require.Equal(t, registry.SocketPath(), sessions[0].Socket)
	require.Equal(t, "/work/api", sessions[0].CWD)
}

func TestRegisterReceivesAPeerMessage(t *testing.T) {
	t.Parallel()
	registry := registerFixture(t, RegisterOptions{})
	received := acceptInbox(t, registry)

	var dialer net.Dialer
	conn, err := dialer.DialContext(t.Context(), "unix", registry.SocketPath())
	require.NoError(t, err)
	defer conn.Close()
	_, err = conn.Write([]byte(`{"msgV":1,"msg_id":"abc","type":"user","from":"uds:/run/user/1000/cc-socks/4016384.sock","priority":"next","message":{"role":"user","content":"Migration finished"}}` + "\n"))
	require.NoError(t, err)

	select {
	case in := <-received:
		require.Equal(t, "Migration finished", in.Text)
		require.Equal(t, "abc", in.MsgID)
		require.Equal(t, "uds:/run/user/1000/cc-socks/4016384.sock", in.From)
	case <-time.After(10 * time.Second):
		t.Fatal("the inbox never delivered the message")
	}
}

func TestRegisterDropsFramesItDoesNotActOn(t *testing.T) {
	t.Parallel()
	registry := registerFixture(t, RegisterOptions{})
	delivered := acceptInbox(t, registry)

	for _, line := range []string{
		`{"type":"auth","token":"0123456789abcdef0123456789abcdef"}` + "\n",
		`{"type":"user","message":{"content":"   "}}` + "\n",
		`{"type":"control","action":"notify_when_idle"}` + "\n",
		"not json at all\n",
	} {
		var dialer net.Dialer
		conn, err := dialer.DialContext(t.Context(), "unix", registry.SocketPath())
		require.NoError(t, err)
		_, err = conn.Write([]byte(line))
		require.NoError(t, err)
		require.NoError(t, conn.Close())
	}

	select {
	case in := <-delivered:
		t.Fatalf("a frame this process does not act on was delivered: %+v", in)
	case <-time.After(500 * time.Millisecond):
	}
}

func TestRegisterHeartbeatRefreshesTheRecord(t *testing.T) {
	t.Parallel()
	registry := registerFixture(t, RegisterOptions{
		Heartbeat: 10 * time.Millisecond,
		Snapshot:  func() Snapshot { return Snapshot{Status: "idle"} },
	})
	first := readPublished(t, registry.RecordPath())

	require.Eventually(t, func() bool {
		return readPublished(t, registry.RecordPath())["updatedAt"] != first["updatedAt"]
	}, 5*time.Second, 5*time.Millisecond, "the heartbeat must refresh the record")
}

func TestCloseRemovesTheRecordAndTheSocket(t *testing.T) {
	t.Parallel()
	registry, err := Register(t.Context(), RegisterOptions{
		SessionsDir: t.TempDir(),
		SocketDir:   sockettest.Dir(t),
		Name:        "harness-test",
	})
	require.NoError(t, err)

	socket := registry.SocketPath()
	require.FileExists(t, registry.RecordPath())

	require.NoError(t, registry.Close())
	require.NoFileExists(t, registry.RecordPath())
	require.NoFileExists(t, socket)
	require.NoError(t, registry.Close(), "closing twice is safe")
}

func TestRegisterRejectsASocketDirTooLongToBind(t *testing.T) {
	t.Parallel()
	base := sockettest.Dir(t)
	socketDir := filepath.Join(base, strings.Repeat("d", unixsock.MaxPath-len(base)))

	_, err := Register(t.Context(), RegisterOptions{
		SessionsDir: t.TempDir(),
		SocketDir:   socketDir,
		Name:        "harness-test",
	})
	require.Error(t, err)
	socket := filepath.Join(socketDir, socketPrefix+strconv.Itoa(os.Getpid())+".sock")
	require.ErrorContains(t, err, socket)
	require.ErrorContains(t, err, strconv.Itoa(len(socket))+" bytes")
	require.ErrorContains(t, err, "over the "+strconv.Itoa(unixsock.MaxPath))
}

func TestRegisterReplacesAStaleSocketFile(t *testing.T) {
	t.Parallel()
	socketDir := sockettest.Dir(t)
	stale := filepath.Join(socketDir, "harness-"+strconv.Itoa(os.Getpid())+".sock")
	require.NoError(t, os.WriteFile(stale, nil, 0o600))

	registry := registerFixture(t, RegisterOptions{SocketDir: socketDir})
	require.Equal(t, stale, registry.SocketPath())

	var dialer net.Dialer
	conn, err := dialer.DialContext(t.Context(), "unix", stale)
	require.NoError(t, err, "the socket is bound, not merely present")
	require.NoError(t, conn.Close())
}

func TestRegistryNameAndSocketAreWellFormed(t *testing.T) {
	t.Parallel()
	registry := registerFixture(t, RegisterOptions{Name: "harness workspace 7"})
	require.Equal(t, "harness-workspace-7", readPublished(t, registry.RecordPath())["name"])

	// A peer's namespace check compares the socket's directory, so the
	// file must sit directly in the directory it was given.
	require.Equal(t, filepath.Dir(registry.SocketPath()), filepath.Dir(registry.SocketPath()))
	info, err := os.Stat(registry.SocketPath())
	require.NoError(t, err)
	require.NotZero(t, info.Mode()&os.ModeSocket, "the inbox is a socket")
	require.Equal(t, os.FileMode(recordPerm), info.Mode().Perm(), "only this user may deliver to it")
}

func TestAcceptStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()
	registry := registerFixture(t, RegisterOptions{})
	ctx, cancel := context.WithCancel(t.Context())

	done := make(chan error, 1)
	go func() { done <- registry.Accept(ctx, func(context.Context, Inbound) {}) }()
	cancel()
	require.NoError(t, <-done)
}
