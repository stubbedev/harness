package claudesession

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSelfAddressNamesThisProcessInbox(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(ConfigDirEnv, dir)
	require.Empty(t, SelfAddress(), "a process that publishes no record has no address")

	sessions := filepath.Join(dir, "sessions")
	require.NoError(t, os.MkdirAll(sessions, 0o755))
	raw, err := json.Marshal(map[string]any{
		"pid":                 os.Getpid(),
		"messagingSocketPath": "/run/user/1000/cc-socks/harness-123.sock",
	})
	require.NoError(t, err)
	record := filepath.Join(sessions, strconv.Itoa(os.Getpid())+".json")
	require.NoError(t, os.WriteFile(record, raw, 0o644))

	require.Equal(t, "uds:/run/user/1000/cc-socks/harness-123.sock", SelfAddress(),
		"a message names its sender by the inbox it can be answered at")
}

func TestSelfAddressIsEmptyForAnUnreadableRecord(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(ConfigDirEnv, dir)
	sessions := filepath.Join(dir, "sessions")
	require.NoError(t, os.MkdirAll(sessions, 0o755))
	record := filepath.Join(sessions, strconv.Itoa(os.Getpid())+".json")
	require.NoError(t, os.WriteFile(record, []byte("{not json"), 0o644))

	require.Empty(t, SelfAddress())
}
