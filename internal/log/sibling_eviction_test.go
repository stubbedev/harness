package log

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	streamPath     = "/stream"
	hangPath       = "/hang"
	streamChunks   = 40
	streamInterval = 20 * time.Millisecond
)

var errNotHTTP2 = errors.New("stream request was not served over HTTP/2")

func newSiblingServer(t *testing.T, newConns *atomic.Int64, hangReached chan<- struct{}) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case streamPath:
			w.WriteHeader(http.StatusOK)
			for range streamChunks {
				_, _ = io.WriteString(w, "x")
				w.(http.Flusher).Flush()
				select {
				case <-time.After(streamInterval):
				case <-r.Context().Done():
					return
				}
			}
		case hangPath:
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			hangReached <- struct{}{}
			<-r.Context().Done()
		}
	}))
	server.EnableHTTP2 = true
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func startStream(t *testing.T, client *http.Client, server *httptest.Server) <-chan error {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+streamPath, nil)
	require.NoError(t, err)
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		resp, err := client.Do(req)
		close(started)
		if err != nil {
			done <- err
			return
		}
		defer resp.Body.Close()
		if resp.ProtoMajor != 2 {
			done <- errNotHTTP2
			return
		}
		body, err := io.ReadAll(resp.Body)
		if err == nil && len(body) != streamChunks {
			err = io.ErrUnexpectedEOF
		}
		done <- err
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("stream request got no response")
	}
	return done
}

func hangUntilDone(t *testing.T, ctx context.Context, client *http.Client, server *httptest.Server, hangReached <-chan struct{}) <-chan error {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+hangPath, nil)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		resp, err := client.Do(req)
		if err != nil {
			done <- err
			return
		}
		defer resp.Body.Close()
		_, err = io.ReadAll(resp.Body)
		done <- err
	}()
	select {
	case <-hangReached:
	case <-time.After(5 * time.Second):
		t.Fatal("hanging request never reached the server")
	}
	return done
}

func requireStreamCompletes(t *testing.T, stream <-chan error) {
	t.Helper()
	select {
	case err := <-stream:
		require.NoError(t, err, "a sibling request's failure must not tear down the shared HTTP/2 connection")
	case <-time.After(10 * time.Second):
		t.Fatal("stream did not finish")
	}
}

func TestProviderTransportKeepsSiblingStreamWhenOneRequestIsCancelled(t *testing.T) {
	t.Parallel()

	var newConns atomic.Int64
	hangReached := make(chan struct{}, 1)
	server := newSiblingServer(t, &newConns, hangReached)
	transport := newTestH2Transport(t, server)
	transport.deadConnAfter = 0
	client := &http.Client{Transport: transport}

	stream := startStream(t, client, server)
	ctx, cancel := context.WithCancel(t.Context())
	hang := hangUntilDone(t, ctx, client, server, hangReached)
	cancel()
	require.ErrorIs(t, <-hang, context.Canceled)

	requireStreamCompletes(t, stream)
	require.Equal(t, int64(1), newConns.Load(), "both requests share one HTTP/2 connection")
}

func TestProviderTransportKeepsLiveConnectionWhenSiblingTimesOut(t *testing.T) {
	t.Parallel()

	var newConns atomic.Int64
	hangReached := make(chan struct{}, 1)
	server := newSiblingServer(t, &newConns, hangReached)
	transport := newTestH2Transport(t, server)
	transport.deadConnAfter = 10 * streamInterval
	client := &http.Client{Transport: transport}

	stream := startStream(t, client, server)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	hang := hangUntilDone(t, ctx, client, server, hangReached)
	require.ErrorIs(t, <-hang, context.DeadlineExceeded)

	requireStreamCompletes(t, stream)
	require.Equal(t, int64(1), newConns.Load(), "both requests share one HTTP/2 connection")
}

func TestDefaultPathSignatureIgnoresInterfacesOffTheDefaultRoute(t *testing.T) {
	t.Parallel()

	const header = "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\tMTU\tWindow\tIRTT\n"
	table := func(gateway string, extra ...string) string {
		lines := []string{
			"wlan0\t00000000\t" + gateway + "\t0003\t0\t0\t600\t00000000\t0\t0\t0",
			"wlan0\t0000A8C0\t00000000\t0001\t0\t0\t600\t00FFFFFF\t0\t0\t0",
		}
		return header + strings.Join(append(lines, extra...), "\n") + "\n"
	}
	addrs := map[string]string{"wlan0": "192.168.1.10/24", "veth1": "172.17.0.1/16"}
	addrsOf := func(name string) string { return addrs[name] }

	base := defaultPathSignature(table("0101A8C0"), addrsOf)

	withContainer := table("0101A8C0", "br-1\t000011AC\t00000000\t0001\t0\t0\t0\t0000FFFF\t0\t0\t0")
	addrs["veth1"] = "172.18.0.1/16"
	require.Equal(t, base, defaultPathSignature(withContainer, addrsOf),
		"container bridges and veths off the default route are not a network change")

	require.NotEqual(t, base, defaultPathSignature(table("FE01A8C0"), addrsOf),
		"a new default gateway is a network change")

	addrs["wlan0"] = "10.0.0.5/24"
	require.NotEqual(t, base, defaultPathSignature(table("0101A8C0"), addrsOf),
		"a new address on the default route's interface is a network change")
}
