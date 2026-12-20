package agent

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stubbedev/harness/internal/subagents"

	"charm.land/fantasy"

	"github.com/stubbedev/harness/internal/message"
)

// maxLiveInboxMessages caps how many unread background-agent messages may
// pend on one dispatching session. Beyond the cap send_message fails: a
// dispatcher that never reads would otherwise let a child grow its context
// without bound. The failure is the backpressure — the child's model sees
// the error and can stop sending.
const maxLiveInboxMessages = 50

// SubagentInboxMessage is a message a running background sub-agent sent to
// the session that dispatched it.
type SubagentInboxMessage struct {
	AgentName string
	Handle    string
	// ChildSessionID identifies the sender's session so the frontend can
	// attribute the report-back to its background task.
	ChildSessionID string
	Text           string
	// Steering carries a user message that was already persisted to the
	// child session (the steer path, see Coordinator.SteerSubagent). The
	// draining fold injects it into the child's context as-is instead of
	// creating a SubagentNote, so the steering message reads as plain
	// user text and is stored exactly once.
	Steering *message.Message
}

// SubagentInboxSource supplies the messages background sub-agents sent to a
// session. SessionAgent drains it in PrepareStep so a message from a running
// child lands in its dispatcher's next step rather than in the child's
// dispatch result. The coordinator is the only implementation.
type SubagentInboxSource interface {
	DrainSubagentInbox(sessionID string) []SubagentInboxMessage
	// RestoreSubagentInbox puts drained messages that could not be
	// delivered back at the front of the session's inbox, so the next
	// step reads them instead of losing them.
	RestoreSubagentInbox(sessionID string, msgs []SubagentInboxMessage)
}

// SubagentDispatchDiscarder undoes a sub-agent dispatch that started
// while its message was still streaming and whose step then discarded
// it: the model never saw its result, so the run is cancelled and no wait
// or report ever mentions it. The coordinator is the only implementation.
type SubagentDispatchDiscarder interface {
	DiscardSubagentDispatch(childSessionID string)
}

// QueueArrivalNotifier is told when a prompt is queued for a busy
// session. The coordinator is the only implementation: it stamps the
// arrival so a tool call can report it, and wakes a wait parked on the
// session so the prompt is surfaced instead of sleeping to the timeout.
type QueueArrivalNotifier interface {
	NotifyQueueArrival(sessionID string)
}

// liveInbox is the per-dispatching-session inbox for messages from running
// background sub-agents. Unlike the per-child completion inbox, entries are
// keyed by the parent session and many children may write the same key
// concurrently, so appends and drains share one mutex and preserve arrival
// order across children.
//
// Wakeups use close-and-replace channels: notify closes the current channel
// (waking every waiter, however many are blocked on it) and installs a fresh
// one. A waiter re-fetches the channel each loop iteration before it drains,
// which makes record -> notify strictly ordered against drain -> select, so
// no wakeup can be lost between the state check and the wait.
type liveInbox struct {
	mu      sync.Mutex
	items   map[string][]SubagentInboxMessage
	signals signalMap
	// steerable holds the child sessions whose run is live and still
	// takes steps, so a steering message recorded for one is read.
	steerable map[string]bool
}

// errSubagentNotRunning is returned for steering a child whose run has
// ended or never started: it takes no further step to read the message.
var errSubagentNotRunning = errors.New("agent is not running")

func newLiveInbox() *liveInbox {
	return &liveInbox{
		items:     make(map[string][]SubagentInboxMessage),
		steerable: make(map[string]bool),
	}
}

// openSteering marks a child session's run as live, so steering
// messages for it are accepted.
func (in *liveInbox) openSteering(childSessionID string) {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.steerable[childSessionID] = true
}

// closeSteering ends a child session's run for steering and returns the
// steering messages it never read. Under the same lock as
// recordSteering, so a message is either returned here or refused
// there, never lost in between.
func (in *liveInbox) closeSteering(childSessionID string) []SubagentInboxMessage {
	in.mu.Lock()
	defer in.mu.Unlock()
	delete(in.steerable, childSessionID)
	unread := in.items[childSessionID]
	delete(in.items, childSessionID)
	return unread
}

// isSteerable reports whether a child session's run accepts steering.
func (in *liveInbox) isSteerable(childSessionID string) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	return in.steerable[childSessionID]
}

// recordSteering queues a steering message for a live child run.
func (in *liveInbox) recordSteering(childSessionID string, msg SubagentInboxMessage) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if !in.steerable[childSessionID] {
		return errSubagentNotRunning
	}
	if pending, ok := in.appendLocked(childSessionID, msg); !ok {
		return fmt.Errorf("the agent already has %d unread messages pending; wait for it to take a step", pending)
	}
	return nil
}

// signalChan returns the current wakeup channel for a session. Fetch it
// before draining state; see the type comment for the ordering argument.
func (in *liveInbox) signalChan(parentSessionID string) chan struct{} {
	return in.signals.Chan(parentSessionID)
}

// notify wakes everyone waiting on the session's inbox.
func (in *liveInbox) notify(parentSessionID string) {
	in.signals.Broadcast(parentSessionID)
}

// record appends a message to a session's inbox, refusing once the cap is
// reached so a sender that outpaces its dispatcher gets an error instead of
// growing the dispatcher's context without bound.
func (in *liveInbox) record(parentSessionID string, msg SubagentInboxMessage) error {
	in.mu.Lock()
	defer in.mu.Unlock()
	if pending, ok := in.appendLocked(parentSessionID, msg); !ok {
		return fmt.Errorf(
			"the orchestrator already has %d unread messages pending and is not reading them; stop sending messages and finish your run",
			pending,
		)
	}
	return nil
}

// appendLocked appends under the held lock unless the session already
// has the capped number of messages pending. It returns the pending
// count and whether the message was appended.
func (in *liveInbox) appendLocked(sessionID string, msg SubagentInboxMessage) (int, bool) {
	pending := in.items[sessionID]
	if len(pending) >= maxLiveInboxMessages {
		return len(pending), false
	}
	in.items[sessionID] = append(pending, msg)
	return len(pending) + 1, true
}

// drain takes every pending message for a session.
func (in *liveInbox) drain(parentSessionID string) []SubagentInboxMessage {
	in.mu.Lock()
	defer in.mu.Unlock()
	msgs := in.items[parentSessionID]
	delete(in.items, parentSessionID)
	return msgs
}

// restore puts drained messages back ahead of whatever arrived since.
// They were accepted once, so the cap that refuses new senders does not
// apply to them.
func (in *liveInbox) restore(parentSessionID string, msgs []SubagentInboxMessage) {
	if len(msgs) == 0 {
		return
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	in.items[parentSessionID] = append(slices.Clone(msgs), in.items[parentSessionID]...)
}

// forget drops everything kept for a session that no longer exists: its
// pending messages, its steering state and its wakeup channel.
func (in *liveInbox) forget(sessionID string) {
	in.mu.Lock()
	delete(in.items, sessionID)
	delete(in.steerable, sessionID)
	in.mu.Unlock()
	in.signals.Forget(sessionID)
}

// drainFrom takes the pending messages sent via the given handles, leaving
// the rest for later readers.
func (in *liveInbox) drainFrom(parentSessionID string, handles map[string]bool) []SubagentInboxMessage {
	in.mu.Lock()
	defer in.mu.Unlock()
	items := in.items[parentSessionID]
	var taken, kept []SubagentInboxMessage
	for _, item := range items {
		if handles[item.Handle] {
			taken = append(taken, item)
		} else {
			kept = append(kept, item)
		}
	}
	if len(kept) == 0 {
		delete(in.items, parentSessionID)
	} else {
		in.items[parentSessionID] = kept
	}
	return taken
}

// backgroundRun tracks one sub-agent dispatched in the background: the agent
// tool returned a handle immediately, and the child runs on its own goroutine
// until it completes, fails, or is cancelled. Its final response (including
// any SubagentStop hook context) is kept here until the dispatcher collects
// it with the wait tool, which hands it back exactly once and then lets the
// text go. The record itself lives as long as the session that dispatched
// it, so a result survives the turn that started it and remains
// collectable in later turns.
type backgroundRun struct {
	handle        string
	childSession  string
	parentSession string
	agentName     string
	// spec is what a resume needs to run this dispatch again in its own
	// child session, and whether that is possible at all.
	spec dispatchSpec

	mu sync.Mutex
	// status is the run's lifecycle; the run has finished exactly when
	// it is terminal, so there is no separate flag to disagree with it.
	status    subagents.RunStatus
	result    string
	resultErr bool
	worktree  *WorktreeResult
	queued    bool
	collected bool
	// noAutoResume marks a run harness must not restart on its own: it
	// already was, or the orchestrator stopped it deliberately. An
	// explicit resume still works.
	noAutoResume bool
}

// setSpec records what continuing this dispatch needs. It is called once, as
// the dispatch starts.
func (r *backgroundRun) setSpec(spec dispatchSpec) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spec = spec
}

// resumable reports whether the run stopped without finishing and can be
// continued in its child session.
func (r *backgroundRun) resumable() bool {
	_, ok := r.resumableRun()
	return ok
}

// resumableRun describes the run when it can be continued.
func (r *backgroundRun) resumableRun() (ResumableRun, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.spec.resumable || !r.status.IsResumable() {
		return ResumableRun{}, false
	}
	return ResumableRun{
		ChildSessionID: r.childSession,
		Name:           r.agentName,
		Color:          r.spec.color,
		Model:          r.spec.model,
		Status:         r.status,
	}, true
}

// finished reports whether the run is over, without taking anything.
func (r *backgroundRun) finished() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status.IsTerminal()
}

// reactivate prepares a finished run to be resumed: the result it collected
// last time is dropped, and its status goes back to running. It reports false
// when the run is still live, which no resume may interrupt.
func (r *backgroundRun) reactivate() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.status.IsTerminal() {
		return false
	}
	r.status = subagents.StatusRunning
	r.result = ""
	r.resultErr = false
	r.collected = false
	r.queued = true
	return true
}

// suppressAutoResume records that harness must not restart this run on its
// own: it already did once, or the run was stopped deliberately.
func (r *backgroundRun) suppressAutoResume() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.noAutoResume = true
}

// autoResumeSuppressed reports whether harness must leave the run alone until
// something asks for it explicitly.
func (r *backgroundRun) autoResumeSuppressed() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.noAutoResume
}

// finish records the terminal state exactly once. Later calls are no-ops so
// a duplicate finish cannot overwrite the collected result.
func (r *backgroundRun) finish(status subagents.RunStatus, resp fantasy.ToolResponse) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.status.IsTerminal() {
		return
	}
	if !status.IsTerminal() {
		// A run cannot finish into a live status; one that tries has
		// failed in a way nothing else reported.
		status = subagents.StatusFailed
	}
	r.status = status
	r.result = resp.Content
	r.resultErr = resp.IsError
	var metadata struct {
		Worktree *WorktreeResult `json:"worktree"`
	}
	if json.Unmarshal([]byte(resp.Metadata), &metadata) == nil {
		r.worktree = metadata.Worktree
	}
}

// snapshot returns the run's current state.
func (r *backgroundRun) snapshot() (finished bool, status subagents.RunStatus, result string, resultErr bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.status.IsTerminal(), r.status, r.result, r.resultErr
}

// take returns the run's state and claims its result for this caller, in
// one lock, so two waits racing on one finished run cannot both be told
// they collected it.
func (r *backgroundRun) take() (finished bool, status subagents.RunStatus, result string, resultErr bool, delivered bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	finished = r.status.IsTerminal()
	delivered = finished && !r.collected
	result = r.result
	if delivered {
		r.collected = true
		// Handed back: a later wait only reports that it was, so the
		// text, which can be a whole report, is not kept for it.
		r.result = ""
	}
	return finished, r.status, result, r.resultErr, delivered
}

// isFinished reports whether the run has terminated.
func (r *backgroundRun) isFinished() bool {
	finished, _, _, _ := r.snapshot()
	return finished
}

func (r *backgroundRun) markStarted() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.queued = false
}

func (r *backgroundRun) isQueued() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.queued
}

func (r *backgroundRun) isCollected() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.collected
}

// subagentHandlePrefix starts every background dispatch handle. What
// follows it is random, so handles carry no order and a wait recognises one
// by this shape alone.
const subagentHandlePrefix = "bg-"

// newSubagentHandle mints a short, model-friendly handle for a background
// dispatch (the prefix plus 8 hex chars). Collisions are handled by the
// caller.
func newSubagentHandle() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// crypto/rand failing is a broken system; fall back to something
		// still unique-ish rather than panicking in the dispatch path.
		return fmt.Sprintf("%s%x", subagentHandlePrefix, time.Now().UnixNano())
	}
	return subagentHandlePrefix + hex.EncodeToString(b[:])
}

// isSubagentHandle reports whether id has the shape newSubagentHandle
// mints. Such a handle reaches the model only in the result of the call
// that registered it, so one this session does not own is either invented
// or already forgotten, and never arrives later.
func isSubagentHandle(id string) bool {
	digits, ok := strings.CutPrefix(id, subagentHandlePrefix)
	if !ok || digits == "" {
		return false
	}
	for _, digit := range digits {
		if (digit < '0' || digit > '9') && (digit < 'a' || digit > 'f') {
			return false
		}
	}
	return true
}
