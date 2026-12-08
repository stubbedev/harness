package claudesession

import (
	"os"
	"strconv"
	"sync"
	"time"
)

const (
	// burstMessages is how many messages one sender may deliver inside
	// burstWindow before the rest of the window is dropped. A peer
	// delivers one frame per connection, so a loop, a retry storm or a
	// confused agent is what this bounds; a conversation stays far below
	// it.
	burstMessages = 8

	// burstWindow is the span a sender's budget covers. It resets whole:
	// a sender that spread its messages evenly gets a fresh budget at the
	// same moment as one that did not, which is enough to bound a flood
	// without holding a queue of arrival times per sender.
	burstWindow = 10 * time.Second

	// maxInFlight bounds how many connections the inbox serves at once,
	// so a flood costs a bounded number of goroutines instead of one per
	// connection.
	maxInFlight = 8
)

// deliveryBudget bounds what peers may push at this process. Each method is
// safe for concurrent use: connections are served on their own goroutines.
type deliveryBudget struct {
	// now is the clock, injected so a test does not have to wait out a
	// window.
	now func() time.Time

	slots chan struct{}

	mu      sync.Mutex
	senders map[string]*senderWindow
}

type senderWindow struct {
	start time.Time
	count int
}

// peerIdentity is who opened a connection to this process's inbox: the uid
// that must be this user's, and the pid a delivery budget is kept per.
type peerIdentity struct {
	uid int
	pid int
}

// sameUser reports whether identity is this user. A delivery from anyone
// else is refused: the inbox is a surface for the user's own agents, and
// the socket is already private to them.
func (id peerIdentity) sameUser() bool { return id.uid == os.Getuid() }

func newDeliveryBudget() *deliveryBudget {
	return &deliveryBudget{
		now:     time.Now,
		slots:   make(chan struct{}, maxInFlight),
		senders: make(map[string]*senderWindow),
	}
}

// enter claims a connection slot, and reports false when the inbox is
// already serving its maximum. Every successful enter needs a leave.
func (b *deliveryBudget) enter() bool {
	select {
	case b.slots <- struct{}{}:
		return true
	default:
		return false
	}
}

func (b *deliveryBudget) leave() { <-b.slots }

// allow records one message from the sender and reports whether it fits the
// budget of the window it arrived in. A sender this process cannot identify
// is accounted under an empty key, so it shares one budget.
func (b *deliveryBudget) allow(sender string) bool {
	now := b.now()

	b.mu.Lock()
	defer b.mu.Unlock()

	window, ok := b.senders[sender]
	if !ok || now.Sub(window.start) >= burstWindow {
		b.senders[sender] = &senderWindow{start: now, count: 1}
		b.forgetExpired(now)
		return true
	}
	if window.count >= burstMessages {
		return false
	}
	window.count++
	return true
}

// forgetExpired drops the senders whose window has passed, so a machine
// that saw many peers does not keep a counter for each of them. The caller
// holds the lock.
func (b *deliveryBudget) forgetExpired(now time.Time) {
	for sender, window := range b.senders {
		if now.Sub(window.start) >= burstWindow {
			delete(b.senders, sender)
		}
	}
}

// budgetKey is what a delivery is accounted against: the sender's pid when
// the kernel named it, and otherwise a key derived from the frame's own
// sender field.
func budgetKey(id peerIdentity, ok bool, from string) string {
	if ok {
		return "pid:" + strconv.Itoa(id.pid)
	}
	return "from:" + from
}
