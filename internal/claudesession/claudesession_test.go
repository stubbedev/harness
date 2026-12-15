package claudesession

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func writeRecord(t *testing.T, dir, name string, rec map[string]any) {
	t.Helper()
	raw, err := json.Marshal(rec)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), raw, 0o644))
}

func liveSocket(t *testing.T, dir string) string {
	t.Helper()
	socket := filepath.Join(dir, "inbox.sock")
	require.NoError(t, os.WriteFile(socket, nil, 0o600))
	return socket
}

func liveRecord(t *testing.T, dir string) map[string]any {
	t.Helper()
	return map[string]any{
		"pid":                 os.Getpid(),
		"sessionId":           "11111111-2222-3333-4444-555555555555",
		"name":                "api-worker",
		"cwd":                 "/work/api",
		"status":              "idle",
		"kind":                "interactive",
		"version":             "2.1.337",
		"messagingSocketPath": liveSocket(t, dir),
		"peerFeatures":        []string{"notify_idle"},
		"updatedAt":           time.Now().UnixMilli(),
	}
}

func TestDiscoverInReadsLiveRecord(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	rec := liveRecord(t, dir)
	writeRecord(t, dir, "1234.json", rec)

	sessions, err := DiscoverIn(dir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)

	got := sessions[0]
	require.Equal(t, os.Getpid(), got.PID)
	require.Equal(t, "11111111-2222-3333-4444-555555555555", got.SessionID)
	require.Equal(t, "api-worker", got.Name)
	require.Equal(t, "/work/api", got.CWD)
	require.Equal(t, "idle", got.Status)
	require.Equal(t, "interactive", got.Kind)
	require.Equal(t, "2.1.337", got.Version)
	require.Equal(t, rec["messagingSocketPath"], got.Socket)
	require.Equal(t, []string{"notify_idle"}, got.PeerFeatures)
	require.True(t, got.UpdatedAt.After(time.Now().Add(-time.Minute)))
}

func TestDiscoverInMissingDirectoryIsEmpty(t *testing.T) {
	t.Parallel()
	sessions, err := DiscoverIn(filepath.Join(t.TempDir(), "absent"))
	require.NoError(t, err)
	require.Empty(t, sessions)
}

func TestDiscoverInRejectsAPathThatIsNotADirectory(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "sessions")
	require.NoError(t, os.WriteFile(path, nil, 0o600))

	_, err := DiscoverIn(path)
	require.ErrorContains(t, err, path+" is not a directory")
}

func TestDiscoverInSkipsRecordsWithoutLiveSocket(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()

	gone := liveRecord(t, dir)
	gone["messagingSocketPath"] = filepath.Join(dir, "gone.sock")
	writeRecord(t, dir, "11.json", gone)

	unbound := liveRecord(t, dir)
	unbound["messagingSocketPath"] = ""
	writeRecord(t, dir, "12.json", unbound)

	writeRecord(t, dir, "13.json", map[string]any{"name": "no pid"})

	sessions, err := DiscoverIn(dir)
	require.NoError(t, err)
	require.Empty(t, sessions)
}

func TestDiscoverInSkipsUnparsableRecordAndKeyFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeRecord(t, dir, "1234.json", liveRecord(t, dir))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "1234.abc.key"), []byte("secret"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "5678.json"), []byte("{truncated"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("ignore me"), 0o644))

	sessions, err := DiscoverIn(dir)
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.Equal(t, "api-worker", sessions[0].Name)
}

func TestDiscoverInOrdersByName(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for _, name := range []string{"web", "api", "migration"} {
		rec := liveRecord(t, dir)
		rec["name"] = name
		writeRecord(t, dir, name+".json", rec)
	}

	sessions, err := DiscoverIn(dir)
	require.NoError(t, err)
	require.Len(t, sessions, 3)
	require.Equal(t, []string{"api", "migration", "web"}, []string{
		sessions[0].Name, sessions[1].Name, sessions[2].Name,
	})
}

func TestMatch(t *testing.T) {
	t.Parallel()
	sessions := []Session{
		{PID: 10, Name: "api-worker", CWD: "/work/api"},
		{PID: 11, Name: "web-worker", CWD: "/work/web", Socket: "/run/cc-socks/11.sock"},
		{PID: 12, Name: "api-docs", CWD: "/work/docs"},
	}

	tests := []struct {
		name   string
		target string
		want   int
		errFor string
	}{
		{name: "exact name", target: "api-worker", want: 10},
		{name: "exact name is case insensitive", target: "WEB-WORKER", want: 11},
		{name: "pid", target: "11", want: 11},
		{name: "socket path", target: "/run/cc-socks/11.sock", want: 11},
		{name: "unique name substring", target: "web", want: 11},
		{name: "unique cwd substring", target: "/work/docs", want: 12},
		{name: "ambiguous name", target: "api", errFor: `"api" matches 2 sessions`},
		{name: "missing", target: "nope", errFor: `no live agent session matches "nope"`},
		{name: "missing pid", target: "99", errFor: "no live agent session has pid 99"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := Match(sessions, tt.target)
			if tt.errFor != "" {
				require.ErrorContains(t, err, tt.errFor)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, got.PID)
		})
	}
}

func TestNormalizeSender(t *testing.T) {
	t.Parallel()
	require.Equal(t, "harness", normalizeSender(""))
	require.Equal(t, "harness", normalizeSender("   "))
	require.Equal(t, "harness-1", normalizeSender("harness 1"))
	require.Equal(t, "harness/kontainer", normalizeSender("harness/kontainer"))
	require.Equal(t, "uds:/run/user/1000/cc-socks/harness-1.sock", normalizeSender("uds:/run/user/1000/cc-socks/harness-1.sock"),
		"a sender that names its inbox keeps the address intact, so a reply reaches it")
	require.Len(t, normalizeSender(strings.Repeat("a", maxSenderLen+10)), maxSenderLen)
}
