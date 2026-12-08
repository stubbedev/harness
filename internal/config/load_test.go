package config

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/csync"
	"github.com/stubbedev/harness/internal/env"
	"github.com/stubbedev/harness/internal/oauth"
)

func TestMain(m *testing.M) {
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))

	exitVal := m.Run()
	os.Exit(exitVal)
}

func TestConfig_LoadFromBytes(t *testing.T) {
	data1 := []byte(`{"providers": {"openai": {"api_key": "key1", "base_url": "https://api.openai.com/v1"}}}`)
	data2 := []byte(`{"providers": {"openai": {"api_key": "key2", "base_url": "https://api.openai.com/v2"}}}`)
	data3 := []byte(`{"providers": {"openai": {}}}`)

	loadedConfig, err := loadFromBytes([][]byte{data1, data2, data3})

	require.NoError(t, err)
	require.NotNil(t, loadedConfig)
	require.Equal(t, 1, loadedConfig.Providers.Len())
	pc, _ := loadedConfig.Providers.Get("openai")
	require.Equal(t, "key2", pc.APIKey)
	require.Equal(t, "https://api.openai.com/v2", pc.BaseURL)
}

func TestLookupConfigs_BoundedByProject(t *testing.T) {
	// Force GlobalConfig and GlobalConfigData to point at locations we
	// control so they can be present in the result without polluting
	// the developer's real config.
	globalDir := t.TempDir()
	dataDir := t.TempDir()
	t.Setenv("HARNESS_GLOBAL_CONFIG", globalDir)
	t.Setenv("HARNESS_GLOBAL_DATA", dataDir)

	t.Run("does not pick up harness.yaml above non-git project", func(t *testing.T) {
		parent := t.TempDir()

		// harness.yaml above the project must not be adopted.
		require.NoError(t, os.WriteFile(
			filepath.Join(parent, "harness.yaml"),
			[]byte(`{}`),
			0o644,
		))

		project := filepath.Join(parent, "project")
		require.NoError(t, os.Mkdir(project, 0o755))

		got := lookupConfigs(project)
		for _, p := range got {
			require.NotEqual(t, filepath.Join(parent, "harness.yaml"), p)
		}
	})

	t.Run("does not climb out of git worktree to find harness.yaml", func(t *testing.T) {
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git not available")
		}

		parent := t.TempDir()

		require.NoError(t, os.WriteFile(
			filepath.Join(parent, "harness.yaml"),
			[]byte(`{}`),
			0o644,
		))

		worktree := filepath.Join(parent, "worktree")
		require.NoError(t, os.Mkdir(worktree, 0o755))
		gitInit := exec.CommandContext(t.Context(), "git", "init", "-q")
		gitInit.Dir = worktree
		require.NoError(t, gitInit.Run())

		got := lookupConfigs(worktree)
		strayEval, err := filepath.EvalSymlinks(filepath.Join(parent, "harness.yaml"))
		require.NoError(t, err)
		for _, p := range got {
			pEval, err := filepath.EvalSymlinks(p)
			if err != nil {
				continue
			}
			require.NotEqual(t, strayEval, pEval, "must not adopt parent harness.yaml")
		}
	})

	t.Run("picks up harness.yaml inside the project", func(t *testing.T) {
		project := t.TempDir()
		local := filepath.Join(project, "harness.yaml")
		require.NoError(t, os.WriteFile(local, []byte(`{}`), 0o644))

		got := lookupConfigs(project)

		localEval, err := filepath.EvalSymlinks(local)
		require.NoError(t, err)
		var foundLocal bool
		for _, p := range got {
			pEval, err := filepath.EvalSymlinks(p)
			if err != nil {
				continue
			}
			if pEval == localEval {
				foundLocal = true
				break
			}
		}
		require.True(t, foundLocal, "expected project harness.yaml to be in lookup result: %v", got)
	})

	t.Run("global config is always included regardless of boundary", func(t *testing.T) {
		project := t.TempDir()

		got := lookupConfigs(project)
		// Global config and global data path are always prepended,
		// even when no project file exists.
		require.Contains(t, got, GlobalConfig())
		require.Contains(t, got, GlobalConfigData())
	})

	t.Run("both project spellings are discovered", func(t *testing.T) {
		project := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(project, "harness.yaml"), []byte(""), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(project, ".harness.yaml"), []byte(""), 0o644))

		got := lookupConfigs(project)
		require.Contains(t, got, filepath.Join(project, "harness.yaml"))
		require.Contains(t, got, filepath.Join(project, ".harness.yaml"))
	})

	t.Run("the .yml spelling is discovered", func(t *testing.T) {
		project := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(project, "harness.yml"), []byte(""), 0o644))

		got := lookupConfigs(project)
		require.Contains(t, got, filepath.Join(project, "harness.yml"))
	})

	t.Run("the hidden spelling wins over the visible one", func(t *testing.T) {
		project := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(project, "harness.yaml"), []byte(""), 0o644))
		require.NoError(t, os.WriteFile(filepath.Join(project, ".harness.yaml"), []byte(""), 0o644))

		got := lookupConfigs(project)
		// Later paths are merged last and therefore win, so .harness.yaml
		// must come after harness.yaml.
		visible := slices.Index(got, filepath.Join(project, "harness.yaml"))
		hidden := slices.Index(got, filepath.Join(project, ".harness.yaml"))
		require.NotEqual(t, -1, visible)
		require.NotEqual(t, -1, hidden)
		require.Greater(t, hidden, visible)
	})

	t.Run("system config is loaded first", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("system config not supported on Windows")
		}

		got := lookupConfigs(t.TempDir())
		require.NotEmpty(t, got)
		// The system-wide config must be first so it has the lowest
		// priority when configs are merged.
		require.Equal(t, "/etc/harness/config.yaml", got[0])
	})
}

// TestLookupConfigs_MCPJSON verifies where the shared Claude Code project
// .mcp.json sits in the discovery order: inside the project boundary, and
// between the global configs and the native project configs so a name
// conflict resolves in favor of harness.yaml.
func TestLookupConfigs_MCPJSON(t *testing.T) {
	t.Setenv("HARNESS_GLOBAL_CONFIG", t.TempDir())
	t.Setenv("HARNESS_GLOBAL_DATA", t.TempDir())

	t.Run("is discovered inside the project", func(t *testing.T) {
		project := t.TempDir()
		mcpJSON := filepath.Join(project, ".mcp.json")
		require.NoError(t, os.WriteFile(mcpJSON, []byte("{}"), 0o644))

		got := lookupConfigs(project)
		require.Contains(t, got, mcpJSON)
	})

	t.Run("is not picked up above a non-git project", func(t *testing.T) {
		parent := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(parent, ".mcp.json"), []byte("{}"), 0o644))
		project := filepath.Join(parent, "project")
		require.NoError(t, os.Mkdir(project, 0o755))

		got := lookupConfigs(project)
		require.NotContains(t, got, filepath.Join(parent, ".mcp.json"))
	})

	t.Run("loads before native project configs", func(t *testing.T) {
		project := t.TempDir()
		mcpJSON := filepath.Join(project, ".mcp.json")
		local := filepath.Join(project, "harness.yaml")
		require.NoError(t, os.WriteFile(mcpJSON, []byte("{}"), 0o644))
		require.NoError(t, os.WriteFile(local, []byte("{}"), 0o644))

		got := lookupConfigs(project)
		// Later paths are merged last and therefore win, so the native
		// harness.yaml must come after .mcp.json.
		require.Less(t, slices.Index(got, mcpJSON), slices.Index(got, local))
	})

	t.Run("loads after the global configs", func(t *testing.T) {
		project := t.TempDir()
		mcpJSON := filepath.Join(project, ".mcp.json")
		require.NoError(t, os.WriteFile(mcpJSON, []byte("{}"), 0o644))

		got := lookupConfigs(project)
		// Later paths are merged last and therefore win, so the project
		// .mcp.json must come after the global configs it shadows.
		require.Greater(t, slices.Index(got, mcpJSON), slices.Index(got, GlobalConfigData()))
	})
}

func TestLoadFromConfigPaths_InvalidYAML(t *testing.T) {
	t.Parallel()

	t.Run("identifies the offending file", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		good := filepath.Join(tmpDir, "good.yaml")
		bad := filepath.Join(tmpDir, "bad.yaml")
		require.NoError(t, os.WriteFile(good, []byte("providers: {}\n"), 0o644))
		require.NoError(t, os.WriteFile(bad, []byte("options:\n  debug: true\n   bad: indent\n"), 0o644))

		_, _, err := loadFromConfigPaths(context.Background(), []string{good, bad})
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid YAML in config file")
		require.Contains(t, err.Error(), "bad.yaml")
	})

	t.Run("skips missing, empty, and comment-only files", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		empty := filepath.Join(tmpDir, "empty.yaml")
		comments := filepath.Join(tmpDir, "comments.yaml")
		require.NoError(t, os.WriteFile(empty, []byte(""), 0o644))
		require.NoError(t, os.WriteFile(comments, []byte("# nothing to see here\n"), 0o644))

		cfg, loaded, err := loadFromConfigPaths(context.Background(), []string{
			filepath.Join(tmpDir, "nonexistent.yaml"),
			empty,
			comments,
		})
		require.NoError(t, err)
		require.NotNil(t, cfg)
		require.Empty(t, loaded)
	})

	t.Run("reads JSON written as YAML", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		flow := filepath.Join(tmpDir, "flow.yaml")
		require.NoError(t, os.WriteFile(flow, []byte(`{"options": {"debug": true}}`), 0o644))

		cfg, _, err := loadFromConfigPaths(context.Background(), []string{flow})
		require.NoError(t, err)
		require.NotNil(t, cfg.Options)
		require.True(t, cfg.Options.Debug)
	})

	t.Run("keeps env references unexpanded at parse time", func(t *testing.T) {
		t.Parallel()
		tmpDir := t.TempDir()
		path := filepath.Join(tmpDir, "env.yaml")
		require.NoError(t, os.WriteFile(path, []byte(
			"providers:\n  openai:\n    api_key: ${OPENAI_API_KEY}\n",
		), 0o644))

		cfg, _, err := loadFromConfigPaths(context.Background(), []string{path})
		require.NoError(t, err)
		provider, ok := cfg.Providers.Get("openai")
		require.True(t, ok)
		// Resolution happens later, against the environment; the parsed
		// config still holds the template the user wrote.
		require.Equal(t, "${OPENAI_API_KEY}", provider.APIKey)
	})
}

// captureWarnings swaps in a slog default that collects warning-level
// records into a JSON buffer for the duration of the test.
func captureWarnings(t *testing.T) *strings.Builder {
	t.Helper()
	var buf strings.Builder
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// TestLoadFromConfigPaths_ConflictWarningNamesKeys verifies that when two
// config files coexist in the same directory, the merge warning names the
// overlapping top-level keys so a shadowed setting is easy to spot.
func TestLoadFromConfigPaths_ConflictWarningNamesKeys(t *testing.T) {
	capture := captureWarnings

	t.Run("names overlapping keys", func(t *testing.T) {
		buf := capture(t)
		tmpDir := t.TempDir()
		visible := filepath.Join(tmpDir, "harness.yaml")
		hidden := filepath.Join(tmpDir, ".harness.yaml")
		require.NoError(t, os.WriteFile(visible, []byte("options:\n  debug: true\nproviders: {}\n"), 0o644))
		require.NoError(t, os.WriteFile(hidden, []byte("options:\n  debug: false\n"), 0o644))

		_, _, err := loadFromConfigPaths(context.Background(), []string{visible, hidden})
		require.NoError(t, err)
		require.Contains(t, buf.String(), "later file taking precedence")
		require.Contains(t, buf.String(), `"conflicting_keys":"options"`)
		require.Contains(t, buf.String(), `"file":".harness.yaml"`)
	})

	t.Run("no warning when nothing overlaps", func(t *testing.T) {
		buf := capture(t)
		tmpDir := t.TempDir()
		visible := filepath.Join(tmpDir, "harness.yaml")
		hidden := filepath.Join(tmpDir, ".harness.yaml")
		require.NoError(t, os.WriteFile(visible, []byte("providers: {}\n"), 0o644))
		require.NoError(t, os.WriteFile(hidden, []byte("options:\n  debug: true\n"), 0o644))

		_, _, err := loadFromConfigPaths(context.Background(), []string{visible, hidden})
		require.NoError(t, err)
		require.NotContains(t, buf.String(), "later file taking precedence",
			"disjoint coexistence should not warn")
	})

	t.Run("no warning across different directories", func(t *testing.T) {
		buf := capture(t)
		parent := t.TempDir()
		child := filepath.Join(parent, "child")
		require.NoError(t, os.Mkdir(child, 0o755))
		outer := filepath.Join(parent, "harness.yaml")
		inner := filepath.Join(child, "harness.yaml")
		require.NoError(t, os.WriteFile(outer, []byte("options:\n  debug: true\n"), 0o644))
		require.NoError(t, os.WriteFile(inner, []byte("options:\n  debug: false\n"), 0o644))

		_, _, err := loadFromConfigPaths(context.Background(), []string{outer, inner})
		require.NoError(t, err)
		require.NotContains(t, buf.String(), "later file taking precedence",
			"layered directories are the normal case, not a conflict")
	})
}

// TestLoadFromConfigPaths_MCPJSON verifies that a project .mcp.json in the
// shared Claude Code format merges into the config's mcp map with the
// source format's stdio default, and that native configs keep precedence.
// The subtests stay sequential: some of them swap slog's default handler.
func TestLoadFromConfigPaths_MCPJSON(t *testing.T) {
	t.Run("decodes mcpServers and defaults the type to stdio", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), ".mcp.json")
		require.NoError(t, os.WriteFile(path, []byte(`{
			"mcpServers": {
				"filesystem": {"command": "npx", "args": ["-y", "server-filesystem"]},
				"linear": {"type": "http", "url": "https://mcp.linear.app/mcp"}
			}
		}`), 0o644))

		cfg, loaded, err := loadFromConfigPaths(context.Background(), []string{path})
		require.NoError(t, err)
		require.Equal(t, []string{path}, loaded)
		require.Len(t, cfg.MCP, 2)

		filesystem := cfg.MCP["filesystem"]
		require.Equal(t, MCPStdio, filesystem.Type)
		require.Equal(t, "npx", filesystem.Command)
		require.Equal(t, []string{"-y", "server-filesystem"}, filesystem.Args)

		linear := cfg.MCP["linear"]
		require.Equal(t, MCPHttp, linear.Type)
		require.Equal(t, "https://mcp.linear.app/mcp", linear.URL)
	})

	t.Run("native harness.yaml wins over it on a name conflict", func(t *testing.T) {
		dir := t.TempDir()
		mcpJSON := filepath.Join(dir, ".mcp.json")
		local := filepath.Join(dir, "harness.yaml")
		require.NoError(t, os.WriteFile(mcpJSON, []byte(`{"mcpServers": {"fs": {"command": "from-mcp-json"}}}`), 0o644))
		require.NoError(t, os.WriteFile(local, []byte("mcp:\n  fs:\n    type: stdio\n    command: from-yaml\n"), 0o644))

		cfg, _, err := loadFromConfigPaths(context.Background(), []string{mcpJSON, local})
		require.NoError(t, err)
		require.Equal(t, "from-yaml", cfg.MCP["fs"].Command)
	})

	t.Run("warns and is skipped when mcpServers is missing", func(t *testing.T) {
		buf := captureWarnings(t)
		path := filepath.Join(t.TempDir(), ".mcp.json")
		require.NoError(t, os.WriteFile(path, []byte(`{"other": true}`), 0o644))

		cfg, loaded, err := loadFromConfigPaths(context.Background(), []string{path})
		require.NoError(t, err)
		require.Empty(t, loaded)
		require.Empty(t, cfg.MCP)
		require.Contains(t, buf.String(), "holds no mcpServers object")
	})

	t.Run("skips an empty mcpServers object silently", func(t *testing.T) {
		buf := captureWarnings(t)
		path := filepath.Join(t.TempDir(), ".mcp.json")
		require.NoError(t, os.WriteFile(path, []byte(`{"mcpServers": {}}`), 0o644))

		_, loaded, err := loadFromConfigPaths(context.Background(), []string{path})
		require.NoError(t, err)
		require.Empty(t, loaded)
		require.Empty(t, buf.String())
	})

	t.Run("rejects a malformed mcpServers value", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), ".mcp.json")
		require.NoError(t, os.WriteFile(path, []byte(`{"mcpServers": []}`), 0o644))

		_, _, err := loadFromConfigPaths(context.Background(), []string{path})
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid MCP config file")
		require.Contains(t, err.Error(), path)
	})

	t.Run("unknown server fields warn like native configs", func(t *testing.T) {
		buf := captureWarnings(t)
		path := filepath.Join(t.TempDir(), ".mcp.json")
		require.NoError(t, os.WriteFile(path, []byte(`{"mcpServers": {"x": {"comand": "npx"}}}`), 0o644))

		_, _, err := loadFromConfigPaths(context.Background(), []string{path})
		require.NoError(t, err)
		require.Contains(t, buf.String(), "unknown field")
	})
}

// testStore wraps a Config in a minimal ConfigStore for testing.
func testStore(cfg *Config) *ConfigStore {
	return &ConfigStore{config: cfg}
}

func TestConfig_setDefaults(t *testing.T) {
	t.Run("sets default data directory", func(t *testing.T) {
		t.Setenv("HARNESS_GLOBAL_DATA", t.TempDir())
		cfg := &Config{}
		workingDir := t.TempDir()

		cfg.setDefaults(workingDir, "")

		require.NotNil(t, cfg.Options)
		require.NotNil(t, cfg.Options.TUI)
		require.NotNil(t, cfg.Options.ContextPaths)
		require.NotNil(t, cfg.Providers)
		require.NotNil(t, cfg.Models)
		require.NotNil(t, cfg.LSP)
		require.NotNil(t, cfg.MCP)
		// The default data directory lives under the global data root,
		// not inside the project, and resolves deterministically.
		require.Equal(t,
			DefaultWorkspaceDataDirectory(workingDir),
			cfg.Options.DataDirectory,
		)
		cfg.setDefaults(workingDir, "")
		require.Equal(t,
			DefaultWorkspaceDataDirectory(workingDir),
			cfg.Options.DataDirectory,
			"default data directory must be deterministic",
		)
		require.NoFileExists(t, filepath.Join(workingDir, defaultDataDirectory))
		require.Equal(t, "AGENTS.md", cfg.Options.InitializeAs)
		// DiffMode is deliberately left empty: Diff reads the zero value as
		// DiffModeAuto, which lets the terminal width choose the layout.
		require.Empty(t, cfg.Options.TUI.DiffMode)
		require.EqualValues(t, DiffModeAuto, cfg.Options.TUI.Diff())
		require.Equal(t, ScrollbarDefault, cfg.Options.TUI.Scrollbar)
		require.Equal(t, ExitBannerDefault, cfg.Options.TUI.ExitBanner)
		for _, path := range defaultContextPaths {
			require.Contains(t, cfg.Options.ContextPaths, path)
		}
	})

	t.Run("sets TUI defaults only when unset", func(t *testing.T) {
		cfg := &Config{}
		workingDir := t.TempDir()

		cfg.setDefaults(workingDir, "")

		require.Empty(t, cfg.Options.TUI.DiffMode)
		require.Equal(t, ScrollbarDefault, cfg.Options.TUI.Scrollbar)
		require.Equal(t, ExitBannerDefault, cfg.Options.TUI.ExitBanner)

		cfg.Options.TUI.DiffMode = DiffModeSplit
		cfg.Options.TUI.Scrollbar = ScrollbarNever
		cfg.Options.TUI.ExitBanner = ExitBannerCompact
		cfg.Options.TUI.Icons = IconSetASCII
		cfg.Options.TUI.Color = ColorNever
		cfg.setDefaults(workingDir, "")

		require.EqualValues(t, IconSetASCII, cfg.Options.TUI.IconSet())
		require.EqualValues(t, ColorNever, cfg.Options.TUI.ColorMode())
		require.Equal(t, DiffModeSplit, cfg.Options.TUI.DiffMode)
		require.Equal(t, ScrollbarNever, cfg.Options.TUI.Scrollbar)
		require.Equal(t, ExitBannerCompact, cfg.Options.TUI.ExitBanner)
	})

	t.Run("prunes orphaned OAuth token MCP entries but keeps real ones", func(t *testing.T) {
		cfg := &Config{
			MCP: map[string]MCPConfig{
				"orphan":     {OAuthToken: &oauth.Token{AccessToken: "stale"}},
				"real-http":  {Type: MCPHttp, URL: "https://example.com/mcp", OAuthToken: &oauth.Token{AccessToken: "live"}},
				"real-stdio": {Type: MCPStdio, Command: "npx"},
				"malformed":  {Command: "npx"}, // missing type but has a command: surface the error, don't prune
			},
		}

		cfg.setDefaults(t.TempDir(), "")

		require.NotContains(t, cfg.MCP, "orphan", "orphaned token entry should be pruned")
		require.Contains(t, cfg.MCP, "real-http")
		require.Contains(t, cfg.MCP, "real-stdio")
		require.Contains(t, cfg.MCP, "malformed", "malformed entry should survive so its error surfaces")
	})

	t.Run("resolves relative configured data directory from working directory", func(t *testing.T) {
		cfg := &Config{Options: &Options{DataDirectory: "."}}
		workingDir := filepath.Join(t.TempDir(), "worktree")

		cfg.setDefaults(workingDir, "")

		require.Equal(t, workingDir, cfg.Options.DataDirectory)
	})

	t.Run("resolves relative flag data directory from working directory", func(t *testing.T) {
		cfg := &Config{}
		workingDir := filepath.Join(t.TempDir(), "worktree")

		cfg.setDefaults(workingDir, "./state")

		require.Equal(t, filepath.Join(workingDir, "state"), cfg.Options.DataDirectory)
	})

	t.Run("preserves absolute configured data directory", func(t *testing.T) {
		// Use a platform-appropriate absolute path so the test runs
		// the same way on POSIX and Windows.
		absDir := filepath.Join(t.TempDir(), "data")
		cfg := &Config{Options: &Options{DataDirectory: absDir}}

		cfg.setDefaults(filepath.Join(t.TempDir(), "worktree"), "")

		require.Equal(t, absDir, cfg.Options.DataDirectory)
	})

	t.Run("workspace merge re-entry keeps an absolute data directory", func(t *testing.T) {
		// Simulate the load and reload paths: defaults are applied
		// twice with the data directory potentially carried through
		// from an earlier merge as a relative string.
		workingDir := filepath.Join(t.TempDir(), "worktree")
		cfg := &Config{}
		cfg.setDefaults(workingDir, "")

		// Workspace JSON sets data_directory to a relative value; the
		// merge replaces the struct, then setDefaults runs again.
		cfg.Options.DataDirectory = "./state"
		cfg.setDefaults(workingDir, "")

		require.True(t, filepath.IsAbs(cfg.Options.DataDirectory),
			"data directory must remain absolute after re-merge, got %q",
			cfg.Options.DataDirectory)
		require.Equal(t, filepath.Join(workingDir, "state"), cfg.Options.DataDirectory)
	})

	t.Run("does not adopt .harness from a parent project", func(t *testing.T) {
		t.Setenv("HARNESS_GLOBAL_DATA", t.TempDir())
		parent := t.TempDir()

		// A legacy .harness in the parent must not become the child's
		// data directory: without a git context joining them, each gets
		// its own workspace directory under the global root.
		require.NoError(t, os.Mkdir(filepath.Join(parent, defaultDataDirectory), 0o755))

		child := filepath.Join(parent, "child")
		require.NoError(t, os.Mkdir(child, 0o755))

		cfg := &Config{}
		cfg.setDefaults(child, "")

		require.Equal(t, DefaultWorkspaceDataDirectory(child), cfg.Options.DataDirectory)
		require.NotEqual(t, DefaultWorkspaceDataDirectory(parent), cfg.Options.DataDirectory)
	})

	t.Run("subdirectories of a git worktree share one workspace directory", func(t *testing.T) {
		t.Setenv("HARNESS_GLOBAL_DATA", t.TempDir())
		if _, err := exec.LookPath("git"); err != nil {
			t.Skip("git not available")
		}

		parent := t.TempDir()

		// A stray legacy .harness above the worktree root must be
		// irrelevant: the workspace is keyed by the git worktree root,
		// never by anything outside it.
		require.NoError(t, os.Mkdir(filepath.Join(parent, defaultDataDirectory), 0o755))

		worktree := filepath.Join(parent, "worktree")
		require.NoError(t, os.Mkdir(worktree, 0o755))

		sub := filepath.Join(worktree, "pkg")
		require.NoError(t, os.Mkdir(sub, 0o755))

		// Make worktree a real git repo so the boundary detection
		// resolves to it, mirroring what happens with linked worktrees
		// in real usage.
		gitInit := exec.CommandContext(t.Context(), "git", "init", "-q")
		gitInit.Dir = worktree
		require.NoError(t, gitInit.Run())

		subCfg := &Config{}
		subCfg.setDefaults(sub, "")
		rootCfg := &Config{}
		rootCfg.setDefaults(worktree, "")

		require.Equal(t, rootCfg.Options.DataDirectory, subCfg.Options.DataDirectory,
			"subdir launches must share the worktree-root workspace")
		require.NotContains(t, subCfg.Options.DataDirectory, filepath.Join(parent, defaultDataDirectory))
	})
}

func TestConfig_setDefaults_autoSummarize(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name               string
		ratio, wantRatio   float64
		buffer, wantBuffer int64
	}{
		{"unset keeps zero", 0, 0, 0, 0},
		{"in range is kept", 0.3, 0.3, 40_000, 40_000},
		{"ratio of one is dropped", 1, 0, 0, 0},
		{"ratio above one is dropped", 2.5, 0, 0, 0},
		{"negative ratio is dropped", -0.5, 0, 0, 0},
		{"negative buffer is dropped", 0, 0, -1, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cfg := &Config{Options: &Options{AutoSummarizeRatio: tc.ratio, AutoSummarizeBuffer: tc.buffer}}
			cfg.setDefaults(t.TempDir(), "")
			require.InDelta(t, tc.wantRatio, cfg.Options.AutoSummarizeRatio, 1e-9)
			require.Equal(t, tc.wantBuffer, cfg.Options.AutoSummarizeBuffer)
		})
	}
}

func TestConfig_configureProviders(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          "openai",
			APIKey:      "$OPENAI_API_KEY",
			APIEndpoint: "https://api.openai.com/v1",
			Models: []catalog.Model{{
				ID: "test-model",
			}},
		},
	}

	cfg := &Config{}
	cfg.setDefaults("/tmp", "")
	env := env.NewFromMap(map[string]string{
		"OPENAI_API_KEY": "test-key",
	})
	resolver := NewShellVariableResolver(env)
	err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
	require.NoError(t, err)
	require.Equal(t, 1, cfg.Providers.Len())

	// We want to make sure that we keep the configured API key as a placeholder
	pc, _ := cfg.Providers.Get("openai")
	require.Equal(t, "$OPENAI_API_KEY", pc.APIKey)
}

// TestConfig_configureProvidersMigratesRenamedIDs covers a config
// written against the old catwalk catalog: the provider ids changed
// when the catalog moved to models.dev, and an entry that matches no
// known provider would otherwise be dropped for having no base URL.
func TestConfig_configureProvidersMigratesRenamedIDs(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          "opencode",
			APIKey:      "$OPENCODE_API_KEY",
			APIEndpoint: "https://opencode.ai/zen/v1",
			Models:      []catalog.Model{{ID: "test-model"}},
		},
	}

	cfg := &Config{Providers: csync.NewMap[catalog.InferenceProvider, ProviderConfig]()}
	cfg.Providers.Set("opencode-zen", ProviderConfig{APIKey: "xyz"})
	cfg.setDefaults("/tmp", "")

	env := env.NewFromMap(map[string]string{})
	resolver := NewShellVariableResolver(env)
	require.NoError(t, cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders))

	_, stale := cfg.Providers.Get("opencode-zen")
	require.False(t, stale, "the former id does not survive the migration")

	pc, ok := cfg.Providers.Get("opencode")
	require.True(t, ok, "the entry is applied under the current id")
	require.Equal(t, "xyz", pc.APIKey)
	require.Equal(t, catalog.InferenceProvider("opencode"), pc.ID)
	require.Equal(t, "https://opencode.ai/zen/v1", pc.BaseURL)
	require.Len(t, pc.Models, 1)
}

func anthropicOAuthConfig(t *testing.T, globalDataPath string) (*Config, *ConfigStore, []catalog.Provider) {
	t.Helper()
	knownProviders := []catalog.Provider{{
		ID:          catalog.InferenceProviderAnthropic,
		APIKey:      "$ANTHROPIC_API_KEY",
		APIEndpoint: "https://api.anthropic.com",
		Models:      []catalog.Model{{ID: "claude"}},
	}}
	cfg := &Config{Providers: csync.NewMap[catalog.InferenceProvider, ProviderConfig]()}
	cfg.Providers.Set(catalog.InferenceProviderAnthropic, ProviderConfig{OAuthToken: &oauth.Token{AccessToken: "subscription"}})
	cfg.setDefaults(t.TempDir(), "")
	return cfg, &ConfigStore{config: cfg, globalDataPath: globalDataPath}, knownProviders
}

func TestConfig_configureProvidersRemovesAnthropicOAuth(t *testing.T) {
	t.Parallel()
	globalPath := filepath.Join(t.TempDir(), stateConfigFile)
	cfg, store, knownProviders := anthropicOAuthConfig(t, globalPath)
	require.NoError(t, store.SetConfigField(ScopeGlobal, ProviderFieldPath(catalog.InferenceProviderAnthropic, "oauth"), oauth.Token{AccessToken: "subscription"}))
	require.True(t, store.HasConfigField(ScopeGlobal, ProviderPath(catalog.InferenceProviderAnthropic)))

	environ := env.NewFromMap(map[string]string{})
	require.NoError(t, cfg.configureProviders(context.Background(), store, environ, NewShellVariableResolver(environ), knownProviders))

	_, inMemory := cfg.Providers.Get(catalog.InferenceProviderAnthropic)
	require.False(t, inMemory)
	require.False(t, store.HasConfigField(ScopeGlobal, ProviderPath(catalog.InferenceProviderAnthropic)))
}

func TestConfig_configureProvidersFailsWhenAnthropicOAuthRemovalFails(t *testing.T) {
	t.Parallel()
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	require.NoError(t, os.WriteFile(blocker, nil, 0o600))
	cfg, store, knownProviders := anthropicOAuthConfig(t, filepath.Join(blocker, stateConfigFile))

	environ := env.NewFromMap(map[string]string{})
	err := cfg.configureProviders(context.Background(), store, environ, NewShellVariableResolver(environ), knownProviders)
	require.ErrorContains(t, err, "remove unsupported anthropic OAuth provider")

	_, inMemory := cfg.Providers.Get(catalog.InferenceProviderAnthropic)
	require.True(t, inMemory)
}

// TestConfig_configureProvidersKeepsCurrentIDOverLegacy covers a config
// that names both spellings: the current id wins and the stale entry is
// dropped rather than overwriting it.
func TestConfig_configureProvidersKeepsCurrentIDOverLegacy(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          "opencode",
			APIKey:      "$OPENCODE_API_KEY",
			APIEndpoint: "https://opencode.ai/zen/v1",
			Models:      []catalog.Model{{ID: "test-model"}},
		},
	}

	cfg := &Config{Providers: csync.NewMap[catalog.InferenceProvider, ProviderConfig]()}
	cfg.Providers.Set("opencode-zen", ProviderConfig{APIKey: "stale"})
	cfg.Providers.Set("opencode", ProviderConfig{APIKey: "current"})
	cfg.setDefaults("/tmp", "")

	env := env.NewFromMap(map[string]string{})
	resolver := NewShellVariableResolver(env)
	require.NoError(t, cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders))

	require.Equal(t, 1, cfg.Providers.Len())
	pc, ok := cfg.Providers.Get("opencode")
	require.True(t, ok)
	require.Equal(t, "current", pc.APIKey)
}

func TestConfig_configureProvidersWithOverride(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          "openai",
			APIKey:      "$OPENAI_API_KEY",
			APIEndpoint: "https://api.openai.com/v1",
			Models: []catalog.Model{{
				ID: "test-model",
			}},
		},
	}

	cfg := &Config{
		Providers: csync.NewMap[catalog.InferenceProvider, ProviderConfig](),
	}
	cfg.Providers.Set("openai", ProviderConfig{
		APIKey:  "xyz",
		BaseURL: "https://api.openai.com/v2",
		Models: []catalog.Model{
			{
				ID:   "test-model",
				Name: "Updated",
			},
			{
				ID: "another-model",
			},
		},
	})
	cfg.setDefaults("/tmp", "")

	env := env.NewFromMap(map[string]string{
		"OPENAI_API_KEY": "test-key",
	})
	resolver := NewShellVariableResolver(env)
	err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
	require.NoError(t, err)
	require.Equal(t, 1, cfg.Providers.Len())

	// We want to make sure that we keep the configured API key as a placeholder
	pc, _ := cfg.Providers.Get("openai")
	require.Equal(t, "xyz", pc.APIKey)
	require.Equal(t, "https://api.openai.com/v2", pc.BaseURL)
	require.Len(t, pc.Models, 2)
	require.Equal(t, "Updated", pc.Models[0].Name)
}

func TestConfig_configureProvidersWithNewProvider(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          "openai",
			APIKey:      "$OPENAI_API_KEY",
			APIEndpoint: "https://api.openai.com/v1",
			Models: []catalog.Model{{
				ID: "test-model",
			}},
		},
	}

	cfg := &Config{
		Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
			"custom": {
				APIKey:  "xyz",
				BaseURL: "https://api.someendpoint.com/v2",
				Models: []catalog.Model{
					{
						ID: "test-model",
					},
				},
			},
		}),
	}
	cfg.setDefaults("/tmp", "")
	env := env.NewFromMap(map[string]string{
		"OPENAI_API_KEY": "test-key",
	})
	resolver := NewShellVariableResolver(env)
	err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
	require.NoError(t, err)
	// Should be to because of the env variable
	require.Equal(t, cfg.Providers.Len(), 2)

	// We want to make sure that we keep the configured API key as a placeholder
	pc, _ := cfg.Providers.Get("custom")
	require.Equal(t, "xyz", pc.APIKey)
	// Make sure we set the ID correctly
	require.Equal(t, catalog.InferenceProvider("custom"), pc.ID)
	require.Equal(t, "https://api.someendpoint.com/v2", pc.BaseURL)
	require.Len(t, pc.Models, 1)

	_, ok := cfg.Providers.Get("openai")
	require.True(t, ok, "OpenAI provider should still be present")
}

func TestConfig_configureProvidersBedrockWithCredentials(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          catalog.InferenceProviderBedrock,
			APIKey:      "",
			APIEndpoint: "",
			Models: []catalog.Model{{
				ID: "anthropic.claude-sonnet-4-20250514-v1:0",
			}},
		},
	}

	cfg := &Config{}
	cfg.setDefaults("/tmp", "")
	env := env.NewFromMap(map[string]string{
		"AWS_ACCESS_KEY_ID":     "test-key-id",
		"AWS_SECRET_ACCESS_KEY": "test-secret-key",
	})
	resolver := NewShellVariableResolver(env)
	err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
	require.NoError(t, err)
	require.Equal(t, cfg.Providers.Len(), 1)

	bedrockProvider, ok := cfg.Providers.Get(catalog.InferenceProviderBedrock)
	require.True(t, ok, "Bedrock provider should be present")
	require.Len(t, bedrockProvider.Models, 1)
	require.Equal(t, "anthropic.claude-sonnet-4-20250514-v1:0", bedrockProvider.Models[0].ID)
}

func TestConfig_configureProvidersBedrockWithoutCredentials(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          catalog.InferenceProviderBedrock,
			APIKey:      "",
			APIEndpoint: "",
			Models: []catalog.Model{{
				ID: "anthropic.claude-sonnet-4-20250514-v1:0",
			}},
		},
	}

	cfg := &Config{}
	cfg.setDefaults("/tmp", "")
	env := env.NewFromMap(map[string]string{})
	resolver := NewShellVariableResolver(env)
	err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
	require.NoError(t, err)
	// Provider should not be configured without credentials
	require.Equal(t, cfg.Providers.Len(), 0)
}

// TestConfig_configureProvidersBedrockUnresolvedAPIKeyTemplate pins the
// shape the real catalog ships: the Bedrock entry carries
// "$AWS_ACCESS_KEY_ID" as its key, so an unresolved template is never
// empty and must not be mistaken for a credential.
func TestConfig_configureProvidersBedrockUnresolvedAPIKeyTemplate(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:     catalog.InferenceProviderBedrock,
			APIKey: "$AWS_ACCESS_KEY_ID",
			Models: []catalog.Model{{
				ID: "anthropic.claude-sonnet-4-20250514-v1:0",
			}},
		},
	}

	cfg := &Config{}
	cfg.setDefaults("/tmp", "")
	bare := env.NewFromMap(map[string]string{})
	resolver := NewShellVariableResolver(bare)
	err := cfg.configureProviders(context.Background(), testStore(cfg), bare, resolver, knownProviders)
	require.NoError(t, err)
	require.Equal(t, 0, cfg.Providers.Len(), "a template that resolves to nothing is not a credential")

	// The same template with the variable set does configure it.
	cfg = &Config{}
	cfg.setDefaults("/tmp", "")
	withKey := env.NewFromMap(map[string]string{
		"AWS_ACCESS_KEY_ID":     "test-key-id",
		"AWS_SECRET_ACCESS_KEY": "test-secret-key",
	})
	resolver = NewShellVariableResolver(withKey)
	err = cfg.configureProviders(context.Background(), testStore(cfg), withKey, resolver, knownProviders)
	require.NoError(t, err)
	_, ok := cfg.Providers.Get(catalog.InferenceProviderBedrock)
	require.True(t, ok, "Bedrock is configured once the key resolves")
}

func TestConfig_configureProvidersVertexAIWithCredentials(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          catalog.InferenceProviderVertexAI,
			APIKey:      "",
			APIEndpoint: "",
			Models: []catalog.Model{{
				ID: "gemini-pro",
			}},
		},
	}

	cfg := &Config{}
	cfg.setDefaults("/tmp", "")
	env := env.NewFromMap(map[string]string{
		"VERTEXAI_PROJECT":  "test-project",
		"VERTEXAI_LOCATION": "us-central1",
	})
	resolver := NewShellVariableResolver(env)
	err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
	require.NoError(t, err)
	require.Equal(t, cfg.Providers.Len(), 1)

	vertexProvider, ok := cfg.Providers.Get(catalog.InferenceProviderVertexAI)
	require.True(t, ok, "VertexAI provider should be present")
	require.Len(t, vertexProvider.Models, 1)
	require.Equal(t, "gemini-pro", vertexProvider.Models[0].ID)
	require.Equal(t, "test-project", vertexProvider.ExtraParams["project"])
	require.Equal(t, "us-central1", vertexProvider.ExtraParams["location"])
}

func TestConfig_configureProvidersVertexAIWithoutCredentials(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          catalog.InferenceProviderVertexAI,
			APIKey:      "",
			APIEndpoint: "",
			Models: []catalog.Model{{
				ID: "gemini-pro",
			}},
		},
	}

	cfg := &Config{}
	cfg.setDefaults("/tmp", "")
	env := env.NewFromMap(map[string]string{
		"GOOGLE_GENAI_USE_VERTEXAI": "false",
		"GOOGLE_CLOUD_PROJECT":      "test-project",
		"GOOGLE_CLOUD_LOCATION":     "us-central1",
	})
	resolver := NewShellVariableResolver(env)
	err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
	require.NoError(t, err)
	// Provider should not be configured without proper credentials
	require.Equal(t, cfg.Providers.Len(), 0)
}

func TestConfig_configureProvidersVertexAIMissingProject(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          catalog.InferenceProviderVertexAI,
			APIKey:      "",
			APIEndpoint: "",
			Models: []catalog.Model{{
				ID: "gemini-pro",
			}},
		},
	}

	cfg := &Config{}
	cfg.setDefaults("/tmp", "")
	env := env.NewFromMap(map[string]string{
		"GOOGLE_GENAI_USE_VERTEXAI": "true",
		"GOOGLE_CLOUD_LOCATION":     "us-central1",
	})
	resolver := NewShellVariableResolver(env)
	err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
	require.NoError(t, err)
	// Provider should not be configured without project
	require.Equal(t, cfg.Providers.Len(), 0)
}

func TestConfig_configureProvidersSetProviderID(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          "openai",
			APIKey:      "$OPENAI_API_KEY",
			APIEndpoint: "https://api.openai.com/v1",
			Models: []catalog.Model{{
				ID: "test-model",
			}},
		},
	}

	cfg := &Config{}
	cfg.setDefaults("/tmp", "")
	env := env.NewFromMap(map[string]string{
		"OPENAI_API_KEY": "test-key",
	})
	resolver := NewShellVariableResolver(env)
	err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
	require.NoError(t, err)
	require.Equal(t, cfg.Providers.Len(), 1)

	// Provider ID should be set
	pc, _ := cfg.Providers.Get("openai")
	require.Equal(t, catalog.InferenceProvider("openai"), pc.ID)
}

func TestConfig_EnabledProviders(t *testing.T) {
	t.Run("all providers enabled", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"openai": {
					ID:      "openai",
					APIKey:  "key1",
					Disable: false,
				},
				"anthropic": {
					ID:      "anthropic",
					APIKey:  "key2",
					Disable: false,
				},
			}),
		}

		enabled := cfg.EnabledProviders()
		require.Len(t, enabled, 2)
	})

	t.Run("some providers disabled", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"openai": {
					ID:      "openai",
					APIKey:  "key1",
					Disable: false,
				},
				"anthropic": {
					ID:      "anthropic",
					APIKey:  "key2",
					Disable: true,
				},
			}),
		}

		enabled := cfg.EnabledProviders()
		require.Len(t, enabled, 1)
		require.Equal(t, catalog.InferenceProvider("openai"), enabled[0].ID)
	})

	t.Run("empty providers map", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMap[catalog.InferenceProvider, ProviderConfig](),
		}

		enabled := cfg.EnabledProviders()
		require.Len(t, enabled, 0)
	})
}

func TestConfig_IsConfigured(t *testing.T) {
	t.Run("returns true when at least one provider is enabled", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"openai": {
					ID:      "openai",
					APIKey:  "key1",
					Disable: false,
				},
			}),
		}

		require.True(t, cfg.IsConfigured())
	})

	t.Run("returns false when no providers are configured", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMap[catalog.InferenceProvider, ProviderConfig](),
		}

		require.False(t, cfg.IsConfigured())
	})

	t.Run("returns false when all providers are disabled", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"openai": {
					ID:      "openai",
					APIKey:  "key1",
					Disable: true,
				},
				"anthropic": {
					ID:      "anthropic",
					APIKey:  "key2",
					Disable: true,
				},
			}),
		}

		require.False(t, cfg.IsConfigured())
	})
}

func TestConfig_setupAgentsWithNoDisabledTools(t *testing.T) {
	cfg := &Config{
		Options: &Options{
			DisabledTools: []string{},
		},
	}

	cfg.SetupAgents()
	coderAgent, ok := cfg.Agents[AgentCoder]
	require.True(t, ok)
	assert.Equal(t, AllToolNames(), coderAgent.AllowedTools)

	taskAgent, ok := cfg.Agents[AgentTask]
	require.True(t, ok)
	assert.Equal(t, []string{"shell", "edit", "lsp", "fetch", "web_search", "send_message", "view", "write"}, taskAgent.AllowedTools)
}

func TestConfig_setupAgentsWithDisabledTools(t *testing.T) {
	cfg := &Config{
		Options: &Options{
			DisabledTools: []string{
				"edit",
				"fetch",
			},
		},
	}

	cfg.SetupAgents()
	coderAgent, ok := cfg.Agents[AgentCoder]
	require.True(t, ok)

	assert.Equal(t, []string{"agent", "shell", "harness", "lsp", "research", "memory", "peer", "question", "web_search", "send_message", "view", "verify", "write", "mcp_resource"}, coderAgent.AllowedTools)

	taskAgent, ok := cfg.Agents[AgentTask]
	require.True(t, ok)
	// edit is in the disabled set, so it drops out of the subagent tool set.
	assert.Equal(t, []string{"shell", "lsp", "web_search", "send_message", "view", "write"}, taskAgent.AllowedTools)
}

func TestConfig_setupAgentsWithEveryReadOnlyToolDisabled(t *testing.T) {
	cfg := &Config{
		Options: &Options{
			DisabledTools: []string{
				"fetch",
				"lsp",
				"send_message",
				"shell",
				"view",
				"web_search",
			},
		},
	}

	cfg.SetupAgents()
	coderAgent, ok := cfg.Agents[AgentCoder]
	require.True(t, ok)
	assert.Equal(t, []string{"agent", "harness", "edit", "research", "memory", "peer", "question", "verify", "write", "mcp_resource"}, coderAgent.AllowedTools)

	taskAgent, ok := cfg.Agents[AgentTask]
	require.True(t, ok)
	// The write tools survive disabling every read-only tool: the built-in
	// subagent set is read-and-edit, not read-only.
	assert.Equal(t, []string{"edit", "write"}, taskAgent.AllowedTools)
}

func TestConfig_configureProvidersWithDisabledProvider(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          "openai",
			APIKey:      "$OPENAI_API_KEY",
			APIEndpoint: "https://api.openai.com/v1",
			Models: []catalog.Model{{
				ID: "test-model",
			}},
		},
	}

	cfg := &Config{
		Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
			"openai": {
				Disable: true,
			},
		}),
	}
	cfg.setDefaults("/tmp", "")

	env := env.NewFromMap(map[string]string{
		"OPENAI_API_KEY": "test-key",
	})
	resolver := NewShellVariableResolver(env)
	err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
	require.NoError(t, err)

	require.Equal(t, cfg.Providers.Len(), 1)
	prov, exists := cfg.Providers.Get("openai")
	require.True(t, exists)
	require.True(t, prov.Disable)
}

func TestConfig_configureProvidersCustomProviderValidation(t *testing.T) {
	t.Run("custom provider with missing API key is allowed, but not known providers", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					BaseURL: "https://api.custom.com/v1",
					Models: []catalog.Model{{
						ID: "test-model",
					}},
				},
				"openai": {
					APIKey: "$MISSING",
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.NoError(t, err)

		require.Equal(t, cfg.Providers.Len(), 1)
		_, exists := cfg.Providers.Get("custom")
		require.True(t, exists)
	})

	t.Run("custom provider with missing BaseURL is removed", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey: "test-key",
					Models: []catalog.Model{{
						ID: "test-model",
					}},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.NoError(t, err)

		require.Equal(t, cfg.Providers.Len(), 0)
		_, exists := cfg.Providers.Get("custom")
		require.False(t, exists)
	})

	t.Run("custom provider with shell-expanded BaseURL is kept", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "test-key",
					BaseURL: "$(echo https://api.custom.com/v1)",
					Models: []catalog.Model{{
						ID: "test-model",
					}},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.NoError(t, err)

		require.Equal(t, 1, cfg.Providers.Len())
		_, exists := cfg.Providers.Get("custom")
		require.True(t, exists, "a BaseURL supplied via shell expansion must pass endpoint validation")
	})

	t.Run("custom provider with env var BaseURL is kept", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "test-key",
					BaseURL: "$CUSTOM_API_URL",
					Models: []catalog.Model{{
						ID: "test-model",
					}},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{
			"CUSTOM_API_URL": "https://api.custom.com/v1",
		})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.NoError(t, err)

		require.Equal(t, 1, cfg.Providers.Len())
		_, exists := cfg.Providers.Get("custom")
		require.True(t, exists, "a BaseURL supplied via an env variable must pass endpoint validation")
	})

	t.Run("custom provider whose BaseURL resolves to empty is removed", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "test-key",
					BaseURL: "$MISSING_API_URL",
					Models: []catalog.Model{{
						ID: "test-model",
					}},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.NoError(t, err)

		require.Equal(t, 0, cfg.Providers.Len())
		_, exists := cfg.Providers.Get("custom")
		require.False(t, exists, "a raw-non-empty BaseURL that resolves to empty must be rejected")
	})

	t.Run("BaseURL resolving to empty with disable_default_providers returns an error", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "test-key",
					BaseURL: "$MISSING_API_URL",
					Models: []catalog.Model{{
						ID: "test-model",
					}},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")
		cfg.Options.DisableDefaultProviders = true

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.Error(t, err, "the sole custom provider is invalid after resolution, so configuration must fail")
	})

	t.Run("custom provider with no models attempts discovery and is removed on failure", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "test-key",
					BaseURL: "https://api.custom.com/v1",
					Models:  []catalog.Model{},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.NoError(t, err)

		// Discovery fails (unreachable URL) so provider is removed.
		require.Equal(t, 0, cfg.Providers.Len())
		_, exists := cfg.Providers.Get("custom")
		require.False(t, exists)
	})

	t.Run("custom provider with no models and discover_models:false is removed", func(t *testing.T) {
		discoverFalse := false
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:             "test-key",
					BaseURL:            "https://api.custom.com/v1",
					Models:             []catalog.Model{},
					AutoDiscoverModels: &discoverFalse,
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.NoError(t, err)

		require.Equal(t, 0, cfg.Providers.Len())
		_, exists := cfg.Providers.Get("custom")
		require.False(t, exists)
	})

	t.Run("custom provider with models and discover_models:true merges discovered models", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data": [
				{"id": "existing-model", "object": "model"},
				{"id": "discovered-model", "object": "model"}
			]}`))
		}))
		defer server.Close()

		discoverTrue := true
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "test-key",
					BaseURL: server.URL + "/v1",
					Models: []catalog.Model{
						{ID: "existing-model", Name: "My Custom Name", ContextWindow: 200000},
					},
					AutoDiscoverModels: &discoverTrue,
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.NoError(t, err)

		require.Equal(t, 1, cfg.Providers.Len())
		p, exists := cfg.Providers.Get("custom")
		require.True(t, exists)
		require.Len(t, p.Models, 2)

		// User-specified model keeps its custom fields.
		require.Equal(t, "existing-model", p.Models[0].ID)
		require.Equal(t, "My Custom Name", p.Models[0].Name)
		require.Equal(t, int64(200000), p.Models[0].ContextWindow)

		// Discovered model is appended.
		require.Equal(t, "discovered-model", p.Models[1].ID)
	})

	t.Run("custom provider with models and no discover_models uses only listed models", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "test-key",
					BaseURL: "https://api.custom.com/v1",
					Models: []catalog.Model{
						{ID: "my-model", Name: "My Model"},
					},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.NoError(t, err)

		require.Equal(t, 1, cfg.Providers.Len())
		p, exists := cfg.Providers.Get("custom")
		require.True(t, exists)
		require.Len(t, p.Models, 1)
		require.Equal(t, "my-model", p.Models[0].ID)
	})

	t.Run("custom provider with no models auto-discovers successfully", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data": [
				{"id": "auto-model-a", "object": "model"},
				{"id": "auto-model-b", "object": "model"}
			]}`))
		}))
		defer server.Close()

		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "test-key",
					BaseURL: server.URL + "/v1",
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.NoError(t, err)

		require.Equal(t, 1, cfg.Providers.Len())
		p, exists := cfg.Providers.Get("custom")
		require.True(t, exists)
		require.Len(t, p.Models, 2)
		require.Equal(t, "auto-model-a", p.Models[0].ID)
		require.Equal(t, "auto-model-b", p.Models[1].ID)
	})

	t.Run("custom provider with unsupported type is removed", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "test-key",
					BaseURL: "https://api.custom.com/v1",
					Type:    "unsupported",
					Models: []catalog.Model{{
						ID: "test-model",
					}},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.NoError(t, err)

		require.Equal(t, cfg.Providers.Len(), 0)
		_, exists := cfg.Providers.Get("custom")
		require.False(t, exists)
	})

	t.Run("valid custom provider is kept and ID is set", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "$CUSTOM_API_KEY",
					BaseURL: "https://api.custom.com/v1",
					Type:    catalog.TypeOpenAI,
					Models: []catalog.Model{{
						ID: "test-model",
					}},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{"CUSTOM_API_KEY": "resolved$secret"})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.NoError(t, err)

		require.Equal(t, cfg.Providers.Len(), 1)
		customProvider, exists := cfg.Providers.Get("custom")
		require.True(t, exists)
		require.Equal(t, catalog.InferenceProvider("custom"), customProvider.ID)
		require.Equal(t, "$CUSTOM_API_KEY", customProvider.APIKey)
		require.Equal(t, "resolved$secret", customProvider.ResolvedAPIKey)
		require.Equal(t, "https://api.custom.com/v1", customProvider.BaseURL)
	})

	t.Run("OAuth token replaces only the resolved credential", func(t *testing.T) {
		const apiKeyTemplate = "$CUSTOM_API_KEY"
		token := &oauth.Token{AccessToken: "oauth$token'\\path"}
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:     apiKeyTemplate,
					BaseURL:    "https://api.custom.com/v1",
					OAuthToken: token,
					Models:     []catalog.Model{{ID: "test-model"}},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{"CUSTOM_API_KEY": "must-not-be-used"})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, nil)
		require.NoError(t, err)

		provider, exists := cfg.Providers.Get("custom")
		require.True(t, exists)
		require.Equal(t, apiKeyTemplate, provider.APIKey)
		require.Equal(t, token.AccessToken, provider.ResolvedAPIKey)
		require.NoError(t, provider.APIKeyResolutionError)
	})

	t.Run("custom API key resolution failure is retained for provider construction", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "$(false)",
					BaseURL: "https://api.custom.com/v1",
					Models:  []catalog.Model{{ID: "test-model"}},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, nil)
		require.NoError(t, err)

		provider, exists := cfg.Providers.Get("custom")
		require.True(t, exists)
		require.Empty(t, provider.ResolvedAPIKey)
		require.Error(t, provider.APIKeyResolutionError)
	})

	t.Run("custom anthropic provider is supported", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom-anthropic": {
					APIKey:  "test-key",
					BaseURL: "https://api.anthropic.com/v1",
					Type:    catalog.TypeAnthropic,
					Models: []catalog.Model{{
						ID: "claude-3-sonnet",
					}},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.NoError(t, err)

		require.Equal(t, cfg.Providers.Len(), 1)
		customProvider, exists := cfg.Providers.Get("custom-anthropic")
		require.True(t, exists)
		require.Equal(t, catalog.InferenceProvider("custom-anthropic"), customProvider.ID)
		require.Equal(t, "test-key", customProvider.APIKey)
		require.Equal(t, "https://api.anthropic.com/v1", customProvider.BaseURL)
		require.Equal(t, catalog.TypeAnthropic, customProvider.Type)
	})

	t.Run("disabled custom provider is removed", func(t *testing.T) {
		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "test-key",
					BaseURL: "https://api.custom.com/v1",
					Type:    catalog.TypeOpenAI,
					Disable: true,
					Models: []catalog.Model{{
						ID: "test-model",
					}},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.NoError(t, err)

		require.Equal(t, cfg.Providers.Len(), 0)
		_, exists := cfg.Providers.Get("custom")
		require.False(t, exists)
	})
}

func TestConfig_configureProvidersEnhancedCredentialValidation(t *testing.T) {
	t.Run("VertexAI provider removed when credentials missing with existing config", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:          catalog.InferenceProviderVertexAI,
				APIKey:      "",
				APIEndpoint: "",
				Models: []catalog.Model{{
					ID: "gemini-pro",
				}},
			},
		}

		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				catalog.InferenceProviderVertexAI: {
					BaseURL: "custom-url",
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{
			"GOOGLE_GENAI_USE_VERTEXAI": "false",
		})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)

		require.Equal(t, cfg.Providers.Len(), 0)
		_, exists := cfg.Providers.Get(catalog.InferenceProviderVertexAI)
		require.False(t, exists)
	})

	t.Run("Bedrock provider removed when AWS credentials missing with existing config", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:          catalog.InferenceProviderBedrock,
				APIKey:      "",
				APIEndpoint: "",
				Models: []catalog.Model{{
					ID: "anthropic.claude-sonnet-4-20250514-v1:0",
				}},
			},
		}

		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				catalog.InferenceProviderBedrock: {
					BaseURL: "custom-url",
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)

		require.Equal(t, cfg.Providers.Len(), 0)
		_, exists := cfg.Providers.Get(catalog.InferenceProviderBedrock)
		require.False(t, exists)
	})

	t.Run("provider removed when API key missing with existing config", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:          "openai",
				APIKey:      "$MISSING_API_KEY",
				APIEndpoint: "https://api.openai.com/v1",
				Models: []catalog.Model{{
					ID: "test-model",
				}},
			},
		}

		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"openai": {
					BaseURL: "custom-url",
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)

		require.Equal(t, cfg.Providers.Len(), 0)
		_, exists := cfg.Providers.Get("openai")
		require.False(t, exists)
	})

	t.Run("known provider should still be added if the endpoint is missing the client will use default endpoints", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:          "openai",
				APIKey:      "$OPENAI_API_KEY",
				APIEndpoint: "$MISSING_ENDPOINT",
				Models: []catalog.Model{{
					ID: "test-model",
				}},
			},
		}

		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"openai": {
					APIKey: "test-key",
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{
			"OPENAI_API_KEY": "test-key",
		})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)

		require.Equal(t, cfg.Providers.Len(), 1)
		_, exists := cfg.Providers.Get("openai")
		require.True(t, exists)
	})
}

func TestConfig_defaultModelSelection(t *testing.T) {
	t.Run("default behavior uses the default models for given provider", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:                  "openai",
				APIKey:              "abc",
				DefaultLargeModelID: "large-model",
				DefaultSmallModelID: "small-model",
				Models: []catalog.Model{
					{
						ID:               "large-model",
						DefaultMaxTokens: 1000,
					},
					{
						ID:               "small-model",
						DefaultMaxTokens: 500,
					},
				},
			},
		}

		cfg := &Config{}
		cfg.setDefaults("/tmp", "")
		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)

		large, small, err := cfg.defaultModelSelection(knownProviders)
		require.NoError(t, err)
		require.Equal(t, "large-model", large.Model)
		require.Equal(t, catalog.InferenceProvider("openai"), large.Provider)
		require.Equal(t, int64(1000), large.MaxTokens)
		require.Equal(t, "small-model", small.Model)
		require.Equal(t, catalog.InferenceProvider("openai"), small.Provider)
		require.Equal(t, int64(500), small.MaxTokens)
	})
	t.Run("should error if no providers configured", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:                  "openai",
				APIKey:              "$MISSING_KEY",
				DefaultLargeModelID: "large-model",
				DefaultSmallModelID: "small-model",
				Models: []catalog.Model{
					{
						ID:               "large-model",
						DefaultMaxTokens: 1000,
					},
					{
						ID:               "small-model",
						DefaultMaxTokens: 500,
					},
				},
			},
		}

		cfg := &Config{}
		cfg.setDefaults("/tmp", "")
		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)

		_, _, err = cfg.defaultModelSelection(knownProviders)
		require.Error(t, err)
	})
	t.Run("should not error if model is missing", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:                  "openai",
				APIKey:              "abc",
				DefaultLargeModelID: "large-model",
				DefaultSmallModelID: "small-model",
				Models: []catalog.Model{
					{
						ID:               "not-large-model",
						DefaultMaxTokens: 1000,
					},
					{
						ID:               "small-model",
						DefaultMaxTokens: 500,
					},
				},
			},
		}

		cfg := &Config{}
		cfg.setDefaults("/tmp", "")
		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)
		_, _, err = cfg.defaultModelSelection(knownProviders)
		require.NoError(t, err)
	})

	t.Run("should configure the default models with a custom provider", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:                  "openai",
				APIKey:              "$MISSING", // will not be included in the config
				DefaultLargeModelID: "large-model",
				DefaultSmallModelID: "small-model",
				Models: []catalog.Model{
					{
						ID:               "not-large-model",
						DefaultMaxTokens: 1000,
					},
					{
						ID:               "small-model",
						DefaultMaxTokens: 500,
					},
				},
			},
		}

		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "test-key",
					BaseURL: "https://api.custom.com/v1",
					Models: []catalog.Model{
						{
							ID:               "model",
							DefaultMaxTokens: 600,
						},
					},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")
		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)
		large, small, err := cfg.defaultModelSelection(knownProviders)
		require.NoError(t, err)
		require.Equal(t, "model", large.Model)
		require.Equal(t, catalog.InferenceProvider("custom"), large.Provider)
		require.Equal(t, int64(600), large.MaxTokens)
		require.Equal(t, "model", small.Model)
		require.Equal(t, catalog.InferenceProvider("custom"), small.Provider)
		require.Equal(t, int64(600), small.MaxTokens)
	})

	t.Run("should fail if no model configured", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:                  "openai",
				APIKey:              "$MISSING", // will not be included in the config
				DefaultLargeModelID: "large-model",
				DefaultSmallModelID: "small-model",
				Models: []catalog.Model{
					{
						ID:               "not-large-model",
						DefaultMaxTokens: 1000,
					},
					{
						ID:               "small-model",
						DefaultMaxTokens: 500,
					},
				},
			},
		}

		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "test-key",
					BaseURL: "https://api.custom.com/v1",
					Models:  []catalog.Model{},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")
		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)
		_, _, err = cfg.defaultModelSelection(knownProviders)
		require.Error(t, err)
	})
	t.Run("should use the default provider first", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:                  "openai",
				APIKey:              "set",
				DefaultLargeModelID: "large-model",
				DefaultSmallModelID: "small-model",
				Models: []catalog.Model{
					{
						ID:               "large-model",
						DefaultMaxTokens: 1000,
					},
					{
						ID:               "small-model",
						DefaultMaxTokens: 500,
					},
				},
			},
		}

		cfg := &Config{
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"custom": {
					APIKey:  "test-key",
					BaseURL: "https://api.custom.com/v1",
					Models: []catalog.Model{
						{
							ID:               "large-model",
							DefaultMaxTokens: 1000,
						},
					},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")
		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)
		large, small, err := cfg.defaultModelSelection(knownProviders)
		require.NoError(t, err)
		require.Equal(t, "large-model", large.Model)
		require.Equal(t, catalog.InferenceProvider("openai"), large.Provider)
		require.Equal(t, int64(1000), large.MaxTokens)
		require.Equal(t, "small-model", small.Model)
		require.Equal(t, catalog.InferenceProvider("openai"), small.Provider)
		require.Equal(t, int64(500), small.MaxTokens)
	})
}

func TestConfig_configureProvidersDisableDefaultProviders(t *testing.T) {
	t.Run("when enabled, ignores all default providers and requires full specification", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:          "openai",
				APIKey:      "$OPENAI_API_KEY",
				APIEndpoint: "https://api.openai.com/v1",
				Models: []catalog.Model{{
					ID: "gpt-4",
				}},
			},
		}

		// User references openai but doesn't fully specify it (no base_url, no
		// models). This should be rejected because disable_default_providers
		// treats all providers as custom.
		cfg := &Config{
			Options: &Options{
				DisableDefaultProviders: true,
			},
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"openai": {
					APIKey: "$OPENAI_API_KEY",
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{
			"OPENAI_API_KEY": "test-key",
		})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.ErrorContains(t, err, "no custom providers")

		// openai should NOT be present because it lacks base_url and models.
		require.Equal(t, 0, cfg.Providers.Len())
		_, exists := cfg.Providers.Get("openai")
		require.False(t, exists, "openai should not be present without full specification")
	})

	t.Run("when enabled, fully specified providers work", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:          "openai",
				APIKey:      "$OPENAI_API_KEY",
				APIEndpoint: "https://api.openai.com/v1",
				Models: []catalog.Model{{
					ID: "gpt-4",
				}},
			},
		}

		// User fully specifies their provider.
		cfg := &Config{
			Options: &Options{
				DisableDefaultProviders: true,
			},
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"my-llm": {
					APIKey:  "$MY_API_KEY",
					BaseURL: "https://my-llm.example.com/v1",
					Models: []catalog.Model{{
						ID: "my-model",
					}},
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{
			"MY_API_KEY":     "test-key",
			"OPENAI_API_KEY": "test-key",
		})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)

		// Only fully specified provider should be present.
		require.Equal(t, 1, cfg.Providers.Len())
		provider, exists := cfg.Providers.Get("my-llm")
		require.True(t, exists, "my-llm should be present")
		require.Equal(t, "https://my-llm.example.com/v1", provider.BaseURL)
		require.Len(t, provider.Models, 1)

		// Default openai should NOT be present.
		_, exists = cfg.Providers.Get("openai")
		require.False(t, exists, "openai should not be present")
	})

	t.Run("when disabled, includes all known providers with valid credentials", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:          "openai",
				APIKey:      "$OPENAI_API_KEY",
				APIEndpoint: "https://api.openai.com/v1",
				Models: []catalog.Model{{
					ID: "gpt-4",
				}},
			},
			{
				ID:          "anthropic",
				APIKey:      "$ANTHROPIC_API_KEY",
				APIEndpoint: "https://api.anthropic.com/v1",
				Models: []catalog.Model{{
					ID: "claude-3",
				}},
			},
		}

		// User only configures openai, both API keys are available, but option
		// is disabled.
		cfg := &Config{
			Options: &Options{
				DisableDefaultProviders: false,
			},
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"openai": {
					APIKey: "$OPENAI_API_KEY",
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{
			"OPENAI_API_KEY":    "test-key",
			"ANTHROPIC_API_KEY": "test-key",
		})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)

		// Both providers should be present.
		require.Equal(t, 2, cfg.Providers.Len())
		_, exists := cfg.Providers.Get("openai")
		require.True(t, exists, "openai should be present")
		_, exists = cfg.Providers.Get("anthropic")
		require.True(t, exists, "anthropic should be present")
	})

	t.Run("when enabled, provider missing models attempts discovery but still triggers no-custom-providers error", func(t *testing.T) {
		cfg := &Config{
			Options: &Options{
				DisableDefaultProviders: true,
			},
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"my-llm": {
					APIKey:  "test-key",
					BaseURL: "https://my-llm.example.com/v1",
					Models:  []catalog.Model{}, // No models.
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.ErrorContains(t, err, "no custom providers")

		// Discovery fails (unreachable URL) so provider is removed.
		require.Equal(t, 0, cfg.Providers.Len())
	})

	t.Run("when enabled, provider missing base_url is rejected", func(t *testing.T) {
		cfg := &Config{
			Options: &Options{
				DisableDefaultProviders: true,
			},
			Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
				"my-llm": {
					APIKey: "test-key",
					Models: []catalog.Model{{ID: "model"}},
					// No BaseURL.
				},
			}),
		}
		cfg.setDefaults("/tmp", "")

		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, []catalog.Provider{})
		require.ErrorContains(t, err, "no custom providers")

		// Provider should be rejected for missing base_url.
		require.Equal(t, 0, cfg.Providers.Len())
	})
}

func TestConfig_setDefaultsDisableDefaultProvidersEnvVar(t *testing.T) {
	t.Run("sets option from environment variable", func(t *testing.T) {
		t.Setenv("HARNESS_DISABLE_DEFAULT_PROVIDERS", "true")

		cfg := &Config{}
		cfg.setDefaults("/tmp", "")

		require.True(t, cfg.Options.DisableDefaultProviders)
	})

	t.Run("does not override when env var is not set", func(t *testing.T) {
		cfg := &Config{
			Options: &Options{
				DisableDefaultProviders: true,
			},
		}
		cfg.setDefaults("/tmp", "")

		require.True(t, cfg.Options.DisableDefaultProviders)
	})
}

func TestConfig_configureSelectedModels(t *testing.T) {
	t.Run("reload mode should not persist fallback defaults", func(t *testing.T) {
		dir := t.TempDir()
		globalPath := filepath.Join(dir, "harness.yaml")
		require.NoError(t, os.WriteFile(globalPath, []byte(`{"models":{"large":{"provider":"ghost","model":"missing"}}}`), 0o600))

		knownProviders := []catalog.Provider{
			{
				ID:                  "openai",
				APIKey:              "abc",
				DefaultLargeModelID: "large-model",
				DefaultSmallModelID: "small-model",
				Models: []catalog.Model{
					{ID: "large-model", DefaultMaxTokens: 1000},
					{ID: "small-model", DefaultMaxTokens: 500},
				},
			},
		}

		cfg := &Config{
			Models: map[SelectedModelType]SelectedModel{
				SelectedModelTypeLarge: {Provider: "ghost", Model: "missing"},
			},
		}
		cfg.setDefaults(dir, "")
		store := &ConfigStore{config: cfg, globalDataPath: globalPath}
		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), store, env, resolver, knownProviders)
		require.NoError(t, err)

		resolved, resolveErr := resolveSelectedModels(cfg, knownProviders)
		require.NoError(t, resolveErr)
		applyResolvedModels(cfg, resolved)

		// In-memory falls back to default.
		require.True(t, resolved.LargeFallback)
		require.Equal(t, catalog.InferenceProvider("ghost"), cfg.LargeConfigured.Provider)
		require.Equal(t, "missing", cfg.LargeConfigured.Model)
		require.Equal(t, catalog.InferenceProvider("openai"), cfg.Models[SelectedModelTypeLarge].Provider)
		require.Equal(t, "large-model", cfg.Models[SelectedModelTypeLarge].Model)

		// Disk remains unchanged (resolveSelectedModels never persists).
		data, readErr := os.ReadFile(globalPath)
		require.NoError(t, readErr)
		require.Contains(t, string(data), `"provider":"ghost"`)
		require.Contains(t, string(data), `"model":"missing"`)
	})
	t.Run("should override defaults", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:                  "openai",
				APIKey:              "abc",
				DefaultLargeModelID: "large-model",
				DefaultSmallModelID: "small-model",
				Models: []catalog.Model{
					{
						ID:               "larger-model",
						DefaultMaxTokens: 2000,
					},
					{
						ID:               "large-model",
						DefaultMaxTokens: 1000,
					},
					{
						ID:               "small-model",
						DefaultMaxTokens: 500,
					},
				},
			},
		}

		cfg := &Config{
			Models: map[SelectedModelType]SelectedModel{
				"large": {
					Model: "larger-model",
				},
			},
		}
		cfg.setDefaults("/tmp", "")
		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)

		resolved, resolveErr := resolveSelectedModels(cfg, knownProviders)
		require.NoError(t, resolveErr)
		cfg.Models[SelectedModelTypeLarge] = resolved.Large
		cfg.Models[SelectedModelTypeSmall] = resolved.Small
		large := cfg.Models[SelectedModelTypeLarge]
		small := cfg.Models[SelectedModelTypeSmall]
		require.Equal(t, "larger-model", large.Model)
		require.Equal(t, catalog.InferenceProvider("openai"), large.Provider)
		require.Equal(t, int64(2000), large.MaxTokens)
		require.Equal(t, "small-model", small.Model)
		require.Equal(t, catalog.InferenceProvider("openai"), small.Provider)
		require.Equal(t, int64(500), small.MaxTokens)
	})
	t.Run("should be possible to use multiple providers", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:                  "openai",
				APIKey:              "abc",
				DefaultLargeModelID: "large-model",
				DefaultSmallModelID: "small-model",
				Models: []catalog.Model{
					{
						ID:               "large-model",
						DefaultMaxTokens: 1000,
					},
					{
						ID:               "small-model",
						DefaultMaxTokens: 500,
					},
				},
			},
			{
				ID:                  "anthropic",
				APIKey:              "abc",
				DefaultLargeModelID: "a-large-model",
				DefaultSmallModelID: "a-small-model",
				Models: []catalog.Model{
					{
						ID:               "a-large-model",
						DefaultMaxTokens: 1000,
					},
					{
						ID:               "a-small-model",
						DefaultMaxTokens: 200,
					},
				},
			},
		}

		cfg := &Config{
			Models: map[SelectedModelType]SelectedModel{
				"small": {
					Model:     "a-small-model",
					Provider:  "anthropic",
					MaxTokens: 300,
				},
			},
		}
		cfg.setDefaults("/tmp", "")
		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)

		resolved, resolveErr := resolveSelectedModels(cfg, knownProviders)
		require.NoError(t, resolveErr)
		cfg.Models[SelectedModelTypeLarge] = resolved.Large
		cfg.Models[SelectedModelTypeSmall] = resolved.Small
		large := cfg.Models[SelectedModelTypeLarge]
		small := cfg.Models[SelectedModelTypeSmall]
		require.Equal(t, "large-model", large.Model)
		require.Equal(t, catalog.InferenceProvider("openai"), large.Provider)
		require.Equal(t, int64(1000), large.MaxTokens)
		require.Equal(t, "a-small-model", small.Model)
		require.Equal(t, catalog.InferenceProvider("anthropic"), small.Provider)
		require.Equal(t, int64(300), small.MaxTokens)
	})

	t.Run("should override the max tokens only", func(t *testing.T) {
		knownProviders := []catalog.Provider{
			{
				ID:                  "openai",
				APIKey:              "abc",
				DefaultLargeModelID: "large-model",
				DefaultSmallModelID: "small-model",
				Models: []catalog.Model{
					{
						ID:               "large-model",
						DefaultMaxTokens: 1000,
					},
					{
						ID:               "small-model",
						DefaultMaxTokens: 500,
					},
				},
			},
		}

		cfg := &Config{
			Models: map[SelectedModelType]SelectedModel{
				"large": {
					MaxTokens: 100,
				},
			},
		}
		cfg.setDefaults("/tmp", "")
		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), testStore(cfg), env, resolver, knownProviders)
		require.NoError(t, err)

		resolved, resolveErr := resolveSelectedModels(cfg, knownProviders)
		require.NoError(t, resolveErr)
		cfg.Models[SelectedModelTypeLarge] = resolved.Large
		cfg.Models[SelectedModelTypeSmall] = resolved.Small
		large := cfg.Models[SelectedModelTypeLarge]
		require.Equal(t, "large-model", large.Model)
		require.Equal(t, catalog.InferenceProvider("openai"), large.Provider)
		require.Equal(t, int64(100), large.MaxTokens)
	})
	t.Run("resolve and persist fallback under writeMu does not deadlock", func(t *testing.T) {
		dir := t.TempDir()
		globalPath := filepath.Join(dir, "harness.yaml")
		require.NoError(t, os.WriteFile(globalPath, []byte(`{}`), 0o600))

		knownProviders := []catalog.Provider{
			{
				ID:                  "openai",
				APIKey:              "abc",
				DefaultLargeModelID: "large-model",
				DefaultSmallModelID: "small-model",
				Models: []catalog.Model{
					{ID: "large-model", DefaultMaxTokens: 1000},
					{ID: "small-model", DefaultMaxTokens: 500},
				},
			},
		}

		cfg := &Config{
			Models: map[SelectedModelType]SelectedModel{
				SelectedModelTypeLarge: {Provider: "openai", Model: "this-model-does-not-exist"},
				SelectedModelTypeSmall: {Provider: "openai", Model: "also-does-not-exist"},
			},
		}
		cfg.setDefaults(dir, "")
		store := &ConfigStore{config: cfg, globalDataPath: globalPath}
		env := env.NewFromMap(map[string]string{})
		resolver := NewShellVariableResolver(env)
		err := cfg.configureProviders(context.Background(), store, env, resolver, knownProviders)
		require.NoError(t, err)

		// Simulate the Load path: resolve (pure), then persist fallbacks
		// under writeMu using updateLocked. Before the refactor, the
		// combined configureSelectedModels(persist=true) self-deadlocked
		// because UpdatePreferredModel re-acquired writeMu.
		done := make(chan error, 1)
		go func() {
			resolved, resolveErr := resolveSelectedModels(cfg, knownProviders)
			if resolveErr != nil {
				done <- resolveErr
				return
			}
			cfg.Models[SelectedModelTypeLarge] = resolved.Large
			cfg.Models[SelectedModelTypeSmall] = resolved.Small

			store.writeMu.Lock()
			defer store.writeMu.Unlock()
			if resolved.LargeFallback {
				if err := store.updateLocked(ScopeGlobal, func(c *Config) map[string]any {
					return store.updatePreferredModelFields(c, SelectedModelTypeLarge, resolved.Large)
				}); err != nil {
					done <- err
					return
				}
			}
			if resolved.SmallFallback {
				if err := store.updateLocked(ScopeGlobal, func(c *Config) map[string]any {
					return store.updatePreferredModelFields(c, SelectedModelTypeSmall, resolved.Small)
				}); err != nil {
					done <- err
					return
				}
			}
			done <- nil
		}()

		select {
		case err := <-done:
			require.NoError(t, err)
			// Should have fallen back to defaults.
			require.Equal(t, "large-model", cfg.Models[SelectedModelTypeLarge].Model)
			require.Equal(t, "small-model", cfg.Models[SelectedModelTypeSmall].Model)
		case <-time.After(5 * time.Second):
			t.Fatal("resolve + persist deadlocked under writeMu")
		}
	})
}

// TestConfig_configureProviders_ProviderHeaderResolveError verifies
// that a failing $(cmd) in a provider header fails the provider load
// with a clear message that names the offending header. Provider
// headers share the MCP error contract.
func TestConfig_configureProviders_ProviderHeaderResolveError(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          "openai",
			APIKey:      "$OPENAI_API_KEY",
			APIEndpoint: "https://api.openai.com/v1",
			Models:      []catalog.Model{{ID: "test-model"}},
		},
	}

	cfg := &Config{
		Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
			"openai": {
				ExtraHeaders: map[string]string{
					// Failing $(...) — inner command exits 1. Must
					// propagate as an error, not a silent truncation.
					"X-Broken": "$(false)",
				},
			},
		}),
	}
	cfg.setDefaults("/tmp", "")

	testEnv := env.NewFromMap(map[string]string{
		"OPENAI_API_KEY": "test-key",
		"PATH":           os.Getenv("PATH"),
	})
	resolver := NewShellVariableResolver(testEnv)

	err := cfg.configureProviders(context.Background(), testStore(cfg), testEnv, resolver, knownProviders)
	require.Error(t, err, "failing $(cmd) in a header must fail the provider load")
	require.Contains(t, err.Error(), "X-Broken", "error must name the offending header")
}

// TestConfig_configureProviders_CatalogDefaultWithUnsetVarLoads
// verifies that a catalog-style default header like
// "OpenAI-Organization": "$OPENAI_ORG_ID" loads cleanly under lenient
// nounset (unset → "" → header dropped), and does not fail the load
// or leave the literal template on the wire.
func TestConfig_configureProviders_CatwalkDefaultWithUnsetVarLoads(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          "openai",
			APIKey:      "$OPENAI_API_KEY",
			APIEndpoint: "https://api.openai.com/v1",
			Models:      []catalog.Model{{ID: "test-model"}},
			DefaultHeaders: map[string]string{
				"OpenAI-Organization": "$OPENAI_ORG_ID",
			},
		},
	}

	cfg := &Config{}
	cfg.setDefaults("/tmp", "")

	testEnv := env.NewFromMap(map[string]string{
		"OPENAI_API_KEY": "test-key",
		"PATH":           os.Getenv("PATH"),
	})
	resolver := NewShellVariableResolver(testEnv)

	err := cfg.configureProviders(context.Background(), testStore(cfg), testEnv, resolver, knownProviders)
	require.NoError(t, err, "optional env-gated header must not fail the load")

	pc, ok := cfg.Providers.Get("openai")
	require.True(t, ok, "openai provider must still be configured")
	_, present := pc.ExtraHeaders["OpenAI-Organization"]
	require.False(t, present, "header whose value resolves to empty must be absent")
}

// TestConfig_configureProviders_LiteralEmptyHeaderDropped pins design
// decision #18 for the literal case: a user-authored
// "X-Custom": "" in extra_headers is absent from the resolved map.
// Applies to both known- and custom-provider paths; this test
// exercises the custom-provider loop.
func TestConfig_configureProviders_LiteralEmptyHeaderDropped(t *testing.T) {
	cfg := &Config{
		Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
			"my-llm": {
				APIKey:  "test-key",
				BaseURL: "https://my-llm.example.com/v1",
				Type:    catalog.TypeOpenAI,
				Models:  []catalog.Model{{ID: "m"}},
				ExtraHeaders: map[string]string{
					"X-Custom": "",
					"X-Kept":   "present",
				},
			},
		}),
	}
	cfg.setDefaults("/tmp", "")

	testEnv := env.NewFromMap(map[string]string{
		"PATH": os.Getenv("PATH"),
	})
	resolver := NewShellVariableResolver(testEnv)

	err := cfg.configureProviders(context.Background(), testStore(cfg), testEnv, resolver, []catalog.Provider{})
	require.NoError(t, err)

	pc, ok := cfg.Providers.Get("my-llm")
	require.True(t, ok)
	_, present := pc.ExtraHeaders["X-Custom"]
	require.False(t, present, "literal empty-string header must be dropped")
	require.Equal(t, "present", pc.ExtraHeaders["X-Kept"])
}

// TestConfig_configureProviders_EchoEmptyHeaderDropped pins design
// decision #18 for the non-failing empty case: $(echo) exits 0 with
// empty output, resolves cleanly to "", and must be dropped the same
// way an unset bare $VAR is. Exercises the known-provider loop.
func TestConfig_configureProviders_EchoEmptyHeaderDropped(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          "openai",
			APIKey:      "$OPENAI_API_KEY",
			APIEndpoint: "https://api.openai.com/v1",
			Models:      []catalog.Model{{ID: "test-model"}},
			DefaultHeaders: map[string]string{
				"X-Empty": "$(echo)",
				"X-Kept":  "present",
			},
		},
	}

	cfg := &Config{}
	cfg.setDefaults("/tmp", "")

	testEnv := env.NewFromMap(map[string]string{
		"OPENAI_API_KEY": "test-key",
		"PATH":           os.Getenv("PATH"),
	})
	resolver := NewShellVariableResolver(testEnv)

	err := cfg.configureProviders(context.Background(), testStore(cfg), testEnv, resolver, knownProviders)
	require.NoError(t, err)

	pc, ok := cfg.Providers.Get("openai")
	require.True(t, ok)
	_, present := pc.ExtraHeaders["X-Empty"]
	require.False(t, present, "$(echo) → empty → header must be dropped")
	require.Equal(t, "present", pc.ExtraHeaders["X-Kept"])
}

// TestConfig_configureProviders_UnsetAPIKeySkipsProvider verifies that
// under the lenient-nounset shell resolver, $UNSET_API_KEY expands to
// ("", nil) rather than ("", err), and the existing
// `v == "" || err != nil` skip path at load.go:331 still drops the
// provider. The slog.Warn line is emitted on the same
// path but is not asserted here — internal/config/load_test.go's
// TestMain replaces the default slog handler with an io.Discard
// writer, so capturing that log line would require mid-test handler
// swapping and a sync.Mutex dance that adds more flake surface than
// signal. The observable outcome (provider absent from the map) is
// what downstream code — model picker, agent wiring — actually reads,
// so that's what we pin.
func TestConfig_configureProviders_UnsetAPIKeySkipsProvider(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          "openai",
			APIKey:      "$SOMETHING_UNSET",
			APIEndpoint: "https://api.openai.com/v1",
			Models:      []catalog.Model{{ID: "test-model"}},
		},
	}

	// Existing user config for this known provider so the load.go:332
	// `if configExists` branch fires and actually calls Providers.Del.
	// Without it the provider was never in the map to begin with and
	// the test would pass trivially.
	cfg := &Config{
		Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
			"openai": {BaseURL: "custom-url"},
		}),
	}
	cfg.setDefaults("/tmp", "")

	testEnv := env.NewFromMap(map[string]string{
		"PATH": os.Getenv("PATH"),
	})
	resolver := NewShellVariableResolver(testEnv)

	err := cfg.configureProviders(context.Background(), testStore(cfg), testEnv, resolver, knownProviders)
	require.NoError(t, err, "skip path must not surface as a load error")

	require.Equal(t, 0, cfg.Providers.Len(), "provider with unset API key must be skipped")
	_, exists := cfg.Providers.Get("openai")
	require.False(t, exists)
}

// TestConfig_configureProviders_FailingAPIKeyCmdSkipsProvider pins
// that the two failure modes for APIKey — ("", nil) from an unset var
// under lenient nounset and ("", err) from a failing $(cmd) — are
// equivalent for the skip outcome at load.go:331. The `v == "" ||
// err != nil` check fires on either branch; this test locks in that
// equivalence so a future refactor that splits the check into two
// paths doesn't accidentally start propagating $(false) as a load
// error while keeping unset-var as a silent skip (or vice versa).
func TestConfig_configureProviders_FailingAPIKeyCmdSkipsProvider(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          "openai",
			APIKey:      "$(false)",
			APIEndpoint: "https://api.openai.com/v1",
			Models:      []catalog.Model{{ID: "test-model"}},
		},
	}

	cfg := &Config{
		Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
			"openai": {BaseURL: "custom-url"},
		}),
	}
	cfg.setDefaults("/tmp", "")

	testEnv := env.NewFromMap(map[string]string{
		"PATH": os.Getenv("PATH"),
	})
	resolver := NewShellVariableResolver(testEnv)

	err := cfg.configureProviders(context.Background(), testStore(cfg), testEnv, resolver, knownProviders)
	require.NoError(t, err, "failing $(cmd) in API key must skip provider, not fail load")

	require.Equal(t, 0, cfg.Providers.Len(), "provider with failing $(cmd) API key must be skipped")
	_, exists := cfg.Providers.Get("openai")
	require.False(t, exists)
}

// TestConfig_configureProviders_UnsetAzureEndpointSkipsProvider pins
// the same contract on the Azure path at load.go:287 — APIEndpoint is
// the field that gates Azure and goes through the same
// `v == "" || err != nil` skip check. Covered here so both branches
// of the shared skip pattern (APIKey default path and APIEndpoint
// Azure path) are tested; a future refactor that unifies them can
// rely on these two tests to catch drift.
func TestConfig_configureProviders_UnsetAzureEndpointSkipsProvider(t *testing.T) {
	knownProviders := []catalog.Provider{
		{
			ID:          catalog.InferenceProviderAzure,
			APIKey:      "test-key",
			APIEndpoint: "$UNSET_AZURE_ENDPOINT",
			Models:      []catalog.Model{{ID: "test-model"}},
		},
	}

	cfg := &Config{
		Providers: csync.NewMapFrom(map[catalog.InferenceProvider]ProviderConfig{
			"azure": {BaseURL: ""},
		}),
	}
	cfg.setDefaults("/tmp", "")

	testEnv := env.NewFromMap(map[string]string{
		"PATH": os.Getenv("PATH"),
	})
	resolver := NewShellVariableResolver(testEnv)

	err := cfg.configureProviders(context.Background(), testStore(cfg), testEnv, resolver, knownProviders)
	require.NoError(t, err)

	require.Equal(t, 0, cfg.Providers.Len(), "azure provider with unset endpoint must be skipped")
	_, exists := cfg.Providers.Get("azure")
	require.False(t, exists)
}

func TestConfig_LoadFromBytes_Env(t *testing.T) {
	data := []byte(`{"env": {"AWS_PROFILE": "my-profile", "AWS_REGION": "us-west-2"}}`)

	loadedConfig, err := loadFromBytes([][]byte{data})

	require.NoError(t, err)
	require.NotNil(t, loadedConfig.Env)
	require.Equal(t, "my-profile", loadedConfig.Env["AWS_PROFILE"])
	require.Equal(t, "us-west-2", loadedConfig.Env["AWS_REGION"])
}

func TestConfig_LoadFromBytes_EnvMerge(t *testing.T) {
	data1 := []byte(`{"env": {"AWS_PROFILE": "first", "AWS_REGION": "us-east-1"}}`)
	data2 := []byte(`{"env": {"AWS_PROFILE": "second"}}`)

	loadedConfig, err := loadFromBytes([][]byte{data1, data2})

	require.NoError(t, err)
	require.NotNil(t, loadedConfig.Env)
	require.Equal(t, "second", loadedConfig.Env["AWS_PROFILE"])
	require.Equal(t, "us-east-1", loadedConfig.Env["AWS_REGION"])
}

func TestPushHarnessEnv_RestoresUnsetVariables(t *testing.T) {
	t.Setenv("HARNESS_TEST_ONLY_KEY", "overlay")
	t.Setenv("HARNESS_TEST_PRESET_KEY", "overlay")
	t.Setenv("TEST_PRESET_KEY", "original")
	t.Setenv("TEST_ONLY_KEY", "")
	os.Unsetenv("TEST_ONLY_KEY")

	restore := pushHarnessEnv()
	require.Equal(t, "overlay", os.Getenv("TEST_ONLY_KEY"))
	require.Equal(t, "overlay", os.Getenv("TEST_PRESET_KEY"))
	restore()

	_, set := os.LookupEnv("TEST_ONLY_KEY")
	require.False(t, set, "a variable unset before must be unset again")
	require.Equal(t, "original", os.Getenv("TEST_PRESET_KEY"))
}
