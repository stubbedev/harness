package log

import (
	"context"
	"fmt"
	"net"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// resumeSkew is how much further the wall clock must advance than the
// monotonic clock between two polls to count as a resume from suspend.
const resumeSkew = 5 * time.Second

// NetworkChange describes why the network path a request relied on may be
// stale.
type NetworkChange struct {
	// NetworkChanged reports that the host's interface configuration or
	// default route differs from the last observation.
	NetworkChanged bool
	// Resumed reports that the wall clock advanced substantially more than
	// the monotonic clock, as happens across a suspend and resume.
	Resumed bool
}

// Any reports whether the network path may have changed.
func (c NetworkChange) Any() bool {
	return c.NetworkChanged || c.Resumed
}

// NetworkWatcher detects network configuration changes and resume from
// suspend. Poll before reusing pooled connections, or consume Watch to be
// notified when either happens.
type NetworkWatcher struct {
	snapshot func() string
	clock    func() (wall, mono time.Time)

	mu          sync.Mutex
	initialized bool
	lastNetwork string
	lastWall    time.Time
	lastMono    time.Time
}

// NewNetworkWatcher returns a watcher over the current host's network
// configuration and clocks. The first Poll records a baseline and reports no
// change.
func NewNetworkWatcher() *NetworkWatcher {
	return newNetworkWatcher(networkSignature, systemClock)
}

func newNetworkWatcher(snapshot func() string, clock func() (wall, mono time.Time)) *NetworkWatcher {
	return &NetworkWatcher{snapshot: snapshot, clock: clock}
}

func systemClock() (wall, mono time.Time) {
	now := time.Now()
	return now.Round(0), now
}

// Poll compares the network configuration and clocks with the previous
// observation and returns what changed since then.
func (w *NetworkWatcher) Poll() NetworkChange {
	w.mu.Lock()
	defer w.mu.Unlock()

	network := w.snapshot()
	wall, mono := w.clock()
	if !w.initialized {
		w.initialized = true
		w.lastNetwork = network
		w.lastWall = wall
		w.lastMono = mono
		return NetworkChange{}
	}

	change := NetworkChange{NetworkChanged: network != w.lastNetwork}
	if wall.Sub(w.lastWall)-mono.Sub(w.lastMono) >= resumeSkew {
		change.Resumed = true
	}
	w.lastNetwork = network
	w.lastWall = wall
	w.lastMono = mono
	return change
}

// Watch polls every interval and sends coalesced changes on the returned
// channel until ctx is done. The channel is closed when ctx is done. Poll
// once before starting Watch to establish the baseline.
func (w *NetworkWatcher) Watch(ctx context.Context, interval time.Duration) <-chan NetworkChange {
	if interval <= 0 {
		interval = time.Second
	}
	events := make(chan NetworkChange, 1)
	go func() {
		defer close(events)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				change := w.Poll()
				if !change.Any() {
					continue
				}
				select {
				case events <- change:
				default:
					select {
					case pending := <-events:
						change.NetworkChanged = change.NetworkChanged || pending.NetworkChanged
						change.Resumed = change.Resumed || pending.Resumed
					default:
					}
					select {
					case events <- change:
					default:
					}
				}
			}
		}
	}()
	return events
}

// networkSignature renders the host's interfaces, addresses and default
// routes into a comparable string.
func networkSignature() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return "error:" + err.Error()
	}
	sort.Slice(ifaces, func(i, j int) bool {
		if ifaces[i].Index != ifaces[j].Index {
			return ifaces[i].Index < ifaces[j].Index
		}
		return ifaces[i].Name < ifaces[j].Name
	})
	var b strings.Builder
	for _, iface := range ifaces {
		fmt.Fprintf(&b, "%d|%s|%s|%s|%d|", iface.Index, iface.Name, iface.HardwareAddr, iface.Flags, iface.MTU)
		addrs, err := iface.Addrs()
		if err != nil {
			fmt.Fprintf(&b, "error:%v", err)
		} else {
			formatted := make([]string, len(addrs))
			for i, addr := range addrs {
				formatted[i] = addr.String()
			}
			sort.Strings(formatted)
			b.WriteString(strings.Join(formatted, ","))
		}
		b.WriteByte('\n')
	}
	if routes := defaultRouteSignature(); routes != "" {
		b.WriteString("routes:")
		b.WriteString(routes)
		b.WriteByte('\n')
	}
	return b.String()
}

func defaultRouteSignature() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	data, err := os.ReadFile("/proc/net/route")
	if err != nil {
		return ""
	}
	var defaults []string
	for _, line := range strings.Split(string(data), "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) < 8 || fields[1] != "00000000" {
			continue
		}
		defaults = append(defaults, fields[0]+"|"+fields[2]+"|"+fields[3])
	}
	sort.Strings(defaults)
	return strings.Join(defaults, ",")
}
