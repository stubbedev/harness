//go:build darwin

package procstart

import (
	"fmt"

	"golang.org/x/sys/unix"
)

// Time is when a process started, as the kernel's process table records
// it. Two processes that share a pid never share a start time.
type Time struct{ tv unix.Timeval }

// Read returns the start time of the process with this pid, from the
// kern.proc.pid sysctl.
func Read(pid int) (Time, error) {
	proc, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil {
		return Time{}, fmt.Errorf("reading start time of pid %d: %w", pid, err)
	}
	if got := int(proc.Proc.P_pid); got != pid {
		return Time{}, fmt.Errorf("reading start time of pid %d: kernel returned pid %d: %w", pid, got, unix.ESRCH)
	}
	return Time{tv: proc.Proc.P_starttime}, nil
}
