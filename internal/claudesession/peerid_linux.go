//go:build linux

package claudesession

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/stubbedev/harness/internal/procstart"
)

// machineIDPaths are where the machine id is read from, most preferred
// first, the order a Claude Code session tries them in.
var machineIDPaths = []string{"/etc/machine-id", "/var/lib/dbus/machine-id"}

// processIdentity reports the two values a peer validates a record
// against: the pid domain the process belongs to, and the process start
// time. Both are read the way a Claude Code session reads them, because
// the peer compares the strings it computed with the ones written here.
func processIdentity() (pidDomain, procStart string, err error) {
	return readIdentity(machineIDPaths, "/proc/self/ns/pid", os.Getpid())
}

func readIdentity(machineIDPaths []string, pidNamespaceLink string, pid int) (pidDomain, procStart string, err error) {
	pidDomain, err = readPIDDomain(machineIDPaths, pidNamespaceLink)
	if err != nil {
		return "", "", err
	}
	started, err := procstart.Read(pid)
	if err != nil {
		return "", "", err
	}
	return pidDomain, started.String(), nil
}

// readPIDDomain identifies the pid namespace this process lives in, so
// two machines sharing a socket directory cannot mistake each other's
// pids.
func readPIDDomain(machineIDPaths []string, pidNamespaceLink string) (string, error) {
	machineID, err := readMachineID(machineIDPaths)
	if err != nil {
		return "", err
	}
	ns, err := os.Readlink(pidNamespaceLink)
	if err != nil {
		return "", fmt.Errorf("reading the pid namespace: %w", err)
	}
	return fmt.Sprintf("linux:%s:%s", machineID, ns), nil
}

func readMachineID(paths []string) (string, error) {
	errs := make([]error, 0, len(paths))
	for _, path := range paths {
		machineID, err := os.ReadFile(path)
		if err == nil {
			return strings.TrimSpace(string(machineID)), nil
		}
		errs = append(errs, err)
	}
	return "", fmt.Errorf("reading the machine id: %w", errors.Join(errs...))
}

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
