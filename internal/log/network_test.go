package log

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestNetworkWatcherDetectsNetworkChangeAndResume(t *testing.T) {
	t.Parallel()

	var sig atomic.Value
	sig.Store("a")
	wall := time.Unix(1_000, 0)
	mono := time.Unix(10_000, 0)
	watcher := newNetworkWatcher(
		func() string { return sig.Load().(string) },
		func() (time.Time, time.Time) { return wall, mono },
	)

	require.False(t, watcher.Poll().Any(), "the first poll establishes the baseline")
	require.False(t, watcher.Poll().Any(), "nothing changed")

	sig.Store("b")
	mono = mono.Add(time.Second)
	change := watcher.Poll()
	require.True(t, change.NetworkChanged)
	require.False(t, change.Resumed)

	wall = wall.Add(30 * time.Second)
	mono = mono.Add(time.Second)
	change = watcher.Poll()
	require.False(t, change.NetworkChanged)
	require.True(t, change.Resumed)

	// A wall clock jump that is mostly matched by the monotonic clock is not a
	// suspend, even if the two drift slightly apart.
	wall = wall.Add(6 * time.Second)
	mono = mono.Add(5 * time.Second)
	require.False(t, watcher.Poll().Any())
}

func TestNetworkWatcherWatchReportsChanges(t *testing.T) {
	t.Parallel()

	var sig atomic.Value
	sig.Store("a")
	watcher := newNetworkWatcher(
		func() string { return sig.Load().(string) },
		systemClock,
	)
	require.False(t, watcher.Poll().Any())

	ctx, cancel := context.WithCancel(t.Context())
	events := watcher.Watch(ctx, time.Millisecond)
	sig.Store("b")

	select {
	case change := <-events:
		require.True(t, change.NetworkChanged)
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not report the network change")
	}
	cancel()
	select {
	case _, ok := <-events:
		require.False(t, ok, "the event channel must close on cancel")
	case <-time.After(5 * time.Second):
		t.Fatal("watcher did not close its event channel")
	}
}
