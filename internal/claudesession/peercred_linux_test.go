//go:build linux

package claudesession

import (
	"context"
	"net"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/sockettest"
)

func TestIdentifyPeerReadsThisProcess(t *testing.T) {
	t.Parallel()
	socket := sockettest.Path(t, "peer.sock")
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	defer func() { _ = listener.Close() }()

	var dialer net.Dialer
	client, err := dialer.DialContext(t.Context(), "unix", socket)
	require.NoError(t, err)
	defer client.Close()

	server, err := listener.(*net.UnixListener).Accept()
	require.NoError(t, err)
	defer server.Close()

	identity, ok := identifyPeer(server)
	require.True(t, ok, "a unix connection carries the credentials of the process on the other end")
	require.Equal(t, os.Getuid(), identity.uid)
	require.Equal(t, os.Getpid(), identity.pid)
}

// TestInboxRefusesABurstFromOneSender drives the inbox the way a flooding
// peer would, one connection per message, and asserts the process stops
// taking them.
func TestInboxRefusesABurstFromOneSender(t *testing.T) {
	t.Parallel()
	registry := registerFixture(t, RegisterOptions{Name: "harness-burst"})

	received := make(chan Inbound, burstMessages*2)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	go func() {
		_ = registry.Accept(ctx, func(_ context.Context, in Inbound) { received <- in })
	}()

	// One message at a time, with the frame given time to be handled: this
	// is a sender over its budget, not a sender over its connection slots.
	for i := range burstMessages + 2 {
		require.NoError(t, Send(t.Context(), registry.SocketPath(), Message{From: "harness", Text: "flood"}))
		require.Eventually(t, func() bool {
			return len(received) == min(i+1, burstMessages)
		}, 5*time.Second, 10*time.Millisecond, "message %d settles", i+1)
	}

	require.Len(t, received, burstMessages, "a sender past its budget is dropped, not queued")
}

// TestInboxServesABoundedNumberOfConnectionsAtOnce holds connections open
// on the socket and asserts the inbox stops taking new ones once its slots
// are spent, rather than spawning a goroutine per connection.
func TestInboxServesABoundedNumberOfConnectionsAtOnce(t *testing.T) {
	t.Parallel()
	registry := registerFixture(t, RegisterOptions{Name: "harness-slots"})
	acceptInbox(t, registry)

	held := make([]net.Conn, 0, maxInFlight)
	t.Cleanup(func() {
		for _, conn := range held {
			_ = conn.Close()
		}
	})

	for range maxInFlight {
		var dialer net.Dialer
		conn, err := dialer.DialContext(t.Context(), "unix", registry.SocketPath())
		require.NoError(t, err)
		held = append(held, conn)
		// A byte with no frame: the connection stays open, holding its
		// slot, until the read deadline the registry set.
		_, err = conn.Write([]byte(" "))
		require.NoError(t, err)
	}

	require.Eventually(t, func() bool {
		return len(registry.budget.slots) == maxInFlight
	}, 5*time.Second, 10*time.Millisecond, "every slot is held by a connection the peer keeps open")
	require.False(t, registry.budget.enter(), "no further connection is served while the slots are taken")
}
