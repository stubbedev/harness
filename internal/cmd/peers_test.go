//go:build !windows

package cmd

import (
	"bytes"
	"encoding/json"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/claudesession"
	"github.com/stubbedev/harness/internal/claudesession/claudesessiontest"
	"github.com/stubbedev/harness/internal/sockettest"
)

func claudeSessions(t *testing.T) (sessionsDir string, socket string) {
	t.Helper()
	configDir := claudesessiontest.Isolate(t)

	sessionsDir = filepath.Join(configDir, "sessions")
	require.NoError(t, os.MkdirAll(sessionsDir, 0o755))
	socket = filepath.Join(configDir, "inbox.sock")
	return sessionsDir, socket
}

// writeClaudeSession publishes a record the way another agent does: the
// same fields, and a version that is not this implementation's.
func writeClaudeSession(t *testing.T, sessionsDir, socket, name string) {
	t.Helper()
	rec := map[string]any{
		"pid":                 os.Getpid(),
		"sessionId":           "11111111-2222-3333-4444-555555555555",
		"name":                name,
		"cwd":                 "/work/api",
		"status":              "idle",
		"version":             "1.0.6",
		"messagingSocketPath": socket,
	}
	raw, err := json.Marshal(rec)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(sessionsDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sessionsDir, "1234.json"), raw, 0o644))
}

// writeHarnessSession publishes the record a harness instance leaves behind.
func writeHarnessSession(t *testing.T, sessionsDir, socket, name string) {
	t.Helper()
	rec := map[string]any{
		"pid":                 os.Getpid(),
		"sessionId":           "22222222-3333-4444-5555-666666666666",
		"name":                name,
		"cwd":                 "/work/kontainer",
		"status":              "busy",
		"version":             claudesession.RecordVersion,
		"messagingSocketPath": socket,
	}
	raw, err := json.Marshal(rec)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(sessionsDir, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sessionsDir, "5678.json"), raw, 0o644))
}

func touchSocket(t *testing.T, socket string) {
	t.Helper()
	require.NoError(t, os.WriteFile(socket, nil, 0o600))
}

func listenInbox(t *testing.T, socket string) net.Listener {
	t.Helper()
	sockettest.RequireFits(t, socket)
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

// TestPeersListShowsHarnessAndOtherAgentsInOneOutput pins the listing as one
// table over one transport: a harness instance and another agent that
// publishes the same record are shown together, each labelled for what it is.
func TestPeersListShowsHarnessAndOtherAgentsInOneOutput(t *testing.T) {
	sessionsDir, socket := claudeSessions(t)
	touchSocket(t, socket)
	writeClaudeSession(t, sessionsDir, socket, "api-worker")
	writeHarnessSession(t, sessionsDir, socket, "harness-kontainer")

	var out bytes.Buffer
	peersListCmd.SetOut(&out)
	peersListCmd.SetErr(&out)
	peersListCmd.SetContext(t.Context())

	require.NoError(t, peersListCmd.RunE(peersListCmd, nil))

	printed := ansi.Strip(out.String())
	require.Contains(t, printed, "api-worker")
	require.Contains(t, printed, "harness-kontainer")
	require.Contains(t, printed, "agent", "the other agent says what it is")
	require.Contains(t, printed, "harness", "and so does the harness instance")
}

// TestPeersSendToADepartedInstanceNamesTheReason covers the failure a peer
// has to be able to report: the record is still there, the process is not, and
// the send says so instead of appearing to succeed.
func TestPeersSendToADepartedInstanceNamesTheReason(t *testing.T) {
	sessionsDir, socket := claudeSessions(t)
	touchSocket(t, socket)
	writeHarnessSession(t, sessionsDir, socket, "harness-gone")

	var out bytes.Buffer
	peersSendCmd.SetOut(&out)
	peersSendCmd.SetErr(&out)
	peersSendCmd.SetContext(t.Context())

	err := peersSendCmd.RunE(peersSendCmd, []string{"harness-gone", "anyone there?"})
	require.ErrorContains(t, err, "failed to connect to the peer inbox")
	require.ErrorContains(t, err, socket, "the failure names the inbox")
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
	claudeSessions(t)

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
	claudeSessions(t)
	socket := sockettest.Path(t, "self.sock")
	ln := listenInbox(t, socket)
	t.Setenv(claudesession.SelfSocketEnv, socket)
	t.Setenv(claudesession.SelfTokenEnv, "0123456789abcdef0123456789abcdef")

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
		auth, frame, ok := strings.Cut(string(raw), "\n")
		require.True(t, ok, "the auth line precedes the message")
		require.JSONEq(t, `{"type":"auth","token":"0123456789abcdef0123456789abcdef"}`, auth,
			"a message to the exporting session authenticates with the token it exported")
		require.Contains(t, frame, "reply text")
	case <-time.After(10 * time.Second):
		t.Fatal("the session never received a message")
	}
	require.Equal(t, "Delivered to self ("+socket+")\n", out.String())
}
