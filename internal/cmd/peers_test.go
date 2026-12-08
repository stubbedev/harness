//go:build !windows

package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/claudesession"
)

// maxSocketPath is the shortest sun_path a platform this binds sockets on
// allows, terminator included: 104 bytes on macOS, 108 on Linux.
const maxSocketPath = 104

// shortTempDir returns a directory short enough to hold a unix socket on
// every platform: the sun_path a socket binds is 104 bytes on macOS, and
// t.TempDir embeds the test name, which alone can leave no room for it.
func shortTempDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "peers")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

func claudeSessions(t *testing.T) (sessionsDir string, socket string) {
	t.Helper()
	configDir := shortTempDir(t)
	t.Setenv(configDirEnvForTest, configDir)

	sessionsDir = filepath.Join(configDir, "sessions")
	require.NoError(t, os.MkdirAll(sessionsDir, 0o755))
	socket = filepath.Join(configDir, "inbox.sock")
	return sessionsDir, socket
}

// configDirEnvForTest is Claude Code's own configuration directory
// variable; the package under test reads it unchanged.
const configDirEnvForTest = "CLAUDE_CONFIG_DIR"

func writeClaudeSession(t *testing.T, sessionsDir, socket, name string) {
	t.Helper()
	rec := map[string]any{
		"pid":                 os.Getpid(),
		"sessionId":           "11111111-2222-3333-4444-555555555555",
		"name":                name,
		"cwd":                 "/work/api",
		"status":              "idle",
		"messagingSocketPath": socket,
	}
	raw, err := json.Marshal(rec)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(sessionsDir, "1234.json"), raw, 0o644))
}

func touchSocket(t *testing.T, socket string) {
	t.Helper()
	require.NoError(t, os.WriteFile(socket, nil, 0o600))
}

func listenInbox(t *testing.T, socket string) net.Listener {
	t.Helper()
	// 104 bytes is the shortest sun_path a platform this binds on allows,
	// terminator included. A longer path fails as "invalid argument", which
	// names neither the reason nor the limit.
	require.LessOrEqual(t, len(socket), maxSocketPath,
		"the socket path %s is %d bytes, over the %d a unix socket allows", socket, len(socket), maxSocketPath)
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

func TestPeersListJSON(t *testing.T) {
	sessionsDir, socket := claudeSessions(t)
	writeClaudeSession(t, sessionsDir, socket, "api-worker")
	touchSocket(t, socket)

	var out bytes.Buffer
	peersListCmd.SetOut(&out)
	peersListCmd.SetErr(&out)
	peersListCmd.SetContext(t.Context())
	require.NoError(t, peersListCmd.Flags().Set("json", "true"))
	t.Cleanup(func() { _ = peersListCmd.Flags().Set("json", "false") })

	require.NoError(t, peersListCmd.RunE(peersListCmd, nil))

	var got []claudesession.Session
	require.NoError(t, json.Unmarshal(out.Bytes(), &got))
	require.Len(t, got, 1)
	require.Equal(t, "api-worker", got[0].Name)
	require.Equal(t, socket, got[0].Socket)
}

func TestPeersListWithoutSessions(t *testing.T) {
	claudeSessions(t)

	var out bytes.Buffer
	peersListCmd.SetOut(&out)
	peersListCmd.SetErr(&out)
	peersListCmd.SetContext(t.Context())

	require.NoError(t, peersListCmd.RunE(peersListCmd, nil))
	require.Equal(t, "No live agent sessions found on this machine.\n", out.String())
}

func TestPeersSendDeliversToTheNamedSession(t *testing.T) {
	sessionsDir, socket := claudeSessions(t)
	writeClaudeSession(t, sessionsDir, socket, "api-worker")
	ln := listenInbox(t, socket)

	received := make(chan []byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		raw, err := io.ReadAll(conn)
		if err != nil {
			return
		}
		received <- raw
	}()

	var out bytes.Buffer
	peersSendCmd.SetOut(&out)
	peersSendCmd.SetErr(&out)
	peersSendCmd.SetContext(t.Context())

	require.NoError(t, peersSendCmd.RunE(peersSendCmd, []string{"api-worker", "migration", "finished"}))

	select {
	case raw := <-received:
		var f struct {
			Type      string `json:"type"`
			From      string `json:"from"`
			SessionID string `json:"session_id"`
			Message   struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		require.NoError(t, json.Unmarshal(bytes.TrimSpace(raw), &f))
		require.Equal(t, "user", f.Type)
		require.Equal(t, "harness", f.From)
		require.Equal(t, "11111111-2222-3333-4444-555555555555", f.SessionID)
		require.Equal(t, "migration finished", f.Message.Content)
	case <-time.After(10 * time.Second):
		t.Fatal("the session never received a message")
	}

	require.Equal(t, "Delivered to api-worker (/work/api)\n", out.String())
}

func TestPeersSendUnknownSessionFails(t *testing.T) {
	claudeSessions(t)

	var out bytes.Buffer
	peersSendCmd.SetOut(&out)
	peersSendCmd.SetErr(&out)
	peersSendCmd.SetContext(t.Context())

	err := peersSendCmd.RunE(peersSendCmd, []string{"nope", "hi"})
	require.ErrorContains(t, err, `no live agent session matches "nope"`)
}

func TestPeersSendSelfNeedsTheEnvironmentSocket(t *testing.T) {
	t.Setenv(claudesession.SelfSocketEnv, "")

	var out bytes.Buffer
	peersSendCmd.SetOut(&out)
	peersSendCmd.SetErr(&out)
	peersSendCmd.SetContext(t.Context())
	require.NoError(t, peersSendCmd.Flags().Set("self", "true"))
	t.Cleanup(func() { _ = peersSendCmd.Flags().Set("self", "false") })

	err := peersSendCmd.RunE(peersSendCmd, []string{"ignored", "hi"})
	require.ErrorContains(t, err, "only a Claude Code session sets")
}

func TestPeersSendSelfDeliversToTheExportingSession(t *testing.T) {
	socket := filepath.Join(shortTempDir(t), "self.sock")
	ln := listenInbox(t, socket)
	t.Setenv(claudesession.SelfSocketEnv, socket)

	received := make(chan []byte, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		raw, _ := io.ReadAll(conn)
		received <- raw
	}()

	var out bytes.Buffer
	peersSendCmd.SetOut(&out)
	peersSendCmd.SetErr(&out)
	peersSendCmd.SetContext(t.Context())
	require.NoError(t, peersSendCmd.Flags().Set("self", "true"))
	t.Cleanup(func() { _ = peersSendCmd.Flags().Set("self", "false") })

	require.NoError(t, peersSendCmd.RunE(peersSendCmd, []string{"own", "reply text"}))

	select {
	case raw := <-received:
		require.Contains(t, string(raw), "reply text")
	case <-time.After(10 * time.Second):
		t.Fatal("the session never received a message")
	}
	require.Equal(t, "Delivered to self ("+socket+")\n", out.String())
}
