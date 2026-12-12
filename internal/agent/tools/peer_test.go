//go:build linux

package tools

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"charm.land/fantasy"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/claudesession"
	"github.com/stubbedev/harness/internal/claudesession/claudesessiontest"
)

// peerFixture points discovery at a temporary record directory and returns
// it with a socket path a fixture peer listens on.
func peerFixture(t *testing.T) (sessionsDir, socket string) {
	t.Helper()
	dir := claudesessiontest.Isolate(t)
	return filepath.Join(dir, "sessions"), filepath.Join(dir, "inbox.sock")
}

// publishPeer writes the record a live session leaves behind: one the
// listing accepts, naming the socket it listens on.
func publishPeer(t *testing.T, sessionsDir, socket, name string, version string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(sessionsDir, 0o755))
	raw, err := json.Marshal(map[string]any{
		"pid":                 os.Getpid(),
		"sessionId":           "11111111-2222-3333-4444-555555555555",
		"name":                name,
		"cwd":                 "/work/api",
		"status":              "idle",
		"version":             version,
		"kind":                "interactive",
		"messagingSocketPath": socket,
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(sessionsDir, "1234.json"), raw, 0o644))
}

// listenPeer binds the socket a fixture peer is addressed at and returns the
// frames that arrive on it.
func listenPeer(t *testing.T, socket string) <-chan map[string]any {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })

	frames := make(chan map[string]any, 1)
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		line, err := bufio.NewReader(conn).ReadBytes('\n')
		if err != nil {
			return
		}
		var frame map[string]any
		if err := json.Unmarshal(line, &frame); err != nil {
			return
		}
		frames <- frame
	}()
	return frames
}

func runPeerTool(t *testing.T, params PeerParams) string {
	t.Helper()
	input, err := json.Marshal(params)
	require.NoError(t, err)
	resp, err := NewPeerTool().Run(t.Context(), fantasy.ToolCall{ID: "test-call", Name: PeerToolName, Input: string(input)})
	require.NoError(t, err)
	if resp.IsError {
		return "error: " + resp.Content
	}
	return resp.Content
}

func TestPeerToolListsHarnessInstancesAndOtherAgents(t *testing.T) {
	sessionsDir, socket := peerFixture(t)
	listenPeer(t, socket)
	publishPeer(t, sessionsDir, socket, "harness-api", claudesession.RecordVersion)

	out := runPeerTool(t, PeerParams{Action: "list"})

	require.Contains(t, out, "harness-api")
	require.Contains(t, out, "(harness)")
	require.Contains(t, out, "idle")
	require.Contains(t, out, "/work/api")
}

func TestPeerToolListsNothingWhenNoPeerIsLive(t *testing.T) {
	peerFixture(t)

	out := runPeerTool(t, PeerParams{Action: "list"})

	require.Equal(t, "No other agent sessions are live on this machine.", out)
}

func TestPeerToolAuthenticatesAsTheSessionThatStartedIt(t *testing.T) {
	sessionsDir, socket := peerFixture(t)
	t.Setenv(claudesession.SelfTokenEnv, "0123456789abcdef0123456789abcdef")
	frames := listenPeer(t, socket)
	publishPeer(t, sessionsDir, socket, "api-worker", "1.0.6")

	out := runPeerTool(t, PeerParams{Action: "send", Address: "api-worker", Message: "hello"})

	require.Contains(t, out, "Delivered to api-worker")
	select {
	case frame := <-frames:
		require.Equal(t, map[string]any{"type": "auth", "token": "0123456789abcdef0123456789abcdef"}, frame)
	case <-time.After(10 * time.Second):
		t.Fatal("no frame arrived at the peer's inbox")
	}
}

func TestPeerToolSendsToANamedPeer(t *testing.T) {
	sessionsDir, socket := peerFixture(t)
	frames := listenPeer(t, socket)
	publishPeer(t, sessionsDir, socket, "api-worker", "1.0.6")

	out := runPeerTool(t, PeerParams{
		Action:  "send",
		Address: "api-worker",
		Message: "the migration landed",
	})

	require.Contains(t, out, "Delivered to api-worker")
	select {
	case frame := <-frames:
		require.Equal(t, "user", frame["type"])
		require.Equal(t, "the migration landed", frame["message"].(map[string]any)["content"])
		require.Equal(t, "harness", frame["from"], "a process that publishes no record names itself harness")
	case <-time.After(10 * time.Second):
		t.Fatal("no frame arrived at the peer's inbox")
	}
}

func TestPeerToolNamesTheSenderWithItsOwnAddress(t *testing.T) {
	sessionsDir, socket := peerFixture(t)
	ownSocket := filepath.Join(filepath.Dir(sessionsDir), "own.sock")
	frames := listenPeer(t, socket)
	publishPeer(t, sessionsDir, socket, "other", claudesession.RecordVersion)

	// This process publishes a record of its own, so a message it sends
	// carries a reply address rather than a bare name.
	require.NoError(t, os.MkdirAll(sessionsDir, 0o755))
	raw, err := json.Marshal(map[string]any{
		"pid":                 os.Getpid(),
		"messagingSocketPath": ownSocket,
	})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(sessionsDir, strconv.Itoa(os.Getpid())+".json"), raw, 0o644))

	runPeerTool(t, PeerParams{Action: "send", Address: "other", Message: "hello"})

	select {
	case frame := <-frames:
		require.Equal(t, "uds:"+ownSocket, frame["from"], "the addressee can answer in one call")
	case <-time.After(10 * time.Second):
		t.Fatal("no frame arrived at the peer's inbox")
	}
}

func TestPeerToolRefusesAnUnknownPeer(t *testing.T) {
	peerFixture(t)

	out := runPeerTool(t, PeerParams{Action: "send", Address: "nope", Message: "hi"})

	require.Contains(t, out, "error: no live agent session matches")
}

func TestPeerToolRefusesAnEmptyMessage(t *testing.T) {
	peerFixture(t)

	out := runPeerTool(t, PeerParams{Action: "send", Address: "api-worker", Message: "  "})

	require.Equal(t, "error: a message is required to send", out)
}

func TestPeerToolRejectsAnUnknownAction(t *testing.T) {
	peerFixture(t)

	require.Contains(t, runPeerTool(t, PeerParams{Action: "shout"}), "unknown action")
	require.Contains(t, runPeerTool(t, PeerParams{}), "an action is required")
}

func TestPeerKindNamesWhatARecordBelongsTo(t *testing.T) {
	t.Parallel()
	require.Equal(t, "harness", peerKind(claudesession.Session{Version: claudesession.RecordVersion}))
	require.Equal(t, "another agent 1.0.6", peerKind(claudesession.Session{Version: "1.0.6"}))
	require.Equal(t, "another agent", peerKind(claudesession.Session{}))
}

func TestPeerLabelFallsBackToThePID(t *testing.T) {
	t.Parallel()
	require.Equal(t, "api-worker", peerLabel(claudesession.Session{Name: "api-worker"}))
	require.Equal(t, "pid "+strconv.Itoa(os.Getpid()), peerLabel(claudesession.Session{PID: os.Getpid()}))
}
