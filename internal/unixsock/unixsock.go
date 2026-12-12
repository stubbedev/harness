// Package unixsock holds the platform's limit on the path a unix socket
// binds at. An over-long path fails the bind with a bare "invalid
// argument" from the kernel, which names neither the path nor the limit.
package unixsock

import (
	"fmt"
	"syscall"
)

// MaxPath is the longest filesystem path a unix socket can bind at on
// this platform: the sun_path field less its NUL terminator, 107 bytes
// on Linux and 103 on macOS and the BSDs.
const MaxPath = len(syscall.RawSockaddrUnix{}.Path) - 1

// CheckPath reports an error naming path, its length and [MaxPath] when
// path is too long for a unix socket to bind at.
func CheckPath(path string) error {
	if len(path) > MaxPath {
		return fmt.Errorf("the socket path %s is %d bytes, over the %d a unix socket allows on this platform", path, len(path), MaxPath)
	}
	return nil
}
