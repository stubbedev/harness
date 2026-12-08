//go:build linux

package claudesession

import (
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// processIdentity reports the two values a peer validates a record
// against: the pid domain the process belongs to, and the process start
// time. Both are read the way a Claude Code session reads them, because
// the peer compares the strings it computed with the ones written here.
func processIdentity() (domain, start string, ok bool) {
	domain, domainOK := readPIDDomain()
	start, startOK := processStart(os.Getpid())
	if !domainOK || !startOK {
		return "", "", false
	}
	return domain, start, true
}

// pidDomain identifies the pid namespace this process lives in, so two
// machines sharing a socket directory cannot mistake each other's pids.
func readPIDDomain() (string, bool) {
	machineID, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		if machineID, err = os.ReadFile("/var/lib/dbus/machine-id"); err != nil {
			return "", false
		}
	}
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		return "", false
	}
	return fmt.Sprintf("linux:%s:%s", strings.TrimSpace(string(machineID)), ns), true
}

// processStart reads the process start time from /proc/<pid>/stat: the
// twenty-second field, in clock ticks since boot.
func processStart(pid int) (string, bool) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return "", false
	}
	// The command name is parenthesised and may itself contain spaces or
	// parentheses, so fields are counted from after the last ')'.
	close := strings.LastIndexByte(string(raw), ')')
	if close < 0 || close+2 >= len(raw) {
		return "", false
	}
	fields := strings.Fields(string(raw[close+2:]))
	if len(fields) < 20 {
		return "", false
	}
	start := fields[19]
	if _, err := strconv.ParseUint(start, 10, 64); err != nil {
		return "", false
	}
	return start, true
}

// unsupportedIdentityReason explains why registration is unavailable. On
// Linux it never is, so this is empty.
func unsupportedIdentityReason() string { return "" }

// socketDirCandidates lists the directories a Claude Code session accepts
// for an inbox socket, most preferred first.
func socketDirCandidates() []string {
	dirs := []string{}
	if runtimeDir := os.Getenv("XDG_RUNTIME_DIR"); runtimeDir != "" {
		dirs = append(dirs, filepath.Join(runtimeDir, "cc-socks"))
	}
	if uid := os.Getuid(); uid >= 0 {
		dirs = append(dirs, filepath.Join("/run/user", strconv.Itoa(uid), "cc-socks"))
	}
	return append(dirs,
		filepath.Join(os.TempDir(), fmt.Sprintf("cc-socks-%d", os.Getuid())),
		filepath.Join(os.TempDir(), "cc-socks"),
	)
}

func listen(socket string) (net.Listener, error) {
	var lc net.ListenConfig
	return lc.Listen(context.Background(), "unix", socket)
}
