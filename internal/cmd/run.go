package cmd

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"time"

	"charm.land/log/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/term"
	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"github.com/stubbedev/harness/internal/agentstate"
	"github.com/stubbedev/harness/internal/app"
	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/client"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/herdr"
	"github.com/stubbedev/harness/internal/proto"
	"github.com/stubbedev/harness/internal/pubsub"
	"github.com/stubbedev/harness/internal/tmux"
	"github.com/stubbedev/harness/internal/ui/anim"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/keys"
	"github.com/stubbedev/harness/internal/workspace"
)

var runCmd = &cobra.Command{
	Aliases: []string{"r"},
	Use:     "run [prompt...]",
	Short:   "Run a single non-interactive prompt",
	Long: `Run a single prompt in non-interactive mode and exit.
The prompt can be provided as arguments or piped from stdin.`,
	Example: `
# Run a simple prompt
harness run "Guess my 5 favorite Pokémon"

# Pipe input from stdin
curl https://example.com | harness run "Summarize this website"

# Read from a file
harness run "What is this code doing?" <<< prrr.go

# Redirect output to a file
harness run "Generate a hot README for this project" > MY_HOT_README.md

# Run in quiet mode (hide the spinner)
harness run --quiet "Generate a README for this project"

# Run in verbose mode (show logs)
harness run --verbose "Generate a README for this project"

# Use a specific reasoning effort
# Levels depend on the model, unsupported values are rejected
# with the accepted values listed
harness run --reasoning-effort high "What is the meaning of life?"

# Continue a previous session
harness run --session {session-id} "Follow up on your last response"

# Continue the most recent session
harness run --continue "Follow up on your last response"

# Print JSON lines: the session first, then the reply as it streams
harness run --json "Summarize this project"

  `,
	RunE: func(cmd *cobra.Command, args []string) error {
		var (
			quiet, _           = cmd.Flags().GetBool("quiet")
			verbose, _         = cmd.Flags().GetBool("verbose")
			largeModel, _      = cmd.Flags().GetString("model")
			smallModel, _      = cmd.Flags().GetString("small-model")
			reasoningEffort, _ = cmd.Flags().GetString("reasoning-effort")
			sessionID, _       = cmd.Flags().GetString("session")
			useLast, _         = cmd.Flags().GetBool("continue")
			asJSON, _          = cmd.Flags().GetBool("json")
		)

		// Cancel on SIGINT or SIGTERM.
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, os.Kill)
		defer cancel()

		prompt := strings.Join(args, " ")

		prompt, err := MaybePrependStdin(prompt)
		if err != nil {
			slog.Error("Failed to read from stdin", "error", err)
			return err
		}

		if prompt == "" {
			return fmt.Errorf("no prompt provided")
		}

		output, onSession := runOutput(asJSON)

		if useClientServer() {
			c, ws, cleanup, err := connectToServer(cmd)
			if err != nil {
				return err
			}
			defer cleanup()

			if !ws.Config.IsConfigured() {
				return errNoProvider()
			}

			if err := refuseUnresolvedLarge(largeModel, ws.Config); err != nil {
				return err
			}

			clientWs := workspace.NewClientWorkspace(c, *ws)
			if err := clientWs.InitCoderAgentNonInteractive(ctx); err != nil {
				return fmt.Errorf("failed to initialize agent: %w", err)
			}

			if sessionID != "" {
				sess, err := resolveSessionByID(ctx, c, ws.ID, sessionID)
				if err != nil {
					return err
				}
				sessionID = sess.ID
			}

			if verbose {
				slog.SetDefault(slog.New(log.New(os.Stderr)))
			}

			return runNonInteractive(ctx, c, ws, runRequest{
				prompt: prompt, largeModel: largeModel, smallModel: smallModel, reasoningEffort: reasoningEffort,
				hideSpinner: quiet || verbose || asJSON, continueSessionID: sessionID, useLast: useLast,
				output: output, onSession: onSession,
			})
		}

		ws, cleanup, err := setupLocalWorkspace(cmd)
		if err != nil {
			return err
		}
		defer cleanup()

		if !ws.Config().IsConfigured() {
			return errNoProvider()
		}

		if err := refuseUnresolvedLarge(largeModel, ws.Config()); err != nil {
			return err
		}

		if verbose {
			slog.SetDefault(slog.New(log.New(os.Stderr)))
		}

		appWs := ws.(*workspace.AppWorkspace)

		if sessionID != "" {
			sess, err := resolveSessionID(ctx, appWs.App().Sessions, sessionID)
			if err != nil {
				return err
			}
			sessionID = sess.ID
		}

		opts := app.NonInteractiveOptions{
			Output:            output,
			OnSession:         onSession,
			Prompt:            prompt,
			LargeModel:        largeModel,
			SmallModel:        smallModel,
			ReasoningEffort:   reasoningEffort,
			ContinueSessionID: sessionID,
			UseLast:           useLast,
		}
		if !quiet && !verbose && !asJSON {
			opts.NewSpinner = runSpinner(ws.Config())
		}
		return appWs.App().RunNonInteractive(ctx, opts)
	},
}

type runRequest struct {
	prompt, largeModel, smallModel, reasoningEffort string
	hideSpinner                                     bool
	continueSessionID                               string
	useLast                                         bool
	output                                          io.Writer
	onSession                                       func(sessionID string) error
}

func runOutput(asJSON bool) (io.Writer, func(sessionID string) error) {
	if !asJSON {
		return os.Stdout, func(string) error { return nil }
	}
	events := newRunEvents(os.Stdout)
	return events, events.session
}

// errNoProvider refuses a run that has no provider to reach. The setup
// happens in the TUI, so it names the key that starts it rather than
// sending the user to a command that would only say the same thing.
func errNoProvider() error {
	return fmt.Errorf("no providers configured - open 'harness' and press %s to connect one",
		keys.Active().Models.Help().Key)
}

func init() {
	runCmd.Flags().BoolP("quiet", "q", false, "Hide spinner")
	runCmd.Flags().BoolP("verbose", "v", false, "Show logs")
	runCmd.Flags().StringP("model", "m", "", "Model to use. Accepts 'model' or 'provider/model' to disambiguate models with the same name across providers")
	runCmd.Flags().String("small-model", "", "Small model to use. If not provided, uses the default small model for the provider")
	runCmd.Flags().String("reasoning-effort", "", "Reasoning effort for the model (e.g. low, medium, high). Levels depend on the model; unsupported values are rejected with the accepted values listed")
	runCmd.Flags().Bool("json", false, "Print JSON lines: the session first, then the reply as it streams")
	addSessionFlags(runCmd)
}

// addSessionFlags declares the flags that pick the session a command
// resumes, the same way for every command that takes them.
func addSessionFlags(cmd *cobra.Command) {
	cmd.Flags().StringP("session", "s", "", "Continue a previous session by ID")
	cmd.Flags().BoolP("continue", "C", false, "Continue the most recent session")
	cmd.MarkFlagsMutuallyExclusive("session", "continue")
}

// runNonInteractive executes the agent via the server and streams output
// to stdout.
func runNonInteractive(ctx context.Context, c *client.Client, ws *proto.Workspace, req runRequest) error {
	slog.Info("Running in non-interactive mode")
	prompt, largeModel, smallModel, reasoningEffort := req.prompt, req.largeModel, req.smallModel, req.reasoningEffort
	hideSpinner, continueSessionID, useLast := req.hideSpinner, req.continueSessionID, req.useLast

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	if largeModel != "" || smallModel != "" {
		if err := overrideModels(ctx, c, ws, largeModel, smallModel); err != nil {
			return fmt.Errorf("failed to override models: %w", err)
		}
		cfg, err := c.GetConfig(ctx, ws.ID)
		if err != nil {
			slog.Debug("Failed to refresh config after model override", "error", err)
		} else {
			ws.Config = cfg
		}
	}

	fmt.Fprintln(os.Stderr, resolvedLargeLine(ws.Config))

	// The reasoning effort applies to the model that will actually run.
	// On a continued session without an explicit model override, the
	// model is resolved later from the session's last assistant message,
	// so the override is applied after that restore instead.
	deferredEffort := (continueSessionID != "" || useLast) && largeModel == "" && smallModel == ""
	if reasoningEffort != "" && !deferredEffort {
		if err := overrideReasoningEffort(ctx, c, ws.ID, reasoningEffort); err != nil {
			return err
		}
	}

	var (
		spin      app.Spinner
		stderrTTY bool
		progress  bool
	)

	stderrTTY = term.IsTerminal(os.Stderr.Fd())
	progress = ws.Config.Options.ProgressEnabled()

	if !hideSpinner && stderrTTY {
		spin = runSpinner(ws.Config)(ctx, cancel)
	}

	stopSpinner := func() {
		if spin != nil {
			spin.Stop()
			spin = nil
		}
	}

	// Wait for the agent to become ready (MCP init, etc).
	if err := waitForAgent(ctx, c, ws.ID); err != nil {
		stopSpinner()
		return fmt.Errorf("agent not ready: %w", err)
	}

	// Force-update agent models so MCP tools are loaded.
	if err := c.UpdateAgent(ctx, ws.ID); err != nil {
		slog.Warn("Failed to update agent", "error", err)
	}

	defer stopSpinner()

	sess, err := resolveSession(ctx, c, ws.ID, continueSessionID, useLast)
	if err != nil {
		return fmt.Errorf("failed to resolve session: %w", err)
	}
	if continueSessionID != "" || useLast {
		slog.Info("Continuing session for non-interactive run", "session_id", sess.ID)
		// If no explicit model override was requested, restore the
		// model/provider from the last assistant message in the
		// session, provided it is still available.
		if largeModel == "" && smallModel == "" {
			if err := restoreModelFromSession(ctx, c, ws, sess.ID); err != nil {
				slog.Warn("Failed to restore model from session", "error", err)
			}
		}
	} else {
		slog.Info("Created session for non-interactive run", "session_id", sess.ID)
	}

	if reasoningEffort != "" && deferredEffort {
		if err := overrideReasoningEffort(ctx, c, ws.ID, reasoningEffort); err != nil {
			return err
		}
	}

	if err := req.onSession(sess.ID); err != nil {
		return err
	}

	events, err := c.SubscribeEvents(ctx, ws.ID)
	if err != nil {
		return fmt.Errorf("failed to subscribe to events: %w", err)
	}

	// Mint a per-call RunID so we can correlate the terminal
	// RunComplete with *this* SendMessage even if the session was
	// busy and another turn finished first. Without it the stream
	// loop would exit on whichever RunComplete arrived first for
	// the same session and drop the queued prompt's output.
	runID := uuid.New().String()
	if err := c.SendMessage(ctx, ws.ID, sess.ID, runID, prompt); err != nil {
		return fmt.Errorf("failed to send message: %w", err)
	}

	stream := &runStream{
		sessionID: sess.ID,
		runID:     runID,
		out:       req.output,
		read:      make(map[string]int),
	}

	// Start multiplexer integrations when running inside a herdr or
	// tmux pane.
	hc := herdr.Init()
	hc.SetSessionID(sess.ID)
	defer hc.Close()
	tc := tmux.Init()
	tc.SetSessionID(sess.ID)
	defer tc.Close()

	defer func() {
		if progress && stderrTTY {
			_, _ = fmt.Fprintf(os.Stderr, ansi.ResetProgressBar)
		}
		_, _ = fmt.Fprintln(req.output)
	}()

	forward := func(ev any) {
		if progress && stderrTTY {
			_, _ = fmt.Fprintf(os.Stderr, ansi.SetIndeterminateProgressBar)
		}
		// Forward events to the multiplexer integrations when running
		// inside a herdr or tmux pane.
		if hev := agentstate.Translate(ev); hev != nil {
			hc.HandleEvent(hev)
			tc.HandleEvent(hev)
		}
	}
	return followRun(ctx, events, stream, forward, stopSpinner)
}

// followRun streams the run's events until its terminal event. A stream
// that closes first is an error, not a finished run: the server drops a
// subscriber that falls behind, and exiting 0 there would pass partial
// output off as the whole answer.
func followRun[E any](ctx context.Context, events <-chan E, stream *runStream, forward func(any), stopSpinner func()) error {
	for {
		select {
		case ev, ok := <-events:
			if !ok {
				stopSpinner()
				if err := ctx.Err(); err != nil {
					return err
				}
				return fmt.Errorf("event stream closed before run %s completed", stream.runID)
			}
			forward(ev)
			done, err := stream.handle(ev, stopSpinner)
			if err != nil {
				return err
			}
			if done {
				return nil
			}

		case <-ctx.Done():
			stopSpinner()
			return ctx.Err()
		}
	}
}

// runStream tracks the per-message stdout cursor and the
// reconciliation state used by [runNonInteractive] to translate
// streaming SSE events into a final, complete stdout for `harness run`.
// It is split out so the state machine can be exercised in unit tests
// without spinning up the full server/client harness.
//
// runID, when non-empty, is the authoritative correlator for the
// terminal RunComplete event: the stream suppresses live message
// events and only exits on a RunComplete whose RunID matches, so a
// turn that finishes first on the same session (e.g. when our prompt
// was queued behind a busy session) cannot contaminate stdout or
// terminate us prematurely. When empty (older servers, tests that
// don't supply one) the stream falls back to SessionID-only matching
// and live message streaming, which is still correct for the
// single-turn case.
type runStream struct {
	sessionID string
	runID     string
	out       io.Writer
	read      map[string]int
	printed   bool
}

// handle processes one SSE event. Returns done=true when the run
// loop should exit (RunComplete observed); returns an error only
// when the agent run failed (not on context cancel — that path is
// handled by the caller's select). stopSpinner is called on the
// first observable assistant output and on completion; passing nil
// is safe for tests.
func (s *runStream) handle(ev any, stopSpinner func()) (done bool, err error) {
	stop := func() {
		if stopSpinner != nil {
			stopSpinner()
		}
	}
	switch e := ev.(type) {
	case pubsub.Event[proto.Message]:
		msg := e.Payload
		if msg.SessionID != s.sessionID || msg.Role != proto.Assistant || len(msg.Parts) == 0 {
			return false, nil
		}
		if s.runID != "" {
			return false, nil
		}
		stop()

		content := msg.Content().String()
		readBytes := s.read[msg.ID]
		if len(content) < readBytes {
			slog.Error("Non-interactive: message content shorter than read bytes",
				"message_length", len(content), "read_bytes", readBytes)
			return false, fmt.Errorf("message content is shorter than read bytes: %d < %d", len(content), readBytes)
		}

		part := content[readBytes:]
		if readBytes == 0 {
			part = strings.TrimLeft(part, " \t")
		}
		if s.printed || strings.TrimSpace(part) != "" {
			s.printed = true
			fmt.Fprint(s.out, part)
		}
		s.read[msg.ID] = len(content)
		return false, nil

	case pubsub.Event[proto.RunComplete]:
		// RunComplete is the authoritative end-of-run signal. We
		// exit on it instead of guessing from message finish parts,
		// which fire on every tool-call step too and were the
		// source of the regression where `harness run` exited
		// mid-turn on finish.reason == tool_use.
		//
		// Correlation:
		//   - if we minted a RunID for this SendMessage, only the
		//     event whose RunID matches is ours; any other turn
		//     finishing first on the same session (busy-session
		//     queue path) must be ignored.
		//   - if we have no RunID (older server, tests), fall back
		//     to SessionID matching.
		if s.runID != "" {
			if e.Payload.RunID != s.runID {
				return false, nil
			}
		} else if e.Payload.SessionID != s.sessionID {
			return false, nil
		}
		stop()
		if e.Payload.Error != "" && !e.Payload.Cancelled {
			return true, fmt.Errorf("agent run failed: %s", e.Payload.Error)
		}
		// Reconcile stdout against the authoritative final
		// assistant text carried in the event. The pubsub fan-in
		// does not serialize publishes across upstream brokers, so
		// the final message event may not have reached this loop
		// yet; the embedded Text field is the backstop that
		// guarantees the full final text always appears on stdout.
		if e.Payload.MessageID != "" {
			full := e.Payload.Text
			readBytes := s.read[e.Payload.MessageID]
			if readBytes < len(full) {
				tail := full[readBytes:]
				if readBytes == 0 {
					tail = strings.TrimLeft(tail, " \t")
				}
				if s.printed || strings.TrimSpace(tail) != "" {
					s.printed = true
					fmt.Fprint(s.out, tail)
				}
			}
		}
		return true, nil

	case pubsub.Event[proto.AgentEvent]:
		if e.Payload.Error == nil {
			return false, nil
		}
		// Attribute the error to our run before treating it as
		// fatal. Async errors from an unrelated workspace run share
		// this channel, so a foreign failure must not abort us:
		//   - if the event carries a RunID, it is the authoritative
		//     correlator: it must match our run exactly, otherwise it
		//     belongs to a different request and we ignore it.
		//   - if the event carries no RunID (older server), fall back
		//     to SessionID: it must be present and match our session,
		//     otherwise we ignore it.
		if e.Payload.RunID != "" {
			if e.Payload.RunID != s.runID {
				return false, nil
			}
		} else if e.Payload.SessionID == "" || e.Payload.SessionID != s.sessionID {
			return false, nil
		}
		stop()
		return true, fmt.Errorf("agent error: %w", e.Payload.Error)
	}
	return false, nil
}

// waitForAgent polls GetAgentInfo until the agent is ready, with a
// timeout.
func waitForAgent(ctx context.Context, c *client.Client, wsID string) error {
	timeout := time.After(30 * time.Second)
	for {
		info, err := c.GetAgentInfo(ctx, wsID)
		if err == nil && info.IsReady {
			return nil
		}
		select {
		case <-timeout:
			if err != nil {
				return fmt.Errorf("timeout waiting for agent: %w", err)
			}
			return fmt.Errorf("timeout waiting for agent readiness")
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// refuseUnresolvedLarge fails harness run when models.large was set and
// did not resolve. -m / --model wins and skips this check. Interactive
// TUI is not gated here.
func refuseUnresolvedLarge(cliLarge string, cfg *config.Config) error {
	if cliLarge != "" || cfg == nil || !cfg.LargeFallback {
		return nil
	}
	requested := cfg.LargeConfigured
	id := requested.Model
	if requested.Provider != "" && requested.Model != "" {
		id = string(requested.Provider) + "/" + requested.Model
	}
	return fmt.Errorf("models.large %s does not resolve; harness run refusing to start (pass -m provider/model to override)", id)
}

// resolvedLargeLine is the default-verbosity model pin for headless runs.
// Shared implementation lives on config.Config so app.RunNonInteractive can
// use the same printer without importing cmd.
func resolvedLargeLine(cfg *config.Config) string {
	return cfg.ResolvedLargeLine()
}

// overrideModels resolves model strings and updates the workspace
// configuration via the server.
func overrideModels(
	ctx context.Context,
	c *client.Client,
	ws *proto.Workspace,
	largeModel, smallModel string,
) error {
	cfg, err := c.GetConfig(ctx, ws.ID)
	if err != nil {
		return fmt.Errorf("failed to get config: %w", err)
	}

	providers := cfg.Providers.Copy()

	largeMatches, smallMatches, err := app.FindModels(providers, largeModel, smallModel)
	if err != nil {
		return err
	}

	var largeProviderID catalog.InferenceProvider

	if largeModel != "" {
		found, err := app.ValidateModels(largeMatches, largeModel, "large")
		if err != nil {
			return err
		}
		largeProviderID = found.Provider
		slog.Info("Overriding large model", "provider", found.Provider, "model", found.ModelID)
		if err := c.UpdatePreferredModel(ctx, ws.ID, config.ScopeWorkspace, config.SelectedModelTypeLarge, config.SelectedModel{
			Provider: found.Provider,
			Model:    found.ModelID,
		}); err != nil {
			return fmt.Errorf("failed to set large model: %w", err)
		}
	}

	switch {
	case smallModel != "":
		found, err := app.ValidateModels(smallMatches, smallModel, "small")
		if err != nil {
			return err
		}
		slog.Info("Overriding small model", "provider", found.Provider, "model", found.ModelID)
		if err := c.UpdatePreferredModel(ctx, ws.ID, config.ScopeWorkspace, config.SelectedModelTypeSmall, config.SelectedModel{
			Provider: found.Provider,
			Model:    found.ModelID,
		}); err != nil {
			return fmt.Errorf("failed to set small model: %w", err)
		}

	case largeModel != "":
		sm, err := c.GetDefaultSmallModel(ctx, ws.ID, largeProviderID)
		if err != nil {
			slog.Warn("Failed to get default small model", "error", err)
		} else if sm != nil {
			if err := c.UpdatePreferredModel(ctx, ws.ID, config.ScopeWorkspace, config.SelectedModelTypeSmall, *sm); err != nil {
				return fmt.Errorf("failed to set small model: %w", err)
			}
		}
	}

	return c.UpdateAgent(ctx, ws.ID)
}

// restoreModelFromSession reads the last assistant message in the
// session and, if it used a different provider/model than the current
// config, updates the preferred model on the server provided the
// provider/model is still available. This ensures that continuing a
// session uses the same model that produced the last response.
func restoreModelFromSession(ctx context.Context, c *client.Client, ws *proto.Workspace, sessionID string) error {
	msgs, err := c.ListMessages(ctx, ws.ID, sessionID)
	if err != nil {
		return fmt.Errorf("failed to list messages: %w", err)
	}

	var lastAssistant *proto.Message
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == proto.Assistant && !msgs[i].IsSummaryMessage {
			lastAssistant = &msgs[i]
			break
		}
	}
	if lastAssistant == nil || lastAssistant.Provider == "" || lastAssistant.Model == "" {
		return nil
	}

	cfg := ws.Config
	currentLarge := cfg.Models[config.SelectedModelTypeLarge]
	if currentLarge.Provider == lastAssistant.Provider && currentLarge.Model == lastAssistant.Model {
		return nil
	}

	if !cfg.IsModelAvailable(lastAssistant.Provider, lastAssistant.Model) {
		slog.Debug("Skipping model restoration: provider/model not available",
			"provider", lastAssistant.Provider,
			"model", lastAssistant.Model)
		return nil
	}

	selectedModel := config.SelectedModel{
		Provider: lastAssistant.Provider,
		Model:    lastAssistant.Model,
	}
	if err := c.UpdatePreferredModel(ctx, ws.ID, config.ScopeWorkspace, config.SelectedModelTypeLarge, selectedModel); err != nil {
		return fmt.Errorf("failed to set large model: %w", err)
	}

	if _, ok := cfg.Models[config.SelectedModelTypeSmall]; !ok {
		sm, err := c.GetDefaultSmallModel(ctx, ws.ID, lastAssistant.Provider)
		if err != nil {
			slog.Warn("Failed to get default small model", "error", err)
		} else if sm != nil {
			if err := c.UpdatePreferredModel(ctx, ws.ID, config.ScopeWorkspace, config.SelectedModelTypeSmall, *sm); err != nil {
				slog.Warn("Failed to set small model during session restore", "error", err)
			}
		}
	}

	return c.UpdateAgent(ctx, ws.ID)
}

// overrideReasoningEffort validates the requested reasoning effort against
// the large model in effect for this run (which may have been overridden by
// --model or restored from a continued session) and applies it on the
// server.
func overrideReasoningEffort(ctx context.Context, c *client.Client, wsID, reasoningEffort string) error {
	cfg, err := c.GetConfig(ctx, wsID)
	if err != nil {
		return fmt.Errorf("failed to get config: %w", err)
	}

	selected, ok := cfg.Models[config.SelectedModelTypeLarge]
	if !ok {
		return fmt.Errorf("no large model selected; set one with the --model flag or 'model large'")
	}
	if err := cfg.ValidateReasoningEffort(selected.Provider, selected.Model, reasoningEffort); err != nil {
		return err
	}
	selected.ReasoningEffort = reasoningEffort
	slog.Info("Overriding reasoning effort for non-interactive run",
		"provider", selected.Provider,
		"model", selected.Model,
		"reasoning_effort", reasoningEffort)
	if err := c.UpdatePreferredModel(ctx, wsID, config.ScopeWorkspace, config.SelectedModelTypeLarge, selected); err != nil {
		return fmt.Errorf("failed to set reasoning effort: %w", err)
	}
	return c.UpdateAgent(ctx, wsID)
}

// resolveSession returns the session to use for a non-interactive run.
// If continueSessionID is set it fetches that session; if useLast is set it
// returns the most recently updated top-level session; otherwise it creates a
// new one.
func resolveSession(ctx context.Context, c *client.Client, wsID, continueSessionID string, useLast bool) (*proto.Session, error) {
	switch {
	case continueSessionID != "":
		sess, err := c.GetSession(ctx, wsID, continueSessionID)
		if err != nil {
			return nil, fmt.Errorf("session not found: %s", continueSessionID)
		}
		if sess.ParentSessionID != "" {
			return nil, fmt.Errorf("cannot continue a child session: %s", continueSessionID)
		}
		return sess, nil

	case useLast:
		sessions, err := c.ListSessions(ctx, wsID)
		if err != nil {
			return nil, fmt.Errorf("no sessions found to continue")
		}
		// Only top-level sessions qualify, the same rule the explicit-ID
		// branch enforces; seeding from sessions[0] let a child win.
		var last *proto.Session
		for i := range sessions {
			s := &sessions[i]
			if s.ParentSessionID == "" && (last == nil || s.UpdatedAt > last.UpdatedAt) {
				last = s
			}
		}
		if last == nil {
			return nil, fmt.Errorf("no sessions found to continue")
		}
		return last, nil

	default:
		return c.CreateSession(ctx, wsID, "non-interactive")
	}
}

// resolveSessionByID resolves a session ID that may be a full UUID or a hash
// prefix returned by harness session list.
func resolveSessionByID(ctx context.Context, c *client.Client, wsID, id string) (*proto.Session, error) {
	get := func(ctx context.Context, id string) (proto.Session, error) {
		s, err := c.GetSession(ctx, wsID, id)
		if err != nil {
			return proto.Session{}, err
		}
		return *s, nil
	}
	list := func(ctx context.Context) ([]proto.Session, error) { return c.ListSessions(ctx, wsID) }
	s, err := resolveSessionPrefix(ctx, id, get, list, func(s proto.Session) string { return s.ID }, nil)
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// runSpinner returns the progress spinner of a non-interactive run, in
// the configured theme, falling back to the one the large model's provider
// maps to. Both the in-process and the client/server run use it.
func runSpinner(cfg *config.Config) func(context.Context, context.CancelFunc) app.Spinner {
	return func(ctx context.Context, cancel context.CancelFunc) app.Spinner {
		t := common.ThemeStylesForConfig(cfg, cfg.Models[config.SelectedModelTypeLarge].Provider)
		s := newSpinner(ctx, cancel, anim.Settings{
			Size:        10,
			Label:       "Generating",
			GradColorA:  t.WorkingGradFromColor,
			GradColorB:  t.WorkingGradToColor,
			CycleColors: true,
		})
		s.Start()
		return s
	}
}
