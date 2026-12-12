//go:build !windows

package claudesession

import (
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/sockettest"
)

func listenInbox(t *testing.T) (net.Listener, string) {
	t.Helper()
	socket := sockettest.Path(t, "inbox.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	return ln, socket
}
