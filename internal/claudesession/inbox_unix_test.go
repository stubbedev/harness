//go:build !windows

package claudesession

import (
	"net"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func listenInbox(t *testing.T) (net.Listener, string) {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "inbox.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	return ln, socket
}
