package cmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/stubbedev/harness/internal/envvars"

	tea "charm.land/bubbletea/v2"
	fang "charm.land/fang/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	xstrings "github.com/charmbracelet/x/exp/strings"
	"github.com/charmbracelet/x/term"
	"github.com/spf13/cobra"
	"github.com/stubbedev/harness/internal/agent"
	"github.com/stubbedev/harness/internal/app"
	"github.com/stubbedev/harness/internal/client"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/crash"
	"github.com/stubbedev/harness/internal/db"
	"github.com/stubbedev/harness/internal/filepathext"
	"github.com/stubbedev/harness/internal/fsext"
	"github.com/stubbedev/harness/internal/lock"
	harnesslog "github.com/stubbedev/harness/internal/log"
	"github.com/stubbedev/harness/internal/procalive"
	"github.com/stubbedev/harness/internal/projects"
	"github.com/stubbedev/harness/internal/proto"
	"github.com/stubbedev/harness/internal/server"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/shell"
	"github.com/stubbedev/harness/internal/skills"
	"github.com/stubbedev/harness/internal/subagents"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/exitbanner"
	ui "github.com/stubbedev/harness/internal/ui/model"
	"github.com/stubbedev/harness/internal/ui/styles"
	"github.com/stubbedev/harness/internal/version"
	"github.com/stubbedev/harness/internal/workspace"
)

var clientHost string

func init() {
	rootCmd.PersistentFlags().StringP("cwd", "c", "", "Current working directory")
	rootCmd.PersistentFlags().StringP("data-dir", "D", "", "Custom harness data directory")
	rootCmd.PersistentFlags().BoolP("debug", "d", false, "Debug")
	rootCmd.PersistentFlags().StringVarP(&clientHost, "host", "H", server.DefaultHost(), "Connect to a specific harness server host (for advanced users)")
	rootCmd.Flags().BoolP("help", "h", false, "Help")
	rootCmd.PersistentFlags().StringSlice("channels", nil, "MCP servers to enable as channels (repeatable), e.g. --channels server:webhook")
	_ = rootCmd.PersistentFlags().MarkHidden("channels")
	addSessionFlags(rootCmd)

	rootCmd.AddCommand(
		runCmd,
		dirsCmd,
		projectsCmd,
		updateProvidersCmd,
		logsCmd,
		crashesCmd,
		logoutCmd,
		schemaCmd,
		loginCmd,
		statsCmd,
		sessionCmd,
		extensionsCmd,
		peersCmd,
	)
}

var rootCmd = &cobra.Command{
	Use:   "harness",
	Short: "A terminal-first AI assistant for software development",
	Long:  "A glamorous, terminal-first AI assistant for software development and adjacent tasks",
	Example: `
# Run in interactive mode
harness

# Run non-interactively
harness run "Guess my 5 favorite Pokémon"

# Run a non-interactively with pipes and redirection
cat README.md | harness run "make this more glamorous" > GLAMOROUS_README.md

# Run with debug logging in a specific directory
harness --debug --cwd /path/to/project

# Run with custom data directory
harness --data-dir /path/to/custom/.harness

# Continue a previous session
harness --session {session-id}

# Continue the most recent session
harness --continue
  `,
	RunE: func(cmd *cobra.Command, args []string) error {
		sessionID, _ := cmd.Flags().GetString("session")
		continueLast, _ := cmd.Flags().GetBool("continue")

		ws, cleanup, err := setupWorkspaceWithProgressBar(cmd)
		if err != nil {
			return err
		}
		defer cleanup()

		if sessionID != "" {
			sess, err := resolveWorkspaceSessionID(cmd.Context(), ws, sessionID)
			if err != nil {
				return err
			}
			sessionID = sess.ID
		}

		com := common.DefaultCommon(ws)
		model := ui.New(com, sessionID, continueLast)

		inputFilter := ui.NewFilter()
		var env uv.Environ = os.Environ()
		program := tea.NewProgram(
			newPanicCapturingModel(model),
			tea.WithEnvironment(env),
			tea.WithContext(cmd.Context()),
			tea.WithFilter(captureTUIFilter(inputFilter.Filter)),
		)
		go ws.Subscribe(program)

		var banner config.ExitBanner
		theme := ""
		var displayOptions *config.TUIOptions
		if cfg := com.Config(); cfg != nil {
			banner = cfg.Options.TUI.ExitBanner
			theme = cfg.Options.TUI.Theme
			displayOptions = cfg.Options.TUI
		}

		reportsBefore := crash.Written()
		tee := teeStderr()
		_, err = program.Run()
		printed := tee.stop(errors.Is(err, tea.ErrProgramPanic))
		// The banner carries the only command that gets the user back to
		// this session, so it prints whether the program exited cleanly or
		// not: the crash paths are exactly when it matters most.
		printSessionResume(exitSummary(ws, model, err), banner, theme, styles.DisplayFor(displayOptions))
		if err != nil {
			slog.Error("TUI run error", "error", err)
			if errors.Is(err, tea.ErrProgramPanic) {
				return tuiPanicError(reportsBefore, printed)
			}
			return errors.New("Harness crashed. If metrics are enabled, we were notified about it. If you'd like to report it, please copy the stacktrace above and open an issue at https://github.com/stubbedev/harness/issues/new?template=bug.yml") //nolint:staticcheck
		}
		return nil
	},
}

var logoMark = lipgloss.NewStyle().Foreground(lipgloss.Color("#ffb454")).SetString(`
██╗  ██╗
██║  ██║
███████║
██╔══██║
██║  ██║
╚═╝  ╚═╝
`)

// exitSummary gathers what the exit banner reports about the run. The queued
// count is read back from the workspace because it outlives the TUI, and a
// read failure only costs the count: the banner still names the session to
// resume.
func exitSummary(ws workspace.Workspace, model *ui.UI, runErr error) exitbanner.Summary {
	summary := exitbanner.Summary{
		Session:     model.CurrentSession(),
		Interrupted: runErr != nil,
	}
	if summary.Session != nil {
		if queued, err := ws.AgentQueuedPrompts(summary.Session.ID); err == nil {
			summary.QueuedPrompts = queued
		}
	}
	return summary
}

// printSessionResume prints the exit banner after the TUI exits, including the
// session title, the run's state and the hint to resume it with `harness -s
// <id>`. The banner style decides how much of that is shown; see
// config.ExitBanner.
func printSessionResume(summary exitbanner.Summary, banner config.ExitBanner, theme string, display styles.Display) {
	tw, _, _ := term.GetSize(os.Stdout.Fd())
	body := exitbanner.Render(banner, summary, tw, theme, display)
	if body == "" {
		return
	}
	fmt.Fprintln(colorprofile.NewWriter(os.Stderr, os.Environ()), body)
}

// copied from cobra:
const defaultVersionTemplate = `{{with .DisplayName}}{{printf "%s " .}}{{end}}{{printf "version %s" .Version}}
`

func Execute() {
	// config.Load uses slog internally during provider resolution, but
	// the file-based logger isn't set up until after config is loaded
	// (because the log path depends on the data directory from config).
	// Buffer that window instead of letting it leak to stderr: the
	// records are replayed into the log file once harnesslog.Setup
	// installs the real handler, so a provider that was skipped or
	// migrated at load time is still explained afterwards. Crash
	// collection logs through it too.
	slog.SetDefault(slog.New(harnesslog.Early()))

	// A panic nobody recovers, in any goroutine, and fatal runtime errors
	// leave their trace in the report directory (see crash.WatchFatal).
	// os.Exit skips deferred calls, so every exit below ends the watch
	// itself.
	stopFatal := crash.WatchFatal()
	defer stopFatal()

	// Panics that escape a command (anything outside the TUI's own
	// recovery, which reports through the same package) get one last
	// chance to leave a report before the process dies.
	defer reportCLIPanic(stopFatal)

	// NOTE: very hacky: we create a colorprofile writer with STDOUT, then make
	// it forward to a bytes.Buffer, write the colored logo mark to it, and then
	// finally prepend it in the version template.
	// Unfortunately cobra doesn't give us a way to set a function to handle
	// printing the version, and PreRunE runs after the version is already
	// handled, so that doesn't work either.
	// This is the only way I could find that works relatively well.
	if stdoutIsTTY() {
		var b bytes.Buffer
		w := colorprofile.NewWriter(os.Stdout, os.Environ())
		w.Forward = &b
		_, _ = w.WriteString(logoMark.String())
		rootCmd.SetVersionTemplate(b.String() + "\n" + defaultVersionTemplate)
	}
	if err := fang.Execute(
		context.Background(),
		rootCmd,
		fang.WithVersion(version.Version),
		fang.WithNotifySignal(os.Interrupt),
	); err != nil {
		stopFatal()
		os.Exit(1)
	}
}

// reportCLIPanic is the last-chance recover in Execute: it persists a
// report for a panic that escaped a command before the process dies.
// stopFatal ends the fatal-crash watch: the panic has its report, and
// the process exits without running Execute's defers.
func reportCLIPanic(stopFatal func()) {
	r := recover()
	if r == nil {
		return
	}
	path := crash.Capture("cli", r)
	if path != "" {
		fmt.Fprintf(os.Stderr, "Harness panicked; report saved to %s (see `harness crashes`)\n", path)
	} else {
		fmt.Fprintf(os.Stderr, "Harness panicked; no report could be written to %s\n", crash.Dir())
	}
	stopFatal()
	os.Exit(1)
}

// supportsProgressBar tries to determine whether the current terminal supports
// progress bars by looking into environment variables.
func supportsProgressBar() bool {
	if !term.IsTerminal(os.Stderr.Fd()) {
		return false
	}
	termProg := os.Getenv("TERM_PROGRAM")
	_, isWindowsTerminal := os.LookupEnv("WT_SESSION")

	return isWindowsTerminal || xstrings.ContainsAnyOf(strings.ToLower(termProg), "ghostty", "iterm2", "rio")
}

// useClientServer returns true when the client/server architecture is
// enabled via the HARNESS_CLIENT_SERVER environment variable.
func useClientServer() bool {
	v, _ := strconv.ParseBool(os.Getenv(envvars.ClientServer))
	return v
}

// setupWorkspaceWithProgressBar wraps setupWorkspace with an optional
// terminal progress bar shown during initialization.
func setupWorkspaceWithProgressBar(cmd *cobra.Command) (workspace.Workspace, func(), error) {
	showProgress := supportsProgressBar()
	if showProgress {
		_, _ = fmt.Fprintf(os.Stderr, ansi.SetIndeterminateProgressBar)
	}

	ws, cleanup, err := setupWorkspace(cmd)

	if showProgress {
		_, _ = fmt.Fprintf(os.Stderr, ansi.ResetProgressBar)
	}

	return ws, cleanup, err
}

// setupWorkspace returns a Workspace and cleanup function. When
// HARNESS_CLIENT_SERVER=1, it connects to a server process and returns a
// ClientWorkspace. Otherwise it creates an in-process app.App and
// returns an AppWorkspace.
func setupWorkspace(cmd *cobra.Command) (workspace.Workspace, func(), error) {
	if useClientServer() {
		return setupClientServerWorkspace(cmd)
	}
	return setupLocalWorkspace(cmd)
}

// setupLocalWorkspace creates an in-process app.App and wraps it in an
// AppWorkspace.
func setupLocalWorkspace(cmd *cobra.Command) (workspace.Workspace, func(), error) {
	debug, _ := cmd.Flags().GetBool("debug")
	channels, _ := cmd.Flags().GetStringSlice("channels")
	dataDir, _ := cmd.Flags().GetString("data-dir")
	ctx := cmd.Context()

	cwd, err := ResolveCwd(cmd)
	if err != nil {
		return nil, nil, err
	}

	store, err := config.Init(cwd, dataDir, debug)
	if err != nil {
		return nil, nil, err
	}

	cfg := store.Config()
	store.SetEnabledChannels(channels)

	if err := config.EnsureDataDir(cfg.Options.DataDirectory); err != nil {
		return nil, nil, err
	}

	if err := projects.Register(cwd, cfg.Options.DataDirectory); err != nil {
		slog.Warn("Failed to register project", "error", err)
	}

	conn, err := db.Connect(ctx, cfg.Options.DataDirectory)
	if err != nil {
		return nil, nil, err
	}

	logFile := filepath.Join(cfg.Options.DataDirectory, "logs", "harness.log")
	harnesslog.Setup(logFile, debug)

	// Discover skills once before app.New. Local mode hosts a single
	// workspace per process, so WithGlobalMirror keeps the package
	// globals (which the TUI reads via skills.GetLatestStates) in sync
	// with the manager.
	discoveryCfg := agent.SkillsDiscoveryConfig(store)
	allSkills, activeSkills, skillStates := skills.DiscoverFromConfig(discoveryCfg)
	skillsMgr := skills.NewManager(
		allSkills, activeSkills, skillStates,
		skills.WithGlobalMirror(),
		skills.WithResolvedPaths(discoveryCfg.ResolvePaths()),
		skills.WithWorkingDir(discoveryCfg.WorkingDir),
	)

	subagentsCfg := subagents.DiscoveryConfigFromStore(store, skillsMgr)
	allSubagents, activeSubagents, subagentStates := subagents.DiscoverFromConfig(subagentsCfg)
	subagentsMgr := subagents.NewManager(allSubagents, activeSubagents, subagentStates)

	appInstance, err := app.New(ctx, conn, store, skillsMgr, subagentsMgr)
	if err != nil {
		_ = conn.Close()
		slog.Error("Failed to create app instance", "error", err)
		return nil, nil, err
	}

	ws := workspace.NewAppWorkspace(appInstance, store)
	// An interactive instance is addressable from the moment it opens,
	// not only once it has chatted: the record and the inbox exist as
	// soon as the app does, so another agent session can message a
	// harness that is sitting idle.
	appInstance.StartPeerInbox(ctx)
	cleanup := func() { appInstance.Shutdown() }
	return ws, cleanup, nil
}

// setupClientServerWorkspace connects to a server process and wraps the
// result in a ClientWorkspace.
func setupClientServerWorkspace(cmd *cobra.Command) (workspace.Workspace, func(), error) {
	c, protoWs, _, err := connectToServer(cmd)
	if err != nil {
		return nil, nil, err
	}

	clientWs := workspace.NewClientWorkspace(c, *protoWs)

	if protoWs.Config.IsConfigured() {
		if err := clientWs.InitCoderAgent(cmd.Context()); err != nil {
			slog.Error("Failed to initialize coder agent", "error", err)
		}
	}

	// Clean up via Shutdown rather than connectToServer's closure: it stops
	// the subscription's reconnect/recovery loop first, so our own exit
	// cannot be mistaken for a lost workspace and re-created mid-quit.
	return clientWs, clientWs.Shutdown, nil
}

// connectToServer ensures the server is running, creates a client and
// workspace, and returns a cleanup function that deletes the workspace.
func connectToServer(cmd *cobra.Command) (*client.Client, *proto.Workspace, func(), error) {
	hostURL, err := server.ParseHostURL(clientHost)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("invalid host URL: %w", err)
	}

	readyTimeout, err := serverReadyTimeout()
	if err != nil {
		return nil, nil, nil, err
	}

	if err := ensureServer(cmd, hostURL, readyTimeout); err != nil {
		return nil, nil, nil, err
	}

	debug, _ := cmd.Flags().GetBool("debug")
	channels, _ := cmd.Flags().GetStringSlice("channels")
	dataDir, _ := cmd.Flags().GetString("data-dir")

	cwd, err := ResolveCwd(cmd)
	if err != nil {
		return nil, nil, nil, err
	}

	// The server accepts only an absolute data_dir; resolve a relative
	// --data-dir against the working directory the way the local config
	// loader would.
	if dataDir != "" {
		dataDir = filepathext.SmartJoin(cwd, dataDir)
	}

	c, err := client.NewClient(cwd, hostURL.Scheme, hostURL.Host)
	if err != nil {
		return nil, nil, nil, err
	}

	wsReq := proto.Workspace{
		Path:     cwd,
		DataDir:  dataDir,
		Debug:    debug,
		Channels: channels,
		Version:  version.Version,
		Env:      os.Environ(),
	}

	ws, err := createWorkspaceOnLiveServer(cmd.Context(), c, wsReq, func() error {
		return replaceExitingServer(cmd, hostURL, readyTimeout)
	})
	if err != nil {
		return nil, nil, nil, err
	}

	if ws.Config != nil {
		logFile := filepath.Join(ws.Config.Options.DataDirectory, "logs", "harness.log")
		harnesslog.Setup(logFile, debug)
	}

	// Retiring the client releases every claim it holds, so it covers
	// workspaces this process created but never learned the ID of.
	cleanup := func() {
		if err := c.RetireClient(context.Background()); err != nil {
			_ = c.DeleteWorkspace(context.Background(), ws.ID)
		}
	}
	return c, ws, cleanup, nil
}

// maxStaleServerRetries bounds how many times workspace creation may be
// retried against a replacement server. Only one client can lose the race
// against a given server's shutdown, so a single retry is normally enough;
// the bound just keeps a pathological loop finite.
const maxStaleServerRetries = 3

// createWorkspaceOnLiveServer creates the workspace, retrying against a
// replacement when the server it reached has already committed to shutting
// itself down for being idle.
//
// That race is unavoidable: the server decides to exit while no client is
// talking to it, and a client can arrive between that decision and the
// socket going away. The decision is final on the server's side, so the
// only correct response is to bring up a fresh server and ask again
// instead of failing the command.
func createWorkspaceOnLiveServer(
	ctx context.Context, c *client.Client, req proto.Workspace, replace func() error,
) (*proto.Workspace, error) {
	for attempt := range maxStaleServerRetries {
		ws, err := c.CreateWorkspace(ctx, req)
		if err == nil {
			return ws, nil
		}
		if !errors.Is(err, client.ErrServerShuttingDown) || attempt == maxStaleServerRetries-1 {
			return nil, fmt.Errorf("failed to create workspace: %w", err)
		}
		slog.Warn("Server is shutting down; retrying against a replacement",
			"attempt", attempt+1, "error", err)
		if err := replace(); err != nil {
			return nil, err
		}
	}
	return nil, fmt.Errorf("failed to create workspace: server kept shutting down")
}

// replaceExitingServer waits out the socket of a server that has committed
// to exiting, then brings up a fresh one.
func replaceExitingServer(cmd *cobra.Command, hostURL *url.URL, readyTimeout time.Duration) error {
	if hostURL.Scheme == "unix" {
		if err := awaitSocketGone(cmd.Context(), hostURL); err != nil {
			return err
		}
	}
	if err := spawnAndWaitReady(cmd, hostURL, readyTimeout); err != nil {
		return fmt.Errorf("failed to initialize harness server: %w", err)
	}
	return nil
}

// ensureServer auto-starts a detached server if the socket file does not
// exist. When the socket exists, it verifies that the running server
// version matches the client; on mismatch it shuts down the old server
// and starts a fresh one. Every readiness wait is bounded by readyTimeout.
func ensureServer(cmd *cobra.Command, hostURL *url.URL, readyTimeout time.Duration) error {
	// Initialize the persistent log here so stale-socket diagnostics
	// emitted before connectToServer runs are captured in the per-host
	// server log file. harnesslog.Setup uses sync.Once internally, so the
	// later call from connectToServer becomes a no-op.
	debug, _ := cmd.Flags().GetBool("debug")
	logFile := filepath.Join(config.GlobalCacheDir(), "server-"+safeHostName(hostURL), "harness.log")
	harnesslog.Setup(logFile, debug)

	switch hostURL.Scheme {
	case "unix", "npipe":
		var needsStart bool
		_, statErr := os.Stat(hostURL.Host)
		switch {
		case statErr == nil:
			// Probe the socket explicitly before the version-check
			// path. A stale unix socket file (the previous server
			// exited without cleaning up) would otherwise make
			// restartIfStale spin on a non-responsive endpoint; here
			// we detect it with a short DialTimeout and remove the
			// orphaned file so the normal spawn path can run.
			if hostURL.Scheme == "unix" {
				conn, dialErr := net.DialTimeout( //nolint:noctx
					hostURL.Scheme, hostURL.Host, 200*time.Millisecond,
				)
				if dialErr == nil {
					conn.Close()
				} else if server.IsStaleSocketErr(dialErr) {
					slog.Warn("Stale socket detected, removing",
						"path", hostURL.Host, "error", dialErr)
					if err := os.Remove(hostURL.Host); err != nil && !errors.Is(err, fs.ErrNotExist) {
						return fmt.Errorf("failed to remove stale server socket %q: %w", hostURL.Host, err)
					}
					needsStart = true
					break
				}
			}
			restarted, err := restartIfStale(cmd, hostURL)
			if err != nil {
				slog.Warn("Failed to check server version", "error", err)
			}
			needsStart = restarted || err != nil
		case errors.Is(statErr, fs.ErrNotExist):
			needsStart = true
		default:
			slog.Warn("Unexpected error stat'ing server socket, attempting cleanup",
				"path", hostURL.Host, "error", statErr)
			if err := os.Remove(hostURL.Host); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("failed to remove stale server socket %q: %w", hostURL.Host, err)
			}
			needsStart = true
		}

		if needsStart {
			if err := spawnAndWaitReady(cmd, hostURL, readyTimeout); err != nil {
				return fmt.Errorf("failed to initialize harness server: %w", err)
			}
			return nil
		}

		if err := waitForServerReady(cmd.Context(), hostURL, readyTimeout); err != nil {
			return fmt.Errorf("failed to initialize harness server: %w", err)
		}
	}

	return nil
}

// spawnAndWaitReady serializes the spawn-and-wait-for-readiness sequence
// across concurrent clients via an exclusive flock on
// $XDG_CACHE_HOME/harness/server-<safeHost>/start.lock. See
// [startServerOnce].
func spawnAndWaitReady(cmd *cobra.Command, hostURL *url.URL, readyTimeout time.Duration) error {
	chDir, err := perHostServerDir(hostURL)
	if err != nil {
		return err
	}
	return startServerOnce(cmd.Context(), chDir, hostURL, readyTimeout, func() (int, error) {
		return startDetachedServer(hostURL)
	})
}

// startServerOnce starts a server with start and waits for it to answer,
// holding the start lock in dir so concurrent clients start at most one.
//
// After acquiring the lock it re-probes readiness so that a client that
// blocked while another client was spawning can skip its own spawn and
// just use the now-running server. A server still starting when its
// client gave up waiting is not raced either: the pid of every server
// spawned here stays in the start marker until a client sees it answer,
// and while that process lives the next client waits for it instead of
// spawning another. The lock is held only for the duration of "spawn +
// readiness probe" and released before the caller resumes its normal
// lifetime.
func startServerOnce(
	ctx context.Context, dir string, hostURL *url.URL, readyTimeout time.Duration, start func() (int, error),
) error {
	release, err := lock.File(ctx, filepath.Join(dir, "start.lock"))
	if err != nil {
		// If the lock itself is unavailable, fall back to the
		// unsynchronized path rather than blocking the user.
		slog.Warn("Failed to acquire spawn lock, proceeding without single-flight", "error", err)
		if _, err := start(); err != nil {
			return err
		}
		return waitForServerReady(ctx, hostURL, readyTimeout)
	}
	defer release()

	marker := filepath.Join(dir, "start.pid")

	// Another client may have just finished spawning while we were
	// waiting on the lock; if the server is already responsive, skip
	// the spawn entirely.
	probeCtx, cancel := context.WithTimeout(ctx, 200*time.Millisecond)
	probeErr := quickHealthProbe(probeCtx, hostURL)
	cancel()
	if probeErr == nil {
		return removeStartMarker(marker)
	}

	pid, err := readStartMarker(marker)
	if err != nil {
		return err
	}
	if pid != 0 && procalive.Alive(pid) {
		slog.Info("Waiting for the server an earlier client started", "pid", pid)
		if err := waitForServerReady(ctx, hostURL, readyTimeout); err != nil {
			return fmt.Errorf("server process %d, started by an earlier client, is running but not ready: %w", pid, err)
		}
		return removeStartMarker(marker)
	}

	pid, err = start()
	if err != nil {
		return err
	}
	if err := fsext.WriteFileAtomic(marker, []byte(strconv.Itoa(pid)), 0o600); err != nil {
		return fmt.Errorf("failed to record server start in %s: %w", marker, err)
	}
	if err := waitForServerReady(ctx, hostURL, readyTimeout); err != nil {
		return err
	}
	return removeStartMarker(marker)
}

// readStartMarker returns the pid recorded in the start marker at path,
// or 0 when there is none.
func readStartMarker(path string) (int, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("failed to read server start marker %s: %w", path, err)
	}
	pid, err := strconv.Atoi(string(b))
	if err != nil || pid <= 0 {
		return 0, fmt.Errorf("server start marker %s holds %q, not a pid", path, b)
	}
	return pid, nil
}

// removeStartMarker deletes the start marker at path once the server it
// names has answered.
func removeStartMarker(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("failed to remove server start marker %s: %w", path, err)
	}
	return nil
}

// quickHealthProbe issues a single readiness request with the caller's
// context and returns nil iff the server is responsive right now.
func quickHealthProbe(ctx context.Context, hostURL *url.URL) error {
	httpClient, reqURL, err := readinessHTTPClient(hostURL)
	if err != nil {
		return err
	}
	return probeHealth(ctx, httpClient, reqURL, hostURL)
}

// perHostServerDir returns (and creates) the cache directory used for
// per-host server state (logs, start.lock, etc.). The path is derived
// from the parsed host URL rather than the global flag so the same key
// is computed regardless of where the host came from.
func perHostServerDir(hostURL *url.URL) (string, error) {
	chDir := filepath.Join(config.GlobalCacheDir(), "server-"+safeHostName(hostURL))
	if err := os.MkdirAll(chDir, 0o700); err != nil {
		return "", fmt.Errorf("failed to create server working directory: %w", err)
	}
	return chDir, nil
}

// safeHostName returns a filesystem-safe identifier for hostURL,
// suitable for use as a directory name. It mirrors the input shape of
// the --host flag so client and server compute the same key.
func safeHostName(hostURL *url.URL) string {
	return safeNameRegexp.ReplaceAllString(
		hostURL.Scheme+"://"+hostURL.Host+hostURL.Path, "_",
	)
}

// defaultServerReadyTimeout is the readiness budget when
// HARNESS_SERVER_READY_TIMEOUT is unset.
const defaultServerReadyTimeout = 10 * time.Second

// serverReadyTimeout returns the total budget for the readiness probe:
// HARNESS_SERVER_READY_TIMEOUT parsed as a positive Go duration, or
// [defaultServerReadyTimeout] when it is unset.
func serverReadyTimeout() (time.Duration, error) {
	v := os.Getenv(envvars.ServerReadyTimeout)
	if v == "" {
		return defaultServerReadyTimeout, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("%s=%q is not a Go duration: %w", envvars.ServerReadyTimeout, v, err)
	}
	if d <= 0 {
		return 0, fmt.Errorf("%s=%q must be a positive duration", envvars.ServerReadyTimeout, v)
	}
	return d, nil
}

// errServerNotReady is the cause of the readiness deadline elapsing, as
// opposed to the caller's own context ending.
var errServerNotReady = errors.New("server did not become ready")

// waitForServerReady polls GET /v1/health until the server responds with
// any 2xx status or timeout elapses. Each attempt uses a short
// per-attempt timeout so a hung listener doesn't burn the whole budget.
//
// The HTTP transport is built to mirror how *client.Client dials so the
// same unix socket / npipe / tcp setups all work uniformly here.
func waitForServerReady(ctx context.Context, hostURL *url.URL, timeout time.Duration) error {
	httpClient, reqURL, err := readinessHTTPClient(hostURL)
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeoutCause(ctx, timeout, errServerNotReady)
	defer cancel()

	const perAttempt = 100 * time.Millisecond
	for {
		attemptCtx, cancelAttempt := context.WithTimeout(ctx, perAttempt)
		err := probeHealth(attemptCtx, httpClient, reqURL, hostURL)
		cancelAttempt()
		if err == nil {
			return nil
		}

		select {
		case <-ctx.Done():
			if cause := context.Cause(ctx); errors.Is(cause, errServerNotReady) {
				return fmt.Errorf("%w at %s within %s: %w", cause, hostURL.Redacted(), timeout, err)
			}
			return ctx.Err()
		case <-time.After(perAttempt):
		}
	}
}

// readinessHTTPClient builds an *http.Client whose transport dials the
// server using the same scheme-aware logic as *client.Client (unix
// socket, named pipe, or tcp).
func readinessHTTPClient(hostURL *url.URL) (*http.Client, string, error) {
	c, err := client.NewClient("", hostURL.Scheme, hostURL.Host)
	if err != nil {
		return nil, "", err
	}

	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		return c.Dial(ctx, network, addr)
	}
	if hostURL.Scheme == "unix" || hostURL.Scheme == "npipe" {
		tr.DisableCompression = true
	}

	httpClient := &http.Client{Transport: tr}

	// For unix sockets / named pipes we still need a syntactically valid
	// HTTP URL; the actual address is resolved by the dialer.
	host := hostURL.Host
	if hostURL.Scheme == "unix" || hostURL.Scheme == "npipe" {
		host = client.DummyHost
	}
	reqURL := (&url.URL{Scheme: "http", Host: host, Path: "/v1/health"}).String()
	return httpClient, reqURL, nil
}

// probeHealth issues a single GET to the readiness endpoint and treats
// any 2xx response as success.
func probeHealth(ctx context.Context, h *http.Client, reqURL string, hostURL *url.URL) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return err
	}
	if hostURL.Scheme == "unix" || hostURL.Scheme == "npipe" {
		req.Host = client.DummyHost
	}
	rsp, err := h.Do(req)
	if err != nil {
		return err
	}
	defer rsp.Body.Close()
	_, _ = io.Copy(io.Discard, rsp.Body)
	if rsp.StatusCode < 200 || rsp.StatusCode >= 300 {
		return fmt.Errorf("server health check failed: %s", rsp.Status)
	}
	return nil
}

// restartIfStale checks whether the running server matches the current
// client version. When they differ it asks the server to stand down and,
// if it agrees, removes the stale socket so the caller can start a fresh
// server.
//
// The request is conditional and the server has the last word: it refuses
// while it is hosting anything, because BuildID derives from the
// executable's mtime, so any rebuild (including every `go run`) makes a
// second session look like an upgrade and would otherwise kill the first
// session's workspaces. Servers too old to understand the conditional
// command are left running for the same reason — the request they do
// understand is unconditional. They shut themselves down when they go
// idle, and the next client then finds no socket and spawns a current one.
//
// It returns restarted=true only when the server accepted the shutdown and
// the caller must spawn a replacement.
func restartIfStale(cmd *cobra.Command, hostURL *url.URL) (restarted bool, err error) {
	c, err := client.NewClient("", hostURL.Scheme, hostURL.Host)
	if err != nil {
		return false, err
	}
	vi, err := c.VersionInfo(cmd.Context())
	if err != nil {
		return false, err
	}
	if vi.Version == version.Version && vi.BuildID == version.BuildID {
		return false, nil
	}
	versionFields := []any{
		"server_version", vi.Version,
		"client_version", version.Version,
		"server_build_id", vi.BuildID,
		"client_build_id", version.BuildID,
	}
	// Every refusal — in use, too old to be asked, or unreachable — leads to
	// the same safe outcome: keep using the running server. The wrapped
	// error says which it was.
	if err := c.ShutdownServerIfIdle(cmd.Context()); err != nil {
		if !errors.Is(err, client.ErrUnsupported) {
			slog.Warn("Server version differs but it will not stand down; reusing it",
				append(versionFields, "error", err)...)
			return false, nil
		}
		// The server predates shutdown_if_idle. Fall back to the
		// unconditional command, but only after verifying it is idle.
		if !shutdownLegacyStaleServer(cmd.Context(), c, versionFields) {
			return false, nil
		}
	}
	slog.Info("Stale server accepted shutdown, restarting", versionFields...)
	if err := awaitSocketGone(cmd.Context(), hostURL); err != nil {
		return true, err
	}
	return true, nil
}

// shutdownLegacyStaleServer handles a stale server too old to understand the
// idle-checked shutdown. That server's only "shutdown" command is
// unconditional and would take live sessions down, so it is used only after
// listing workspaces confirms the server is idle. It reports whether the
// server accepted the shutdown; every other outcome (unreachable, busy, or a
// refused shutdown) is logged and reported as false so the caller reuses the
// running server.
func shutdownLegacyStaleServer(ctx context.Context, c *client.Client, versionFields []any) bool {
	workspaces, err := c.ListWorkspaces(ctx)
	if err != nil {
		slog.Warn("Server version differs but it will not stand down; reusing it",
			append(versionFields, "list_error", err)...)
		return false
	}
	if len(workspaces) > 0 {
		slog.Warn("Server version differs and has active workspaces; reusing it",
			append(versionFields, "workspaces", len(workspaces))...)
		return false
	}
	if err := c.ShutdownServer(ctx); err != nil {
		slog.Warn("Server version differs but it will not stand down; reusing it",
			append(versionFields, "error", err)...)
		return false
	}
	return true
}

// awaitSocketGone gives a server that has committed to exiting a moment to
// release its socket, then force-removes whatever is left: the old process
// has latched its decision and will not serve requests again.
func awaitSocketGone(ctx context.Context, hostURL *url.URL) error {
	for range 20 {
		if _, err := os.Stat(hostURL.Host); errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
	}
	_ = os.Remove(hostURL.Host)
	return nil
}

var safeNameRegexp = regexp.MustCompile(`[^a-zA-Z0-9._-]`)

// startDetachedServer starts a server process detached from this one and
// returns its pid.
func startDetachedServer(hostURL *url.URL) (int, error) {
	exe, err := os.Executable()
	if err != nil {
		return 0, fmt.Errorf("failed to get executable path: %w", err)
	}

	chDir, err := perHostServerDir(hostURL)
	if err != nil {
		return 0, err
	}

	cmdArgs := []string{"server"}
	if clientHost != server.DefaultHost() {
		cmdArgs = append(cmdArgs, "--host", clientHost)
	}

	// Use context.Background() so the parent's context cancellation does not
	// kill the spawned server. detachProcess (Setsid on !windows,
	// DETACHED_PROCESS on windows) is what truly detaches the child from
	// this process's lifetime.
	c := exec.CommandContext(context.Background(), exe, cmdArgs...)
	// The detached server outlives any pane it was started from.
	// Strip the multiplexer pane vars so its per-workspace apps do not
	// claim agent state on (and later unset options for) a pane the
	// server is merely observing; the pane-bound client process owns
	// reporting.
	c.Env = shell.WithoutMultiplexerEnv(os.Environ())
	stdoutPath := filepath.Join(chDir, "stdout.log")
	stderrPath := filepath.Join(chDir, "stderr.log")
	detachProcess(c)

	stdout, err := os.Create(stdoutPath)
	if err != nil {
		return 0, fmt.Errorf("failed to create stdout log file: %w", err)
	}
	defer stdout.Close()
	c.Stdout = stdout

	stderr, err := os.Create(stderrPath)
	if err != nil {
		return 0, fmt.Errorf("failed to create stderr log file: %w", err)
	}
	defer stderr.Close()
	c.Stderr = stderr

	if err := c.Start(); err != nil {
		return 0, fmt.Errorf("failed to start harness server: %w", err)
	}

	pid := c.Process.Pid
	go func() {
		if err := c.Wait(); err != nil {
			slog.Warn("Detached harness server exited", "pid", pid, "error", err)
		}
	}()
	return pid, nil
}

func MaybePrependStdin(prompt string) (string, error) {
	if term.IsTerminal(os.Stdin.Fd()) {
		return prompt, nil
	}
	fi, err := os.Stdin.Stat()
	if err != nil {
		return prompt, err
	}
	// Check if stdin is a named pipe ( | ) or regular file ( < ).
	if fi.Mode()&os.ModeNamedPipe == 0 && !fi.Mode().IsRegular() {
		return prompt, nil
	}
	bts, err := io.ReadAll(os.Stdin)
	if err != nil {
		return prompt, err
	}
	return string(bts) + "\n\n" + prompt, nil
}

// resolveWorkspaceSessionID resolves a session ID that may be a full
// UUID, full hash, or hash prefix. Works against the Workspace
// interface so both local and client/server paths get hash prefix
// support.
func resolveWorkspaceSessionID(ctx context.Context, ws workspace.Workspace, id string) (session.Session, error) {
	return resolveSessionPrefix(ctx, id, ws.GetSession, ws.ListSessions, sessionID, nil)
}

func ResolveCwd(cmd *cobra.Command) (string, error) {
	cwd, _ := cmd.Flags().GetString("cwd")
	if cwd != "" {
		err := os.Chdir(cwd)
		if err != nil {
			return "", fmt.Errorf("failed to change directory: %w", err)
		}
		return cwd, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("failed to get current working directory: %w", err)
	}
	return cwd, nil
}
