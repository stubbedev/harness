package claudesession

import (
	"encoding/json"
	"io"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

const testSessionID = "11111111-2222-3333-4444-555555555555"

func receive(t *testing.T, ln net.Listener) <-chan []byte {
	t.Helper()
	lines := make(chan []byte, 1)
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
		lines <- raw
	}()
	return lines
}

func waitFor(t *testing.T, lines <-chan []byte) []string {
	t.Helper()
	select {
	case raw := <-lines:
		text := strings.TrimSuffix(string(raw), "\n")
		require.NotEmpty(t, text)
		return strings.Split(text, "\n")
	case <-time.After(10 * time.Second):
		t.Fatal("no frames arrived on the inbox socket")
		return nil
	}
}

func decode(t *testing.T, line string) map[string]any {
	t.Helper()
	var f map[string]any
	require.NoError(t, json.Unmarshal([]byte(line), &f))
	return f
}

func TestSendDeliversOneUserFrame(t *testing.T) {
	t.Setenv(SelfTokenEnv, "")
	ln, socket := listenInbox(t)
	lines := receive(t, ln)

	require.NoError(t, Send(t.Context(), socket, Message{
		From:      "harness",
		Text:      "schema migration finished",
		SessionID: testSessionID,
	}))

	got := waitFor(t, lines)
	require.Len(t, got, 1)

	f := decode(t, got[0])
	require.Equal(t, userFrameType, f["type"])
	require.Equal(t, "harness", f["from"])
	require.Equal(t, testSessionID, f["session_id"])
	require.Equal(t, map[string]any{"content": "schema migration finished"}, f["message"])

	id, err := uuid.Parse(f["msg_id"].(string))
	require.NoError(t, err, "every message carries an id so receipts can be correlated")
	require.NotNil(t, id)
}

func TestSendAuthenticatesWhenTheEnvironmentCarriesAToken(t *testing.T) {
	t.Setenv(SelfTokenEnv, "0123456789abcdef0123456789abcdef")
	ln, socket := listenInbox(t)
	lines := receive(t, ln)

	require.NoError(t, Send(t.Context(), socket, Message{From: "harness", Text: "hello"}))

	got := waitFor(t, lines)
	require.Len(t, got, 2)
	require.Equal(t, map[string]any{
		"type":  authFrameType,
		"token": "0123456789abcdef0123456789abcdef",
	}, decode(t, got[0]))
	require.Equal(t, userFrameType, decode(t, got[1])["type"])
}

func TestSendSanitizesTheSenderName(t *testing.T) {
	t.Setenv(SelfTokenEnv, "")
	ln, socket := listenInbox(t)
	lines := receive(t, ln)

	require.NoError(t, Send(t.Context(), socket, Message{From: "harness main session", Text: "hi"}))

	require.Equal(t, "harness-main-session", decode(t, waitFor(t, lines)[0])["from"])
}

func TestSendRefusesAnEmptyMessage(t *testing.T) {
	t.Parallel()
	_, socket := listenInbox(t)
	require.ErrorContains(t, Send(t.Context(), socket, Message{Text: "  \n"}), "refusing to send an empty message")
}

func TestSendRefusesAnOversizeMessage(t *testing.T) {
	t.Parallel()
	_, socket := listenInbox(t)
	err := Send(t.Context(), socket, Message{Text: strings.Repeat("a", maxLineBytes)})
	require.ErrorContains(t, err, "over the")
}

func TestSendReportsAnUnreachableInbox(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	err := Send(t.Context(), dir+"/absent.sock", Message{Text: "hi"})
	require.ErrorContains(t, err, "failed to connect to the peer inbox")
}
