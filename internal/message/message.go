package message

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/db"
	"github.com/stubbedev/harness/internal/pubsub"
)

// defaultUpdateDebounce is the default debounce window for [Service.Update].
// Streaming deltas that arrive within the window are coalesced into a
// single SQL write and a single pubsub event. Terminal updates
// (finish/error/cancel/tool-call structural changes) bypass the
// debounce and flush synchronously.
const defaultUpdateDebounce = 33 * time.Millisecond

const (
	// MaxAttachmentSize is the largest attachment, in bytes, a prompt may
	// carry.
	MaxAttachmentSize = 5 << 20
	// MaxAttachments is the most attachments one prompt may carry.
	MaxAttachments = 10
)

// ErrAttachmentsRefused means a prompt's attachments exceed
// MaxAttachments or MaxAttachmentSize.
var ErrAttachmentsRefused = errors.New("attachments refused")

// ValidateAttachments reports whether a prompt may carry attachments.
func ValidateAttachments(attachments []Attachment) error {
	if len(attachments) > MaxAttachments {
		return fmt.Errorf("%w: %d attachments; the limit is %d", ErrAttachmentsRefused, len(attachments), MaxAttachments)
	}
	for _, a := range attachments {
		if len(a.Content) > MaxAttachmentSize {
			return fmt.Errorf("%w: %s is %d bytes; the limit is %d", ErrAttachmentsRefused, a.FileName, len(a.Content), MaxAttachmentSize)
		}
	}
	return nil
}

type CreateMessageParams struct {
	Role             MessageRole
	Parts            []ContentPart
	Model            string
	Provider         catalog.InferenceProvider
	IsSummaryMessage bool
}

// Service is the public interface to the message store.
//
// [Service.Update] is eventually consistent: it accepts new state into
// an in-memory buffer and writes it to SQLite plus publishes a
// [pubsub.UpdatedEvent] on the next debounce tick (default
// [defaultUpdateDebounce]) or on the next terminal-state update,
// whichever comes first. Terminal-state updates — those that finish
// the message, add or finish a tool call, or end a reasoning section —
// flush synchronously before [Service.Update] returns.
//
// Callers that need stronger ordering (e.g. tests, shutdown,
// session-switch reads) must use [Service.Flush] or [Service.FlushAll]
// before reading via [Service.Get] / [Service.List]. Without an
// explicit flush, a read can race the debounce timer and miss the
// most recent in-memory state.
type Service interface {
	pubsub.Subscriber[Message]
	Create(ctx context.Context, sessionID string, params CreateMessageParams) (Message, error)
	Update(ctx context.Context, message Message) error
	// UpdateBuffered is [Service.Update] for structural changes that
	// arrive in a burst, such as the tool calls fantasy reports one after
	// another once a stream has ended. Subscribers see message at once,
	// on the must-deliver path a terminal Update takes, but the SQL
	// write is coalesced with the rest of the burst: it lands on the
	// debounce tick, on the next synchronous Update or Flush of the
	// message, or ahead of the next [Service.Create] in its session,
	// whichever comes first. The last rule is what keeps a row that
	// refers to the message, such as the result of one of its tool
	// calls, from reaching the database before the message does.
	UpdateBuffered(ctx context.Context, message Message) error
	Get(ctx context.Context, id string) (Message, error)
	List(ctx context.Context, sessionID string) ([]Message, error)
	// ListFrom lists the session's messages from the one with fromID on,
	// that message included, in order. A fromID the session does not
	// hold fails with an error wrapping [sql.ErrNoRows]: an anchor that
	// points nowhere is a broken invariant, not a reason to send the
	// whole history.
	ListFrom(ctx context.Context, sessionID, fromID string) ([]Message, error)
	ListUserMessages(ctx context.Context, sessionID string) ([]Message, error)
	// ListUnfinishedAssistants returns every assistant message that has
	// no finish, grouped by session and oldest first within one. Read
	// before any turn runs, these are turns a process that died left.
	ListUnfinishedAssistants(ctx context.Context) ([]Message, error)
	// PromptHistory returns the newest maxEntries prompt-history entries
	// of the session's user messages, newest first: the text of each
	// prompt and each shell command, marked as such. An empty sessionID
	// reads every session. It decodes nothing but those strings.
	PromptHistory(ctx context.Context, sessionID string, maxEntries int64) ([]PromptHistoryEntry, error)
	// GetLastAssistantMessage returns the provider and model that
	// produced the latest non-summary assistant message; every other
	// field of the returned Message is left empty because no caller
	// reads them.
	GetLastAssistantMessage(ctx context.Context, sessionID string) (Message, error)
	Delete(ctx context.Context, id string) error
	// DeleteFrom deletes the message with fromID and every message after
	// it in the session, as one statement, and returns them newest first.
	// A fromID the session does not hold deletes nothing.
	DeleteFrom(ctx context.Context, sessionID, fromID string) ([]Message, error)

	// Flush synchronously drains any pending debounced state for the
	// given message ID, performs the SQL write, and publishes the
	// resulting [pubsub.UpdatedEvent]. Idempotent; cheap no-op if no
	// updates are pending. Use this before any read that must observe
	// the latest [Service.Update].
	Flush(ctx context.Context, id string) error

	// FlushAll synchronously drains pending debounced state for every
	// message known to the service. Intended for shutdown and
	// session-switch paths.
	FlushAll(ctx context.Context) error
}

// pendingState holds the in-memory coalescing buffer for a single
// message ID. All fields except where noted are guarded by
// service.mu. The flushing flag serializes concurrent flushers for
// the same ID so SQL writes never reorder.
type pendingState struct {
	// latest is the most recent [Message] passed to [Service.Update]
	// that has not yet been flushed.
	latest Message

	// dirty is true when latest contains state that has not been
	// written to SQL since the last successful flush.
	dirty bool

	// flushing is true while a goroutine is performing the SQL write
	// for this ID. New updates are still accepted (and re-mark dirty)
	// but other flushers must back off.
	flushing bool

	// timer is the active debounce timer, or nil if no flush is
	// scheduled. Stopped and reset when a terminal update preempts
	// the debounce window.
	timer *time.Timer

	// baseline is the projection of the snapshot most recently
	// written to SQL that terminal-state detection needs. Used as the
	// baseline for [shouldFlushNow].
	baseline flushBaseline

	// hasFlushed is false until the first successful write for this
	// ID; until then baseline is the zero value and must not be
	// treated as a real prior state.
	hasFlushed bool

	// sessionID is the session the message belongs to, so Create can
	// find the buffered writes it must not overtake.
	sessionID string

	// seq numbers the snapshots accepted for this ID; latest is
	// snapshot seq.
	seq uint64

	// bufferedSeq is the newest snapshot accepted by UpdateBuffered and
	// writtenSeq the newest one written to SQL. A buffered write is
	// outstanding while bufferedSeq is ahead of writtenSeq.
	bufferedSeq uint64
	writtenSeq  uint64

	// publishedSeq is the newest snapshot handed to subscribers. A
	// publish of an older one is skipped, so a flush that lands after
	// UpdateBuffered published a newer state never steps subscribers
	// back to the state it wrote.
	publishedSeq uint64

	// deleted is set once the message's row is deleted. A flush still
	// holding this state publishes nothing after that, so subscribers
	// never see the message again once they were told it is gone.
	deleted bool

	// publishMu serializes publishing for this ID, so the check against
	// publishedSeq and deleted and the publish it allows happen as one
	// step, and a deletion is published only after any update publish in
	// progress. It is never taken while service.mu is held.
	publishMu sync.Mutex

	// partsEnc reuses the encoding of the parts that did not change
	// between this message's debounced flushes, so a long stream does
	// not re-encode every part on every flush. Only the flush of this ID
	// touches it (flushes of one ID are serialized by flushing).
	partsEnc partsEncoder
}

// flushBaseline is the compact projection of a flushed [Message] that
// [shouldFlushNow] compares against. Pending state lives for as long
// as the process does, so it retains this instead of the whole
// Message: a finished stream would otherwise pin its parts — reasoning
// text, tool inputs, tool results — on the heap forever.
type flushBaseline struct {
	toolCallsFinished   []bool
	reasoningFinishedAt int64
}

// newFlushBaseline projects the fields [shouldFlushNow] reads out of a
// flushed message.
func newFlushBaseline(m *Message) flushBaseline {
	calls := m.ToolCalls()
	finished := make([]bool, len(calls))
	for i, c := range calls {
		finished[i] = c.Finished
	}
	return flushBaseline{
		toolCallsFinished:   finished,
		reasoningFinishedAt: m.ReasoningContent().FinishedAt,
	}
}

type service struct {
	*pubsub.Broker[Message]
	q        db.Querier
	debounce time.Duration

	mu      sync.Mutex
	pending map[string]*pendingState

	decoded *decodedParts
}

// ServiceOption configures a [Service] at construction.
type ServiceOption func(*service)

// WithDebounce overrides the debounce window for [Service.Update]. A
// zero or negative value disables debouncing entirely (every update
// flushes synchronously). Intended primarily for tests.
func WithDebounce(d time.Duration) ServiceOption {
	return func(s *service) {
		s.debounce = d
	}
}

func NewService(q db.Querier, opts ...ServiceOption) Service {
	s := &service{
		Broker:   pubsub.NewStreamingBroker[Message](),
		q:        q,
		debounce: defaultUpdateDebounce,
		pending:  make(map[string]*pendingState),
		decoded:  newDecodedParts(decodedPartsBudget),
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

func (s *service) Delete(ctx context.Context, id string) error {
	message, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	err = s.q.DeleteMessage(ctx, message.ID)
	if err != nil {
		return err
	}
	s.publishDeleted([]Message{message})
	return nil
}

// publishDeleted drops the pending state of messages whose rows are
// gone and tells subscribers they were deleted. Each pending state is
// marked deleted before its deletion is published under its publishMu,
// so an update publish of a flush already running either lands before
// the deletion or not at all.
func (s *service) publishDeleted(deleted []Message) {
	states := make([]*pendingState, len(deleted))
	s.mu.Lock()
	for i, msg := range deleted {
		p, ok := s.pending[msg.ID]
		if !ok {
			continue
		}
		if p.timer != nil {
			p.timer.Stop()
			p.timer = nil
		}
		p.deleted = true
		delete(s.pending, msg.ID)
		states[i] = p
	}
	s.mu.Unlock()
	for i, msg := range deleted {
		s.decoded.forget(msg.ID)
		p := states[i]
		if p == nil {
			s.Publish(pubsub.DeletedEvent, msg.Clone())
			continue
		}
		p.publishMu.Lock()
		s.Publish(pubsub.DeletedEvent, msg.Clone())
		p.publishMu.Unlock()
	}
}

func (s *service) DeleteFrom(ctx context.Context, sessionID, fromID string) ([]Message, error) {
	rows, err := s.q.DeleteMessagesFrom(ctx, db.DeleteMessagesFromParams{SessionID: sessionID, AnchorID: fromID})
	if err != nil {
		return nil, err
	}
	deleted := make([]Message, 0, len(rows))
	for _, row := range rows {
		msg, err := s.fromDBItem(row)
		if err != nil {
			return nil, err
		}
		deleted = append(deleted, msg)
	}
	// RETURNING order is unspecified; subscribers observe the transcript
	// unwinding from its end. SQLite deletes in rowid order, so reversing
	// it before the stable sort keeps same-second rows newest first.
	slices.Reverse(deleted)
	slices.SortStableFunc(deleted, func(a, b Message) int {
		return cmp.Compare(b.CreatedAt, a.CreatedAt)
	})
	s.publishDeleted(deleted)
	return deleted, nil
}

func (s *service) Create(ctx context.Context, sessionID string, params CreateMessageParams) (Message, error) {
	// A buffered update goes to SQL ahead of the new row: a tool result
	// must never be stored before the assistant message holding its
	// call, or a crash in between leaves a result with no call.
	if err := s.flushBuffered(ctx, sessionID); err != nil {
		return Message{}, err
	}
	if params.Role != Assistant {
		params.Parts = append(params.Parts, Finish{
			Reason: "stop",
		})
	}
	partsJSON, err := marshalParts(params.Parts)
	if err != nil {
		return Message{}, err
	}
	isSummary := int64(0)
	if params.IsSummaryMessage {
		isSummary = 1
	}
	dbMessage, err := s.q.CreateMessage(ctx, db.CreateMessageParams{
		ID:               uuid.New().String(),
		SessionID:        sessionID,
		Role:             string(params.Role),
		Parts:            string(partsJSON),
		Model:            sql.NullString{String: params.Model, Valid: true},
		Provider:         sql.NullString{String: string(params.Provider), Valid: params.Provider != ""},
		IsSummaryMessage: isSummary,
		Visible:          boolInt((&Message{Parts: params.Parts, IsSummaryMessage: params.IsSummaryMessage}).CountsInTranscript()),
	})
	if err != nil {
		return Message{}, err
	}
	message, err := s.fromDBItem(dbMessage)
	if err != nil {
		return Message{}, err
	}
	// Clone the message before publishing to avoid race conditions with
	// concurrent modifications to the Parts slice.
	s.Publish(pubsub.CreatedEvent, message.Clone())
	return message, nil
}

// Update accepts a new state for a message and either flushes
// synchronously (terminal updates, debounce <= 0) or buffers it until
// the next debounce tick. See [Service] for the contract.
func (s *service) Update(ctx context.Context, msg Message) error {
	cloned := msg.Clone()

	// Zero or negative debounce: flush every update synchronously. This
	// preserves the pre-coalescing behaviour for tests and any caller
	// that explicitly opted out via [WithDebounce].
	if s.debounce <= 0 {
		s.mu.Lock()
		s.acceptLocked(cloned)
		s.mu.Unlock()
		return s.flushOne(ctx, msg.ID, true)
	}

	s.mu.Lock()
	p := s.acceptLocked(cloned)

	var prev *flushBaseline
	if p.hasFlushed {
		prev = &p.baseline
	}
	terminal := shouldFlushNow(prev, &cloned)

	if terminal {
		if p.timer != nil {
			p.timer.Stop()
			p.timer = nil
		}
		s.mu.Unlock()
		return s.flushOne(ctx, msg.ID, true)
	}

	s.scheduleLocked(msg.ID, p)
	s.mu.Unlock()
	return nil
}

// UpdateBuffered implements [Service.UpdateBuffered].
func (s *service) UpdateBuffered(ctx context.Context, msg Message) error {
	if s.debounce <= 0 {
		return s.Update(ctx, msg)
	}
	cloned := msg.Clone()
	s.mu.Lock()
	p := s.acceptLocked(cloned)
	p.bufferedSeq = p.seq
	seq := p.seq
	s.scheduleLocked(msg.ID, p)
	s.mu.Unlock()
	s.publish(ctx, p, cloned, seq, true)
	return nil
}

// acceptLocked records msg as the latest state of its ID and returns
// the pending state holding it. Caller holds s.mu.
func (s *service) acceptLocked(msg Message) *pendingState {
	p, ok := s.pending[msg.ID]
	if !ok {
		p = &pendingState{}
		s.pending[msg.ID] = p
	}
	p.latest = msg
	p.dirty = true
	p.sessionID = msg.SessionID
	p.seq++
	return p
}

// scheduleLocked arms one debounce flush for id, unless one is armed or
// a flush is running: a running flush picks the trailing dirty bit up
// itself, a sync flusher by looping and a timer-fired one by arming a
// timer on its way out. Caller holds s.mu.
func (s *service) scheduleLocked(id string, p *pendingState) {
	if p.timer != nil || p.flushing {
		return
	}
	p.timer = time.AfterFunc(s.debounce, func() {
		// Detached from caller ctx so a cancelled stream context does
		// not strand the buffered write.
		_ = s.flushOne(context.Background(), id, false)
	})
}

// flushBuffered writes every buffered update of the session's messages
// that has not reached SQL yet. Create runs it first, so a new row never
// lands ahead of a message state it may refer to.
func (s *service) flushBuffered(ctx context.Context, sessionID string) error {
	s.mu.Lock()
	var ids []string
	for id, p := range s.pending {
		if p.sessionID == sessionID && p.bufferedSeq > p.writtenSeq {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	for _, id := range ids {
		if err := s.flushOne(ctx, id, true); err != nil {
			return err
		}
	}
	return nil
}

// publish hands snapshot seq of p to subscribers unless a newer one was
// published already, on the must-deliver path when mustDeliver is set.
func (s *service) publish(ctx context.Context, p *pendingState, msg Message, seq uint64, mustDeliver bool) {
	p.publishMu.Lock()
	defer p.publishMu.Unlock()
	s.mu.Lock()
	skip := p.deleted || seq <= p.publishedSeq
	if !skip {
		p.publishedSeq = seq
	}
	s.mu.Unlock()
	if skip {
		return
	}
	if mustDeliver {
		s.PublishMustDeliver(ctx, pubsub.UpdatedEvent, msg)
	} else {
		s.Publish(pubsub.UpdatedEvent, msg)
	}
}

// Flush implements [Service.Flush].
func (s *service) Flush(ctx context.Context, id string) error {
	return s.flushOne(ctx, id, true)
}

// FlushAll implements [Service.FlushAll]. It snapshots every ID with
// outstanding work — either dirty buffered state or a flush already in
// flight — then drains each one. Picking up in-flight IDs ensures
// FlushAll cannot return while a timer-fired write is still mid-SQL,
// which is what shutdown and session-switch callers rely on.
func (s *service) FlushAll(ctx context.Context) error {
	s.mu.Lock()
	ids := make([]string, 0, len(s.pending))
	for id, p := range s.pending {
		if p.dirty || p.flushing {
			ids = append(ids, id)
		}
	}
	s.mu.Unlock()
	var firstErr error
	for _, id := range ids {
		if err := s.flushOne(ctx, id, true); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// flushOne drains a single message ID. When syncCaller is true the
// caller is willing to wait through a concurrent in-flight flush so
// that, on return, the flushed state equals latest at the moment of
// return.
// When false (timer-fired path) we bail if another flusher is already
// running; that flusher will pick up the trailing dirty bit.
//
// Order matters: a sync caller must wait for any in-flight flush to
// drain even when the buffer is currently clean — that in-flight
// write has not yet updated the SQL row, so returning early would
// violate the contract that on success the flushed state reflects the
// most recent state.
func (s *service) flushOne(ctx context.Context, id string, syncCaller bool) error {
	for {
		s.mu.Lock()
		p, ok := s.pending[id]
		if !ok {
			s.mu.Unlock()
			return nil
		}
		if p.flushing {
			if !syncCaller {
				s.mu.Unlock()
				return nil
			}
			s.mu.Unlock()
			// Brief yield; in-flight write should land in <1ms typical.
			time.Sleep(time.Millisecond)
			continue
		}
		if !p.dirty {
			s.mu.Unlock()
			return nil
		}

		if p.timer != nil {
			p.timer.Stop()
			p.timer = nil
		}
		snap := p.latest
		snapSeq := p.seq
		// Decide whether this snapshot represents a terminal event
		// against the prior baseline. We must do this before resetting
		// dirty/flushing because shouldFlushNow looks at p.baseline
		// (which is what was on disk before this write).
		var prev *flushBaseline
		if p.hasFlushed {
			prev = &p.baseline
		}
		isTerminal := shouldFlushNow(prev, &snap)
		p.flushing = true
		p.dirty = false
		s.mu.Unlock()

		err := s.write(ctx, snap, &p.partsEnc)

		s.mu.Lock()
		p.flushing = false
		switch {
		case err == nil:
			p.baseline = newFlushBaseline(&snap)
			p.hasFlushed = true
			p.writtenSeq = snapSeq
		case errors.Is(err, sql.ErrNoRows):
			// The row is gone, so no retry can land: the state goes
			// with it and nothing is published for it.
			p.deleted = true
			s.dropPendingLocked(id, p)
			s.mu.Unlock()
			return err
		default:
			// Restore dirty so the next caller retries.
			p.dirty = true
		}
		// If a delta arrived during the SQL write and we are a sync
		// caller, the user expects that delta to land too.
		wasDirty := p.dirty
		if !wasDirty {
			// Nothing left to write, so drop the snapshot: holding
			// latest would pin the message's parts. A finished message
			// takes no more deltas, so its whole entry goes; a later
			// update simply starts a fresh one.
			if snap.IsFinished() {
				s.dropPendingLocked(id, p)
			} else {
				p.latest = Message{}
				// The parts are no longer held here; drop the cached
				// encodings so they do not pin a streamed response's
				// strings until the next delta.
				p.partsEnc.reset()
			}
		} else if !syncCaller && err == nil {
			// State accepted during a timer-fired write gets a timer of
			// its own rather than waiting on a caller that may never
			// come. A failed write is left to the next caller instead
			// of retrying on a loop.
			s.scheduleLocked(id, p)
		}
		s.mu.Unlock()

		if err != nil {
			return err
		}

		// Terminal events — message finished, tool call added or
		// finished, reasoning ended — use the bounded must-deliver
		// path so they never get dropped under channel contention. A
		// snapshot older than one UpdateBuffered already published is
		// not published again.
		s.publish(ctx, p, snap, snapSeq, isTerminal)

		if wasDirty && syncCaller {
			continue
		}
		return nil
	}
}

// dropPendingLocked removes p as the pending state of id, unless a
// deletion already replaced it with a fresh one. Caller holds s.mu.
func (s *service) dropPendingLocked(id string, p *pendingState) {
	if s.pending[id] == p {
		delete(s.pending, id)
	}
}

// write performs the unguarded SQL write + UpdatedAt stamp. Caller
// owns publishing. Writing a message whose row does not exist fails
// with an error wrapping [sql.ErrNoRows].
func (s *service) write(ctx context.Context, msg Message, enc *partsEncoder) error {
	parts, err := enc.marshal(msg.Parts)
	if err != nil {
		return err
	}
	finishedAt := sql.NullInt64{}
	if f := msg.FinishPart(); f != nil {
		finishedAt.Int64 = f.Time
		finishedAt.Valid = true
	}
	rows, err := s.q.UpdateMessage(ctx, db.UpdateMessageParams{
		ID:                      msg.ID,
		Parts:                   string(parts),
		PrismModelID:            sql.NullString{String: msg.PrismModelID, Valid: msg.PrismModelID != ""},
		PrismModelName:          sql.NullString{String: msg.PrismModelName, Valid: msg.PrismModelName != ""},
		PrismHypercreditSavings: nullableFloat(msg.PrismHypercreditSavings),
		PrismDollarSavings:      nullableFloat(msg.PrismDollarSavings),
		FinishedAt:              finishedAt,
		Visible:                 boolInt(msg.CountsInTranscript()),
	})
	if err != nil {
		return fmt.Errorf("updating message %s: %w", msg.ID, err)
	}
	if rows == 0 {
		return fmt.Errorf("updating message %s: %w", msg.ID, sql.ErrNoRows)
	}
	return nil
}

func boolInt(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

func nullableFloat(v *float64) sql.NullFloat64 {
	if v == nil {
		return sql.NullFloat64{}
	}
	return sql.NullFloat64{Float64: *v, Valid: true}
}

func floatPtr(v sql.NullFloat64) *float64 {
	if !v.Valid {
		return nil
	}
	value := v.Float64
	return &value
}

// shouldFlushNow returns true when next represents a structural
// change that must not be silently coalesced: the message just
// finished, the tool-call set grew, a tool call transitioned to
// finished, or reasoning just finished. prev is the last-flushed
// snapshot (or nil if no write has landed yet).
//
// The tool-call comparison walks next.Parts directly: this runs once
// per streamed delta and materializing a []ToolCall per delta cost an
// allocation on every token just to read two fields.
func shouldFlushNow(prev *flushBaseline, next *Message) bool {
	if next.IsFinished() {
		return true
	}

	var prevCalls []bool
	var prevReasoningFinishedAt int64
	if prev != nil {
		prevCalls = prev.toolCallsFinished
		prevReasoningFinishedAt = prev.reasoningFinishedAt
	}
	idx := 0
	for _, part := range next.Parts {
		call, ok := part.(ToolCall)
		if !ok {
			continue
		}
		if idx >= len(prevCalls) {
			// More tool calls than the baseline flushed.
			return true
		}
		if call.Finished != prevCalls[idx] {
			return true
		}
		idx++
	}
	if idx != len(prevCalls) {
		// Fewer tool calls than the baseline flushed.
		return true
	}
	if next.ReasoningContent().FinishedAt > 0 && prevReasoningFinishedAt == 0 {
		return true
	}
	return false
}

func (s *service) Get(ctx context.Context, id string) (Message, error) {
	dbMessage, err := s.q.GetMessage(ctx, id)
	if err != nil {
		return Message{}, err
	}
	return s.fromDBItem(dbMessage)
}

func (s *service) List(ctx context.Context, sessionID string) ([]Message, error) {
	dbMessages, err := s.q.ListMessagesBySession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	return s.convertAll(dbMessages)
}

func (s *service) ListFrom(ctx context.Context, sessionID, fromID string) ([]Message, error) {
	// The query keys on the anchor's timestamp, which is whole seconds:
	// rows written in the same second as the anchor come back with it,
	// so the anchor itself is found by id and everything before it is
	// dropped here.
	dbMessages, err := s.q.ListMessagesBySessionFrom(ctx, db.ListMessagesBySessionFromParams{
		SessionID: sessionID,
		ID:        fromID,
	})
	if err != nil {
		return nil, err
	}
	start := -1
	for i, m := range dbMessages {
		if m.ID == fromID {
			start = i
			break
		}
	}
	if start < 0 {
		return nil, fmt.Errorf("listing messages of session %s from %s: anchor message: %w", sessionID, fromID, sql.ErrNoRows)
	}
	dbMessages = dbMessages[start:]
	return s.convertAll(dbMessages)
}

func (s *service) ListUserMessages(ctx context.Context, sessionID string) ([]Message, error) {
	dbMessages, err := s.q.ListUserMessagesBySession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	return s.convertAll(dbMessages)
}

func (s *service) ListUnfinishedAssistants(ctx context.Context) ([]Message, error) {
	dbMessages, err := s.q.ListUnfinishedAssistantMessages(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing unfinished assistant messages: %w", err)
	}
	return s.convertAll(dbMessages)
}

type PromptHistoryEntry struct {
	Text  string `json:"text"`
	Shell bool   `json:"shell"`
}

func (s *service) PromptHistory(ctx context.Context, sessionID string, maxEntries int64) ([]PromptHistoryEntry, error) {
	if maxEntries <= 0 {
		return nil, fmt.Errorf("reading prompt history: max entries must be positive, got %d", maxEntries)
	}
	if sessionID == "" {
		rows, err := s.q.ListPromptHistory(ctx, maxEntries)
		if err != nil {
			return nil, fmt.Errorf("reading prompt history: %w", err)
		}
		return promptHistoryEntries(rows), nil
	}
	rows, err := s.q.ListSessionPromptHistory(ctx, db.ListSessionPromptHistoryParams{
		SessionID:  sessionID,
		MaxEntries: maxEntries,
	})
	if err != nil {
		return nil, fmt.Errorf("reading prompt history of session %s: %w", sessionID, err)
	}
	return promptHistoryEntries(rows), nil
}

// promptHistoryEntries converts the rows of either history query, which
// hold only text and shell command parts.
func promptHistoryEntries[R db.ListPromptHistoryRow | db.ListSessionPromptHistoryRow](rows []R) []PromptHistoryEntry {
	entries := make([]PromptHistoryEntry, len(rows))
	for i, r := range rows {
		row := db.ListPromptHistoryRow(r)
		entries[i] = PromptHistoryEntry{Text: row.Entry, Shell: partType(row.PartType) == shellCommandType}
	}
	return entries
}

// GetLastAssistantMessage returns the provider and model of the last
// non-summary assistant message; the query projects only those two
// columns.
func (s *service) GetLastAssistantMessage(ctx context.Context, sessionID string) (Message, error) {
	row, err := s.q.GetLastAssistantMessageBySession(ctx, sessionID)
	if err != nil {
		return Message{}, err
	}
	return Message{
		Model:    row.Model.String,
		Provider: catalog.InferenceProvider(row.Provider.String),
	}, nil
}

// convertAll converts DB rows, stopping at the first parse failure.
// fromDBItem is fallible (attachment parsing), so the error policy is
// shared by every list method.
func (s *service) convertAll(dbMessages []db.Message) ([]Message, error) {
	messages := make([]Message, len(dbMessages))
	for i, dbMessage := range dbMessages {
		var err error
		if messages[i], err = s.fromDBItem(dbMessage); err != nil {
			return nil, err
		}
	}
	return messages, nil
}

func (s *service) fromDBItem(item db.Message) (Message, error) {
	parts, err := s.decoded.decode(item.ID, item.Parts)
	if err != nil {
		return Message{}, err
	}
	return Message{
		ID:                      item.ID,
		SessionID:               item.SessionID,
		Role:                    MessageRole(item.Role),
		Parts:                   parts,
		Model:                   item.Model.String,
		Provider:                catalog.InferenceProvider(item.Provider.String),
		CreatedAt:               item.CreatedAt,
		UpdatedAt:               item.UpdatedAt,
		IsSummaryMessage:        item.IsSummaryMessage != 0,
		PrismModelID:            item.PrismModelID.String,
		PrismModelName:          item.PrismModelName.String,
		PrismHypercreditSavings: floatPtr(item.PrismHypercreditSavings),
		PrismDollarSavings:      floatPtr(item.PrismDollarSavings),
	}, nil
}

type partType string

const (
	reasoningType    partType = "reasoning"
	textType         partType = "text"
	imageURLType     partType = "image_url"
	binaryType       partType = "binary"
	toolCallType     partType = "tool_call"
	toolResultType   partType = "tool_result"
	finishType       partType = "finish"
	shellCommandType partType = "shell_command"
	subagentNoteType partType = "subagent_note"
	contextNoteType  partType = "context_note"
)

type partWrapper struct {
	Type partType    `json:"type"`
	Data ContentPart `json:"data"`
}

func marshalParts(parts []ContentPart) ([]byte, error) {
	wrappedParts := make([]partWrapper, len(parts))
	for i, part := range parts {
		wrappedParts[i] = partWrapper{Type: part.partType(), Data: part}
	}
	return json.Marshal(wrappedParts)
}

// partDecoders maps each stored part type to its decoder.
var partDecoders = map[partType]func(*jsontext.Decoder) (ContentPart, error){
	reasoningType:    decodePart[ReasoningContent],
	textType:         decodePart[TextContent],
	imageURLType:     decodePart[ImageURLContent],
	binaryType:       decodePart[BinaryContent],
	toolCallType:     decodePart[ToolCall],
	toolResultType:   decodePart[ToolResult],
	finishType:       decodePart[Finish],
	shellCommandType: decodePart[ShellCommand],
	subagentNoteType: decodePart[SubagentNote],
	contextNoteType:  decodePart[ContextNote],
}

var partsDecodeOptions = json.DefaultOptionsV1()

// PartTypes returns a zero value of every content part type the store
// knows, ordered by stored type name. Layers that mirror parts, such as
// the wire protocol, walk it to prove they cover every one.
func PartTypes() []ContentPart {
	types := slices.Sorted(maps.Keys(partDecoders))
	parts := make([]ContentPart, 0, len(types))
	for _, typ := range types {
		part, err := withPartsDecoder([]byte("{}"), partDecoders[typ])
		if err != nil {
			panic(fmt.Sprintf("message: part type %q cannot decode its zero value: %v", typ, err))
		}
		parts = append(parts, part)
	}
	return parts
}

var partsDecoderPool = sync.Pool{New: func() any { return new(jsontext.Decoder) }}

func withPartsDecoder[T any](data []byte, decode func(*jsontext.Decoder) (T, error)) (T, error) {
	dec := partsDecoderPool.Get().(*jsontext.Decoder)
	dec.Reset(bytes.NewBuffer(data), partsDecodeOptions)
	defer func() {
		dec.Reset(bytes.NewBuffer(nil))
		partsDecoderPool.Put(dec)
	}()
	return decode(dec)
}

func decodePart[T ContentPart](dec *jsontext.Decoder) (ContentPart, error) {
	var part T
	if err := jsonv2.UnmarshalDecode(dec, &part, partsDecodeOptions); err != nil {
		return nil, err
	}
	return part, nil
}

// unmarshalParts decodes stored parts. A part type this build does not
// know (written by a newer one) is skipped rather than failing the whole
// message, so an older binary can still open every session.
func unmarshalParts(data []byte) ([]ContentPart, error) {
	return withPartsDecoder(data, decodeParts)
}

func decodeParts(dec *jsontext.Decoder) ([]ContentPart, error) {
	if dec.PeekKind() == 'n' {
		if _, err := dec.ReadToken(); err != nil {
			return nil, err
		}
		return []ContentPart{}, nil
	}
	if err := readDelim(dec, '['); err != nil {
		return nil, err
	}
	var parts []ContentPart
	for dec.PeekKind() != ']' {
		part, ok, err := decodeWrappedPart(dec)
		if err != nil {
			return nil, err
		}
		if ok {
			parts = append(parts, part)
		}
	}
	if err := readDelim(dec, ']'); err != nil {
		return nil, err
	}
	if parts == nil {
		parts = []ContentPart{}
	}
	return parts, nil
}

func decodeWrappedPart(dec *jsontext.Decoder) (ContentPart, bool, error) {
	if err := readDelim(dec, '{'); err != nil {
		return nil, false, err
	}
	var (
		typ     partType
		typed   bool
		part    ContentPart
		decoded bool
		held    jsontext.Value
	)
	for dec.PeekKind() != '}' {
		name, err := dec.ReadToken()
		if err != nil {
			return nil, false, err
		}
		switch name.String() {
		case "type":
			tok, err := dec.ReadToken()
			if err != nil {
				return nil, false, err
			}
			typ, typed = partType(tok.String()), true
		case "data":
			decode, known := partDecoders[typ]
			switch {
			case !typed:
				value, err := dec.ReadValue()
				if err != nil {
					return nil, false, err
				}
				held = value.Clone()
			case !known:
				if err := dec.SkipValue(); err != nil {
					return nil, false, err
				}
			default:
				if part, err = decode(dec); err != nil {
					return nil, false, err
				}
				decoded = true
			}
		default:
			if err := dec.SkipValue(); err != nil {
				return nil, false, err
			}
		}
	}
	if err := readDelim(dec, '}'); err != nil {
		return nil, false, err
	}
	decode, known := partDecoders[typ]
	if !known {
		slog.Warn("Skipping unknown message part type", "type", typ)
		return nil, false, nil
	}
	if decoded {
		return part, true, nil
	}
	if held == nil {
		return nil, false, fmt.Errorf("message parts: %q part has no data", typ)
	}
	part, err := withPartsDecoder(held, decode)
	if err != nil {
		return nil, false, err
	}
	return part, true, nil
}

func readDelim(dec *jsontext.Decoder, want jsontext.Kind) error {
	tok, err := dec.ReadToken()
	if err != nil {
		return err
	}
	if tok.Kind() != want {
		return fmt.Errorf("message parts: expected %v, found %v", want, tok.Kind())
	}
	return nil
}
