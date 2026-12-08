//go:build windows

package claudesession

import (
	"net"
	"testing"

	"github.com/Microsoft/go-winio"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func listenInbox(t *testing.T) (net.Listener, string) {
	t.Helper()
	socket := pipePrefix + "harness-claudesession-" + uuid.NewString()
	ln, err := winio.ListenPipe(socket, nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	return ln, socket
}
