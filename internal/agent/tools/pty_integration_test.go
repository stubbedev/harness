package tools

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

// shellOrSkip returns the path of the named shell, skipping when this
// machine does not have it.
func shellOrSkip(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Skipf("no %s on this machine", name)
	}
	return path
}

// runOne runs one command in a fresh runner over shell and returns its
// output, requiring it to succeed.
func runOne(t *testing.T, shell, command string) string {
	t.Helper()
	r := newRunnerWithShell(t, shell)
	require.Equal(t, ptyPromptRe, r.promptRe, "the startup hook installs the prompt marker")
	requireSessionShell(t, r, shell)
	res, err := r.Type(t.Context(), command, 10)
	require.NoError(t, err)
	require.NotNil(t, res.ExitCode)
	require.Equal(t, 0, *res.ExitCode)
	return res.Output
}

func TestShellIntegration_ZshSourcesUserFilesThroughMovedZdotdir(t *testing.T) {
	zsh := shellOrSkip(t, "zsh")
	home := t.TempDir()
	conf := filepath.Join(home, ".config", "zsh")
	require.NoError(t, os.MkdirAll(conf, 0o755))
	// The common layout: ~/.zshenv moves ZDOTDIR, and the rc file lives
	// there.
	require.NoError(t, os.WriteFile(filepath.Join(home, ".zshenv"), []byte("ZDOTDIR=$HOME/.config/zsh\nexport FROM_ENV=1\n"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(conf, ".zshrc"), []byte("export FROM_RC=1\nalias ls='ls --boom'\nHISTFILE=$HOME/.zsh_history\n"), 0o644))
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", "")

	out := runOne(t, zsh, `echo "$FROM_ENV $FROM_RC $HISTFILE $ZDOTDIR"; alias ls 2>/dev/null; [[ -o zle ]] && echo zle-on; true`)
	require.Equal(t, "1 1 /dev/null "+conf, out)
}

// newZshRunnerWithRc starts a zsh session whose only user rc file is rc.
func newZshRunnerWithRc(t *testing.T, rc string) *ptyRunner {
	t.Helper()
	zsh := shellOrSkip(t, "zsh")
	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, ".zshrc"), []byte(rc), 0o644))
	t.Setenv("HOME", home)
	t.Setenv("ZDOTDIR", "")
	r := newRunnerWithShell(t, zsh)
	requireSessionShell(t, r, zsh)
	return r
}

// precmdBackgroundsSubshellChild is the shape of atuin's precmd hook: a
// subshell that backgrounds a child outliving it, which leaves the
// terminal with the subshell's process group.
const precmdBackgroundsSubshellChild = "autoload -U add-zsh-hook\n" +
	"__bg_hook() { (sleep 0.5 &) }\n" +
	"add-zsh-hook precmd __bg_hook\n"

func TestShellIntegration_ZshSurvivesPrecmdHookBackgroundingSubshellChild(t *testing.T) {
	r := newZshRunnerWithRc(t, precmdBackgroundsSubshellChild)
	for i := range 3 {
		res, err := r.Type(t.Context(), fmt.Sprintf("echo round-%d", i), 10)
		require.NoError(t, err)
		require.Nil(t, res.ShellExit, "the shell must not exit after round %d", i)
		require.Equal(t, fmt.Sprintf("round-%d", i), res.Output)
	}
}

func TestShellIntegration_ZshKeepsStateAcrossCommandsWithBackgroundingPrecmdHook(t *testing.T) {
	r := newZshRunnerWithRc(t, precmdBackgroundsSubshellChild)
	dir := t.TempDir()
	res, err := r.Type(t.Context(), "cd "+dir+" && kept=yes", 10)
	require.NoError(t, err)
	require.NotNil(t, res.ExitCode)
	require.Equal(t, 0, *res.ExitCode)

	res, err = r.Type(t.Context(), `echo "$PWD $kept"`, 10)
	require.NoError(t, err)
	require.Nil(t, res.ShellExit)
	require.Equal(t, dir+" yes", res.Output)
}

func TestShellIntegration_BashSourcesBashrc(t *testing.T) {
	bash := shellOrSkip(t, "bash")
	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, ".bashrc"), []byte("export FROM_RC=1\nalias ls='ls --boom'\nHISTFILE=$HOME/.bash_history\n"), 0o644))
	t.Setenv("HOME", home)

	out := runOne(t, bash, `echo "$FROM_RC $HISTFILE"; alias ls 2>/dev/null; [[ -o emacs || -o vi ]] && echo editor-on; true`)
	require.Equal(t, "1 /dev/null", out)
}

func TestShellIntegration_ShSourcesUserEnv(t *testing.T) {
	sh := shellOrSkip(t, "sh")
	env := filepath.Join(t.TempDir(), "env.sh")
	require.NoError(t, os.WriteFile(env, []byte("FROM_ENV=1\n"), 0o644))
	t.Setenv("ENV", env)

	out := runOne(t, sh, `echo "$FROM_ENV $HISTFILE ${HARNESS_USER_ENV-unset} $ENV"`)
	require.Equal(t, "1 /dev/null unset "+env, out)
}

func TestShellIntegration_UnknownShellHasNoHook(t *testing.T) {
	t.Parallel()
	_, ok := launchFor("/usr/bin/fish", posixDialect)
	require.False(t, ok)
	_, ok = launchFor("pwsh.exe", powershellDialect)
	require.False(t, ok)
}

func TestIntegrationDir_IsContentAddressed(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	a, err := integrationDir(map[string]string{"rc": "one"})
	require.NoError(t, err)
	b, err := integrationDir(map[string]string{"rc": "two"})
	require.NoError(t, err)
	require.NotEqual(t, a, b)
	got, err := os.ReadFile(filepath.Join(a, "rc"))
	require.NoError(t, err)
	require.Equal(t, "one", string(got))
}

func TestShellSession_CarriesAgentMarkers(t *testing.T) {
	sh := shellOrSkip(t, "sh")
	require.Equal(t, "1 harness harness", runOne(t, sh, `echo "$HARNESS $AGENT $AI_AGENT"`))
}
