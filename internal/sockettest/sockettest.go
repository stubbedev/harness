// Package sockettest provides directories a unix socket fixture can bind
// in. t.TempDir embeds the test name, which alone can leave no room for a
// socket path under the platform's limit ([unixsock.MaxPath]).
package sockettest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/unixsock"
)

// Dir returns a fresh directory directly under the system temp root,
// removed when the test ends.
func Dir(tb testing.TB) string {
	tb.Helper()
	dir, err := os.MkdirTemp("", "sock")
	require.NoError(tb, err, "failed to create a socket fixture directory")
	tb.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// Path returns the path of a socket called name in a fresh [Dir], and
// fails the test when it does not fit under [unixsock.MaxPath].
func Path(tb testing.TB, name string) string {
	tb.Helper()
	socket := filepath.Join(Dir(tb), name)
	RequireFits(tb, socket)
	return socket
}

// RequireFits fails the test when socket is longer than a unix socket may
// bind, naming the path and the limit rather than leaving the kernel to
// report "invalid argument".
func RequireFits(tb testing.TB, socket string) {
	tb.Helper()
	require.NoError(tb, unixsock.CheckPath(socket))
}
