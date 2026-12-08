//go:build !linux

package claudesession

import "net"

// identifyPeer reports nothing on this platform: there is no credential the
// kernel attaches to a connection here, which is why registration stays off
// where a record's process identity cannot be validated either.
func identifyPeer(net.Conn) (peerIdentity, bool) { return peerIdentity{}, false }
