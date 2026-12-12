//go:build !linux && !darwin

package procstart

import (
	"errors"
	"fmt"
	"runtime"
)

// Time is never produced on this platform: [Read] always fails.
type Time struct{}

// Read reports that process start times are not available on this
// platform.
func Read(pid int) (Time, error) {
	return Time{}, fmt.Errorf("reading start time of pid %d on %s: %w", pid, runtime.GOOS, errors.ErrUnsupported)
}
