package workspace

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/stubbedev/harness/internal/agent"
	mcptools "github.com/stubbedev/harness/internal/agent/tools/mcp"
	"github.com/stubbedev/harness/internal/app"
	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/checkpoints"
	"github.com/stubbedev/harness/internal/commands"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/extensions"
	"github.com/stubbedev/harness/internal/history"
	"github.com/stubbedev/harness/internal/lsp"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/oauth"
	"github.com/stubbedev/harness/internal/proto"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/shell"
	"github.com/stubbedev/harness/internal/skills"
	"github.com/stubbedev/harness/internal/subagents"
)

// AppWorkspace implements the Workspace interface by delegating
// directly to an in-process [app.App] instance. This is the default
// mode when the client/server architecture is not enabled.
//
// The server wraps each hosted workspace in one too, so every operation
// has one implementation whether a frontend reaches it in-process or
// over RPC.
type AppWorkspace struct {
	app   *app.App
	store *config.ConfigStore
	// env is appended to the process environment for shell commands.
	// A server sets it to the environment the client registered with.
	env []string
}

// AppWorkspaceOption configures an [AppWorkspace].
type AppWorkspaceOption func(*AppWorkspace)

// WithEnv adds env to the environment shell commands run with.
func WithEnv(env []string) AppWorkspaceOption {
	return func(w *AppWorkspace) { w.env = env }
}

// NewAppWorkspace creates a new AppWorkspace wrapping the given app
// and config store.
func NewAppWorkspace(a *app.App, store *config.ConfigStore, opts ...AppWorkspaceOption) *AppWorkspace {
	w := &AppWorkspace{
		app:   a,
		store: store,
	}
	for _, opt := range opts {
		opt(w)
	}
	return w
}

// -- Sessions --

func (w *AppWorkspace) CreateSession(ctx context.Context, title string) (session.Session, error) {
	return w.app.Sessions.Create(ctx, title)
}

func (w *AppWorkspace) GetSession(ctx context.Context, sessionID string) (session.Session, error) {
	return w.app.Sessions.Get(ctx, sessionID)
}

func (w *AppWorkspace) ListSessions(ctx context.Context) ([]session.Session, error) {
	return w.app.Sessions.List(ctx)
}

func (w *AppWorkspace) RenameSession(ctx context.Context, sessionID, title string) error {
	return w.app.Sessions.Rename(ctx, sessionID, title)
}

// DeleteSession deletes a session and every session below it. It refuses
// with ErrSessionBusy while an agent runs in any of them, since the run
// would keep calling the provider and then fail writing to rows that no
// longer exist.
func (w *AppWorkspace) DeleteSession(ctx context.Context, sessionID string) error {
	ids, err := w.app.Sessions.Tree(ctx, sessionID)
	if err != nil {
		return err
	}
	for _, id := range ids {
		busy, err := w.AgentIsSessionBusy(ctx, id)
		if err != nil {
			return err
		}
		if busy {
			return fmt.Errorf("cannot delete session %s while session %s runs: %w", sessionID, id, ErrSessionBusy)
		}
	}
	if err := w.app.Sessions.Delete(ctx, sessionID); err != nil {
		return err
	}
	w.app.Checkpoints.DeleteSession(sessionID)
	return nil
}

// SetCurrentSession reports the active session to herdr so the pane
// can persist a resumable reference. Multi-client presence tracking
// is irrelevant in single-client local mode, but herdr still needs
// to know which session is live to support agent resume.
func (w *AppWorkspace) SetCurrentSession(ctx context.Context, sessionID string) error {
	w.app.ReportCurrentSession(sessionID)
	return nil
}

// -- Messages --

func (w *AppWorkspace) ListMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	// Drain any debounced updates so the caller observes the latest
	// in-memory state. message.Service buffers streaming deltas and a
	// cold List would otherwise miss them at session-switch time.
	if err := w.app.Messages.FlushAll(ctx); err != nil {
		return nil, err
	}
	return w.app.Messages.List(ctx, sessionID)
}

func (w *AppWorkspace) ListUserMessages(ctx context.Context, sessionID string) ([]message.Message, error) {
	return w.app.Messages.ListUserMessages(ctx, sessionID)
}

// promptHistoryLimit is how many prompt-history entries the editor's
// history navigation is given.
const promptHistoryLimit = 1000

func (w *AppWorkspace) PromptHistory(ctx context.Context, sessionID string) ([]message.PromptHistoryEntry, error) {
	return w.app.Messages.PromptHistory(ctx, sessionID, promptHistoryLimit)
}

// -- Agent --

func (w *AppWorkspace) AgentRun(ctx context.Context, sessionID, prompt string, attachments ...message.Attachment) error {
	if w.app.AgentCoordinator == nil {
		return ErrAgentNotInitialized
	}
	if err := message.ValidateAttachments(attachments); err != nil {
		return err
	}
	_, err := w.app.AgentCoordinator.Run(ctx, sessionID, prompt, attachments...)
	return err
}

func (w *AppWorkspace) AgentRunShellCommand(ctx context.Context, sessionID, command string, termWidth int, onProgress func(string), isFirstMessage bool) (proto.ShellCommandResponse, error) {
	var persist shell.PersistFunc
	if sessionID != "" {
		persist = func(cmd, output string, exitCode int) error {
			return shell.PersistOutput(ctx, w.app.Messages, sessionID, cmd, output, exitCode)
		}
	}

	opts := shell.RunOptions{
		Command:   command,
		Cwd:       w.store.WorkingDir(),
		TermWidth: termWidth,
	}
	if len(w.env) > 0 {
		opts.Env = append(os.Environ(), w.env...)
	}

	var result shell.CaptureResult
	var err error

	if onProgress != nil {
		result, err = shell.RunAndCaptureStream(ctx, opts, onProgress)
	} else {
		result, err = shell.RunAndPersist(ctx, opts, persist)
	}

	if err != nil && onProgress == nil {
		return proto.ShellCommandResponse{}, err
	}

	// Persist if we used the streaming path (persist wasn't called by RunAndPersist).
	if onProgress != nil && persist != nil {
		if persistErr := persist(command, result.Output, result.ExitCode); persistErr != nil {
			slog.Error("Failed to persist shell command output", "error", persistErr, "command", command)
		}
	}

	// Generate a title from the shell command if it was the first message.
	if isFirstMessage && w.app.AgentCoordinator != nil {
		titleCtx := context.WithoutCancel(ctx)
		w.app.AgentCoordinator.GenerateTitle(titleCtx, sessionID, "$ "+command)
	}

	return proto.ShellCommandResponse{
		Output:   result.Output,
		ExitCode: result.ExitCode,
	}, nil
}

func (w *AppWorkspace) AgentCancel(sessionID string) error {
	if w.app.AgentCoordinator != nil {
		w.app.AgentCoordinator.Cancel(sessionID)
	}
	return nil
}

func (w *AppWorkspace) AgentIsBusy(context.Context) (bool, error) {
	if w.app.AgentCoordinator == nil {
		return false, nil
	}
	return w.app.AgentCoordinator.IsBusy(), nil
}

func (w *AppWorkspace) AgentIsSessionBusy(_ context.Context, sessionID string) (bool, error) {
	if w.app.AgentCoordinator == nil {
		return false, nil
	}
	return w.app.AgentCoordinator.IsSessionBusy(sessionID), nil
}

func (w *AppWorkspace) AgentModel(context.Context) (AgentModel, error) {
	if w.app.AgentCoordinator == nil {
		return AgentModel{}, nil
	}
	m := w.app.AgentCoordinator.Model()
	return AgentModel{
		CatalogCfg: m.CatalogCfg,
		ModelCfg:   m.ModelCfg,
	}, nil
}

func (w *AppWorkspace) AgentIsReady(context.Context) bool {
	return w.app.AgentCoordinator != nil
}

func (w *AppWorkspace) AgentReadyErr(context.Context) error {
	if w.app.AgentCoordinator == nil {
		return ErrAgentNotInitialized
	}
	return nil
}

func (w *AppWorkspace) AgentQueuedPrompts(sessionID string) (int, error) {
	if w.app.AgentCoordinator == nil {
		return 0, nil
	}
	return w.app.AgentCoordinator.QueuedPrompts(sessionID), nil
}

func (w *AppWorkspace) AgentQueuedPromptsList(_ context.Context, sessionID string) ([]string, error) {
	if w.app.AgentCoordinator == nil {
		return nil, nil
	}
	return w.app.AgentCoordinator.QueuedPromptsList(sessionID), nil
}

func (w *AppWorkspace) AgentClearQueue(sessionID string) error {
	if w.app.AgentCoordinator != nil {
		w.app.AgentCoordinator.ClearQueue(sessionID)
	}
	return nil
}

func (w *AppWorkspace) AgentSummarize(ctx context.Context, sessionID, instructions string) error {
	if w.app.AgentCoordinator == nil {
		return ErrAgentNotInitialized
	}
	return w.app.AgentCoordinator.Summarize(ctx, sessionID, instructions)
}

func (w *AppWorkspace) UpdateAgentModel(ctx context.Context) error {
	return w.app.UpdateAgentModel(ctx)
}

func (w *AppWorkspace) InitCoderAgent(ctx context.Context) error {
	return w.app.InitCoderAgent(ctx)
}

func (w *AppWorkspace) InitCoderAgentNonInteractive(ctx context.Context) error {
	return w.app.InitCoderAgentNonInteractive(ctx)
}

func (w *AppWorkspace) GetDefaultSmallModel(providerID catalog.InferenceProvider) (config.SelectedModel, error) {
	return w.app.GetDefaultSmallModel(providerID), nil
}

// -- Questions --

func (w *AppWorkspace) QuestionAnswer(_ context.Context, responses []question.Answer) bool {
	return w.app.Questions.Answer(responses)
}

func (w *AppWorkspace) QuestionCancel(context.Context) bool {
	return w.app.Questions.Cancel()
}

// -- FileTracker --

func (w *AppWorkspace) FileTrackerRecordRead(ctx context.Context, sessionID, path string) error {
	w.app.FileTracker.RecordRead(ctx, sessionID, path)
	return nil
}

func (w *AppWorkspace) FileTrackerLastReadTime(ctx context.Context, sessionID, path string) (time.Time, error) {
	return w.app.FileTracker.LastReadTime(ctx, sessionID, path), nil
}

func (w *AppWorkspace) FileTrackerListReadFiles(ctx context.Context, sessionID string) ([]string, error) {
	return w.app.FileTracker.ListReadFiles(ctx, sessionID)
}

// -- History --

func (w *AppWorkspace) ListSessionHistory(ctx context.Context, sessionID string) ([]history.File, error) {
	return w.app.ListSessionHistory(ctx, sessionID)
}

// -- LSP --

func (w *AppWorkspace) LSPStart(ctx context.Context, path string) error {
	w.app.LSPManager.Start(ctx, path)
	return nil
}

func (w *AppWorkspace) LSPStopAll(ctx context.Context) error {
	w.app.LSPManager.StopAll(ctx)
	return nil
}

func (w *AppWorkspace) LSPGetStates() (map[string]lsp.ClientInfo, error) {
	return app.LSPStatesWithSessionDisabled(w.app.LSPManager), nil
}

func (w *AppWorkspace) LSPGetDiagnosticCounts(name string) (lsp.DiagnosticCounts, error) {
	state, ok := app.GetLSPState(name)
	if !ok || state.Client == nil {
		return lsp.DiagnosticCounts{}, nil
	}
	return state.Client.GetDiagnosticCounts(), nil
}

// LSPFileDiagnostics folds every running server's diagnostics into per-file
// severity counts. Servers publish whole files at a time, so a file missing
// from the map genuinely has no diagnostics.
func (w *AppWorkspace) LSPFileDiagnostics() (map[string]lsp.DiagnosticCounts, error) {
	counts := make(map[string]lsp.DiagnosticCounts)
	for _, client := range w.app.LSPManager.Clients().Seq2() {
		foldFileDiagnostics(counts, client.GetDiagnostics())
	}
	return counts, nil
}

func (w *AppWorkspace) LSPRestartSingle(_ context.Context, name string) error {
	return w.app.LSPManager.RestartSingle(name)
}

func (w *AppWorkspace) LSPSetSessionDisabled(ctx context.Context, name string, disabled bool) error {
	w.app.LSPManager.SetSessionDisabled(ctx, name, disabled)
	return nil
}

// -- Config (read-only) --

func (w *AppWorkspace) Config() *config.Config {
	return w.store.Config()
}

func (w *AppWorkspace) WorkingDir() string {
	return w.store.WorkingDir()
}

func (w *AppWorkspace) Resolver() config.VariableResolver {
	return w.store.Resolver()
}

// -- Config mutations --

func (w *AppWorkspace) UpdatePreferredModel(scope config.Scope, modelType config.SelectedModelType, model config.SelectedModel) error {
	return w.store.UpdatePreferredModel(scope, modelType, model)
}

func (w *AppWorkspace) SetCompactMode(scope config.Scope, enabled bool) error {
	return w.store.SetCompactMode(scope, enabled)
}

func (w *AppWorkspace) SetProviderAPIKey(scope config.Scope, providerID catalog.InferenceProvider, apiKey any) error {
	if err := w.store.SetProviderAPIKey(scope, providerID, apiKey); err != nil {
		return err
	}
	w.store.SignalAuthComplete(providerID)
	return nil
}

func (w *AppWorkspace) SetConfigField(scope config.Scope, key string, value any) error {
	return w.store.SetConfigField(scope, key, value)
}

func (w *AppWorkspace) RemoveConfigField(scope config.Scope, key string) error {
	return w.store.RemoveConfigField(scope, key)
}

func (w *AppWorkspace) ProviderSettings(providerID catalog.InferenceProvider) (config.ProviderConfig, bool, error) {
	return w.store.ProviderSettings(providerID)
}

func (w *AppWorkspace) UpdateProvider(ctx context.Context, scope config.Scope, providerID catalog.InferenceProvider, update config.ProviderUpdate) error {
	if err := w.store.UpdateProvider(ctx, scope, providerID, update); err != nil {
		return err
	}
	w.store.SignalAuthComplete(providerID)
	return nil
}

func (w *AppWorkspace) RemoveProvider(ctx context.Context, scope config.Scope, providerID catalog.InferenceProvider) error {
	return w.store.RemoveProvider(ctx, scope, providerID)
}

func (w *AppWorkspace) ImportCopilot() (*oauth.Token, bool) {
	return w.store.ImportCopilot()
}

func (w *AppWorkspace) RefreshOAuthToken(ctx context.Context, scope config.Scope, providerID catalog.InferenceProvider) error {
	return w.store.RefreshOAuthToken(ctx, scope, providerID)
}

// -- Project lifecycle --

func (w *AppWorkspace) InitializePrompt() (string, error) {
	return agent.InitializePrompt(w.store)
}

func (w *AppWorkspace) ListSkills(_ context.Context) ([]skills.CatalogEntry, error) {
	mgr := w.app.Skills
	return skills.Catalog(mgr.ActiveSkills(), mgr.ResolvedPaths(), mgr.WorkingDir()), nil
}

func (w *AppWorkspace) ReadSkill(_ context.Context, skillID string) ([]byte, skills.SkillReadResult, error) {
	mgr := w.app.Skills
	return skills.ReadContent(mgr.ActiveSkills(), mgr.ResolvedPaths(), mgr.WorkingDir(), skillID)
}

// ActiveSubagents returns the workspace's post-filter list of active subagents
// projected to the frontend-facing SubagentInfo shape. Returns nil when the
// workspace has no Subagents manager configured.
func (w *AppWorkspace) ActiveSubagents() []SubagentInfo {
	mgr := w.app.Subagents
	if mgr == nil {
		return nil
	}
	active := mgr.ActiveSubagents()
	result := make([]SubagentInfo, len(active))
	for i, sa := range active {
		result[i] = SubagentInfo{Name: sa.Name, Description: sa.Description}
	}
	return result
}

// runningSubagentsEnrichTimeout bounds the token-count lookup in
// RunningSubagents. It is generous for a local query and only exists so a
// wedged database cannot park a refresh goroutine forever.
const runningSubagentsEnrichTimeout = 5 * time.Second

// RunningSubagents returns info about the subagent sessions of
// parentSessionID that are running, or that stopped without finishing and
// can be continued, enriched with token counts from the session service
// where available. A stopped run reports the status it stopped in, so a
// frontend that missed its terminal event still keeps it resumable. Returns
// nil when SubagentRuntime is nil.
func (w *AppWorkspace) RunningSubagents(parentSessionID string) []RunningSubagentInfo {
	if w.app.SubagentRuntime == nil {
		return nil
	}
	// A process that starts after sub-agents died has no record of them;
	// the session's transcript does. Registering the interrupted ones first
	// is what puts their rows (and their handles) back.
	var stopped []agent.ResumableRun
	if w.app.AgentCoordinator != nil {
		ctx, cancel := context.WithTimeout(context.Background(), runningSubagentsEnrichTimeout)
		stopped = w.app.AgentCoordinator.RecoverSubagents(ctx, parentSessionID)
		cancel()
	}
	entries := w.app.SubagentRuntime.List(parentSessionID)
	if len(entries) == 0 && len(stopped) == 0 {
		return nil
	}

	// Enrich token counts with one query for every child of the parent
	// rather than a Get per running entry: this runs on every
	// RuntimeEvent-driven refresh (register, status change, finish), so the
	// N round trips per event added up. A lookup failure leaves the counts
	// at zero, matching the previous per-entry behavior.
	//
	// The deadline is the only bound available here: RunningSubagents takes no
	// context (it is called from tea.Cmd closures that have none to give), and
	// token counts are decoration — a slow or wedged query must degrade to
	// zero counts rather than pin the refresh goroutine indefinitely.
	children := make(map[string]session.Session)
	if w.app.Sessions != nil {
		ctx, cancel := context.WithTimeout(context.Background(), runningSubagentsEnrichTimeout)
		list, err := w.app.Sessions.ListChildSessions(ctx, parentSessionID)
		cancel()
		if err == nil {
			for _, child := range list {
				children[child.ID] = child
			}
		}
	}

	result := make([]RunningSubagentInfo, 0, len(entries)+len(stopped))
	listed := make(map[string]bool, len(entries))
	for _, e := range entries {
		listed[e.ChildSessionID] = true
		result = append(result, withTokens(RunningSubagentInfo{
			ChildSessionID:  e.ChildSessionID,
			ParentSessionID: e.ParentSessionID,
			Name:            e.Name,
			Color:           e.Color,
			Model:           e.Model,
			Status:          e.Status,
			StartedAt:       e.StartedAt,
		}, children))
	}
	// A stopped run has no runtime entry to say when it began; its child
	// session was created as it was dispatched.
	for _, run := range stopped {
		if listed[run.ChildSessionID] {
			continue
		}
		info := RunningSubagentInfo{
			ChildSessionID:  run.ChildSessionID,
			ParentSessionID: parentSessionID,
			Name:            run.Name,
			Color:           run.Color,
			Model:           run.Model,
			Status:          run.Status,
		}
		if child, ok := children[run.ChildSessionID]; ok {
			info.StartedAt = time.Unix(child.CreatedAt, 0)
		}
		result = append(result, withTokens(info, children))
	}
	return result
}

// withTokens adds the token counts of info's child session, when known.
func withTokens(info RunningSubagentInfo, children map[string]session.Session) RunningSubagentInfo {
	if child, ok := children[info.ChildSessionID]; ok {
		info.PromptTokens = child.PromptTokens
		info.CompletionTokens = child.CompletionTokens
	}
	return info
}

// RunningJobs returns the background shell jobs the session started, oldest
// first. Returns nil when AgentCoordinator is nil.
func (w *AppWorkspace) RunningJobs(parentSessionID string) []RunningJobInfo {
	if w.app.AgentCoordinator == nil {
		return nil
	}
	jobs := w.app.AgentCoordinator.RunningJobs(parentSessionID)
	result := make([]RunningJobInfo, len(jobs))
	for i, job := range jobs {
		result[i] = RunningJobInfo{
			ID:        job.ID,
			Command:   job.Command,
			State:     job.State,
			StartedAt: job.StartedAt,
			Elapsed:   job.Elapsed,
		}
	}
	return result
}

// CancelSubagent cancels the subagent session with the given childSessionID.
// It is a no-op when AgentCoordinator is nil.
func (w *AppWorkspace) CancelSubagent(childSessionID string) {
	if w.app.AgentCoordinator == nil {
		return
	}
	w.app.AgentCoordinator.Cancel(childSessionID)
}

// SteerAgent delivers a user message to a running sub-agent's own session.
// It errors when AgentCoordinator is nil or the child is not running.
func (w *AppWorkspace) SteerAgent(ctx context.Context, childSessionID, text string) error {
	if w.app.AgentCoordinator == nil {
		return fmt.Errorf("agent is not initialized")
	}
	return w.app.AgentCoordinator.SteerSubagent(ctx, childSessionID, text)
}

// ResumeAgent continues an interrupted sub-agent in its own session.
func (w *AppWorkspace) ResumeAgent(ctx context.Context, childSessionID string) error {
	if w.app.AgentCoordinator == nil {
		return fmt.Errorf("agent is not initialized")
	}
	return w.app.AgentCoordinator.ResumeSubagent(ctx, childSessionID, "you asked to continue it")
}

// AllSubagents returns all discovered subagent definitions projected to the
// frontend-facing SubagentDefInfo shape. Definitions that failed to parse or validate
// are included with Error set, so the Library can surface the diagnostic
// instead of silently dropping the file. Returns nil when the Subagents
// manager is nil.
//
// The result is sorted by name then file path. Broken definitions are merged
// in from the discovery states rather than appended, so a file that fails to
// validate lands next to the valid definition whose name it claims instead of
// in a separate block at the end of the Library.
func (w *AppWorkspace) AllSubagents() []SubagentDefInfo {
	mgr := w.app.Subagents
	if mgr == nil {
		return nil
	}
	all := mgr.AllSubagents()
	cfg := w.store.Config()
	var disabledSubagents []string
	if cfg.Options != nil {
		disabledSubagents = cfg.Options.DisabledSubagents
	}
	disabledSet := make(map[string]bool, len(disabledSubagents))
	for _, name := range disabledSubagents {
		disabledSet[name] = true
	}

	result := make([]SubagentDefInfo, 0, len(all))
	for _, s := range all {
		result = append(result, SubagentDefInfo{
			Name:        s.Name,
			Description: s.Description,
			Color:       s.ResolvedColor(),
			FilePath:    s.FilePath,
			Disabled:    disabledSet[s.Name],
			// Deletion is gated by the same trust rule DeleteUserSubagent
			// enforces, so the dialog only offers to delete what the
			// workspace will actually remove.
			Deletable: subagents.InGlobalDir(s.FilePath),
		})
	}
	for _, st := range mgr.States() {
		if st.State != subagents.StateError {
			continue
		}
		name := st.Name
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(st.Path), filepath.Ext(st.Path))
		}
		errMsg := ""
		if st.Err != nil {
			errMsg = st.Err.Error()
		}
		result = append(result, SubagentDefInfo{
			Name:     name,
			Color:    subagents.AutoColor(name),
			FilePath: st.Path,
			Error:    errMsg,
		})
	}
	// Name first so a broken file sorts beside the valid definition it
	// shadows or duplicates; path breaks the tie, since several files may
	// legitimately claim one name (only one of them wins discovery).
	slices.SortStableFunc(result, func(a, b SubagentDefInfo) int {
		if c := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); c != 0 {
			return c
		}
		return strings.Compare(strings.ToLower(a.FilePath), strings.ToLower(b.FilePath))
	})
	return result
}

// DeleteUserSubagent removes a user-scoped subagent by name. It returns an
// error if the subagent is not found or its file is not inside one of the
// global (user-scope) subagents directories. On success it deletes the file
// from disk and reloads the Subagents manager.
func (w *AppWorkspace) DeleteUserSubagent(name string) error {
	var target *SubagentDefInfo
	for _, info := range w.AllSubagents() {
		// Broken (unparseable/invalid) entries are informational only.
		if info.Error != "" {
			continue
		}
		if info.Name == name {
			cp := info
			target = &cp
			break
		}
	}
	if target == nil {
		return fmt.Errorf("subagent %q not found", name)
	}
	// Deletion is restricted to global (user-scope) dirs — scope labeling is
	// display-oriented, and a monorepo-root or custom-path file must never be
	// deletable as if it were the user's own.
	if !subagents.InGlobalDir(target.FilePath) {
		return fmt.Errorf("subagent %q is not in a user subagents directory and cannot be deleted", name)
	}
	if err := os.Remove(target.FilePath); err != nil {
		return err
	}
	w.reloadSubagents()
	return nil
}

// SetSubagentDisabled enables or disables a subagent by name, persisting the
// change to options.disabled_subagents at project scope and reloading
// discovery. A disabled subagent is filtered out of the active set, which is
// what the dispatcher enum, dispatch lookup, @-mention completions, and the
// @-rewrite all derive from — so it can be neither auto-selected by the main
// agent nor invoked manually.
func (w *AppWorkspace) SetSubagentDisabled(name string, disabled bool) error {
	// Read from the same scope this writes to. w.store.Config() is the merged
	// view, so using it here would copy entries the user disabled globally into
	// the workspace file, pinning them at workspace scope forever.
	current := w.store.StringSliceConfigField(config.ScopeWorkspace, "options.disabled_subagents")
	next := addOrRemove(current, name, disabled)
	if err := w.store.SetConfigField(config.ScopeWorkspace, "options.disabled_subagents", next); err != nil {
		return err
	}
	w.reloadSubagents()
	return nil
}

// reloadSubagents re-runs discovery from the current config and swaps the
// Manager's snapshot, publishing a discovery event. The shared
// DiscoveryConfigFromStore adapter keeps reload inputs (paths, resolver,
// model and skill validation) identical to startup discovery in cmd/root.go
// and backend.go.
func (w *AppWorkspace) reloadSubagents() {
	all, active, states := subagents.DiscoverFromConfig(
		subagents.DiscoveryConfigFromStore(w.store, w.app.Skills),
	)
	w.app.Subagents.Reload(all, active, states)
}

// addOrRemove returns list with name added (when add) or all occurrences
// removed (when !add). The result is a fresh slice; order is otherwise stable.
func addOrRemove(list []string, name string, add bool) []string {
	next := make([]string, 0, len(list)+1)
	for _, n := range list {
		if n != name {
			next = append(next, n)
		}
	}
	if add {
		next = append(next, name)
	}
	return next
}

// -- MCP operations --

func (w *AppWorkspace) MCPGetStates() (map[string]mcptools.ClientInfo, error) {
	return mcptools.GetStates(), nil
}

func (w *AppWorkspace) MCPRefreshPrompts(ctx context.Context, name string) error {
	mcptools.RefreshPrompts(ctx, name)
	return nil
}

func (w *AppWorkspace) MCPRefreshResources(ctx context.Context, name string) error {
	mcptools.RefreshResources(ctx, name)
	return nil
}

func (w *AppWorkspace) RefreshMCPTools(ctx context.Context, name string) error {
	mcptools.RefreshTools(ctx, w.store, name)
	return nil
}

func (w *AppWorkspace) ReadMCPResource(ctx context.Context, name, uri string) ([]MCPResourceContents, error) {
	contents, err := mcptools.ReadResource(ctx, w.store, name, uri)
	if err != nil {
		return nil, err
	}
	result := make([]MCPResourceContents, len(contents))
	for i, c := range contents {
		result[i] = MCPResourceContents{
			URI:      c.URI,
			MIMEType: c.MIMEType,
			Text:     c.Text,
			Blob:     c.Blob,
		}
	}
	return result, nil
}

func (w *AppWorkspace) ListMCPPrompts(context.Context) ([]commands.MCPPrompt, error) {
	return commands.LoadMCPPrompts(), nil
}

func (w *AppWorkspace) GetMCPPrompt(clientID, promptID string, args map[string]string) (string, error) {
	return commands.GetMCPPrompt(w.store, clientID, promptID, args)
}

func (w *AppWorkspace) MCPAuthenticate(ctx context.Context, name string) error {
	return mcptools.AuthenticateMCP(ctx, w.store, name)
}

func (w *AppWorkspace) MCPPendingAuth(context.Context) []mcptools.PendingAuthServer {
	return mcptools.PendingAuthMCPs(w.store)
}

func (w *AppWorkspace) MCPAuthURL(_ context.Context, name string) (string, error) {
	return mcptools.MCPAuthURL(name), nil
}

func (w *AppWorkspace) MCPReconnect(ctx context.Context, name string) error {
	return mcptools.ReconnectSingle(ctx, w.store, name)
}

func (w *AppWorkspace) MCPDisableForSession(_ context.Context, name string) error {
	return mcptools.DisableSingleForSession(w.store, name)
}

// -- Lifecycle --

func (w *AppWorkspace) Subscribe(program *tea.Program) {
	w.app.Subscribe(program)
}

func (w *AppWorkspace) Shutdown() {
	w.app.Shutdown()
}

// App returns the underlying app.App instance.
func (w *AppWorkspace) App() *app.App {
	return w.app
}

// Store returns the underlying config store.
func (w *AppWorkspace) Store() *config.ConfigStore {
	return w.store
}

// Compile-time check that AppWorkspace implements Workspace.
var _ Workspace = (*AppWorkspace)(nil)

// -- Checkpoints --

func (w *AppWorkspace) ListCheckpoints(ctx context.Context, sessionID string) ([]checkpoints.Checkpoint, error) {
	return w.app.Checkpoints.List(ctx, sessionID)
}

func (w *AppWorkspace) Rewind(ctx context.Context, sessionID, messageID string, mode checkpoints.Mode) error {
	// Rewinding mid-run would race the tools still writing to the tree.
	busy, err := w.AgentIsSessionBusy(ctx, sessionID)
	if err != nil {
		return err
	}
	if busy {
		return fmt.Errorf("cannot rewind: %w", ErrSessionBusy)
	}
	return w.app.Checkpoints.Rewind(ctx, sessionID, messageID, mode)
}

// ListExtensionCommands returns the slash commands the workspace's Lua
// extensions registered.
func (w *AppWorkspace) ListExtensionCommands(_ context.Context) ([]extensions.Command, error) {
	return w.app.Extensions.Commands(), nil
}

// RunExtensionCommand expands an extension command into the prompt it
// stands for.
func (w *AppWorkspace) RunExtensionCommand(ctx context.Context, commandID string, args map[string]string) (string, error) {
	return w.app.Extensions.RunCommand(ctx, commandID, args)
}

func (w *AppWorkspace) AgentSetGoal(ctx context.Context, sessionID, condition string) error {
	if strings.TrimSpace(condition) == "" {
		return w.app.Sessions.SetGoal(ctx, sessionID, nil)
	}
	goal, err := session.NewGoal(condition, time.Now())
	if err != nil {
		return err
	}
	return w.app.Sessions.SetGoal(ctx, sessionID, goal)
}
