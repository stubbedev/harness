package claudesession

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFirstCreatableDirReportsEveryCandidateAndCause(t *testing.T) {
	t.Parallel()
	blocker := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	first := filepath.Join(blocker, "first")
	second := filepath.Join(blocker, "second")

	cause := os.MkdirAll(first, socketDirPerm)
	require.Error(t, cause)

	_, err := firstCreatableDir([]string{first, second})
	require.ErrorContains(t, err, "creating "+first+": "+cause.Error())
	require.ErrorContains(t, err, "creating "+second)
}

func TestFirstCreatableDirSkipsToACreatableCandidate(t *testing.T) {
	t.Parallel()
	blocker := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	usable := filepath.Join(t.TempDir(), "socks")

	dir, err := firstCreatableDir([]string{filepath.Join(blocker, "socks"), usable})
	require.NoError(t, err)
	require.Equal(t, usable, dir)
	require.DirExists(t, usable)
}

func TestFirstCreatableDirWithoutCandidatesSaysSo(t *testing.T) {
	t.Parallel()
	_, err := firstCreatableDir(nil)
	require.ErrorContains(t, err, "no candidate directories")
}

func TestLiveSocketDirSurfacesAnUnreadableSessionsDir(t *testing.T) {
	t.Parallel()
	sessions := filepath.Join(t.TempDir(), "sessions")
	require.NoError(t, os.WriteFile(sessions, nil, 0o600))

	_, err := liveSocketDir(sessions)
	require.ErrorContains(t, err, sessions)
}

func TestResolveSocketDirSurfacesAnOverrideItCannotCreate(t *testing.T) {
	t.Parallel()
	blocker := filepath.Join(t.TempDir(), "file")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	override := filepath.Join(blocker, "socks")

	_, err := resolveSocketDir(override, t.TempDir())
	require.ErrorContains(t, err, override)
}
