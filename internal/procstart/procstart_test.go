//go:build linux || darwin

package procstart

import (
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestReadIsStableForALiveProcess(t *testing.T) {
	t.Parallel()
	first, err := Read(os.Getpid())
	require.NoError(t, err)
	require.NotZero(t, first)
	second, err := Read(os.Getpid())
	require.NoError(t, err)
	require.Equal(t, first, second)
}

func TestReadFailsForAReapedProcess(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^$")
	require.NoError(t, cmd.Start())
	pid := cmd.Process.Pid
	require.NoError(t, cmd.Wait())

	_, err = Read(pid)
	require.Error(t, err)
}
