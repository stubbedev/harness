// Package claudesessiontest isolates a test from the Claude Code session
// the test binary may itself run inside.
package claudesessiontest

import (
	"testing"

	"github.com/stubbedev/harness/internal/claudesession"
	"github.com/stubbedev/harness/internal/sockettest"
)

// Isolate points session discovery at a fresh configuration directory
// short enough to hold inbox sockets, and clears the inbox socket and
// peer token a surrounding Claude Code session exports, so the code under
// test sees only what the test sets up. It returns the configuration
// directory. It sets the environment, so a test calling it cannot run in
// parallel.
func Isolate(t *testing.T) string {
	t.Helper()
	dir := sockettest.Dir(t)
	t.Setenv(claudesession.ConfigDirEnv, dir)
	t.Setenv(claudesession.SelfSocketEnv, "")
	t.Setenv(claudesession.SelfTokenEnv, "")
	return dir
}
