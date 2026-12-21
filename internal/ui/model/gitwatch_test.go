package model

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/fsd"
)

// runGit runs git in dir, failing the test on error.
func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.com",
	)
	out, err := cmd.CombinedOutput()
	require.NoError(t, err, "git %s: %s", strings.Join(args, " "), out)
}

func TestResolveGitDirs(t *testing.T) {
	t.Parallel()

	// Build the repo under the checkout, not TMPDIR: git's rev-printed
	// path form varies across git versions and runner images (symlinks
	// resolved or not, Windows short vs long names), and a plain path
	// under the working tree gives every platform the same answer.
	base, err := os.Getwd()
	require.NoError(t, err)
	dir, err := os.MkdirTemp(base, "gitdirs-")
	require.NoError(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })

	runGit(t, dir, "init", "-b", "main")
	wantGitDir := filepath.ToSlash(filepath.Join(dir, ".git"))
	d := resolveGitDirs(dir)
	require.Equal(t, wantGitDir, filepath.ToSlash(d.gitDir))
	require.Equal(t, wantGitDir, filepath.ToSlash(d.commonDir))

	d = resolveGitDirs(t.TempDir())
	require.Empty(t, d.gitDir)
	require.Empty(t, d.commonDir)
}

func TestBranchFromPorcelain(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		status string
		want   string
	}{
		{name: "tracking branch", status: "## main...origin/main", want: "main"},
		{name: "no upstream", status: "## main", want: "main"},
		{name: "dotted branch name", status: "## release/1.0...origin/release/1.0", want: "release/1.0"},
		{name: "ahead and behind", status: "## main...origin/main [ahead 2, behind 3]", want: "main"},
		{name: "detached head", status: "## HEAD (no branch)", want: "HEAD"},
		{name: "unborn branch", status: "## No commits yet on main", want: "main"},
		{name: "no branch header", status: " M a.go", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			require.Equal(t, tt.want, branchFromPorcelain(tt.status))
		})
	}
}

// TestGitWatcherReactive drives the git watcher end to end: the initial
// refresh, the poke path (an agent edit that never touches .git), the
// filesystem path (git add and commit writing the index and refs), and a
// branch switch writing HEAD. It must not run in parallel with other
// watcher tests: the watcher is a package-level singleton with one
// watched target at a time.
func TestGitWatcherReactive(t *testing.T) {
	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	write := func(name string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(name), 0o644))
	}
	write("a.txt")
	runGit(t, dir, "add", "a.txt")
	runGit(t, dir, "commit", "-m", "init")

	status := func() string {
		return gitWatch.status(dir)
	}
	await := func(substring string) {
		t.Helper()
		require.Eventually(t, func() bool {
			return strings.Contains(status(), substring)
		}, 10*time.Second, 50*time.Millisecond, "expected %q in %q", substring, status())
	}
	awaitAbsent := func(substring string) {
		t.Helper()
		require.Eventually(t, func() bool {
			return !strings.Contains(status(), substring)
		}, 10*time.Second, 50*time.Millisecond, "expected %q gone from %q", substring, status())
	}

	// The draw path returns the (empty) cached value and never blocks;
	// the initial refresh lands in the background.
	require.Empty(t, status())
	await("main")
	require.NotContains(t, status(), "[")

	// A worktree-only change is invisible to the .git watch: it is the
	// tool-result poke that must pick it up.
	write("untracked.txt")
	gitWatch.pokeSoon()
	await("?1")

	// git add rewrites the index: the filesystem watch alone must move
	// the count from untracked to staged.
	runGit(t, dir, "add", "untracked.txt")
	await("+1")
	require.NotContains(t, status(), "?1")

	// A commit rewrites index and refs; the summary goes quiet again.
	runGit(t, dir, "commit", "-m", "second")
	awaitAbsent("[")

	// Checking out a branch rewrites HEAD.
	runGit(t, dir, "checkout", "-b", "feature")
	await("feature")

	// Detached HEAD shows the short SHA, not the literal "HEAD".
	runGit(t, dir, "checkout", "--detach")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "git", "-C", dir, "rev-parse", "--short", "HEAD").Output()
	require.NoError(t, err)
	await(strings.TrimSpace(string(out)))
	runGit(t, dir, "checkout", "feature")
	await("feature")
}

// TestGitWatcherWatchesMetacharacterPaths covers the watch patterns: a
// git directory whose path holds glob metacharacters must still be
// watched, and only its direct children, never the object store below.
func TestGitWatcherWatchesMetacharacterPaths(t *testing.T) {
	t.Parallel()

	fw, err := fsd.New()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, fw.Close()) })
	w := &gitWatcher{watcher: fw}

	gitDir := filepath.Join(t.TempDir(), "a[b]{c}", ".git")
	require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "refs", "heads"), 0o755))
	require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "objects", "ab"), 0o755))
	w.applyWatches(gitDir, gitDir)
	require.Equal(t, []string{
		gitDir,
		filepath.Join(gitDir, "refs"),
		filepath.Join(gitDir, "refs", "heads"),
	}, w.watchDirs)

	require.NoError(t, os.WriteFile(filepath.Join(gitDir, "objects", "ab", "cd"), nil, 0o644))
	head := filepath.Join(gitDir, "HEAD")
	require.NoError(t, os.WriteFile(head, []byte("ref: refs/heads/main\n"), 0o644))
	timeout := time.After(10 * time.Second)
	for {
		select {
		case ev := <-fw.Events():
			require.NotContains(t, ev.Path, "objects")
			if ev.Path == head {
				return
			}
		case <-timeout:
			t.Fatal("no event for HEAD")
		}
	}
}

// TestGitWatcherOverflowRefreshes covers a watcher that fell behind:
// fsd drops events past its buffer and reports ErrOverflow instead, so
// the overflow itself must trigger a refresh. The test watcher has no
// filesystem watch and the backstop is far off, so only the overflow
// can surface the new file in time.
func TestGitWatcherOverflowRefreshes(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	runGit(t, dir, "init", "-b", "main")
	w := newGitWatcher()
	w.started.Do(func() {})
	errs := make(chan error, 1)
	go w.loop(nil, errs)

	require.Empty(t, w.status(dir))
	require.Eventually(t, func() bool {
		return strings.Contains(w.status(dir), "main")
	}, 10*time.Second, 50*time.Millisecond)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), nil, 0o644))
	errs <- fsd.ErrOverflow
	require.Eventually(t, func() bool {
		return strings.Contains(w.status(dir), "?1")
	}, gitWatchBackstop/2, 50*time.Millisecond, "overflow did not refresh %q", w.status(dir))
}

// TestGitWatcherApplyWatches covers the capped watch list and dynamic
// swap: retargeting replaces the old patterns instead of accumulating
// them.
func TestGitWatcherApplyWatches(t *testing.T) {
	t.Parallel()

	fw, err := fsd.New()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, fw.Close()) })
	w := &gitWatcher{watcher: fw}

	gitDir := filepath.Join(t.TempDir(), ".git")
	require.NoError(t, os.MkdirAll(filepath.Join(gitDir, "refs", "heads"), 0o755))
	for i := range gitWatchMaxWatchDirs + 8 {
		require.NoError(t, os.Mkdir(filepath.Join(gitDir, "refs", "heads", fmt.Sprintf("b%d", i)), 0o755))
	}
	w.applyWatches(gitDir, gitDir)
	require.Len(t, w.watchDirs, gitWatchMaxWatchDirs)

	nextDir := filepath.Join(t.TempDir(), ".git")
	require.NoError(t, os.MkdirAll(filepath.Join(nextDir, "refs", "heads"), 0o755))
	w.applyWatches(nextDir, nextDir)
	require.NotEmpty(t, w.watchDirs)
	for _, dir := range w.watchDirs {
		require.True(t, strings.HasPrefix(dir, nextDir), "stale watch dir %q", dir)
	}
}
