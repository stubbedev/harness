package agent

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/stubbedev/harness/internal/subagents"
)

// subagentRegistry tracks the sub-agents the coordinator runs: the cancel
// of every live run, and the record of every background dispatch, kept
// per dispatching session for as long as that session exists.
type subagentRegistry struct {
	mu      sync.Mutex
	cancels map[string]context.CancelFunc
	runs    map[string]*backgroundRun
	byChild map[string]string
	// byParent indexes the background runs by the session that
	// dispatched them, so a session's lookups and the walk down its tree
	// touch that session's runs rather than every run ever made.
	byParent map[string][]*backgroundRun
	// recovered grades the dispatches this process has already read out of
	// a parent session's transcript, keyed by child session, so a resume
	// sweep neither rescans the history nor registers a run twice.
	recovered map[string]bool
	// scanned holds the last message of each parent session whose
	// transcript has been read for dispatches: a later scan reads only what
	// arrived since.
	scanned map[string]string
	inbox   *liveInbox
}

func newSubagentRegistry() *subagentRegistry {
	return &subagentRegistry{
		cancels:   make(map[string]context.CancelFunc),
		runs:      make(map[string]*backgroundRun),
		byChild:   make(map[string]string),
		byParent:  make(map[string][]*backgroundRun),
		recovered: make(map[string]bool),
		scanned:   make(map[string]string),
		inbox:     newLiveInbox(),
	}
}

func (r *subagentRegistry) register(childSession string, cancel context.CancelFunc) (unregister func()) {
	r.mu.Lock()
	r.cancels[childSession] = cancel
	r.mu.Unlock()
	r.inbox.openSteering(childSession)
	return r.unregisterFunc(childSession)
}

func (r *subagentRegistry) registerBackground(parentSession, childSession, agentName string, cancel context.CancelFunc) (run *backgroundRun, unregister func()) {
	r.mu.Lock()
	run = r.addRunLocked(parentSession, childSession, agentName, dispatchSpec{}, subagents.StatusRunning)
	r.cancels[childSession] = cancel
	r.mu.Unlock()
	r.inbox.openSteering(childSession)
	return run, r.unregisterFunc(childSession)
}

// registerRecovered records a dispatch read back out of a parent session's
// transcript: a run with no goroutine behind it, interrupted until something
// resumes it. handle is reused when the transcript holds one, so a parent that
// remembers the old handle finds the run again. Callers check the child session
// is not already known, so this always registers.
func (r *subagentRegistry) registerRecovered(parentSession, childSession, agentName, handle string, spec dispatchSpec) *backgroundRun {
	r.mu.Lock()
	r.recovered[childSession] = true
	var run *backgroundRun
	if handle == "" {
		run = r.addRunLocked(parentSession, childSession, agentName, spec, subagents.StatusInterrupted)
		run.queued = false
	} else {
		run = &backgroundRun{
			handle:        handle,
			childSession:  childSession,
			parentSession: parentSession,
			agentName:     agentName,
			spec:          spec,
			status:        subagents.StatusInterrupted,
		}
		r.runs[handle] = run
		r.byChild[childSession] = handle
		r.byParent[parentSession] = append(r.byParent[parentSession], run)
	}
	// The run is terminal, so a wait handed it back would otherwise read
	// as one that produced nothing: say what stopped it and how to
	// continue it.
	run.result = fmt.Sprintf(
		"Interrupted before it finished. Its conversation is kept: call the agent tool with resume: true and handles: [%s] to continue it where it stopped.",
		run.handle)
	run.resultErr = true
	r.mu.Unlock()
	return run
}

// addRunLocked stores a new run record under a fresh handle. Callers hold mu.
func (r *subagentRegistry) addRunLocked(parentSession, childSession, agentName string, spec dispatchSpec, status subagents.RunStatus) *backgroundRun {
	run := &backgroundRun{
		handle:        r.newHandleLocked(),
		childSession:  childSession,
		parentSession: parentSession,
		agentName:     agentName,
		spec:          spec,
		status:        status,
		queued:        status == subagents.StatusRunning,
	}
	r.runs[run.handle] = run
	r.byChild[childSession] = run.handle
	r.byParent[parentSession] = append(r.byParent[parentSession], run)
	return run
}

// runsOf returns every recorded run of a dispatching session, oldest first.
func (r *subagentRegistry) runsOf(parentSession string) []*backgroundRun {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.byParent[parentSession])
}

// discovered reports whether the child session's dispatch was already read
// out of a transcript by this process.
func (r *subagentRegistry) discovered(childSession string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.recovered[childSession]
}

// markDiscovered records that the child session's dispatch has been read out
// of a transcript.
func (r *subagentRegistry) markDiscovered(childSession string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.recovered[childSession] = true
}

// scanSince returns the last message of a parent session whose transcript
// was read for dispatches, empty when it never was.
func (r *subagentRegistry) scanSince(parentSession string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.scanned[parentSession]
}

// setScan records how far a parent session's transcript has been read.
func (r *subagentRegistry) setScan(parentSession, messageID string) {
	if messageID == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.scanned[parentSession] = messageID
}

// lookupByChildRecorded returns the run record of a child session, finished
// runs included: a finished run is exactly what a resume starts from.
func (r *subagentRegistry) lookupByChildRecorded(childSession string) (*backgroundRun, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if handle, ok := r.byChild[childSession]; ok {
		run, ok := r.runs[handle]
		return run, ok
	}
	return nil, false
}

// unregisterFunc drops a child run's cancel func when the run ends. The run
// record itself stays: a finished run is what a resume starts from, and a
// parent may still collect its result.
func (r *subagentRegistry) unregisterFunc(childSession string) func() {
	var once sync.Once
	return func() {
		once.Do(func() {
			r.mu.Lock()
			delete(r.cancels, childSession)
			r.mu.Unlock()
			r.inbox.closeSteering(childSession)
		})
	}
}

func (r *subagentRegistry) newHandleLocked() string {
	for {
		handle := newSubagentHandle()
		if _, exists := r.runs[handle]; !exists {
			return handle
		}
	}
}

func (r *subagentRegistry) cancel(childSession string) bool {
	r.mu.Lock()
	cancel, ok := r.cancels[childSession]
	r.mu.Unlock()
	if ok {
		cancel()
	}
	return ok
}

func (r *subagentRegistry) cancelAll() {
	r.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(r.cancels))
	for _, cancel := range r.cancels {
		cancels = append(cancels, cancel)
	}
	r.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

// cancelDescendants cancels every live background run below session,
// walking down the dispatch tree one session at a time.
func (r *subagentRegistry) cancelDescendants(session string) {
	r.mu.Lock()
	var cancels []context.CancelFunc
	seen := map[string]bool{session: true}
	for pending := []string{session}; len(pending) > 0; {
		parent := pending[0]
		pending = pending[1:]
		for _, run := range r.byParent[parent] {
			if seen[run.childSession] {
				continue
			}
			seen[run.childSession] = true
			pending = append(pending, run.childSession)
			if cancel, ok := r.cancels[run.childSession]; ok {
				cancels = append(cancels, cancel)
			}
		}
	}
	r.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (r *subagentRegistry) isRunning(childSession string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.cancels[childSession]
	return ok
}

func (r *subagentRegistry) discard(childSession string) {
	r.mu.Lock()
	if handle, ok := r.byChild[childSession]; ok {
		if run := r.runs[handle]; run != nil {
			r.byParent[run.parentSession] = slices.DeleteFunc(r.byParent[run.parentSession], func(other *backgroundRun) bool {
				return other == run
			})
			if len(r.byParent[run.parentSession]) == 0 {
				delete(r.byParent, run.parentSession)
			}
		}
		delete(r.runs, handle)
	}
	r.mu.Unlock()
	r.cancel(childSession)
}

// forgetSession drops the records of the background runs a deleted
// session dispatched, and its inbox. A run still live is cancelled: its
// dispatcher is gone and nothing can collect what it produces.
func (r *subagentRegistry) forgetSession(session string) {
	r.mu.Lock()
	runs := r.byParent[session]
	delete(r.byParent, session)
	cancels := make([]context.CancelFunc, 0, len(runs))
	for _, run := range runs {
		delete(r.runs, run.handle)
		if r.byChild[run.childSession] == run.handle {
			delete(r.byChild, run.childSession)
		}
		delete(r.recovered, run.childSession)
		if cancel, ok := r.cancels[run.childSession]; ok {
			cancels = append(cancels, cancel)
		}
	}
	r.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	delete(r.scanned, session)
	r.inbox.forget(session)
}

func (r *subagentRegistry) lookupByChild(childSession string) (*backgroundRun, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	handle, ok := r.byChild[childSession]
	if !ok {
		return nil, false
	}
	run, ok := r.runs[handle]
	return run, ok
}

func (r *subagentRegistry) lookupByHandle(parentSession, handle string) (*backgroundRun, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	run, ok := r.runs[handle]
	if !ok || run.parentSession != parentSession {
		return nil, false
	}
	return run, true
}

func (r *subagentRegistry) handles(parentSession string) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	runs := r.byParent[parentSession]
	handles := make([]string, 0, len(runs))
	for _, run := range runs {
		handles = append(handles, run.handle)
	}
	slices.Sort(handles)
	return handles
}
