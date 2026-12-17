package log

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"sync"
	"sync/atomic"
	"time"
)

// providerPingInterval is how long an HTTP/2 provider connection may go
// without reading anything before the transport sends a health-check ping.
const providerPingInterval = 15 * time.Second

// providerPingTimeout is how long the transport waits for the ping's ack
// before it closes the connection as dead.
const providerPingTimeout = 15 * time.Second

// deadConnAfter is how long a connection must have read nothing before a
// failed request may close it. A healthy HTTP/2 connection answers a
// health-check ping well within this, so a connection that still carries
// live streams for other requests is never closed under them.
const deadConnAfter = providerPingInterval + providerPingTimeout

// trackStart anchors the monotonic read timestamps of tracked connections.
var trackStart = time.Now()

type readActivityKey struct{}

type streamActivityKey struct{}

// WithReadActivity returns ctx carrying onRead. A provider request made with
// the returned context calls onRead when its response headers arrive and
// again on every read of the response body that yields bytes.
//
// It sits below the SDKs on purpose. Their SSE decoders swallow keep-alives
// (Anthropic's ping event, the comment lines OpenAI-compatible gateways
// send), so a stream that is alive but between content events looks idle to
// anything above them. The bytes on the wire are the only liveness signal
// every provider shares.
func WithReadActivity(ctx context.Context, onRead func()) context.Context {
	return context.WithValue(ctx, readActivityKey{}, onRead)
}

// StreamActivity observes one provider request as it arrives on the wire:
// whether response headers arrived and how many complete SSE events,
// including keep-alive pings the SDKs swallow, have been read. Its methods
// are safe for concurrent use by the transport's reader and a timeout
// watchdog.
type StreamActivity struct {
	mu           sync.Mutex
	headers      bool
	events       int
	lastEventAt  time.Time
	lineHasData  bool
	eventHasData bool
	skipLF       bool
}

// StreamActivitySnapshot is a point-in-time copy of a [StreamActivity].
type StreamActivitySnapshot struct {
	HeadersReceived bool
	EventsReceived  int
	LastEventAt     time.Time
}

// NewStreamActivity returns a fresh stream activity observer.
func NewStreamActivity() *StreamActivity {
	return &StreamActivity{}
}

// WithStreamActivity returns ctx carrying activity for the provider
// request made with it; [activityTransport] updates it from the response
// headers and body bytes.
func WithStreamActivity(ctx context.Context, activity *StreamActivity) context.Context {
	return context.WithValue(ctx, streamActivityKey{}, activity)
}

// Snapshot returns what the request has received so far.
func (a *StreamActivity) Snapshot() StreamActivitySnapshot {
	a.mu.Lock()
	defer a.mu.Unlock()
	return StreamActivitySnapshot{
		HeadersReceived: a.headers,
		EventsReceived:  a.events,
		LastEventAt:     a.lastEventAt,
	}
}

func (a *StreamActivity) observeHeaders() {
	a.mu.Lock()
	a.headers = true
	a.mu.Unlock()
}

// observeBytes parses SSE line breaks to count complete events. An event
// ends with a blank line; keep-alive pings and comment lines are ordinary
// events, so they are counted before the SDKs discard them.
func (a *StreamActivity) observeBytes(p []byte) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, b := range p {
		if a.skipLF {
			a.skipLF = false
			if b == '\n' {
				continue
			}
		}
		switch b {
		case '\r':
			a.lineBreak()
			a.skipLF = true
		case '\n':
			a.lineBreak()
		default:
			a.lineHasData = true
		}
	}
}

// lineBreak records one SSE line break: a blank line terminates the event
// whose content lines came before it. The caller holds a.mu.
func (a *StreamActivity) lineBreak() {
	if a.lineHasData {
		a.lineHasData = false
		a.eventHasData = true
		return
	}
	if a.eventHasData {
		a.eventHasData = false
		a.events++
		a.lastEventAt = time.Now()
	}
}

// activityTransport reports response reads to the callback a request's
// context carries; see [WithReadActivity]. It also evicts pooled connections
// a failed or timed-out request leaves unusable, and drops the pool when the
// network path changes.
type activityTransport struct {
	base          *http.Transport
	conns         *connTracker
	network       *NetworkWatcher
	deadConnAfter time.Duration

	mu      sync.Mutex
	seq     uint64
	origins map[string]struct{}
	stale   map[string]uint64
}

func newActivityTransport(base *http.Transport) *activityTransport {
	t := &activityTransport{
		base:          base,
		conns:         newConnTracker(),
		network:       NewNetworkWatcher(),
		deadConnAfter: deadConnAfter,
		origins:       make(map[string]struct{}),
		stale:         make(map[string]uint64),
	}
	dial := base.DialContext
	if dial == nil {
		var dialer net.Dialer
		dial = dialer.DialContext
	}
	base.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		conn, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		return t.conns.track(conn), nil
	}
	return t
}

func (t *activityTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if change := t.network.Poll(); change.Any() {
		t.dropAll()
	}

	origin := req.URL.Scheme + "://" + req.URL.Host
	t.mu.Lock()
	t.origins[origin] = struct{}{}
	staleSeq, stale := t.stale[origin]
	t.mu.Unlock()
	if stale {
		// Bypass the pool for this attempt: the stale connection may still be
		// visible to the HTTP/2 pool until its read loop notices the close.
		req = req.Clone(req.Context())
		req.Close = true
	}

	var conns []net.Conn
	trace := &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if info.Conn != nil {
				conns = append(conns, info.Conn)
			}
		},
	}
	reqCtx := req.Context()
	req = req.WithContext(httptrace.WithClientTrace(reqCtx, trace))

	evict := sync.OnceFunc(func() {
		if canceledByCaller(reqCtx) {
			return
		}
		t.evict(origin, conns)
	})
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		evict()
		return resp, err
	}

	onRead, hasReadActivity := req.Context().Value(readActivityKey{}).(func())
	activity, _ := req.Context().Value(streamActivityKey{}).(*StreamActivity)
	if activity != nil {
		activity.observeHeaders()
	}
	switch {
	case hasReadActivity || activity != nil:
		if hasReadActivity {
			onRead()
		}
		resp.Body = &activityBody{
			body:     evictBody{ReadCloser: resp.Body, onError: evict},
			onRead:   onRead,
			activity: activity,
		}
	default:
		resp.Body = &evictBody{ReadCloser: resp.Body, onError: evict}
	}
	if stale {
		t.clearStale(origin, staleSeq)
	}
	return resp, nil
}

// canceledByCaller reports whether ctx was cancelled by its owner rather than
// by a deadline or a timeout cause. Such a request only resets its own
// stream; the connection under it is healthy and may carry other requests.
func canceledByCaller(ctx context.Context) bool {
	if ctx.Err() == nil {
		return false
	}
	return !errors.Is(context.Cause(ctx), context.DeadlineExceeded)
}

// evict marks a failed request's origin stale so the next attempt dials fresh
// instead of waiting out the pool, and closes the connections it ran on that
// have gone silent. HTTP/2 multiplexes every concurrent request to an origin
// over one connection, so closing one that is still reading would fail every
// other in-flight request on it.
func (t *activityTransport) evict(origin string, conns []net.Conn) {
	for _, conn := range conns {
		if tracked, ok := trackedConnOf(conn); ok && tracked.readIdle() >= t.deadConnAfter {
			_ = conn.Close()
		}
	}
	t.base.CloseIdleConnections()
	t.mu.Lock()
	t.seq++
	t.stale[origin] = t.seq
	t.mu.Unlock()
}

func (t *activityTransport) dropAll() {
	t.conns.closeAll()
	t.base.CloseIdleConnections()
	t.mu.Lock()
	t.seq++
	for origin := range t.origins {
		t.stale[origin] = t.seq
	}
	t.mu.Unlock()
}

func (t *activityTransport) clearStale(origin string, seq uint64) {
	t.mu.Lock()
	if t.stale[origin] == seq {
		delete(t.stale, origin)
	}
	t.mu.Unlock()
}

// connTracker keeps every connection dialled through a transport so a
// network change can close them, including ones a context cancellation left
// alive in a pool.
type connTracker struct {
	mu    sync.Mutex
	conns map[net.Conn]struct{}
}

func newConnTracker() *connTracker {
	return &connTracker{conns: make(map[net.Conn]struct{})}
}

func (t *connTracker) track(conn net.Conn) net.Conn {
	tracked := &trackedConn{Conn: conn, tracker: t}
	tracked.markRead()
	t.mu.Lock()
	t.conns[tracked] = struct{}{}
	t.mu.Unlock()
	return tracked
}

func (t *connTracker) remove(conn net.Conn) {
	t.mu.Lock()
	delete(t.conns, conn)
	t.mu.Unlock()
}

func (t *connTracker) closeAll() {
	t.mu.Lock()
	conns := make([]net.Conn, 0, len(t.conns))
	for conn := range t.conns {
		conns = append(conns, conn)
	}
	clear(t.conns)
	t.mu.Unlock()
	for _, conn := range conns {
		_ = conn.Close()
	}
}

type trackedConn struct {
	net.Conn
	tracker  *connTracker
	lastRead atomic.Int64
}

// trackedConnOf returns the tracked connection under conn, unwrapping the TLS
// layer the transport puts on top of a dialled connection.
func trackedConnOf(conn net.Conn) (*trackedConn, bool) {
	if wrapper, ok := conn.(interface{ NetConn() net.Conn }); ok {
		conn = wrapper.NetConn()
	}
	tracked, ok := conn.(*trackedConn)
	return tracked, ok
}

func (c *trackedConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	if n > 0 {
		c.markRead()
	}
	return n, err
}

func (c *trackedConn) markRead() {
	c.lastRead.Store(int64(time.Since(trackStart)))
}

func (c *trackedConn) readIdle() time.Duration {
	return time.Since(trackStart) - time.Duration(c.lastRead.Load())
}

func (c *trackedConn) Close() error {
	err := c.Conn.Close()
	c.tracker.remove(c)
	return err
}

type evictBody struct {
	io.ReadCloser
	onError func()
}

func (b *evictBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		b.onError()
	}
	return n, err
}

type activityBody struct {
	body     evictBody
	onRead   func()
	activity *StreamActivity
}

func (b *activityBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if n > 0 {
		if b.activity != nil {
			b.activity.observeBytes(p[:n])
		}
		if b.onRead != nil {
			b.onRead()
		}
	}
	return n, err
}

func (b *activityBody) Close() error {
	return b.body.Close()
}
