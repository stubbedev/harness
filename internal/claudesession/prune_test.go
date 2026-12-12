//go:build linux

package claudesession

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/procalive"
)

func TestNameSinceTracksTheLastRename(t *testing.T) {
	t.Parallel()
	sessions := t.TempDir()
	snapshot := Snapshot{Name: "harness-first"}
	registry := registerFixture(t, RegisterOptions{
		SessionsDir: sessions,
		Snapshot:    func() Snapshot { return snapshot },
	})
	first := readPublished(t, registry.RecordPath())
	require.Equal(t, "harness-first", first["name"])

	time.Sleep(5 * time.Millisecond)
	snapshot = Snapshot{Name: "harness-second"}
	require.NoError(t, registry.write())
	second := readPublished(t, registry.RecordPath())
	require.Equal(t, "harness-second", second["name"])

	require.Greater(t, second["nameSince"], first["nameSince"], "a rename restarts nameSince")
	require.Equal(t, first["startedAt"], second["startedAt"], "the registration itself did not start over")
}

func TestNameSinceHoldsWhileTheNameDoes(t *testing.T) {
	t.Parallel()
	registry := registerFixture(t, RegisterOptions{
		Snapshot: func() Snapshot { return Snapshot{Name: "harness-steady", Status: "idle"} },
	})
	first := readPublished(t, registry.RecordPath())
	time.Sleep(5 * time.Millisecond)
	require.NoError(t, registry.write())
	second := readPublished(t, registry.RecordPath())

	require.Equal(t, first["nameSince"], second["nameSince"])
}

func TestSnapshotWithoutANameKeepsTheRegisteredOne(t *testing.T) {
	t.Parallel()
	registry := registerFixture(t, RegisterOptions{
		Name:     "harness-registered",
		Snapshot: func() Snapshot { return Snapshot{Status: "busy"} },
	})
	require.Equal(t, "harness-registered", readPublished(t, registry.RecordPath())["name"])
}

func TestPruneLeftoversRemovesOnlyDeadHarnessArtifacts(t *testing.T) {
	t.Parallel()
	sessionsDir := t.TempDir()
	socketDir := t.TempDir()

	deadPID := exitedPID(t)
	livePID := os.Getpid()

	deadSocket := filepath.Join(socketDir, socketPrefix+strconv.Itoa(deadPID)+".sock")
	liveSocket := filepath.Join(socketDir, socketPrefix+strconv.Itoa(livePID)+".sock")
	otherSocket := filepath.Join(socketDir, "4016384.sock")
	for _, path := range []string{deadSocket, liveSocket, otherSocket} {
		require.NoError(t, os.WriteFile(path, nil, 0o600))
	}

	deadRecord := filepath.Join(sessionsDir, strconv.Itoa(deadPID)+".json")
	require.NoError(t, os.WriteFile(deadRecord, []byte(`{"pid":`+strconv.Itoa(deadPID)+`,"version":"harness"}`), 0o644))
	liveRecord := filepath.Join(sessionsDir, strconv.Itoa(livePID)+".json")
	require.NoError(t, os.WriteFile(liveRecord, []byte(`{"pid":`+strconv.Itoa(livePID)+`,"version":"harness"}`), 0o644))
	foreignRecord := filepath.Join(sessionsDir, strconv.Itoa(deadPID+1)+".json")
	require.NoError(t, os.WriteFile(foreignRecord, []byte(`{"pid":`+strconv.Itoa(deadPID+1)+`,"version":"2.1.337"}`), 0o644))

	pruneLeftovers(sessionsDir, socketDir)

	require.NoFileExists(t, deadSocket, "a socket whose process is gone is removed")
	require.FileExists(t, liveSocket)
	require.FileExists(t, otherSocket, "a socket this implementation did not name is left alone")
	require.NoFileExists(t, deadRecord, "a record this implementation wrote for a dead pid is removed")
	require.FileExists(t, liveRecord)
	require.FileExists(t, foreignRecord, "a record a Claude Code session wrote is never touched")
}

func TestPruneLeftoversToleratesMissingDirectories(t *testing.T) {
	t.Parallel()
	pruneLeftovers(filepath.Join(t.TempDir(), "absent"), filepath.Join(t.TempDir(), "absent"))
}

func TestSocketOwnerPID(t *testing.T) {
	t.Parallel()
	pid, ok := socketOwnerPID("harness-4016384.sock")
	require.True(t, ok)
	require.Equal(t, 4016384, pid)

	for _, name := range []string{"4016384.sock", "harness-.sock", "harness-abc.sock", "harness-1.txt"} {
		_, ok := socketOwnerPID(name)
		require.False(t, ok, name)
	}
}

func TestRecordOwnerPID(t *testing.T) {
	t.Parallel()
	pid, ok := recordOwnerPID("4016384.json")
	require.True(t, ok)
	require.Equal(t, 4016384, pid)

	for _, name := range []string{"4016384.key", "abc.json", "4016384.json.tmp"} {
		_, ok := recordOwnerPID(name)
		require.False(t, ok, name)
	}
}

// exitedPID starts and reaps a process, and returns its pid so a test can
// pretend its artifacts outlived it.
func exitedPID(t *testing.T) int {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), "sh", "-c", "exit 0")
	require.NoError(t, cmd.Start())
	pid := cmd.Process.Pid
	require.NoError(t, cmd.Wait())
	require.False(t, procalive.Alive(pid))
	return pid
}
