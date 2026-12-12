package cmd

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/envvars"
)

func TestServerReadyTimeout(t *testing.T) {
	t.Setenv(envvars.ServerReadyTimeout, "")
	d, err := serverReadyTimeout()
	require.NoError(t, err)
	require.Equal(t, defaultServerReadyTimeout, d)

	t.Setenv(envvars.ServerReadyTimeout, "250ms")
	d, err = serverReadyTimeout()
	require.NoError(t, err)
	require.Equal(t, 250*time.Millisecond, d)

	for _, bad := range []string{"soon", "10", "0s", "-1s"} {
		t.Setenv(envvars.ServerReadyTimeout, bad)
		_, err := serverReadyTimeout()
		require.Error(t, err, "%q must be rejected", bad)
		require.ErrorContains(t, err, envvars.ServerReadyTimeout)
		require.ErrorContains(t, err, strconv.Quote(bad))
	}
}

// slowServer is a fake harness server on tcp whose port accepts
// connections at once but answers /v1/health only after delay, the way
// a server that is still initializing looks to the readiness probe.
func slowServer(t *testing.T, delay time.Duration) *url.URL {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	srv := &http.Server{
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) }),
		ReadHeaderTimeout: time.Second,
	}
	timer := time.AfterFunc(delay, func() { _ = srv.Serve(ln) })
	t.Cleanup(func() {
		timer.Stop()
		_ = srv.Close()
		_ = ln.Close()
	})
	return &url.URL{Scheme: "tcp", Host: ln.Addr().String()}
}

func TestWaitForServerReadyDeadline(t *testing.T) {
	t.Parallel()
	hostURL := slowServer(t, time.Hour)

	begin := time.Now()
	err := waitForServerReady(t.Context(), hostURL, 300*time.Millisecond)
	require.ErrorIs(t, err, errServerNotReady)
	require.ErrorContains(t, err, "300ms")
	require.Less(t, time.Since(begin), 2*time.Second, "the wait is bounded by its deadline")

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err = waitForServerReady(ctx, hostURL, time.Minute)
	require.ErrorIs(t, err, context.Canceled)
	require.NotErrorIs(t, err, errServerNotReady)

	require.NoError(t, waitForServerReady(t.Context(), slowServer(t, 200*time.Millisecond), 5*time.Second))
}

// A client whose readiness wait ran out leaves its server starting; the
// next client to take the start lock must wait for that server instead
// of spawning a second one beside it.
func TestStartServerOnceWaitsForSlowStart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	hostURL := slowServer(t, 1500*time.Millisecond)

	var starts atomic.Int32
	start := func() (int, error) {
		starts.Add(1)
		return os.Getpid(), nil
	}

	err := startServerOnce(t.Context(), dir, hostURL, 300*time.Millisecond, start)
	require.ErrorIs(t, err, errServerNotReady)
	require.FileExists(t, filepath.Join(dir, "start.pid"), "a server still starting stays recorded")

	require.NoError(t, startServerOnce(t.Context(), dir, hostURL, 10*time.Second, start))
	require.Equal(t, int32(1), starts.Load(), "a second server was spawned while the first was starting")
	require.NoFileExists(t, filepath.Join(dir, "start.pid"), "a server that answered is no longer starting")
}

// A recorded start whose process is gone is not waited for: the client
// spawns a replacement.
func TestStartServerOnceReplacesDeadStart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	marker := filepath.Join(dir, "start.pid")
	require.NoError(t, os.WriteFile(marker, []byte(strconv.Itoa(reapedPID(t))), 0o600))
	hostURL := slowServer(t, 200*time.Millisecond)

	var starts atomic.Int32
	start := func() (int, error) {
		starts.Add(1)
		return os.Getpid(), nil
	}
	require.NoError(t, startServerOnce(t.Context(), dir, hostURL, 5*time.Second, start))
	require.Equal(t, int32(1), starts.Load())
	require.NoFileExists(t, marker)
}

// reapedPID starts a process, waits for it, and returns the pid it held.
func reapedPID(t *testing.T) int {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	cmd := exec.CommandContext(t.Context(), exe, "-test.run=^$")
	require.NoError(t, cmd.Start())
	pid := cmd.Process.Pid
	require.NoError(t, cmd.Wait())
	return pid
}
