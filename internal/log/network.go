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

// networkSignature renders the network path provider traffic takes into a
// comparable string. On Linux that is the default routes and the IPv4
// addresses of the interfaces they leave through, so interfaces no request
// uses (container veths and bridges coming and going, rotating IPv6 privacy
// addresses) never count as a change; elsewhere it is every interface.
func networkSignature() string {
	if runtime.GOOS == "linux" {
		if routeTable, err := os.ReadFile("/proc/net/route"); err == nil {
			return defaultPathSignature(string(routeTable), interfaceIPv4Addrs)
		}
	}
	return allInterfacesSignature()
}

// defaultPathSignature renders the default routes of a /proc/net/route table
// and the addresses ipv4AddrsOf reports for each interface they use.
func defaultPathSignature(routeTable string, ipv4AddrsOf func(iface string) string) string {
	var routes []string
	ifaces := make(map[string]struct{})
	for _, line := range strings.Split(routeTable, "\n")[1:] {
		fields := strings.Fields(line)
		if len(fields) < 8 || fields[1] != "00000000" {
			continue
		}
		routes = append(routes, fields[0]+"|"+fields[2]+"|"+fields[3]+"|"+fields[6])
		ifaces[fields[0]] = struct{}{}
	}
	sort.Strings(routes)
	names := make([]string, 0, len(ifaces))
	for name := range ifaces {
		names = append(names, name)
	}
	sort.Strings(names)

	var b strings.Builder
	b.WriteString("routes:")
	b.WriteString(strings.Join(routes, ","))
	b.WriteByte('\n')
	for _, name := range names {
		b.WriteString(name)
		b.WriteByte('|')
		b.WriteString(ipv4AddrsOf(name))
		b.WriteByte('\n')
	}
	return b.String()
}

// interfaceIPv4Addrs renders the sorted IPv4 addresses of the named interface.
func interfaceIPv4Addrs(name string) string {
	iface, err := net.InterfaceByName(name)
	if err != nil {
		return "error:" + err.Error()
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return "error:" + err.Error()
	}
	var formatted []string
	for _, addr := range addrs {
		if ipNet, ok := addr.(*net.IPNet); ok && ipNet.IP.To4() != nil {
			formatted = append(formatted, ipNet.String())
		}
	}
	sort.Strings(formatted)
	return strings.Join(formatted, ",")
}

// allInterfacesSignature renders every interface and its addresses, for
// hosts without a readable route table.
func allInterfacesSignature() string {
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
	return b.String()
}
