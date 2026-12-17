package log

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func newH2TLSServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	return server
}

func newTestH2Transport(t *testing.T, server *httptest.Server) *activityTransport {
	t.Helper()
	transport := newProviderTransport(false)
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	transport.base.TLSClientConfig = &tls.Config{
		RootCAs:    pool,
		MinVersion: tls.VersionTLS12,
	}
	transport.deadConnAfter = 100 * time.Millisecond
	t.Cleanup(func() {
		transport.conns.closeAll()
		transport.base.CloseIdleConnections()
	})
	return transport
}

func TestProviderTransportEvictsFrozenHTTP2Connection(t *testing.T) {
	t.Parallel()

	reached := make(chan struct{})
	var reachedOnce sync.Once
	released := make(chan struct{})
	var releaseOnce sync.Once

	var requests atomic.Int64
	server := newH2TLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			reachedOnce.Do(func() { close(reached) })
			<-released
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(func() { releaseOnce.Do(func() { close(released) }) })

	proxy := startFreezingProxy(t, server.Listener.Addr().String())
	transport := newTestH2Transport(t, server)
	client := &http.Client{Transport: transport}

	ctx1, cancel1 := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel1()
	req1, err := http.NewRequestWithContext(ctx1, http.MethodGet, "https://"+proxy.addr()+"/", nil)
	require.NoError(t, err)
	errCh := make(chan error, 1)
	go func() {
		resp, err := client.Do(req1)
		if resp != nil {
			resp.Body.Close()
		}
		errCh <- err
	}()

	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("first request never reached the server")
	}
	proxy.freezeFirst()
	select {
	case err := <-errCh:
		require.Error(t, err)
		require.ErrorIs(t, err, context.DeadlineExceeded)
	case <-time.After(5 * time.Second):
		t.Fatal("first request did not time out")
	}

	ctx2, cancel2 := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel2()
	req2, err := http.NewRequestWithContext(ctx2, http.MethodGet, "https://"+proxy.addr()+"/", nil)
	require.NoError(t, err)
	resp, err := client.Do(req2)
	require.NoError(t, err, "the next request must dial a fresh connection instead of reusing the frozen one")
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	require.Equal(t, "ok", string(body))
	require.Equal(t, 2, resp.ProtoMajor)
	require.GreaterOrEqual(t, proxy.accepted.Load(), int64(2))
}

func TestProviderTransportEvictsConnectionAfterBodyIdleTimeout(t *testing.T) {
	t.Parallel()

	reached := make(chan struct{})
	var reachedOnce sync.Once
	released := make(chan struct{})
	var releaseOnce sync.Once

	var requests atomic.Int64
	server := newH2TLSServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
			reachedOnce.Do(func() { close(reached) })
			<-released
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(func() { releaseOnce.Do(func() { close(released) }) })

	proxy := startFreezingProxy(t, server.Listener.Addr().String())
	transport := newTestH2Transport(t, server)
	client := &http.Client{Transport: transport}

	ctx1, cancel1 := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel1()
	req1, err := http.NewRequestWithContext(ctx1, http.MethodGet, "https://"+proxy.addr()+"/", nil)
	require.NoError(t, err)
	resp1, err := client.Do(req1)
	require.NoError(t, err)
	select {
	case <-reached:
	case <-time.After(5 * time.Second):
		t.Fatal("first request never reached the server")
	}
	_, err = io.ReadAll(resp1.Body)
	resp1.Body.Close()
	require.Error(t, err)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	proxy.freezeFirst()

	ctx2, cancel2 := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel2()
	req2, err := http.NewRequestWithContext(ctx2, http.MethodGet, "https://"+proxy.addr()+"/", nil)
	require.NoError(t, err)
	resp2, err := client.Do(req2)
	require.NoError(t, err, "the retry must never reuse a connection whose body timed out")
	defer resp2.Body.Close()
	body, err := io.ReadAll(resp2.Body)
	require.NoError(t, err)
	require.Equal(t, "ok", string(body))
	require.Equal(t, 2, resp2.ProtoMajor)
}

func TestProviderTransportDropsPooledConnectionsOnNetworkChange(t *testing.T) {
	t.Parallel()

	var newConns atomic.Int64
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "ok")
	}))
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			newConns.Add(1)
		}
	}
	server.Start()
	t.Cleanup(server.Close)

	var sig atomic.Value
	sig.Store("before")
	transport := newProviderTransport(false)
	transport.network = newNetworkWatcher(
		func() string { return sig.Load().(string) },
		systemClock,
	)
	t.Cleanup(func() {
		transport.conns.closeAll()
		transport.base.CloseIdleConnections()
	})
	client := &http.Client{Transport: transport}

	do := func() {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL, nil)
		require.NoError(t, err)
		resp, err := client.Do(req)
		require.NoError(t, err)
		_, err = io.Copy(io.Discard, resp.Body)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
	}

	do()
	require.Equal(t, int64(1), newConns.Load(), "first request opens one connection")
	do()
	require.Equal(t, int64(1), newConns.Load(), "healthy keep-alive connection is reused")

	sig.Store("after")
	do()
	require.Equal(t, int64(2), newConns.Load(), "a network change must drop the pooled connection")
}

type freezeGate struct {
	frozen atomic.Bool
}

type freezingProxy struct {
	ctx      context.Context
	ln       net.Listener
	target   string
	done     chan struct{}
	first    atomic.Pointer[freezeGate]
	accepted atomic.Int64

	mu    sync.Mutex
	conns []net.Conn
	wg    sync.WaitGroup
}

func startFreezingProxy(t *testing.T, target string) *freezingProxy {
	t.Helper()
	ctx := t.Context()
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	p := &freezingProxy{
		ctx:    ctx,
		ln:     ln,
		target: target,
		done:   make(chan struct{}),
	}
	p.wg.Go(p.acceptLoop)
	t.Cleanup(func() {
		_ = ln.Close()
		close(p.done)
		p.mu.Lock()
		conns := append([]net.Conn(nil), p.conns...)
		p.mu.Unlock()
		for _, conn := range conns {
			_ = conn.Close()
		}
		p.wg.Wait()
	})
	return p
}

func (p *freezingProxy) addr() string {
	return p.ln.Addr().String()
}

func (p *freezingProxy) freezeFirst() {
	if gate := p.first.Load(); gate != nil {
		gate.frozen.Store(true)
	}
}

func (p *freezingProxy) acceptLoop() {
	for {
		client, err := p.ln.Accept()
		if err != nil {
			return
		}
		isFirst := p.accepted.Add(1) == 1
		p.wg.Go(func() {
			p.serve(client, isFirst)
		})
	}
}

func (p *freezingProxy) addConn(conn net.Conn) {
	p.mu.Lock()
	p.conns = append(p.conns, conn)
	p.mu.Unlock()
}

func (p *freezingProxy) serve(client net.Conn, isFirst bool) {
	defer client.Close()
	backend, err := (&net.Dialer{}).DialContext(p.ctx, "tcp", p.target)
	if err != nil {
		return
	}
	defer backend.Close()
	p.addConn(client)
	p.addConn(backend)

	gate := &freezeGate{}
	if isFirst {
		p.first.Store(gate)
	}

	done := make(chan struct{}, 2)
	go func() {
		copyUntilFrozen(backend, client, gate, p.done)
		done <- struct{}{}
	}()
	go func() {
		copyUntilFrozen(client, backend, gate, p.done)
		done <- struct{}{}
	}()
	select {
	case <-done:
	case <-p.done:
	}
	_ = client.Close()
	_ = backend.Close()
	<-done
}

func copyUntilFrozen(dst, src net.Conn, gate *freezeGate, done <-chan struct{}) {
	buf := make([]byte, 32*1024)
	for {
		if gate.frozen.Load() {
			<-done
			return
		}
		n, err := src.Read(buf)
		if gate.frozen.Load() {
			<-done
			return
		}
		if n > 0 {
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}
