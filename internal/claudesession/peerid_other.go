//go:build !linux && !windows

package claudesession

import "net"

// processIdentity reports no identity off Linux: the peer record is
// validated against a process start time and pid domain this
// implementation only knows how to read from /proc. Registration stays
// off rather than publishing a record every peer would ignore.
func processIdentity() (pidDomain, procStart string, ok bool) {
	return "", "", false
}

func unsupportedIdentityReason() string {
	return "peer registration needs the process identity a peer validates, which this implementation reads only from /proc (Linux)"
}

func socketDirCandidates() []string { return nil }

func listen(socket string) (net.Listener, error) {
	return nil, errUnsupportedPlatform
}
