package agent

import (
	"context"
	"sync"
)

// signalMap is a per-key close-and-replace wakeup channel. A waiter
// fetches the key's channel before reading the state it waits on and
// selects on it after; broadcast closes and replaces the channel under
// the same lock, so a change landing between the read and the select
// still wakes the waiter.
type signalMap struct {
	mu    sync.Mutex
	chans map[string]chan struct{}
}

// Chan returns the key's current wakeup channel.
func (s *signalMap) Chan(key string) chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.chanLocked(key)
}

// Broadcast wakes everyone waiting on the key.
func (s *signalMap) Broadcast(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.broadcastLocked(key)
}

// Forget wakes everyone waiting on the key one last time and drops its
// channel, for a key that is gone for good.
func (s *signalMap) Forget(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if ch := s.chans[key]; ch != nil {
		close(ch)
		delete(s.chans, key)
	}
}

func (s *signalMap) chanLocked(key string) chan struct{} {
	if s.chans == nil {
		s.chans = map[string]chan struct{}{}
	}
	ch := s.chans[key]
	if ch == nil {
		ch = make(chan struct{})
		s.chans[key] = ch
	}
	return ch
}

func (s *signalMap) broadcastLocked(key string) {
	if ch := s.chans[key]; ch != nil {
		close(ch)
	}
	if s.chans == nil {
		s.chans = map[string]chan struct{}{}
	}
	s.chans[key] = make(chan struct{})
}

// awaitRegistered blocks until resolve reports the record for an id
// registered, the id can no longer register, a wakeup arrives or ctx ends,
// returning nil in the two latter cases. The wakeup channel is fetched
// before resolving, so a registration landing between the two still ends
// the hold: tool calls in one step run concurrently, so the call that mints
// an id may only reach its registry a moment after the wait names it.
func awaitRegistered[T any](ctx context.Context, wake func() chan struct{}, resolve func() (*T, bool)) *T {
	for {
		wakeup := wake()
		record, pending := resolve()
		if record != nil || !pending {
			return record
		}
		select {
		case <-wakeup:
		case <-ctx.Done():
			return nil
		}
	}
}

// awaitPending holds every id a registry may still mint, all within one
// bound, returning the records that registered and the ids that did not.
func awaitPending[T any](ctx context.Context, ids []string, await func(context.Context, string) *T) ([]*T, []string) {
	var records []*T
	var missing []string
	for _, id := range ids {
		if record := await(ctx, id); record != nil {
			records = append(records, record)
			continue
		}
		missing = append(missing, id)
	}
	return records, missing
}

// queueArrivalSignals carries two facts about prompts queued for a busy
// session, both keyed by session:
//
//   - a monotonic epoch, bumped once per queued prompt, so a tool call
//     can tell "a prompt arrived while I ran" from a stable queue by
//     comparing snapshots taken around its execution;
//   - a wakeup channel, so a wait blocked on the session returns the
//     moment a prompt lands instead of sleeping to its timeout.
//
// Both change under the signal map's lock, so a waiter that reads the
// epoch after fetching the channel never misses an arrival.
type queueArrivalSignals struct {
	signalMap
	epochs map[string]uint64
}

func newQueueArrivalSignals() *queueArrivalSignals {
	return &queueArrivalSignals{epochs: map[string]uint64{}}
}

// notify records one queued prompt for the session and wakes every
// waiter parked on it.
func (q *queueArrivalSignals) notify(sessionID string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.epochs[sessionID]++
	q.broadcastLocked(sessionID)
}

// chanFor returns the session's current wakeup channel. Fetch it before
// reading the epoch and select on it after.
func (q *queueArrivalSignals) chanFor(sessionID string) chan struct{} {
	return q.Chan(sessionID)
}

// epoch returns how many prompts have been queued for the session since
// it was first seen.
func (q *queueArrivalSignals) epoch(sessionID string) uint64 {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.epochs[sessionID]
}
