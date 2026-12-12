//go:build !linux

package claudesession

import (
	"errors"
	"fmt"
	"net"
	"runtime"
)

// processIdentity reports no identity off Linux: a peer validates a record
// against a process start time and pid domain this implementation only
// knows how to read from /proc. Registration stays off rather than
// publishing a record every peer would ignore.
func processIdentity() (pidDomain, procStart string, err error) {
	return "", "", fmt.Errorf("reading the process identity a peer validates on %s, which this implementation reads only from /proc (Linux): %w", runtime.GOOS, errors.ErrUnsupported)
}

func socketDirCandidates() []string { return nil }

func listen(socket string) (net.Listener, error) {
	return nil, fmt.Errorf("binding the peer inbox socket %s on %s: %w", socket, runtime.GOOS, errors.ErrUnsupported)
}
