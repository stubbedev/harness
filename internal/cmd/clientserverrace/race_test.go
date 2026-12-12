// Package clientserverrace_test is a regression test for the
// HARNESS_CLIENT_SERVER=1 socket-init race documented in
// docs/notes/2026-05-11-client-server-socket-init-race.md (item F5).
//
// It lives in its own directory so it can build even if other test
// files in internal/cmd are temporarily broken — this test only needs
// the binary, not the cmd package.
package clientserverrace_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stubbedev/harness/internal/envvars"
)

// readinessErrSubstr is the user-visible error string emitted by
// ensureServer when it gives up waiting for the server socket /
// readiness probe (internal/cmd/root.go). Seeing this in any client's
// output means the race fired.
const readinessErrSubstr = "failed to initialize harness server"

const connectedSubstr = "no providers configured"

// numClients is intentionally larger than the typical CPU count to
// ensure the spawn lock + readiness probe are exercised under
// contention.
const numClients = 8

const cleanupGrace = 30 * time.Second

// budgetWithoutDeadline bounds the run when go test sets no deadline
// (-timeout 0), so a server that never comes up still fails the test.
const budgetWithoutDeadline = 5 * time.Minute

func TestClientServerSpawnRace(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping client/server spawn race test in -short mode")
	}
	// The race and its fix are unix-socket specific. Windows uses
	// named pipes via a different code path; not covered here.
	if runtime.GOOS == "windows" {
		t.Skip("skipping unix-socket specific race test on windows")
	}
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("skipping: 'go' not available on PATH")
	}

	repoRoot := repoRootFromTest(t)
	bin := buildHarnessBinary(t, repoRoot)

	// Use /tmp directly so the unix socket path stays under the
	// 104-char sockaddr_un limit on darwin. t.TempDir() can return a
	// path inside /var/folders/... that is too long.
	runDir, err := os.MkdirTemp("/tmp", "harness-race-")
	if err != nil {
		t.Fatalf("mkdtemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(runDir) })

	socketPath := filepath.Join(runDir, "harness.sock")
	host := "unix://" + socketPath

	// Fresh, isolated XDG/HOME so we don't touch the user's real
	// state or any other test's cache. These all live under runDir
	// so cleanup is one RemoveAll.
	cacheHome := filepath.Join(runDir, "cache")
	dataHome := filepath.Join(runDir, "data")
	configHome := filepath.Join(runDir, "config")
	homeDir := filepath.Join(runDir, "home")
	for _, d := range []string{cacheHome, dataHome, configHome, homeDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}

	// The race is in the spawn lock and the readiness probe, not in
	// how fast a server starts: under a loaded machine a fresh server
	// can take longer than the clients' default readiness budget. The
	// clients wait on the server's readiness for as long as the test's
	// own deadline allows, so the deadline is the only clock.
	deadline, ok := t.Deadline()
	if ok {
		deadline = deadline.Add(-cleanupGrace)
	} else {
		deadline = time.Now().Add(budgetWithoutDeadline)
	}
	readyBudget := time.Until(deadline)
	if readyBudget <= 0 {
		t.Fatalf("no time left before the test deadline %s to wait for the server", deadline)
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()

	env := []string{
		"PATH=" + os.Getenv("PATH"),
		envvars.ClientServer + "=1",
		envvars.ServerReadyTimeout + "=" + readyBudget.String(),
		"XDG_CACHE_HOME=" + cacheHome,
		"XDG_DATA_HOME=" + dataHome,
		"XDG_CONFIG_HOME=" + configHome,
		"HOME=" + homeDir,
		envvars.DisableProviderAutoUpdate + "=1",
	}

	// Make sure no server is up before we start.
	if _, err := os.Stat(socketPath); err == nil {
		t.Fatalf("socket %s exists before test started", socketPath)
	}

	// Always try to shut down any server we spawned, regardless of
	// outcome.
	t.Cleanup(func() { shutdownServer(t, socketPath) })

	type result struct {
		idx    int
		output string
		err    error
	}
	results := make([]result, numClients)

	var wg sync.WaitGroup
	start := make(chan struct{})

	for i := range numClients {
		cwd := filepath.Join(runDir, fmt.Sprintf("ws-%d", i))
		if err := os.MkdirAll(cwd, 0o700); err != nil {
			t.Fatalf("mkdir %s: %v", cwd, err)
		}
		c := exec.CommandContext(
			ctx, bin,
			"--host", host,
			"--cwd", cwd,
			"run", "hi",
		)
		c.Env = env
		wg.Go(func() {
			<-start
			out, err := c.CombinedOutput()
			results[i] = result{idx: i, output: string(out), err: err}
		})
	}

	close(start)
	wg.Wait()

	var raceFailures, unconnected []string
	for _, r := range results {
		output := strings.ToLower(r.output)
		report := fmt.Sprintf("client %d (%v):\n%s", r.idx, r.err, r.output)
		switch {
		case strings.Contains(output, readinessErrSubstr):
			raceFailures = append(raceFailures, report)
		case !strings.Contains(output, connectedSubstr):
			unconnected = append(unconnected, report)
		}
	}

	if len(raceFailures) > 0 {
		t.Fatalf(
			"client/server spawn race regressed: %d/%d clients failed\n\n%s",
			len(raceFailures), numClients,
			strings.Join(raceFailures, "\n---\n"),
		)
	}

	if len(unconnected) > 0 {
		t.Fatalf(
			"%d/%d clients exited without a workspace from the server on %s\n\n%s",
			len(unconnected), numClients, socketPath,
			strings.Join(unconnected, "\n---\n"),
		)
	}
}

// repoRootFromTest walks up from this test file's directory to find
// the repo root (the directory containing go.mod). Walking up by a
// fixed count is fragile across reorganisations.
func repoRootFromTest(t *testing.T) string {
	t.Helper()
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatalf("getwd: %v", err)
	}
	dir := cwd
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatalf("could not find go.mod walking up from %s", cwd)
		}
		dir = parent
	}
}

// buildHarnessBinary builds the harness binary once at the start of the
// test and returns the absolute path. Subsequent t.Cleanup removes
// the built artefact.
func buildHarnessBinary(t *testing.T, repoRoot string) string {
	t.Helper()

	binDir, err := os.MkdirTemp("", "harness-race-bin-")
	if err != nil {
		t.Fatalf("mkdtemp bin: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(binDir) })

	binPath := filepath.Join(binDir, "harness")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()

	cmd := exec.CommandContext(ctx, "go", "build", "-o", binPath, ".")
	cmd.Dir = repoRoot
	// Match the project's standard build flags. CGO_ENABLED=0 keeps
	// the binary statically linked and avoids surprising the test on
	// hosts without a C toolchain.
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("go build harness: %v\n%s", err, out)
	}
	return binPath
}

// shutdownServer best-effort terminates any harness server bound to
// socketPath by POSTing to /v1/control. We don't import the project's
// own client package to keep this test free of internal API churn.
func shutdownServer(t *testing.T, socketPath string) {
	t.Helper()
	if _, err := os.Stat(socketPath); err != nil {
		return
	}

	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", socketPath)
		},
	}
	hc := &http.Client{Transport: tr, Timeout: 5 * time.Second}
	defer tr.CloseIdleConnections()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	body := strings.NewReader(`{"command":"shutdown"}`)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		"http://harness.local/v1/control", body)
	if err != nil {
		t.Logf("shutdown: build request: %v", err)
		return
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := hc.Do(req)
	if err != nil {
		// Server may already be gone — not an error.
		t.Logf("shutdown: %v (probably already exited)", err)
		return
	}
	_ = resp.Body.Close()

	// Wait briefly for the socket to disappear so the next test
	// using the same path doesn't race.
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(socketPath); err != nil {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}
