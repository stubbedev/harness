//go:build !windows

package procalive

import (
	"errors"

	"golang.org/x/sys/unix"
)

// Alive reports whether a process with this id exists. A process this
// user may not signal still exists. A zombie also reads as alive until
// its parent reaps it.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := unix.Kill(pid, 0)
	return err == nil || errors.Is(err, unix.EPERM)
}
