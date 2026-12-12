package unixsock

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCheckPath(t *testing.T) {
	t.Parallel()
	require.NoError(t, CheckPath(strings.Repeat("a", MaxPath)))

	long := strings.Repeat("a", MaxPath+1)
	err := CheckPath(long)
	require.Error(t, err)
	require.ErrorContains(t, err, long)
	require.ErrorContains(t, err, strconv.Itoa(MaxPath+1)+" bytes")
	require.ErrorContains(t, err, "over the "+strconv.Itoa(MaxPath))
}

func TestMaxPathIsTheKernelLimit(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets are not bound on windows")
	}
	dir, err := os.MkdirTemp("", "sock")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	name := func(total int) string {
		return filepath.Join(dir, strings.Repeat("s", total-len(dir)-1))
	}
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "unix", name(MaxPath))
	require.NoError(t, err, "a path of MaxPath bytes binds")
	require.NoError(t, ln.Close())

	_, err = lc.Listen(context.Background(), "unix", name(MaxPath+1))
	require.Error(t, err, "a path one byte over MaxPath does not bind")
}
