//go:build !windows

package claudesession

import (
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestProcessAlive(t *testing.T) {
	t.Parallel()
	require.True(t, processAlive(os.Getpid()))

	cmd := exec.CommandContext(t.Context(), "sh", "-c", "exit 0")
	require.NoError(t, cmd.Start())
	reaped := cmd.Process.Pid
	require.NoError(t, cmd.Wait())
	require.False(t, processAlive(reaped), "pid %d was reaped and must read as gone", reaped)
}
