package tools

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/term"
)

// holdShellOpen replaces the shell launcher for one test: the call blocks
// until the returned release channel is closed, then returns the given
// error. Every open made during the test goes through it.
func holdShellOpen(t *testing.T, err error) (entered chan struct{}, release func()) {
	t.Helper()

	original := startShell
	entered = make(chan struct{}, 8)
	gate := make(chan struct{})
	startShell = func(string, string, []string, ...string) (*term.Session, error) {
		entered <- struct{}{}
		<-gate
		return nil, err
	}
	t.Cleanup(func() { startShell = original })

	var once bool
	return entered, func() {
		if !once {
			once = true
			close(gate)
		}
	}
}

func newOpeningRunner(t *testing.T) *ptyRunner {
	t.Helper()

	r := &ptyRunner{shell: "/bin/sh", cwd: t.TempDir()}
	t.Cleanup(r.Close)
	return r
}

// TestTerminalAbandonsAnOpenItIsWaitingOn pins the failure this issue is
// about: a call that needs the shell while another is opening it must be
// able to give up at its own deadline. It used to wait on the state lock
// the opener holds, so its deadline could pass unnoticed and the command
// was reported as having printed nothing.
func TestTerminalAbandonsAnOpenItIsWaitingOn(t *testing.T) {
	// Not parallel: it replaces the package's shell launcher.
	entered, release := holdShellOpen(t, errors.New("no shell today"))
	defer release()

	r := newOpeningRunner(t)
	opening := make(chan error, 1)
	go func() {
		_, err := r.terminal(context.Background())
		opening <- err
	}()
	<-entered

	// The second call finds the open in flight and must not wait past its
	// own deadline for it.
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	_, err := r.terminal(ctx)
	elapsed := time.Since(started)

	require.ErrorIs(t, err, context.DeadlineExceeded, "the wait ends at the caller's deadline")
	require.Contains(t, err.Error(), "did not open", "and says what it was waiting for")
	require.Less(t, elapsed, 5*time.Second, "the abandoned wait took %s", elapsed)

	release()
	<-opening
}

// TestTerminalReportsTheOpenItJoined pins the other half: a call that
// waits for someone else's open gets that open's outcome. A failed open
// used to be logged and then silently retried by the next call, which
// reported the command as having printed nothing.
func TestTerminalReportsTheOpenItJoined(t *testing.T) {
	// Not parallel: it replaces the package's shell launcher.
	wantErr := errors.New("the shell could not start")
	entered, release := holdShellOpen(t, wantErr)
	defer release()

	r := newOpeningRunner(t)
	joining := make(chan error, 1)
	opening := make(chan error, 1)
	go func() {
		_, err := r.terminal(context.Background())
		opening <- err
	}()
	<-entered
	go func() {
		_, err := r.terminal(context.Background())
		joining <- err
	}()

	release()

	require.ErrorIs(t, <-opening, wantErr, "the opener reports why the shell did not start")
	require.ErrorIs(t, <-joining, wantErr, "and so does the call that joined it")
}

// TestTerminalOpensOneShellForConcurrentCallers pins that a caller
// needing a session joins the open already under way instead of launching
// a shell of its own. The count is taken while the open is held, so an
// implementation that opened per caller shows up as more than one.
func TestTerminalOpensOneShellForConcurrentCallers(t *testing.T) {
	// Not parallel: it replaces the package's shell launcher.
	var opens atomic.Int32
	original := startShell
	gate := make(chan struct{})
	entered := make(chan struct{}, 8)
	startShell = func(string, string, []string, ...string) (*term.Session, error) {
		opens.Add(1)
		entered <- struct{}{}
		<-gate
		return nil, errors.New("nope")
	}
	t.Cleanup(func() { startShell = original })

	r := newOpeningRunner(t)
	errs := make(chan error, 4)
	go func() {
		_, err := r.terminal(context.Background())
		errs <- err
	}()
	<-entered
	for range 3 {
		go func() {
			_, err := r.terminal(context.Background())
			errs <- err
		}()
	}

	time.Sleep(50 * time.Millisecond)
	require.Equal(t, int32(1), opens.Load(), "one shell, however many callers needed it")

	close(gate)
	for range 4 {
		require.Error(t, <-errs)
	}
	require.Equal(t, int32(1), opens.Load(), "and the waiters took the one open's outcome")
}
