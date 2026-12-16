package agent

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"charm.land/fantasy"
	"charm.land/fantasy/providers/anthropic"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/log"
	"github.com/stubbedev/harness/internal/message"
)

// fakeLanguageModel is a [fantasy.LanguageModel] stub that records the
// context its methods were called with and can be configured with a custom
// stream body.
type fakeLanguageModel struct {
	generateCtx context.Context
	streamCtx   context.Context
	stream      func(yield func(fantasy.StreamPart) bool)
}

func (f *fakeLanguageModel) Generate(ctx context.Context, _ fantasy.Call) (*fantasy.Response, error) {
	f.generateCtx = ctx
	return &fantasy.Response{}, nil
}

func (f *fakeLanguageModel) Stream(ctx context.Context, _ fantasy.Call) (fantasy.StreamResponse, error) {
	f.streamCtx = ctx
	if f.stream == nil {
		return func(yield func(fantasy.StreamPart) bool) {
			yield(fantasy.StreamPart{})
		}, nil
	}
	return f.stream, nil
}

func (f *fakeLanguageModel) GenerateObject(context.Context, fantasy.ObjectCall) (*fantasy.ObjectResponse, error) {
	return &fantasy.ObjectResponse{}, nil
}

func (f *fakeLanguageModel) StreamObject(context.Context, fantasy.ObjectCall) (fantasy.ObjectStreamResponse, error) {
	return nil, nil
}

func (f *fakeLanguageModel) Provider() string { return "fake" }
func (f *fakeLanguageModel) Model() string    { return "fake-model" }

func TestNewRequestTimeoutModel_Disabled(t *testing.T) {
	t.Parallel()

	inner := &fakeLanguageModel{}
	require.Same(t, inner, newRequestTimeoutModel(inner, 0))
	require.Same(t, inner, newRequestTimeoutModel(inner, -time.Second))
}

func TestRequestTimeoutModel_GenerateDeadline(t *testing.T) {
	t.Parallel()

	inner := &fakeLanguageModel{}
	m := newRequestTimeoutModel(inner, 5*time.Minute)

	_, err := m.Generate(t.Context(), fantasy.Call{})
	require.NoError(t, err)

	_, ok := inner.generateCtx.Deadline()
	require.True(t, ok, "Generate should run under a deadline")
}

func TestRequestTimeoutModel_StreamDeadlineOutlivesCall(t *testing.T) {
	t.Parallel()

	inner := &fakeLanguageModel{}
	m := newRequestTimeoutModel(inner, 5*time.Minute)

	stream, err := m.Stream(t.Context(), fantasy.Call{})
	require.NoError(t, err)

	require.NoError(t, inner.streamCtx.Err(), "the idle timer must not fire while the stream is being consumed")

	for range stream {
	}

	require.ErrorIs(t, inner.streamCtx.Err(), context.Canceled, "the stream context should be released after the stream ends")
}

func TestRequestTimeoutModel_StreamAbortsWhenIdle(t *testing.T) {
	t.Parallel()

	inner := &fakeLanguageModel{}
	// A stream that outlives the idle window: it waits for the context to
	// be done and reports what it observed.
	streamObserved := make(chan error, 1)
	inner.stream = func(yield func(fantasy.StreamPart) bool) {
		<-inner.streamCtx.Done()
		streamObserved <- inner.streamCtx.Err()
	}
	m := newRequestTimeoutModel(inner, 10*time.Millisecond)
	stream, err := m.Stream(t.Context(), fantasy.Call{})
	require.NoError(t, err)

	done := make(chan struct{})
	go func() {
		defer close(done)
		for range stream {
		}
	}()

	select {
	case err := <-streamObserved:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(5 * time.Second):
		t.Fatal("stream was not aborted by the idle timeout")
	}
	<-done
}

func TestRequestTimeoutModel_ActiveStreamSurvives(t *testing.T) {
	t.Parallel()

	inner := &fakeLanguageModel{}
	// A stream that keeps sending data: total runtime exceeds the timeout,
	// but every gap is shorter than the idle window, so it must finish.
	inner.stream = func(yield func(fantasy.StreamPart) bool) {
		for range 6 {
			time.Sleep(10 * time.Millisecond)
			if !yield(fantasy.StreamPart{}) {
				return
			}
		}
	}
	m := newRequestTimeoutModel(inner, 25*time.Millisecond)
	stream, err := m.Stream(t.Context(), fantasy.Call{})
	require.NoError(t, err)

	parts := 0
	for part := range stream {
		require.NoError(t, part.Error)
		parts++
	}
	require.Equal(t, 6, parts)
}

// blockingModel blocks until the context is done and then returns the
// context error, the way a hung provider request would.
type blockingModel struct {
	fakeLanguageModel
}

func (b *blockingModel) Generate(ctx context.Context, _ fantasy.Call) (*fantasy.Response, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestRequestTimeoutModel_GenerateReportsTimeout(t *testing.T) {
	t.Parallel()

	m := newRequestTimeoutModel(&blockingModel{}, 10*time.Millisecond)

	_, err := m.Generate(t.Context(), fantasy.Call{})
	require.Error(t, err)

	var timeoutErr *requestTimeoutError
	require.ErrorAs(t, err, &timeoutErr)
	require.Equal(t, 10*time.Millisecond, timeoutErr.timeout)
	require.ErrorIs(t, err, context.DeadlineExceeded, "the deadline must stay detectable through the chain")
	require.Contains(t, err.Error(), "timed out after 10ms")
}

func TestRequestTimeoutModel_StreamReportsTimeout(t *testing.T) {
	t.Parallel()

	inner := &fakeLanguageModel{}
	// A provider stream that fails with the context error once the deadline
	// fires, mirroring how SDKs surface mid-stream aborts.
	inner.stream = func(yield func(fantasy.StreamPart) bool) {
		<-inner.streamCtx.Done()
		yield(fantasy.StreamPart{Error: inner.streamCtx.Err()})
	}
	m := newRequestTimeoutModel(inner, 10*time.Millisecond)
	stream, err := m.Stream(t.Context(), fantasy.Call{})
	require.NoError(t, err)

	var got error
	for part := range stream {
		if part.Error != nil {
			got = part.Error
		}
	}

	var timeoutErr *requestTimeoutError
	require.ErrorAs(t, got, &timeoutErr)
	require.ErrorIs(t, got, context.DeadlineExceeded)
}

func TestRequestTimeoutModel_ParentCancelPassesThrough(t *testing.T) {
	t.Parallel()

	m := newRequestTimeoutModel(&blockingModel{}, 5*time.Minute)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()

	_, err := m.Generate(ctx, fantasy.Call{})
	require.ErrorIs(t, err, context.Canceled)

	var timeoutErr *requestTimeoutError
	require.NotErrorAs(t, err, &timeoutErr, "user cancellation must not be reported as a timeout")
}

func TestRequestTimeoutErrorMessages(t *testing.T) {
	t.Parallel()

	err := &requestTimeoutError{timeout: time.Second}
	require.Equal(t, "LLM request timed out after 1s", err.Error())
	require.True(t, err.IsRetryable())
	require.Contains(t, err.userMessage(), "1s")
	require.Contains(t, err.userMessage(), "provider or network stopped responding")
	require.NotContains(t, err.userMessage(), "request-timeout")

	err.cause = context.DeadlineExceeded
	require.Equal(t, "LLM request timed out after 1s: context deadline exceeded", err.Error())

	idle := &requestTimeoutError{timeout: 2 * time.Second, idle: true}
	require.Equal(t, "LLM stream received no data for 2s", idle.Error())
	require.True(t, idle.IsRetryable())
	require.Contains(t, idle.userMessage(), "provider or network stopped responding")
	require.Contains(t, idle.userMessage(), "2s")
	require.NotContains(t, idle.userMessage(), "stopped sending data")
	require.NotContains(t, idle.userMessage(), "request-timeout")
}

// timeoutOnlyModel streams a single error part shaped exactly like the one
// requestTimeoutModel produces when its deadline fires.
type timeoutOnlyModel struct {
	fakeLanguageModel
}

func (m *timeoutOnlyModel) Stream(context.Context, fantasy.Call) (fantasy.StreamResponse, error) {
	timeoutErr := &requestTimeoutError{timeout: time.Second, idle: true, cause: context.DeadlineExceeded}
	return func(yield func(fantasy.StreamPart) bool) {
		yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeError, Error: timeoutErr})
	}, nil
}

// TestRequestTimeoutRunFinishMessage pins what the user sees when a request
// exhausts its timeout: a "Request timed out" finish that reports the
// provider or network stopped responding, without blaming the model or
// advertising a longer request_timeout as the fix.
func TestRequestTimeoutRunFinishMessage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping on windows for now")
	}

	env := testEnv(t)
	model := &timeoutOnlyModel{}
	agent, err := coderAgent(nil, env, model, model)
	require.NoError(t, err)

	session, err := env.sessions.Create(t.Context(), "timeout session")
	require.NoError(t, err)

	_, err = agent.Run(t.Context(), SessionAgentCall{
		Prompt:          "Hello",
		SessionID:       session.ID,
		MaxOutputTokens: 10000,
	})
	require.Error(t, err)

	msgs, err := env.messages.List(t.Context(), session.ID)
	require.NoError(t, err)

	var finish *message.Finish
	for _, msg := range msgs {
		if msg.Role != message.Assistant {
			continue
		}
		if part := msg.FinishPart(); part != nil {
			finish = part
		}
	}
	require.NotNil(t, finish, "the assistant message should carry a finish part")
	require.Equal(t, message.FinishReasonError, finish.Reason)
	require.Equal(t, "Request timed out", finish.Message)
	require.Contains(t, finish.Details, "provider or network stopped responding")
	require.Contains(t, finish.Details, "1s")
	require.NotContains(t, finish.Details, "stopped sending data")
	require.NotContains(t, finish.Details, "request-timeout")
}

// TestRequestTimeoutModel_PingsKeepToolCallAlive reproduces the stall of
// GitHub issue #129: Anthropic opens a tool_use block, then sends nothing but
// ping events for longer than the idle timeout while it buffers the
// arguments. The SDK drops pings before fantasy sees them, so only the bytes
// on the wire can tell the timer the stream is alive.
func TestRequestTimeoutModel_PingsKeepToolCallAlive(t *testing.T) {
	t.Parallel()

	const idleTimeout = 150 * time.Millisecond
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher := w.(http.Flusher)
		send := func(event, data string) {
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data)
			flusher.Flush()
		}
		send("message_start", `{"type":"message_start","message":{"id":"msg_1","type":"message","role":"assistant","model":"claude-test","content":[],"stop_reason":null,"usage":{"input_tokens":1,"output_tokens":1}}}`)
		send("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"tool_use","id":"toolu_1","name":"write","input":{}}}`)
		for deadline := time.Now().Add(4 * idleTimeout); time.Now().Before(deadline); {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(idleTimeout / 5):
			}
			send("ping", `{"type":"ping"}`)
		}
		send("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"{\"path\":\"a.txt\","}}`)
		send("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"input_json_delta","partial_json":"\"content\":\"hi\"}"}}`)
		send("content_block_stop", `{"type":"content_block_stop","index":0}`)
		send("message_delta", `{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":5}}`)
		send("message_stop", `{"type":"message_stop"}`)
	}))
	t.Cleanup(server.Close)

	provider, err := anthropic.New(
		anthropic.WithAPIKey("test"),
		anthropic.WithBaseURL(server.URL),
		anthropic.WithHTTPClient(log.NewProviderHTTPClient(false, false)),
	)
	require.NoError(t, err)
	model, err := provider.LanguageModel(t.Context(), "claude-test")
	require.NoError(t, err)

	stream, err := newRequestTimeoutModel(model, idleTimeout).Stream(t.Context(), fantasy.Call{
		Prompt: fantasy.Prompt{fantasy.NewUserMessage("write a.txt")},
	})
	require.NoError(t, err)

	var input string
	var finished bool
	for part := range stream {
		require.NoError(t, part.Error)
		switch part.Type {
		case fantasy.StreamPartTypeToolCall:
			input = part.ToolCallInput
		case fantasy.StreamPartTypeFinish:
			finished = true
		}
	}
	require.True(t, finished, "the stream must run to its finish instead of timing out")
	require.JSONEq(t, `{"path":"a.txt","content":"hi"}`, input)
}

// TestRequestTimeoutModel_StreamReportsTimeoutCause covers the error net/http
// gives a read canceled by the idle timer: the context's cause, which is the
// timeout error itself. Wrapping it in itself made Error recurse forever.
func TestRequestTimeoutModel_StreamReportsTimeoutCause(t *testing.T) {
	t.Parallel()

	inner := &fakeLanguageModel{}
	inner.stream = func(yield func(fantasy.StreamPart) bool) {
		<-inner.streamCtx.Done()
		yield(fantasy.StreamPart{Error: fmt.Errorf("read body: %w", context.Cause(inner.streamCtx))})
	}
	m := newRequestTimeoutModel(inner, 10*time.Millisecond)
	stream, err := m.Stream(t.Context(), fantasy.Call{})
	require.NoError(t, err)

	var got error
	for part := range stream {
		if part.Error != nil {
			got = part.Error
		}
	}

	var timeoutErr *requestTimeoutError
	require.ErrorAs(t, got, &timeoutErr)
	require.ErrorIs(t, got, context.DeadlineExceeded)
	require.Equal(t, "read body: LLM stream received no data for 10ms: context deadline exceeded", got.Error())
}

// cutOffToolCallModel opens a write call, streams part of its arguments and
// then fails with the idle timeout, as the stream of GitHub issue #129 did.
type cutOffToolCallModel struct {
	fakeLanguageModel
}

func (m *cutOffToolCallModel) Stream(context.Context, fantasy.Call) (fantasy.StreamResponse, error) {
	timeoutErr := &requestTimeoutError{timeout: time.Second, idle: true, cause: context.DeadlineExceeded}
	return func(yield func(fantasy.StreamPart) bool) {
		_ = yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeToolInputStart, ID: "call-1", ToolCallName: "write"}) &&
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeToolInputDelta, ID: "call-1", ToolCallInput: `{"path":"a.txt","content":"par`}) &&
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeError, Error: timeoutErr})
	}, nil
}

// TestRequestTimeoutCutOffToolCallResult pins what the model is told about a
// call whose arguments the timeout cut off: that it never ran, and why,
// instead of the generic tool failure that read as a broken write.
func TestRequestTimeoutCutOffToolCallResult(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("skipping on windows for now")
	}

	env := testEnv(t)
	model := &cutOffToolCallModel{}
	agent, err := coderAgent(nil, env, model, model)
	require.NoError(t, err)

	session, err := env.sessions.Create(t.Context(), "cut-off tool call session")
	require.NoError(t, err)

	_, err = agent.Run(t.Context(), SessionAgentCall{
		Prompt:          "Write a.txt",
		SessionID:       session.ID,
		MaxOutputTokens: 10000,
	})
	require.Error(t, err)

	msgs, err := env.messages.List(t.Context(), session.ID)
	require.NoError(t, err)

	var calls []message.ToolCall
	var results []message.ToolResult
	for _, msg := range msgs {
		calls = append(calls, msg.ToolCalls()...)
		results = append(results, msg.ToolResults()...)
	}
	require.Len(t, calls, 1)
	require.True(t, calls[0].Finished)
	require.JSONEq(t, `{}`, calls[0].Input, "cut-off arguments are not valid JSON to replay")
	require.Len(t, results, 1)
	require.Equal(t, "call-1", results[0].ToolCallID)
	require.True(t, results[0].IsError)
	require.False(t, results[0].Canceled)
	require.Equal(t,
		"Error: the tool was not run: the response ended before its arguments finished streaming (LLM stream received no data for 1s: context deadline exceeded)",
		results[0].Content)
}

// suspendClock is an idleClock whose timers run on the wall clock, so a
// suspend gap would fire them the instant the system wakes, while its
// monotonic clock pauses across the suspend.
type suspendClock struct {
	mu     sync.Mutex
	wall   time.Time
	mono   time.Time
	timers []*suspendTimer
}

type suspendTimer struct {
	clock   *suspendClock
	at      time.Time
	fn      func()
	stopped bool
}

func newSuspendClock() *suspendClock {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return &suspendClock{wall: start, mono: start}
}

func (c *suspendClock) now() (time.Time, time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.wall, c.mono
}

func (c *suspendClock) afterFunc(d time.Duration, f func()) timerHandle {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &suspendTimer{clock: c, at: c.wall.Add(d), fn: f}
	c.timers = append(c.timers, t)
	return t
}

func (t *suspendTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	if t.stopped {
		return false
	}
	t.stopped = true
	return true
}

func (c *suspendClock) advanceAwake(d time.Duration) {
	c.advance(d, d)
}

func (c *suspendClock) suspend(d time.Duration) {
	c.advance(d, 0)
}

// advance moves both clocks and runs every timer whose wall deadline passed,
// letting a callback arm its replacement before the next due timer runs.
func (c *suspendClock) advance(wall, mono time.Duration) {
	for {
		c.mu.Lock()
		c.wall = c.wall.Add(wall)
		c.mono = c.mono.Add(mono)
		wall, mono = 0, 0
		now := c.wall
		var due *suspendTimer
		pending := c.timers[:0]
		for _, t := range c.timers {
			if t.stopped {
				continue
			}
			if due == nil && !t.at.After(now) {
				due = t
				continue
			}
			pending = append(pending, t)
		}
		c.timers = pending
		c.mu.Unlock()
		if due == nil {
			return
		}
		due.fn()
	}
}

func TestIdleTimer_SuspendDoesNotConsumeBudget(t *testing.T) {
	t.Parallel()

	clock := newSuspendClock()
	fired := 0
	timer := newIdleTimer(60*time.Second, func() { fired++ }, clock)
	defer timer.stop()

	clock.suspend(time.Hour)
	require.Zero(t, fired, "waking from suspend must not expire the idle budget")

	clock.advanceAwake(59 * time.Second)
	require.Zero(t, fired)

	clock.advanceAwake(time.Second)
	require.Equal(t, 1, fired)
}

func TestIdleTimer_BudgetPausesAcrossSuspend(t *testing.T) {
	t.Parallel()

	clock := newSuspendClock()
	fired := 0
	timer := newIdleTimer(60*time.Second, func() { fired++ }, clock)
	defer timer.stop()

	clock.advanceAwake(30 * time.Second)
	clock.suspend(time.Hour)
	require.Zero(t, fired)

	clock.advanceAwake(29 * time.Second)
	require.Zero(t, fired)

	clock.advanceAwake(time.Second)
	require.Equal(t, 1, fired)
}

// timeoutThenAnswerModel stalls each stream until its request timeout
// cancels the context, like a silent network loss, for the first failures
// attempts, then answers. retryHint wraps the timeout in a transient
// ProviderError with a short retry-after so agent-level tests exercise the
// full retry loop without waiting the default five-second backoff.
type timeoutThenAnswerModel struct {
	fakeLanguageModel
	failures  int
	retryHint bool
	calls     atomic.Int32
}

func (m *timeoutThenAnswerModel) Stream(ctx context.Context, _ fantasy.Call) (fantasy.StreamResponse, error) {
	attempt := int(m.calls.Add(1))
	if attempt <= m.failures {
		return func(yield func(fantasy.StreamPart) bool) {
			<-ctx.Done()
			err := ctx.Err()
			if m.retryHint {
				err = &fantasy.ProviderError{
					Title:           "request timeout",
					Message:         "provider stopped responding",
					TransientError:  true,
					ResponseHeaders: map[string]string{"retry-after-ms": "1"},
					Cause:           context.Cause(ctx),
				}
			}
			yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeError, Error: err})
		}, nil
	}
	return func(yield func(fantasy.StreamPart) bool) {
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextStart, ID: "1"}) {
			return
		}
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "1", Delta: "recovered"}) {
			return
		}
		if !yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextEnd, ID: "1"}) {
			return
		}
		yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeFinish, FinishReason: fantasy.FinishReasonStop})
	}, nil
}

// TestRequestTimeoutModel_RetriesOwnTimeout proves a timeout harness imposed
// while the parent context is alive is retried through the normal retry loop,
// with a fresh attempt completing the stream.
func TestRequestTimeoutModel_RetriesOwnTimeout(t *testing.T) {
	t.Parallel()

	inner := &timeoutThenAnswerModel{failures: 2}
	model := newRequestTimeoutModel(inner, 15*time.Millisecond)
	var retries int
	retry := fantasy.RetryWithExponentialBackoffRespectingRetryHeaders[string](fantasy.RetryOptions{
		MaxRetries:     2,
		InitialDelayIn: time.Millisecond,
		BackoffFactor:  1,
		OnRetry: func(*fantasy.ProviderError, time.Duration) {
			retries++
		},
	})

	got, err := retry(t.Context(), func() (string, error) {
		stream, err := model.Stream(t.Context(), fantasy.Call{})
		if err != nil {
			return "", err
		}
		var text string
		for part := range stream {
			if part.Error != nil {
				return "", part.Error
			}
			text += part.Delta
		}
		return text, nil
	})
	require.NoError(t, err)
	require.Equal(t, "recovered", got)
	require.Equal(t, 3, int(inner.calls.Load()), "Stream must be called max_retries+1 times")
	require.Equal(t, 2, retries, "OnRetry must fire for each retry")
}

// TestRequestTimeoutModel_ParentCancelIsNotRetried proves a user stop still
// aborts immediately instead of triggering a retry.
func TestRequestTimeoutModel_ParentCancelIsNotRetried(t *testing.T) {
	t.Parallel()

	inner := &timeoutThenAnswerModel{failures: 10}
	model := newRequestTimeoutModel(inner, time.Minute)
	var retries int
	retry := fantasy.RetryWithExponentialBackoffRespectingRetryHeaders[struct{}](fantasy.RetryOptions{
		MaxRetries:     3,
		InitialDelayIn: time.Millisecond,
		BackoffFactor:  1,
		OnRetry: func(*fantasy.ProviderError, time.Duration) {
			retries++
		},
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()

	_, err := retry(ctx, func() (struct{}, error) {
		stream, err := model.Stream(ctx, fantasy.Call{})
		if err != nil {
			return struct{}{}, err
		}
		for part := range stream {
			if part.Error != nil {
				return struct{}{}, part.Error
			}
		}
		return struct{}{}, nil
	})
	require.ErrorIs(t, err, context.Canceled)
	var timeoutErr *requestTimeoutError
	require.NotErrorAs(t, err, &timeoutErr)
	require.Equal(t, 1, int(inner.calls.Load()), "user cancellation must make one call")
	require.Zero(t, retries, "user cancellation must not fire OnRetry")
}

// TestRequestTimeoutModel_ParentDeadlineIsNotRetried proves only the harness's
// own request timeout is retryable; an outer deadline still aborts at once.
func TestRequestTimeoutModel_ParentDeadlineIsNotRetried(t *testing.T) {
	t.Parallel()

	inner := &timeoutThenAnswerModel{failures: 10}
	model := newRequestTimeoutModel(inner, time.Minute)
	var retries int
	retry := fantasy.RetryWithExponentialBackoffRespectingRetryHeaders[struct{}](fantasy.RetryOptions{
		MaxRetries:     3,
		InitialDelayIn: time.Millisecond,
		BackoffFactor:  1,
		OnRetry: func(*fantasy.ProviderError, time.Duration) {
			retries++
		},
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Millisecond)
	defer cancel()

	_, err := retry(ctx, func() (struct{}, error) {
		stream, err := model.Stream(ctx, fantasy.Call{})
		if err != nil {
			return struct{}{}, err
		}
		for part := range stream {
			if part.Error != nil {
				return struct{}{}, part.Error
			}
		}
		return struct{}{}, nil
	})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	var timeoutErr *requestTimeoutError
	require.NotErrorAs(t, err, &timeoutErr)
	require.Equal(t, 1, int(inner.calls.Load()), "parent deadline must make one call")
	require.Zero(t, retries, "parent deadline must not fire OnRetry")
}

func TestRequestTimeoutModel_StreamSurvivesSuspend(t *testing.T) {
	t.Parallel()

	clock := newSuspendClock()
	resume := make(chan struct{})
	inner := &fakeLanguageModel{}
	inner.stream = func(yield func(fantasy.StreamPart) bool) {
		<-resume
		if err := inner.streamCtx.Err(); err != nil {
			yield(fantasy.StreamPart{Error: err})
			return
		}
		yield(fantasy.StreamPart{Type: fantasy.StreamPartTypeTextDelta, ID: "1", Delta: "hello"})
	}
	m := requestTimeoutModel{LanguageModel: inner, timeout: 60 * time.Second, clock: clock}
	stream, err := m.Stream(t.Context(), fantasy.Call{})
	require.NoError(t, err)

	clock.suspend(time.Hour)
	require.NoError(t, inner.streamCtx.Err(), "suspend must not abort the in-flight stream")

	close(resume)
	var parts []fantasy.StreamPart
	for part := range stream {
		parts = append(parts, part)
	}
	require.Len(t, parts, 1)
	require.NoError(t, parts[0].Error)
	require.Equal(t, "hello", parts[0].Delta)
}
