package tools

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestShellDescriptionNamesItsWorkingDirectory pins the fact that keeps a
// `cd` off the front of every command. The tool guarantees that each
// session starts in the workspace and stays there; a description that
// does not say so invites the model to restate it in every call.
func TestShellDescriptionNamesItsWorkingDirectory(t *testing.T) {
	t.Parallel()

	dir := filepath.Join(t.TempDir(), "project")
	desc := shellDescription("/bin/zsh", dir)

	require.Contains(t, desc, filepath.ToSlash(dir), "the description says where commands run")
	require.Contains(t, desc, "needs no `cd`", "and says a cd is not needed to reach it")
	require.Contains(t, desc, "`working_dir`", "and where to go when the work is elsewhere")
}

// TestShellDescriptionKeepsItsContract covers the rest of what the model
// is promised, so rewording cannot quietly drop a capability.
func TestShellDescriptionKeepsItsContract(t *testing.T) {
	t.Parallel()

	desc := shellDescription("/usr/bin/fish", t.TempDir())
	for _, want := range []string{
		"`fish`",
		"`run_in_background: true`",
		"`session`",
		"`reset`",
		"cwd",
	} {
		require.True(t, strings.Contains(desc, want), "the description still mentions %s", want)
	}
}
