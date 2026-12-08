//go:build !windows

package claudesession

import (
	"net"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// maxSocketPath is the shortest address a unix socket may bind on a
// platform this package runs on, terminator included: 104 bytes on macOS
// and the BSDs, 108 on Linux. A longer path fails with a bare "invalid
// argument", so a fixture below that limit is checked explicitly.
const maxSocketPath = 104

// shortSocketDir returns a directory short enough to hold an inbox socket
// on every platform. t.TempDir embeds the test name, which alone can leave
// no room for the socket path a test appends to it.
func shortSocketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "cc-inbox")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// inboxSocket returns the path of a socket called name in a directory it
// fits in, so an over-long fixture fails here rather than as "bind:
// invalid argument" from the kernel.
func inboxSocket(t *testing.T, name string) string {
	t.Helper()
	socket := filepath.Join(shortSocketDir(t), name)
	require.LessOrEqual(t, len(socket), maxSocketPath,
		"the socket path %s is %d bytes, over the %d a unix socket allows", socket, len(socket), maxSocketPath)
	return socket
}

func listenInbox(t *testing.T) (net.Listener, string) {
	t.Helper()
	socket := inboxSocket(t, "inbox.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	return ln, socket
}
