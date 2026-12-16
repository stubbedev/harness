package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/fantasy"
	"github.com/stubbedev/harness/internal/log"
)

// requestTimeoutDiagnostics records what a timed-out stream had received
// when the idle timer fired, so a slow first byte can be told apart from a
// stall after the response started.
type requestTimeoutDiagnostics struct {
	headersReceived  bool
	eventsReceived   int
	lastEventAge     time.Duration
	inToolUse        bool
	inputTokens      int64
	inputTokensKnown bool
}

// requestTimeoutError reports that an LLM request exhausted its configured
// request_timeout budget. For streaming requests this is an idle timeout:
// it only fires when the provider sends nothing for the whole window, so a
// slow but actively streaming response is never killed. It wraps the
// underlying error so callers can still match [context.DeadlineExceeded]
// through the chain.
type requestTimeoutError struct {
	timeout     time.Duration
	idle        bool
	cause       error
	diagnostics atomic.Pointer[requestTimeoutDiagnostics]
}

func (e *requestTimeoutError) Error() string {
	msg := fmt.Sprintf("LLM request timed out after %s", e.timeout)
	if e.idle {
		msg = fmt.Sprintf("LLM stream received no data for %s", e.timeout)
	}
	if e.cause != nil {
		return fmt.Sprintf("%s: %v", msg, e.cause)
	}
	return msg
}

func (e *requestTimeoutError) Unwrap() error { return e.cause }

// IsRetryable reports that a timeout harness imposed while the parent
// context was still alive is a transient failure worth retrying on a fresh
// connection. A parent cancellation never produces this error type.
func (e *requestTimeoutError) IsRetryable() bool { return true }

// userMessage explains the timeout in the UI. A timeout only fires after
// retries are exhausted (or disabled), so it reports the provider or network
// failing to respond rather than blaming the model or suggesting a longer
// limit.
func (e *requestTimeoutError) userMessage() string {
	if e.idle {
		return fmt.Sprintf("The provider or network stopped responding: no data was received for %s.", e.timeout)
	}
	return fmt.Sprintf("The provider or network stopped responding within %s.", e.timeout)
}

// logFields returns structured log fields describing the timeout and, for
// a timed-out stream, what had arrived when the idle timer fired.
func (e *requestTimeoutError) logFields() []any {
	fields := []any{
		"timeout", e.timeout.String(),
		"idle", e.idle,
	}
	d := e.diagnostics.Load()
	if d == nil {
		return fields
	}
	fields = append(fields,
		"headers_received", d.headersReceived,
		"events_received", d.eventsReceived,
	)
	if d.eventsReceived > 0 {
		fields = append(fields, "last_event_age", d.lastEventAge.String())
	}
	fields = append(fields, "in_tool_use", d.inToolUse)
	if d.inputTokensKnown {
		fields = append(fields, "input_tokens", d.inputTokens)
	}
	return fields
}

// timeoutLogFields extracts timeout diagnostics from err, including a
// timeout wrapped in a [fantasy.RetryError].
func timeoutLogFields(err error) ([]any, bool) {
	timeoutErr, ok := errors.AsType[*requestTimeoutError](err)
	if !ok {
		return nil, false
	}
	return timeoutErr.logFields(), true
}

type requestInputTokensKey struct{}

// withRequestInputTokens attaches the step's projected input token count
// when the context-window guard computed it.
func withRequestInputTokens(ctx context.Context, tokens int64, known bool) context.Context {
	if !known {
		return ctx
	}
	return context.WithValue(ctx, requestInputTokensKey{}, tokens)
}

func requestInputTokensFromContext(ctx context.Context) (int64, bool) {
	tokens, ok := ctx.Value(requestInputTokensKey{}).(int64)
	return tokens, ok
}

// streamToolState tracks whether the stream currently has an open tool_use
// input block, so a timeout can report it.
type streamToolState struct {
	mu   sync.Mutex
	open map[string]struct{}
}

func newStreamToolState() *streamToolState {
	return &streamToolState{open: make(map[string]struct{})}
}

func (s *streamToolState) observe(partType fantasy.StreamPartType, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch partType {
	case fantasy.StreamPartTypeToolInputStart:
		s.open[id] = struct{}{}
	case fantasy.StreamPartTypeToolInputEnd, fantasy.StreamPartTypeToolCall:
		delete(s.open, id)
	default:
	}
}

func (s *streamToolState) inToolUse() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.open) > 0
}

// requestTimeoutModel wraps a [fantasy.LanguageModel] so requests are
// bounded by the configured request_timeout. Non-streaming calls get a hard
// per-request deadline, applied per call so fantasy's retry loop gives every
// attempt a fresh budget — the same per-request semantics the provider SDKs
// expose. Streams instead get an idle timeout: the budget resets whenever a
// part arrives and only fires when the provider goes silent, so a slow but
// actively streaming response is never aborted.
type requestTimeoutModel struct {
	fantasy.LanguageModel
	timeout time.Duration
	clock   idleClock
}

// newRequestTimeoutModel bounds each request to m with the given timeout. A
// timeout of zero or less, or a nil model, returns m unchanged.
func newRequestTimeoutModel(m fantasy.LanguageModel, timeout time.Duration) fantasy.LanguageModel {
	if m == nil || timeout <= 0 {
		return m
	}
	return requestTimeoutModel{LanguageModel: m, timeout: timeout}
}

// wrapTimedOut replaces err with the requestTimeoutError when this model's
// own deadline fired. Other errors — user cancellation, outer deadlines,
// provider failures — pass through unchanged. Cancellation errors caused by
// our own timer keep the [context.DeadlineExceeded] cause timeoutErr is
// created with, so callers never mistake a timeout for a user cancellation.
// An error that already carries timeoutErr, as net/http reports a read
// canceled with that cause, is returned as is: making it timeoutErr's own
// cause would loop the chain.
func wrapTimedOut(ctx context.Context, timeoutErr *requestTimeoutError, err error) error {
	if err == nil || !errors.Is(context.Cause(ctx), timeoutErr) {
		return err
	}
	switch {
	case errors.Is(err, timeoutErr):
		return err
	case errors.Is(err, context.Canceled):
		return timeoutErr
	default:
		timeoutErr.cause = err
		return timeoutErr
	}
}

// Generate implements [fantasy.LanguageModel]. The request gets a hard
// deadline: there is no incremental progress signal, so the whole call must
// finish within the budget.
func (m requestTimeoutModel) Generate(ctx context.Context, call fantasy.Call) (*fantasy.Response, error) {
	timeoutErr := &requestTimeoutError{timeout: m.timeout, cause: context.DeadlineExceeded}
	ctx, cancel := context.WithTimeoutCause(ctx, m.timeout, timeoutErr)
	defer cancel()
	resp, err := m.LanguageModel.Generate(ctx, call)
	return resp, wrapTimedOut(ctx, timeoutErr, err)
}

// Stream implements [fantasy.LanguageModel].
//
// The stream is consumed after Stream returns, so the timer must outlive
// this call: it fires only after timeout seconds without any activity, and
// is released when iteration ends, whether the stream finishes, breaks, or
// the idle timeout aborts it. Both the initial connection and gaps between
// parts share the same budget.
//
// Activity is a stream part or any bytes read off the response. The second
// is what keeps a long tool call alive: providers can go a minute without a
// content event while they buffer its arguments, and the keep-alives they
// send meanwhile never reach fantasy as parts.
func (m requestTimeoutModel) Stream(ctx context.Context, call fantasy.Call) (fantasy.StreamResponse, error) {
	timeoutErr := &requestTimeoutError{timeout: m.timeout, idle: true, cause: context.DeadlineExceeded}
	inputTokens, inputTokensKnown := requestInputTokensFromContext(ctx)
	activity := log.NewStreamActivity()
	toolState := newStreamToolState()
	ctx, cancel := context.WithCancelCause(ctx)
	clock := m.clock
	if clock == nil {
		clock = systemIdleClock{}
	}
	idle := newIdleTimer(m.timeout, func() {
		diag := &requestTimeoutDiagnostics{
			inToolUse:        toolState.inToolUse(),
			inputTokens:      inputTokens,
			inputTokensKnown: inputTokensKnown,
		}
		snap := activity.Snapshot()
		diag.headersReceived = snap.HeadersReceived
		diag.eventsReceived = snap.EventsReceived
		if snap.EventsReceived > 0 {
			diag.lastEventAge = time.Since(snap.LastEventAt)
		}
		timeoutErr.diagnostics.Store(diag)
		slog.Warn("LLM stream idle timeout fired", timeoutErr.logFields()...)
		cancel(timeoutErr)
	}, clock)
	ctx = log.WithReadActivity(ctx, idle.reset)
	ctx = log.WithStreamActivity(ctx, activity)

	inner, err := m.LanguageModel.Stream(ctx, call)
	if err != nil {
		idle.stop()
		cancel(nil)
		return nil, wrapTimedOut(ctx, timeoutErr, err)
	}
	return func(yield func(fantasy.StreamPart) bool) {
		defer idle.stop()
		defer cancel(nil)
		inner(func(part fantasy.StreamPart) bool {
			idle.reset()
			toolState.observe(part.Type, part.ID)
			part.Error = wrapTimedOut(ctx, timeoutErr, part.Error)
			return yield(part)
		})
	}, nil
}

// idleClock is the idle timer's view of time and timers. now returns both
// the wall and monotonic readings so tests can simulate a suspend, where
// the wall clock advances while the monotonic clock pauses; afterFunc arms
// f to run after d.
type idleClock interface {
	now() (wall, mono time.Time)
	afterFunc(d time.Duration, f func()) timerHandle
}

// timerHandle is the subset of [time.Timer] the idle timer needs.
type timerHandle interface {
	Stop() bool
}

type systemIdleClock struct{}

func (systemIdleClock) now() (time.Time, time.Time) {
	now := time.Now()
	return now.Round(0), now
}

func (systemIdleClock) afterFunc(d time.Duration, f func()) timerHandle {
	return time.AfterFunc(d, f)
}

// idleTimer fires once its timeout passes without a reset. Resets come from
// the stream's consumer and from the transport's reader goroutine at once,
// and one that lands after stop must not re-arm a finished stream's timer.
//
// Suspend time does not count against the timeout: when a timer wakes up,
// it checks the monotonic clock, which pauses across suspend, and re-arms
// for the awake time still left instead of firing on a wall-clock gap.
type idleTimer struct {
	timeout time.Duration
	fire    func()
	clock   idleClock

	mu      sync.Mutex
	timer   timerHandle
	stopped bool
	last    time.Time
	seq     uint64
}

func newIdleTimer(timeout time.Duration, fire func(), clock idleClock) *idleTimer {
	t := &idleTimer{timeout: timeout, fire: fire, clock: clock}
	t.last = t.awakeNow()
	t.mu.Lock()
	t.schedule(timeout)
	t.mu.Unlock()
	return t
}

func (t *idleTimer) awakeNow() time.Time {
	_, mono := t.clock.now()
	return mono
}

// schedule arms the next check, stopping any timer already pending. The
// caller holds t.mu.
func (t *idleTimer) schedule(d time.Duration) {
	t.seq++
	seq := t.seq
	if t.timer != nil {
		t.timer.Stop()
	}
	t.timer = t.clock.afterFunc(d, func() { t.expire(seq) })
}

// expire only fires the callback when the timeout was actually spent awake
// since the last reset; a timer that woke from suspend is re-armed for the
// remaining awake budget instead.
func (t *idleTimer) expire(seq uint64) {
	t.mu.Lock()
	if t.stopped || seq != t.seq {
		t.mu.Unlock()
		return
	}
	elapsed := t.awakeNow().Sub(t.last)
	if elapsed < t.timeout {
		t.schedule(min(t.timeout-elapsed, t.timeout))
		t.mu.Unlock()
		return
	}
	t.stopped = true
	t.timer = nil
	t.mu.Unlock()
	t.fire()
}

func (t *idleTimer) reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped {
		return
	}
	t.last = t.awakeNow()
	t.schedule(t.timeout)
}

func (t *idleTimer) stop() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.stopped = true
	if t.timer != nil {
		t.timer.Stop()
		t.timer = nil
	}
}
