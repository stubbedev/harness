//go:build windows

package procalive

import (
	"os"
	"os/exec"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/sys/windows"
)

func TestAliveIgnoresAnExitedProcessWithAnOpenHandle(t *testing.T) {
	t.Parallel()
	exe, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^$")
	require.NoError(t, cmd.Start())
	pid := cmd.Process.Pid
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION, false, uint32(pid))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, windows.CloseHandle(h)) })
	require.NoError(t, cmd.Wait())

	require.False(t, Alive(pid), "a held handle keeps the pid openable, but the process has exited")
}
