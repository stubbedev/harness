//go:build linux

package claudesession

import (
	"net"
	"syscall"
)

// identifyPeer reads the credentials the kernel attached to a connection.
// A socket carries the identity of the process on the other end, so a
// delivery is attributed to a real local process rather than to whatever
// name its frame claims.
func identifyPeer(conn net.Conn) (peerIdentity, bool) {
	type sysconner interface {
		SyscallConn() (syscall.RawConn, error)
	}
	sc, ok := conn.(sysconner)
	if !ok {
		return peerIdentity{}, false
	}
	raw, err := sc.SyscallConn()
	if err != nil {
		return peerIdentity{}, false
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil || credErr != nil || cred == nil {
		return peerIdentity{}, false
	}
	return peerIdentity{uid: int(cred.Uid), pid: int(cred.Pid)}, true
}
