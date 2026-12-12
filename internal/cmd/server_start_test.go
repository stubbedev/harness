package cmd

import (
	"context"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/envvars"
	"github.com/stubbedev/harness/internal/lock"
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

// holdStartingLock takes the starting lock in dir the way a server
// that is alive but not yet listening holds it.
func holdStartingLock(t *testing.T, dir string) func() {
	t.Helper()
	release, err := lock.TryFile(filepath.Join(dir, startingLockName))
	require.NoError(t, err)
	t.Cleanup(release)
	return release
}

// A server still starting when its client gave up waiting holds the
// starting lock; the next client to take the start lock must wait for
// that server instead of spawning a second one beside it.
func TestStartServerOnceWaitsForSlowStart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	hostURL := slowServer(t, 1500*time.Millisecond)
	holdStartingLock(t, dir)

	var starts atomic.Int32
	start := func() error {
		starts.Add(1)
		return nil
	}

	err := startServerOnce(t.Context(), dir, hostURL, 300*time.Millisecond, start)
	require.ErrorIs(t, err, errServerNotReady)
	require.NoError(t, startServerOnce(t.Context(), dir, hostURL, 10*time.Second, start))
	require.Zero(t, starts.Load(), "a server was spawned while another was starting")
}

// A server that died before listening released the starting lock with
// its process, so whatever now holds its pid cannot keep the next client
// from spawning a replacement.
func TestStartServerOnceReplacesDeadStart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	holdStartingLock(t, dir)()
	hostURL := slowServer(t, 200*time.Millisecond)

	var starts atomic.Int32
	start := func() error {
		starts.Add(1)
		return nil
	}
	require.NoError(t, startServerOnce(t.Context(), dir, hostURL, 5*time.Second, start))
	require.Equal(t, int32(1), starts.Load())
}

// Without the start lock concurrent clients would each spawn a server,
// so a lock that cannot be taken fails the start and names the lock.
func TestStartServerOnceFailsWithoutStartLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	startLock := filepath.Join(dir, startLockName)
	require.NoError(t, os.Mkdir(startLock, 0o700))

	start := func() error {
		t.Fatal("a server was spawned without the start lock")
		return nil
	}
	err := startServerOnce(t.Context(), dir, slowServer(t, time.Hour), time.Second, start)
	require.ErrorContains(t, err, startLock)
}

// A server holds the starting lock until it listens, and only then.
func TestListenStartingHoldsLockUntilListening(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	release := holdStartingLock(t, dir)
	listen := func() (net.Listener, error) {
		var lc net.ListenConfig
		return lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	}

	type result struct {
		ln  net.Listener
		err error
	}
	done := make(chan result, 1)
	go func() {
		ln, err := listenStarting(t.Context(), dir, listen)
		done <- result{ln, err}
	}()
	select {
	case <-done:
		t.Fatal("the server listened while another server was starting")
	case <-time.After(300 * time.Millisecond):
	}
	release()

	res := <-done
	require.NoError(t, res.err)
	t.Cleanup(func() { _ = res.ln.Close() })
	starting, err := serverStarting(dir)
	require.NoError(t, err)
	require.False(t, starting, "a listening server no longer holds the starting lock")
}
