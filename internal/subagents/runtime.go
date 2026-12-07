package subagents

import (
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stubbedev/harness/internal/pubsub"
)

// RunningEntry holds the live state of a single running sub-agent.
type RunningEntry struct {
	ChildSessionID  string
	ParentSessionID string
	Name            string
	Color           string
	Model           string
	Status          RunStatus
	StartedAt       time.Time
}

// RunStatus is where a sub-agent run stands.
type RunStatus string

// Live and terminal statuses for sub-agent runs.
const (
	StatusRunning   RunStatus = "running"
	StatusRetrying  RunStatus = "retrying"
	StatusCompleted RunStatus = "completed"
	StatusCancelled RunStatus = "cancelled"
	StatusFailed    RunStatus = "failed"
	// StatusInterrupted is a run whose process or turn ended before it
	// finished. Nothing is running for it, but it is not over: its child
	// session holds work that can be continued, so it keeps its row and its
	// handle and can be resumed.
	StatusInterrupted RunStatus = "interrupted"
)

// IsTerminal reports whether a run in status s has ended.
func (s RunStatus) IsTerminal() bool {
	switch s {
	case StatusCompleted, StatusCancelled, StatusFailed, StatusInterrupted:
		return true
	default:
		return false
	}
}

// IsResumable reports whether a run in status s stopped without finishing and
// can be continued in its own child session.
func (s RunStatus) IsResumable() bool {
	switch s {
	case StatusCancelled, StatusFailed, StatusInterrupted:
		return true
	default:
		return false
	}
}

// IsLive reports whether a run in status s still has work in flight. A live
// run keeps its row busy; every other status has settled, so its row is a
// record to resume or dismiss, never a row that cannot be got rid of.
func (s RunStatus) IsLive() bool {
	switch s {
	case StatusRunning, StatusRetrying:
		return true
	default:
		return false
	}
}

// Label is the word the tasks strip shows for a status, empty when the row
// describes itself with what the run is doing instead.
func (s RunStatus) Label() string {
	switch s {
	case StatusRetrying, StatusInterrupted, StatusCancelled, StatusFailed:
		return string(s)
	default:
		return ""
	}
}

// RunStatuses lists every status in the order the strip reports them, so a
// surface that counts or renders them per status cannot leave one out when
// a new one is added.
func RunStatuses() []RunStatus {
	return []RunStatus{
		StatusRunning,
		StatusRetrying,
		StatusInterrupted,
		StatusCancelled,
		StatusFailed,
		StatusCompleted,
	}
}

// RuntimeEvent is published whenever the set of running sub-agents changes.
// Finished is non-nil when the event reflects a sub-agent that just finished,
// carrying its final entry (including terminal Status) so the UI can react.
type RuntimeEvent struct {
	ParentSessionID string
	Entries         []RunningEntry
	Finished        *RunningEntry
}

// Runtime tracks which sub-agents are currently running across all sessions.
// There is exactly one Runtime per workspace; it is safe for concurrent use.
type Runtime struct {
	mu      sync.RWMutex
	entries map[string]RunningEntry // keyed by childSessionID
	broker  *pubsub.Broker[RuntimeEvent]
}

// NewRuntime constructs an empty Runtime ready for use.
func NewRuntime() *Runtime {
	return &Runtime{
		entries: make(map[string]RunningEntry),
		broker:  pubsub.NewBroker[RuntimeEvent](),
	}
}

// Register records a new running sub-agent and publishes a RuntimeEvent.
// It is a no-op when r is nil.
func (r *Runtime) Register(parentSessionID, childSessionID, name, color, model string) RunningEntry {
	return r.register(parentSessionID, childSessionID, name, color, model, StatusRunning, time.Now())
}

// RegisterInterrupted records a sub-agent that is not running but can be
// resumed, so it keeps a row and the user can get back to it. startedAt is
// when the interrupted run began, which may be long before this process. It
// is a no-op when r is nil.
func (r *Runtime) RegisterInterrupted(parentSessionID, childSessionID, name, color, model string, startedAt time.Time) RunningEntry {
	return r.register(parentSessionID, childSessionID, name, color, model, StatusInterrupted, startedAt)
}

// register stores entry and publishes a RuntimeEvent.
func (r *Runtime) register(parentSessionID, childSessionID, name, color, model string, status RunStatus, startedAt time.Time) RunningEntry {
	if r == nil {
		return RunningEntry{}
	}
	entry := RunningEntry{
		ChildSessionID:  childSessionID,
		ParentSessionID: parentSessionID,
		Name:            name,
		Color:           color,
		Model:           model,
		Status:          status,
		StartedAt:       startedAt,
	}
	r.mu.Lock()
	r.entries[childSessionID] = entry
	r.mu.Unlock()

	r.publish(parentSessionID)
	return entry
}

// Finish removes a running sub-agent entry with a terminal status and publishes
// a RuntimeEvent whose Finished field carries the removed entry. Use one of the
// Status* constants for finalStatus. It is a no-op when r is nil.
//
// The terminal event is published with must-deliver semantics: once the
// entry is deleted no later event re-announces it, so a lossy publish here
// leaves a spinner running in the TUI forever (reconciliation is only a
// backstop, not a guarantee).
func (r *Runtime) Finish(childSessionID string, finalStatus RunStatus) {
	if r == nil {
		return
	}
	r.mu.Lock()
	entry, ok := r.entries[childSessionID]
	if ok {
		entry.Status = finalStatus
		delete(r.entries, childSessionID)
	}
	r.mu.Unlock()

	if !ok {
		return
	}

	r.broker.PublishMustDeliver(context.Background(), pubsub.UpdatedEvent, RuntimeEvent{
		ParentSessionID: entry.ParentSessionID,
		Entries:         r.entriesFor(entry.ParentSessionID),
		Finished:        &entry,
	})
}

// Forget drops a sub-agent entry without announcing a terminal state, for a
// run whose session no longer exists. It is a no-op when r is nil or the entry
// is unknown.
func (r *Runtime) Forget(childSessionID string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	entry, ok := r.entries[childSessionID]
	if ok {
		delete(r.entries, childSessionID)
	}
	r.mu.Unlock()
	if ok {
		r.publish(entry.ParentSessionID)
	}
}

// SetStatus updates the Status field of a running sub-agent and publishes a
// RuntimeEvent. It is a no-op when r is nil or the entry is not found.
func (r *Runtime) SetStatus(childSessionID string, status RunStatus) {
	if r == nil {
		return
	}
	r.mu.Lock()
	entry, ok := r.entries[childSessionID]
	if ok {
		entry.Status = status
		r.entries[childSessionID] = entry
	}
	r.mu.Unlock()

	if ok {
		r.publish(entry.ParentSessionID)
	}
}

// List returns a snapshot of all running entries belonging to parentSessionID,
// ordered by start time (then child session ID). The returned slice is a copy;
// mutating it does not affect internal state. Returns nil when r is nil or no
// entries match.
func (r *Runtime) List(parentSessionID string) []RunningEntry {
	if r == nil {
		return nil
	}
	return r.entriesFor(parentSessionID)
}

// Subscribe returns a channel that receives RuntimeEvents whenever the set of
// running sub-agents changes. The channel is closed when ctx is cancelled or
// Shutdown is called. Returns a closed channel when r is nil.
func (r *Runtime) Subscribe(ctx context.Context) <-chan pubsub.Event[RuntimeEvent] {
	if r == nil {
		ch := make(chan pubsub.Event[RuntimeEvent])
		close(ch)
		return ch
	}
	return r.broker.Subscribe(ctx)
}

// Shutdown releases broker resources. It is a no-op when r is nil.
func (r *Runtime) Shutdown() {
	if r == nil {
		return
	}
	r.broker.Shutdown()
}

// publish gathers all entries for parentSessionID and sends a RuntimeEvent.
// Called with no locks held.
func (r *Runtime) publish(parentSessionID string) {
	r.broker.Publish(pubsub.UpdatedEvent, RuntimeEvent{
		ParentSessionID: parentSessionID,
		Entries:         r.entriesFor(parentSessionID),
	})
}

// entriesFor returns a snapshot of all entries belonging to parentSessionID,
// ordered by start time (then child session ID) — the entries map iterates in
// random order, and unsorted output would make UI rows shuffle on every event.
// Acquires the read lock; callers must hold no locks.
func (r *Runtime) entriesFor(parentSessionID string) []RunningEntry {
	r.mu.RLock()
	var entries []RunningEntry
	for _, e := range r.entries {
		if e.ParentSessionID == parentSessionID {
			entries = append(entries, e)
		}
	}
	r.mu.RUnlock()

	slices.SortFunc(entries, func(a, b RunningEntry) int {
		if c := a.StartedAt.Compare(b.StartedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ChildSessionID, b.ChildSessionID)
	})
	return entries
}
