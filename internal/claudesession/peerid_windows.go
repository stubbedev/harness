//go:build windows

package claudesession

import "net"

// processIdentity reports no identity on Windows: a Claude Code session
// validates a peer record against the process start time and pid domain
// it computes through Bun's native bindings, which this implementation
// does not reproduce. Registration stays off rather than publishing a
// record every peer would ignore.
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
