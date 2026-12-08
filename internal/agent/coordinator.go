package agent

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"charm.land/fantasy"
	"github.com/stubbedev/harness/internal/agent/notify"
	"github.com/stubbedev/harness/internal/agent/prompt"
	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/agent/tools/mcp"
	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/checkpoints"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/crash"
	"github.com/stubbedev/harness/internal/csync"
	"github.com/stubbedev/harness/internal/discover"
	"github.com/stubbedev/harness/internal/extensions"
	"github.com/stubbedev/harness/internal/filetracker"
	"github.com/stubbedev/harness/internal/history"
	"github.com/stubbedev/harness/internal/hooks"
	"github.com/stubbedev/harness/internal/log"
	"github.com/stubbedev/harness/internal/lsp"
	"github.com/stubbedev/harness/internal/memory"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/oauth"
	"github.com/stubbedev/harness/internal/oauth/copilot"
	"github.com/stubbedev/harness/internal/presence"
	"github.com/stubbedev/harness/internal/pubsub"
	"github.com/stubbedev/harness/internal/question"
	"github.com/stubbedev/harness/internal/session"
	"github.com/stubbedev/harness/internal/skills"
	"github.com/stubbedev/harness/internal/subagents"
	"github.com/stubbedev/harness/internal/toolname"
	"golang.org/x/sync/errgroup"

	"charm.land/fantasy/providers/anthropic"
	"charm.land/fantasy/providers/azure"
	"charm.land/fantasy/providers/bedrock"
	"charm.land/fantasy/providers/google"
	"charm.land/fantasy/providers/openai"
	"charm.land/fantasy/providers/openaicompat"
	"charm.land/fantasy/providers/openrouter"
	"charm.land/fantasy/providers/vercel"
	openaisdk "github.com/charmbracelet/openai-go/option"
	"github.com/qjebbs/go-jsons"
)

// Coordinator errors.
var (
	errCoderAgentNotConfigured         = errors.New("coder agent not configured")
	errModelProviderNotConfigured      = errors.New("model provider not configured")
	errLargeModelNotSelected           = errors.New("large model not selected")
	errSmallModelNotSelected           = errors.New("small model not selected")
	errLargeModelProviderNotConfigured = errors.New("large model provider not configured")
	errSmallModelProviderNotConfigured = errors.New("small model provider not configured")
	errLargeModelNotFound              = errors.New("large model not found in provider config")
	errSmallModelNotFound              = errors.New("small model not found in provider config")
)

type Coordinator interface {
	// INFO: (kujtim) this is not used yet we will use this when we have multiple agents
	// SetMainAgent(string)
	Run(ctx context.Context, sessionID, prompt string, attachments ...message.Attachment) (*fantasy.AgentResult, error)
	// RunAccepted runs a call that was already accepted via
	// BeginAccepted on the fire-and-forget dispatch path. The handle is
	// the only carrier of accept-state across the backend.runAgent /
	// Coordinator / sessionAgent.Run layers: it reaches
	// sessionAgent.Run as SessionAgentCall.Accepted, where it is
	// consumed under dispatchMu once the accepted -> (cancel-on-entry |
	// queued | active) transition is chosen.
	RunAccepted(ctx context.Context, accept *AcceptedRun, sessionID, prompt string, attachments ...message.Attachment) (*fantasy.AgentResult, error)
	BeginAccepted(sessionID string) *AcceptedRun
	Cancel(sessionID string)
	CancelAll()
	IsSessionBusy(sessionID string) bool
	IsBusy() bool
	QueuedPrompts(sessionID string) int
	QueuedPromptsList(sessionID string) []string
	ClearQueue(sessionID string)
	Summarize(context.Context, string, string) error
	Model() Model
	UpdateModels(ctx context.Context) error
	GenerateTitle(ctx context.Context, sessionID, prompt string)
	// SteerSubagent delivers a user message to a running sub-agent's own
	// session: it is persisted to the child session immediately (so the
	// transcript shows it whether or not the run folds it in) and
	// injected into the child's next step. It errors when the child is
	// not running — a finished run never takes another step, so the
	// message could not be delivered.
	SteerSubagent(ctx context.Context, childSessionID, text string) error
	// ResumeSubagent continues an interrupted sub-agent in its own child
	// session, which keeps the provider's cached prefix for that
	// conversation. It errors when nothing can be continued there.
	ResumeSubagent(ctx context.Context, childSessionID, reason string) error
	// RecoverSubagents registers the interrupted dispatches a session's
	// transcript records, so a process that starts after they died can
	// still show and continue them.
	RecoverSubagents(ctx context.Context, sessionID string)
	// RunningJobs reports a session's background shell jobs oldest
	// first, terminal ones included: a status viewer keeps a row only
	// while the job runs and needs the terminal state to reap it.
	RunningJobs(sessionID string) []JobInfo
	// Warmup runs the readiness work the first run would otherwise wait
	// on: the background agent build (system prompt, initial tool
	// palette), for a non-interactive coordinator the bounded wait for
	// MCP initialization too, then the first model/tool rebuild.
	// Calling it right after construction moves that work off the first
	// submit, which would otherwise absorb all of it while the user
	// watches a seemingly dead prompt line. It is idempotent and safe to
	// race with Run: the builds behind it are memoized per generation, so
	// a run that overlaps the warmup waits it out and a run that follows
	// it finds everything hot.
	Warmup(ctx context.Context) error
}

type coordinator struct {
	cfg         *config.ConfigStore
	sessions    session.Service
	messages    message.Service
	questions   question.Service
	history     history.Service
	filetracker filetracker.Service
	lspManager  *lsp.Manager
	notify      pubsub.Publisher[notify.Notification]
	runComplete pubsub.Publisher[notify.RunComplete]
	interactive bool
	presence    *presence.Registry

	currentAgent SessionAgent
	agents       map[string]SessionAgent

	// shellPrewarm opens the top-level agent's shell for a session ahead
	// of its first command; nil when that agent has no shell tool (see
	// buildTools and run).
	shellPrewarm atomic.Pointer[func(sessionID string)]

	// Skills discovery. skillsMgr is the live source of truth (its snapshot
	// changes when the skills Library reloads); allSkills/activeSkills are the
	// construction-time snapshot, used as a fallback when no manager was
	// supplied (e.g. tests) — mirroring subagentsMgr/activeSubagents below.
	skillsMgr    *skills.Manager
	allSkills    []*skills.Skill // Pre-filter: all discovered after dedup.
	activeSkills []*skills.Skill // Post-filter: active skills only.
	skillTracker *skills.Tracker

	// Subagents discovery. subagentsMgr is the live source of truth (its
	// snapshot changes when the Library reloads); activeSubagents is a
	// fallback snapshot used only when no manager was supplied (e.g. tests).
	subagentsMgr    *subagents.Manager
	activeSubagents []*subagents.Subagent

	// hooks fires user-configured hook events from anywhere in the agent
	// pipeline. It reads the live config on every event, so config
	// reloads take effect on the next fire.
	hooks *hooks.Registry

	// subagentMessages is the completion inbox for cross-session messaging:
	// messages sub-agents send via the send_message tool during a blocking
	// dispatch, keyed by child session ID and drained into the dispatch tool
	// result when the run ends.
	subagentMessages *csync.Map[string, []string]

	subagentRuns *subagentRegistry

	// jobs owns every session's background shell jobs: commands the
	// shell tool started detached from any terminal, each with its
	// output log and its result waiting for a later wait (see jobs.go).
	jobs *jobRegistry

	// timers owns every session's primed timers: one-shot waits the
	// timer tool armed, each with its result waiting for a later wait
	// (see timers.go).
	timers *timerRegistry

	// queueArrivals records prompts queued for a busy session: its
	// epoch feeds the tool-result note and its signals wake the wait
	// tool (see queue_signals.go).
	queueArrivals *queueArrivalSignals

	// rootWorkspace is the coordinator's own working directory as an
	// agentWorkspace, built on first use; agents without an isolated
	// workspace run in it.
	rootWorkspaceOnce sync.Once
	rootWorkspace     *agentWorkspace

	// expandedMCPTools records which tools of defer-loaded (tool-search)
	// MCP servers have been loaded into the coder agent's tool set.
	// Server name -> tool names. Consulted by buildTools so a loaded
	// tool survives the tool rebuild that runs at the start of every
	// turn; entries never expire until the process does.
	expandedMCPTools *csync.Map[string, map[string]bool]

	// expandedBuiltins records which deferred built-in tools (see
	// deferredBuiltinTools) the model has loaded through tool_search;
	// same lifetime and role as expandedMCPTools.
	expandedBuiltins *csync.Map[string, bool]

	// expandMu serialises a load through tool_search or an MCP search tool:
	// marking the tools expanded, then rebuilding the coder's tool set.
	// Those tools run in parallel, and two loads racing would lose one:
	// the read-modify-write of a server's expanded set drops a name, or a
	// rebuild that read the marks before the other load set its own lands
	// last and installs a tool set without it.
	expandMu sync.Mutex

	// runtime tracks which sub-agents are currently running.
	runtime *subagents.Runtime

	// subagentModelCache memoizes resolveModelByID results within a config
	// generation. Cleared by UpdateModels to avoid reusing stale clients.
	subagentModelCache *csync.Map[subagentModelKey, Model]

	// rebuildGen records the generation the coder agent's current large
	// and small models plus tool palette were built at, so UpdateModels
	// can skip both builds on turns where nothing they read changed.
	// rebuildLarge is the large model from that build, which
	// refreshCoderSystemPrompt still needs on cache-hit turns. All three
	// are guarded by rebuildGenMu: UpdateModels runs from the per-turn
	// path and from the server's HTTP handlers concurrently.
	rebuildGenValid bool
	rebuildGen      modelToolGen
	rebuildLarge    Model
	rebuildGenMu    sync.Mutex
	// modelEpoch counts the model rebuilds UpdateModels made. An agent
	// built earlier and kept for reuse (the built-in subagents) compares
	// it with the epoch it was built at and resolves its models again
	// when they differ, so a refreshed credential or a reloaded config
	// reaches it too.
	modelEpoch atomic.Uint64

	// background counts the background sub-agent runs in flight, so
	// CancelAll can wait for them to unwind - an isolated run exports its
	// worktree on the way out - before the caller tears the app down.
	background runGroup

	// dispatchSem bounds how many sub-agents run at once across the whole
	// workspace. The agent tool is Parallel and the prompt now actively asks
	// for fan-out, so without a cap one turn can open an unbounded number of
	// concurrent provider streams. A blocking dispatch over the limit waits
	// for a slot; a background one returns its handle at once and its run
	// queues for the slot, so the dispatching turn is never held up.
	dispatchSem chan struct{}

	// subagentPromptXML is the <available_subagents> XML currently baked
	// into the coder system prompt, and memoryIndex/memoryInPrompt are the
	// durable-memory index and enabled state currently baked into it.
	// refreshCoderSystemPrompt compares all three each turn so Library
	// reloads and memory changes reach the prompt without a rebuild when
	// nothing changed. Guarded by subagentPromptXMLMu.
	subagentPromptXML   string
	memoryIndex         string
	memoryInPrompt      bool
	subagentPromptXMLMu sync.Mutex

	// extensions hosts the loaded Lua extensions: their tools join the
	// tool set, their hook handlers fire through the registry, and their
	// commands reach the palette. Nil when none are configured.
	extensions *extensions.Host

	// memory is the durable cross-session memory service, or nil when the
	// caller wired no database (some tests). A nil service disables the
	// feature regardless of config.
	memory memory.Service

	// buildSubagent builds the agent a resumed dispatch runs. Nil means
	// buildDispatchAgent, the real builder; tests install a stub so a
	// resume can be driven without a full agent build.
	buildSubagent func(context.Context, string) (SessionAgent, subagentModel, error)

	// checkpoints records per-turn working-tree snapshots for rewind,
	// or nil when disabled. Only the top-level coder agent uses it.
	checkpoints *checkpoints.Service

	// waitForInit, when non-nil, replaces mcp.WaitForInit for the readiness
	// waits in run and buildAgent. It is a test seam: it lets a test simulate
	// a slow MCP initialization without arming the mcp package's process-wide
	// init gate, whose armed state would otherwise leak into later tests.
	waitForInit func(ctx context.Context) error

	readyWg errgroup.Group
}

// CoordinatorOptions holds the dependencies for NewCoordinator. Using a
// struct keeps the constructor self-documenting and avoids a long
// positional parameter list.
type CoordinatorOptions struct {
	Config       *config.ConfigStore
	Sessions     session.Service
	Messages     message.Service
	Questions    question.Service
	History      history.Service
	FileTracker  filetracker.Service
	LSPManager   *lsp.Manager
	Notify       pubsub.Publisher[notify.Notification]
	RunComplete  pubsub.Publisher[notify.RunComplete]
	Skills       *skills.Manager
	SubagentsMgr *subagents.Manager
	// Extensions hosts the loaded Lua extensions. Optional: a nil host
	// contributes no tools, commands or hook handlers.
	Extensions *extensions.Host
	Runtime    *subagents.Runtime
	// Memory is the durable cross-session memory service. Optional: nil
	// disables the memory tool and prompt injection.
	Memory memory.Service
	// Checkpoints records per-turn working-tree snapshots so a session
	// can be rewound. Optional: nil disables checkpoints.
	Checkpoints *checkpoints.Service
	// Presence publishes this instance in the workspace's cross-process
	// registry and feeds the concurrent-instance context note. Optional:
	// nil disables both directions (tests).
	Presence    *presence.Registry
	Interactive bool
}

func NewCoordinator(ctx context.Context, opts CoordinatorOptions) (Coordinator, error) {
	// Skills are pre-discovered by the caller (see app.New /
	// backend.CreateWorkspace) and passed in via the manager. If no
	// manager was provided (legacy callers), fall back to an in-line
	// discovery so the coordinator still works.
	var allSkills, activeSkills []*skills.Skill
	if opts.Skills != nil {
		allSkills = opts.Skills.AllSkills()
		activeSkills = opts.Skills.ActiveSkills()
	} else {
		allSkills, activeSkills = discoverSkills(opts.Config)
	}
	skillTracker := skills.NewTracker(activeSkills)

	c := &coordinator{
		cfg:          opts.Config,
		sessions:     opts.Sessions,
		messages:     opts.Messages,
		checkpoints:  opts.Checkpoints,
		questions:    opts.Questions,
		history:      opts.History,
		filetracker:  opts.FileTracker,
		lspManager:   opts.LSPManager,
		notify:       opts.Notify,
		runComplete:  opts.RunComplete,
		agents:       make(map[string]SessionAgent),
		skillsMgr:    opts.Skills,
		allSkills:    allSkills,
		activeSkills: activeSkills,
		skillTracker: skillTracker,
		interactive:  opts.Interactive,
		presence:     opts.Presence,
		hooks:        hooks.NewRegistry(opts.Config, opts.Config.WorkingDir(), opts.Config.WorkingDir(), opts.Extensions),
		extensions:   opts.Extensions,
		dispatchSem:  make(chan struct{}, maxConcurrentSubagents(opts.Config)),
		memory:       opts.Memory,
	}
	c.initRegistries()

	c.subagentsMgr = opts.SubagentsMgr
	if opts.SubagentsMgr != nil {
		c.activeSubagents = opts.SubagentsMgr.ActiveSubagents()
	}
	c.runtime = opts.Runtime

	agentCfg, ok := opts.Config.Config().Agents[config.AgentCoder]
	if !ok {
		return nil, errCoderAgentNotConfigured
	}

	// TODO: make this dynamic when we support multiple agents
	subagentXML := subagents.ToPromptXML(c.activeSubagentsList())
	c.subagentPromptXML = subagentXML
	memEnabled := c.memoryEnabled()
	c.memoryInPrompt = memEnabled
	c.memoryIndex = c.renderMemoryIndex(ctx)
	promptOpts := []prompt.Option{
		prompt.WithWorkingDir(c.cfg.WorkingDir()),
		prompt.WithAvailableSubagentsXML(subagentXML),
	}
	if c.modelInvocableSkillCount() > 0 {
		promptOpts = append(promptOpts, prompt.WithSkillSearch(true))
	}
	if memEnabled {
		promptOpts = append(promptOpts, prompt.WithMemoryEnabled(true))
		if c.memoryIndex != "" {
			promptOpts = append(promptOpts, prompt.WithMemoryIndex(c.memoryIndex))
		}
	}
	coderPr, err := coderPrompt(promptOpts...)
	if err != nil {
		return nil, err
	}

	agent, err := c.buildAgent(ctx, coderPr, agentCfg, false, subagentModel{}, &c.readyWg, nil)
	if err != nil {
		return nil, err
	}
	c.currentAgent = agent
	c.agents[config.AgentCoder] = agent
	c.forgetDeletedSessions(ctx)
	return c, nil
}

func (c *coordinator) initRegistries() {
	c.subagentRuns = newSubagentRegistry()
	c.jobs = newJobRegistry()
	c.timers = newTimerRegistry()
	c.subagentMessages = newSubagentInbox()
	c.queueArrivals = newQueueArrivalSignals()
	c.expandedMCPTools = csync.NewMap[string, map[string]bool]()
	c.expandedBuiltins = csync.NewMap[string, bool]()
	c.subagentModelCache = csync.NewMap[subagentModelKey, Model]()
}

// mcpInitWait blocks until MCP initialization completes: via the waitForInit
// test seam when one is installed, or mcp.WaitForInitBudget otherwise.
func (c *coordinator) mcpInitWait(ctx context.Context) error {
	if c.waitForInit != nil {
		return c.waitForInit(ctx)
	}
	return mcp.WaitForInitBudget(ctx, mcp.InitWaitBudget)
}

// Warmup implements Coordinator. It is exactly run's prologue,
// single-sourced here so a coordinator can complete it ahead of the
// first submit (see app.initCoderAgent) and a run that races the warmup
// still goes through the identical sequence.
func (c *coordinator) Warmup(ctx context.Context) error {
	if err := c.readyWg.Wait(); err != nil {
		return err
	}

	// MCP servers connect asynchronously (see mcp.Initialize).
	//
	// Interactive runs never wait for that to finish: the tool list is
	// built from whatever is registered right now, servers still
	// connecting are simply absent from the palette, and they are picked
	// up by later runs once they register and publish
	// EventToolsListChanged. Blocking here froze the TUI for the duration
	// of the slowest server's connect timeout whenever a prompt was sent
	// before initialization finished — most visibly on the first message.
	//
	// Non-interactive runs get a single shot at the tool palette, so they
	// do wait for initialization to settle — but bounded by InitWaitBudget
	// rather than each server's connect timeout, so a server wedged
	// mid-handshake cannot stall a headless run for minutes. Past the
	// budget the turn proceeds without the stragglers; their tools simply
	// stay absent from this run.
	if !c.interactive {
		if err := c.mcpInitWait(ctx); err != nil {
			return fmt.Errorf("failed to wait for MCP initialization: %w", err)
		}
	}
	if err := c.UpdateModels(ctx); err != nil {
		return fmt.Errorf("failed to update models: %w", err)
	}
	return nil
}

// Run implements Coordinator.
func (c *coordinator) Run(ctx context.Context, sessionID string, prompt string, attachments ...message.Attachment) (*fantasy.AgentResult, error) {
	return c.run(ctx, nil, sessionID, prompt, attachments...)
}

// RunAccepted implements Coordinator.
func (c *coordinator) RunAccepted(ctx context.Context, accept *AcceptedRun, sessionID string, prompt string, attachments ...message.Attachment) (*fantasy.AgentResult, error) {
	return c.run(ctx, accept, sessionID, prompt, attachments...)
}

// run is the shared implementation behind Run and RunAccepted. When
// accept is non-nil it is threaded onto the SessionAgentCall as
// Accepted so sessionAgent.Run can consume the accept reservation under
// dispatchMu; when nil (the in-process/local path) no accept tracking
// applies.
func (c *coordinator) run(ctx context.Context, accept *AcceptedRun, sessionID string, prompt string, attachments ...message.Attachment) (*fantasy.AgentResult, error) {
	if err := c.Warmup(ctx); err != nil {
		return nil, err
	}
	// The shell starts while the model reads the prompt: a first command
	// otherwise waits out the shell's whole startup, rc files and all,
	// after the model has already decided to run it.
	if prewarm := c.shellPrewarm.Load(); prewarm != nil {
		(*prewarm)(sessionID)
	}

	// Whatever a previous turn or process left running is picked up here,
	// before this turn reads the transcript: each interrupted child is
	// continued in its own session, so the prefix the provider already
	// cached for it is still the prefix it is sent.
	c.autoResumeInterrupted(ctx, sessionID)

	model := c.currentAgent.Model()
	providerCfg, ok := c.cfg.Config().Providers.Get(model.ModelCfg.Provider)
	if !ok {
		return nil, errModelProviderNotConfigured
	}

	if err := c.refreshTokenIfExpired(ctx, providerCfg); err != nil {
		// NOTE(@andreynering): We don't return here because the event handling to ask the user to reauthenticate
		// depends on the flow below. If refresh fails, proceed with the token we have.
		slog.Error("Failed to refresh OAuth2 token. Proceeding with existing token.", "error", err)
	}

	// Coalesce per-attempt RunComplete payloads so only the final
	// outcome reaches subscribers. Without this, the first attempt's
	// failed RunComplete (unauthorized) would race ahead of the
	// retry's success, and `harness run` would exit on the stale error
	// before ever seeing the retry result. Each attempt's
	// SessionAgentCall.OnComplete hook overwrites latest; we publish
	// exactly once after retries resolve, via PublishMustDeliver, so
	// a momentarily-full subscriber buffer can't silently drop the
	// terminal event.
	var (
		latest    notify.RunComplete
		hasLatest bool
	)
	onComplete := func(rc notify.RunComplete) {
		latest = rc
		hasLatest = true
	}
	// Propagate the caller-supplied RunID (set via agent.WithRunID
	// at the HTTP boundary in backend.SendMessage) onto the
	// SessionAgentCall so the terminal RunComplete event echoes it
	// back. Every attempt fantasy makes after an auth refresh reuses
	// the same RunID; the coalesce closure publishes the final outcome
	// under that same correlator.
	call := newModelCall(model, providerCfg, c.cfg.Config().Options.GetToolStepReasoningEffort())
	call.SessionID = sessionID
	call.RunID = RunIDFromContext(ctx)
	call.Prompt = prompt
	call.Attachments = attachments
	call.OnComplete = onComplete
	call.Accepted = accept
	call.OnAuthRefresh = c.makeAuthRefreshCallback(providerCfg)
	beforeLoaded := c.skillTracker.LoadedNames()
	result, originalErr := c.currentAgent.Run(ctx, call)
	logTurnSkillUsage(sessionID, prompt, c.activeSkillsList(), c.skillTracker, beforeLoaded)
	c.notifyIfUnauthorized(originalErr, model.ModelCfg.Provider)

	if hasLatest && c.runComplete != nil {
		c.runComplete.PublishMustDeliver(ctx, pubsub.UpdatedEvent, latest)
		// Signal to the dispatcher (backend.runAgent) that the
		// authoritative terminal RunComplete for this run was already
		// emitted, so it does not publish a duplicate fallback for the
		// error it is about to receive.
		MarkRunCompletePublished(ctx)
	}
	return result, originalErr
}

// effectiveReasoningEffort returns the reasoning effort to apply for provider calls.
// It prefers the user-selected effort when valid, and otherwise defaults
// to the middle of the levels the model supports (see
// catalog.DefaultReasoningLevel): the strongest level is a deliberate
// manual choice.
func effectiveReasoningEffort(model Model) string {
	if !model.CatalogCfg.CanReason {
		return ""
	}

	if effort := model.ModelCfg.ReasoningEffort; effort != "" && slices.Contains(model.CatalogCfg.ReasoningLevels, effort) {
		return effort
	}
	return catalog.DefaultReasoningLevel(model.CatalogCfg.ReasoningLevels)
}

func isResponsesAPIModel(providerCfg config.ProviderConfig, modelID string) bool {
	if router := catalog.ResponsesAPIRouter(providerCfg.ID); router != nil {
		return router(modelID)
	}
	if m, ok := findCatalogModel(providerCfg, modelID); ok && m.Wire != "" {
		return m.Wire == catalog.TypeOpenAI
	}
	return openai.IsResponsesModel(modelID)
}

func getProviderOptions(model Model, providerCfg config.ProviderConfig) fantasy.ProviderOptions {
	options := fantasy.ProviderOptions{}

	cfgOpts := []byte("{}")
	providerCfgOpts := []byte("{}")
	catalogOpts := []byte("{}")

	if model.ModelCfg.ProviderOptions != nil {
		data, err := json.Marshal(model.ModelCfg.ProviderOptions)
		if err == nil {
			cfgOpts = data
		}
	}

	if providerCfg.ProviderOptions != nil {
		data, err := json.Marshal(providerCfg.ProviderOptions)
		if err == nil {
			providerCfgOpts = data
		}
	}

	if model.CatalogCfg.Options.ProviderOptions != nil {
		data, err := json.Marshal(model.CatalogCfg.Options.ProviderOptions)
		if err == nil {
			catalogOpts = data
		}
	}

	readers := []io.Reader{
		bytes.NewReader(catalogOpts),
		bytes.NewReader(providerCfgOpts),
		bytes.NewReader(cfgOpts),
	}

	got, err := jsons.Merge(readers)
	if err != nil {
		slog.Error("Could not merge call config", "err", err)
		return options
	}

	mergedOptions := make(map[string]any)

	err = json.Unmarshal(got, &mergedOptions)
	if err != nil {
		slog.Error("Could not create config for call", "err", err)
		return options
	}

	reasoningEffort := effectiveReasoningEffort(model)
	shouldSetEffort := model.CatalogCfg.CanReason &&
		reasoningEffort != "" &&
		slices.Contains(model.CatalogCfg.ReasoningLevels, reasoningEffort)

	switch wireFamily(providerCfg, model.CatalogCfg.ID) {
	case openai.Name, azure.Name:
		_, hasReasoningEffort := mergedOptions["reasoning_effort"]
		if !hasReasoningEffort && shouldSetEffort {
			mergedOptions["reasoning_effort"] = reasoningEffort
		}
		if isResponsesAPIModel(providerCfg, model.CatalogCfg.ID) {
			if openai.IsResponsesReasoningModel(model.CatalogCfg.ID) {
				mergedOptions["reasoning_summary"] = "auto"
				mergedOptions["include"] = []openai.IncludeType{openai.IncludeReasoningEncryptedContent}
			}
			parsed, err := openai.ParseResponsesOptions(mergedOptions)
			if err == nil {
				options[openai.Name] = parsed
			}
		} else {
			parsed, err := openai.ParseOptions(mergedOptions)
			if err == nil {
				options[openai.Name] = parsed
			}
		}

	case anthropic.Name, bedrock.Name:
		var (
			_, hasEffort = mergedOptions["effort"]
			_, hasThink  = mergedOptions["thinking"]
			extraBody    = make(map[string]any)
		)

		switch {
		case catalog.IsAlibabaDashScope(providerCfg.ID):
			switch {
			case !hasEffort && shouldSetEffort:
				extraBody["reasoning_effort"] = reasoningEffort
			case !hasThink && model.CatalogCfg.CanReason:
				if model.ModelCfg.Think {
					extraBody["thinking"] = map[string]any{"type": "enabled"}
				} else {
					extraBody["thinking"] = map[string]any{"type": "disabled"}
				}
			}
			mergedOptions["extra_body"] = extraBody

		default:
			switch {
			case !hasEffort && shouldSetEffort:
				mergedOptions["effort"] = reasoningEffort
			case !hasThink && model.ModelCfg.Think:
				mergedOptions["thinking"] = map[string]any{"budget_tokens": 2000}
			}
		}

		parsed, err := anthropic.ParseOptions(mergedOptions)
		if err == nil {
			options[anthropic.Name] = parsed
		}

	case openrouter.Name:
		_, hasReasoning := mergedOptions["reasoning"]
		if !hasReasoning && shouldSetEffort {
			mergedOptions["reasoning"] = map[string]any{
				"enabled": true,
				"effort":  reasoningEffort,
			}
		}
		parsed, err := openrouter.ParseOptions(mergedOptions)
		if err == nil {
			options[openrouter.Name] = parsed
		}

	case vercel.Name:
		_, hasReasoning := mergedOptions["reasoning"]
		if !hasReasoning && shouldSetEffort {
			mergedOptions["reasoning"] = map[string]any{
				"enabled": true,
				"effort":  reasoningEffort,
			}
		}
		parsed, err := vercel.ParseOptions(mergedOptions)
		if err == nil {
			options[vercel.Name] = parsed
		}

	case google.Name:
		_, hasReasoning := mergedOptions["thinking_config"]
		if !hasReasoning {
			if strings.HasPrefix(model.CatalogCfg.ID, "gemini-2") {
				mergedOptions["thinking_config"] = map[string]any{
					"thinking_budget":  2000,
					"include_thoughts": true,
				}
			} else {
				mergedOptions["thinking_config"] = map[string]any{
					"thinking_level":   reasoningEffort,
					"include_thoughts": true,
				}
			}
		}
		parsed, err := google.ParseOptions(mergedOptions)
		if err == nil {
			options[google.Name] = parsed
		}

	case openaicompat.Name:
		if topKInExtraBody(providerCfg) {
			if parsed := knownCustomProviderOptions(mergedOptions, model, providerCfg, reasoningEffort, shouldSetEffort); parsed != nil {
				options[openaicompat.Name] = parsed
			}
			break
		}

		extraBody := make(map[string]any)

		_, hasReasoningEffort := mergedOptions["reasoning_effort"]
		if !hasReasoningEffort && shouldSetEffort {
			switch providerCfg.ID {
			case catalog.InferenceProviderIoNet:
				extraBody["reasoning"] = map[string]string{"effort": reasoningEffort}
			case catalog.InferenceProviderOpenCodeGo, catalog.InferenceProviderOpenCodeZen:
				// MiniMax models use the "thinking" parameter instead of
				// "reasoning_effort". Other models on these providers still
				// use the standard field.
				if !strings.HasPrefix(strings.ToLower(model.CatalogCfg.ID), "minimax") {
					mergedOptions["reasoning_effort"] = reasoningEffort
				}
			default:
				mergedOptions["reasoning_effort"] = reasoningEffort
			}
		}

		// "reasoning effort" is a standard OpenAI field, but "thinking" is not.
		// Setting it in the right way for each provider.
		// TODO: Abstract this in Fantasy somehow?
		// TODO: Allow custom providers to specify how to set this?
		switch id := providerCfg.ID; {
		case id == catalog.InferenceProviderIoNet:
			if _, ok := extraBody["reasoning"]; !ok && model.CatalogCfg.CanReason {
				if model.ModelCfg.Think {
					extraBody["reasoning"] = map[string]string{"effort": "medium"}
				} else {
					extraBody["reasoning"] = map[string]string{"effort": "none"}
				}
			}

		case catalog.IsZAI(id), id == catalog.InferenceProviderDeepSeek:
			if model.ModelCfg.Think || reasoningEffort != "" {
				extraBody["thinking"] = map[string]any{"type": "enabled"}
			} else {
				extraBody["thinking"] = map[string]any{"type": "disabled"}
			}

		case id == catalog.InferenceProviderFireworks:
			// NOTE: Fireworks break if we set both `reasoning_effort` and `thinking`.
			if reasoningEffort == "" {
				if model.ModelCfg.Think {
					extraBody["thinking"] = map[string]any{"type": "enabled"}
				} else {
					extraBody["thinking"] = map[string]any{"type": "disabled"}
				}
			}

		case id == catalog.InferenceProviderBaseten:
			extraBody["chat_template_args"] = map[string]any{
				"enable_thinking": model.ModelCfg.Think || reasoningEffort != "" && reasoningEffort != "none",
			}

		case id == catalog.InferenceProviderOpenCodeGo, id == catalog.InferenceProviderOpenCodeZen:
			// MiniMax M3 uses the "thinking" parameter to control reasoning.
			// "reasoning_split" must be true so thinking content is returned
			// in the "reasoning_content" field instead of inline in "content".
			if strings.HasPrefix(strings.ToLower(model.CatalogCfg.ID), "minimax") {
				if model.CatalogCfg.CanReason && (model.ModelCfg.Think || reasoningEffort != "") {
					extraBody["thinking"] = map[string]any{"type": "adaptive"}
					extraBody["reasoning_split"] = true
				} else {
					extraBody["thinking"] = map[string]any{"type": "disabled"}
				}
			}

		case catalog.IsAlibabaDashScope(id):
			if model.CatalogCfg.CanReason && !shouldSetEffort {
				extraBody["enable_thinking"] = model.ModelCfg.Think
			}
		}

		mergedOptions["extra_body"] = extraBody

		parsed, err := openaicompat.ParseOptions(mergedOptions)
		if err == nil {
			options[openaicompat.Name] = parsed
		}

	default:
		return options
	}

	return options
}

// topKInExtraBody reports whether calls to providerCfg carry top_k in the
// extra_body of their provider options rather than on the call. The known
// custom providers (litellm, llamacpp, lmstudio, ollama, omlx) take it
// there: it is not part of the OpenAI protocol, and Fantasy omits it from
// the request otherwise.
func topKInExtraBody(providerCfg config.ProviderConfig) bool {
	return discover.IsKnownCustomProvider(string(providerCfg.Type))
}

// knownCustomProviderOptions builds the openai-compat options for a known
// custom provider from the merged provider_options: top_k goes under
// extra_body (see topKInExtraBody) and the reasoning effort under
// reasoning_effort. When the merged options do not parse it falls back to
// top_k alone, and returns nil when there is nothing to send.
func knownCustomProviderOptions(mergedOptions map[string]any, model Model, providerCfg config.ProviderConfig, reasoningEffort string, shouldSetEffort bool) *openaicompat.ProviderOptions {
	topK := cmp.Or(model.ModelCfg.TopK, model.CatalogCfg.Options.TopK)
	if topK != nil {
		extraBody, hasExtraBody := mergedOptions["extra_body"].(map[string]any)
		if !hasExtraBody {
			extraBody = make(map[string]any)
			mergedOptions["extra_body"] = extraBody
		}
		if _, hasTopK := extraBody["top_k"]; !hasTopK {
			extraBody["top_k"] = *topK
		}
	}

	_, hasReasoningEffort := mergedOptions["reasoning_effort"]
	if !hasReasoningEffort && shouldSetEffort {
		mergedOptions["reasoning_effort"] = reasoningEffort
	}

	parsed, err := openaicompat.ParseOptions(mergedOptions)
	if err == nil {
		return parsed
	}
	if topK == nil {
		return nil
	}
	slog.Warn(
		"Failed to parse provider_options, falling back to top_k only",
		"provider", providerCfg.ID,
		"error", err,
	)
	parsed, err = openaicompat.ParseOptions(map[string]any{
		"extra_body": map[string]any{"top_k": *topK},
	})
	if err != nil {
		slog.Warn(
			"Failed to parse fallback provider options, this should never happen",
			"provider", providerCfg.ID,
			"error", err,
		)
		return nil
	}
	return parsed
}

// newModelCall returns a call carrying everything the model and its
// provider decide: the output-token budget, the merged provider options
// and the sampling parameters, each falling back from the user's model
// config to the catalog's defaults. The main run and sub-agent runs both
// start from it so neither can drop a setting the other applies.
// toolStepEffort is options.tool_step_reasoning_effort; see
// toolStepProviderOptions.
func newModelCall(model Model, providerCfg config.ProviderConfig, toolStepEffort string) SessionAgentCall {
	maxTokens := model.CatalogCfg.DefaultMaxTokens
	if model.ModelCfg.MaxTokens != 0 {
		maxTokens = model.ModelCfg.MaxTokens
	}
	return SessionAgentCall{
		MaxOutputTokens:         maxTokens,
		ProviderOptions:         getProviderOptions(model, providerCfg),
		ToolStepProviderOptions: toolStepProviderOptions(model, providerCfg, toolStepEffort),
		Temperature:             cmp.Or(model.ModelCfg.Temperature, model.CatalogCfg.Options.Temperature),
		TopP:                    cmp.Or(model.ModelCfg.TopP, model.CatalogCfg.Options.TopP),
		TopK:                    callTopK(providerCfg, cmp.Or(model.ModelCfg.TopK, model.CatalogCfg.Options.TopK)),
		FrequencyPenalty:        cmp.Or(model.ModelCfg.FrequencyPenalty, model.CatalogCfg.Options.FrequencyPenalty),
		PresencePenalty:         cmp.Or(model.ModelCfg.PresencePenalty, model.CatalogCfg.Options.PresencePenalty),
	}
}

// notifyIfUnauthorized asks the user to re-authenticate when a run still
// failed as unauthorized after OnAuthRefresh had its chance. A successful
// retry means there is nothing to ask; AWS SSO is refreshed inside
// OnAuthRefresh and needs no notice.
func (c *coordinator) notifyIfUnauthorized(err error, providerID catalog.InferenceProvider) {
	if err != nil && isUnauthorized(err) && c.notify != nil {
		c.notify.Publish(pubsub.CreatedEvent, notify.Notification{
			Type:       notify.TypeReAuthenticate,
			ProviderID: providerID,
		})
	}
}

// activeSubagentsList returns the current active subagents. It reads the live
// manager snapshot when available (so Library reloads are reflected without a
// restart) and falls back to the construction-time snapshot otherwise.
func (c *coordinator) activeSubagentsList() []*subagents.Subagent {
	if c.subagentsMgr != nil {
		return c.subagentsMgr.ActiveSubagents()
	}
	return c.activeSubagents
}

// activeSkillsList returns the current active skills. It reads the live manager
// snapshot when available (so skills Library reloads are reflected without a
// restart) and falls back to the construction-time snapshot otherwise. Dispatch
// resolves subagents from the live manager, so its skills view must be live
// too — otherwise a `skills:` pin silently misses after a reload and, because
// pinning also suppresses <available_skills>, the subagent runs with no skills.
func (c *coordinator) activeSkillsList() []*skills.Skill {
	if c.skillsMgr != nil {
		return c.skillsMgr.ActiveSkills()
	}
	return c.activeSkills
}

// skillLists returns every discovered skill and the active subset, live
// from the manager when there is one, like activeSkillsList.
func (c *coordinator) skillLists() (all, active []*skills.Skill) {
	if c.skillsMgr != nil {
		return c.skillsMgr.AllSkills(), c.skillsMgr.ActiveSkills()
	}
	return c.allSkills, c.activeSkills
}

// modelInvocableSkillCount reports how many active skills the model may
// reach. Skills marked disable-model-invocation are the user's alone, so a
// workspace holding only those gets no skill_search tool and no skills
// section in the prompt.
func (c *coordinator) modelInvocableSkillCount() int {
	n := 0
	for _, s := range c.activeSkillsList() {
		if !s.DisableModelInvocation {
			n++
		}
	}
	return n
}

// findModelProvider returns the provider config and catalog model for the
// provider that offers modelID. When providerOverride is non-empty only that
// provider is searched. ok is false when no matching provider/model is found.
func (c *coordinator) findModelProvider(modelID string, providerOverride catalog.InferenceProvider) (config.ProviderConfig, catalog.Model, bool) {
	if providerOverride != "" {
		p, ok := c.cfg.Config().Providers.Get(providerOverride)
		if !ok {
			return config.ProviderConfig{}, catalog.Model{}, false
		}
		m, ok := findCatalogModel(p, modelID)
		if !ok {
			return config.ProviderConfig{}, catalog.Model{}, false
		}
		return p, m, true
	}
	// Providers is a csync.Map backed by a native Go map, whose iteration
	// order is randomized — sort by ID first so that when more than one
	// configured provider offers the same model id, the one picked is
	// deterministic across dispatches instead of varying run to run.
	providers := slices.Collect(c.cfg.Config().Providers.Seq())
	slices.SortFunc(providers, func(a, b config.ProviderConfig) int {
		return cmp.Compare(a.ID, b.ID)
	})
	for _, p := range providers {
		if m, ok := findCatalogModel(p, modelID); ok {
			return p, m, true
		}
	}
	return config.ProviderConfig{}, catalog.Model{}, false
}

// findCatalogModel returns the catalog model with the given id from a provider.
func findCatalogModel(providerCfg config.ProviderConfig, modelID string) (catalog.Model, bool) {
	for _, m := range providerCfg.Models {
		if m.ID == modelID {
			return m, true
		}
	}
	return catalog.Model{}, false
}

// buildModel constructs a Model from an already-resolved provider, selected
// model, and catalog model. Shared by buildNamedModel and resolveModelByID.
func (c *coordinator) buildModel(ctx context.Context, providerCfg config.ProviderConfig, selModel config.SelectedModel, catalogModel catalog.Model, isSubAgent bool) (Model, error) {
	provider, err := c.buildProvider(providerCfg, selModel, isSubAgent)
	if err != nil {
		return Model{}, err
	}
	modelID := selModel.Model
	lm, err := provider.LanguageModel(ctx, modelID)
	if err != nil {
		return Model{}, err
	}
	// Bound each request with the configured timeout so unreachable or hung
	// providers fail instead of blocking a session forever. The wrapper is
	// applied per request, so retries get a fresh budget each attempt.
	lm = newRequestTimeoutModel(lm, c.cfg.Config().Options.GetRequestTimeout())
	return Model{Model: lm, CatalogCfg: catalogModel, ModelCfg: selModel, FlatRate: providerCfg.FlatRate, Wire: wireFamily(providerCfg, modelID)}, nil
}

// resolveModelByID finds the provider that offers modelID and builds a Model
// for it. It lets a subagent run on the specific model named in its `model:`
// frontmatter (validated at discovery via Config.IsKnownModel). When
// providerOverride is non-empty only that provider is searched.
//
// Results are memoized in subagentModelCache for the lifetime of the current
// config generation. UpdateModels clears the cache on config reload.
func (c *coordinator) resolveModelByID(ctx context.Context, modelID string, providerOverride catalog.InferenceProvider, isSubAgent bool) (Model, error) {
	key := subagentModelKey{modelID: modelID, provider: providerOverride, isSubAgent: isSubAgent}

	if m, ok := c.subagentModelCache.Get(key); ok {
		return m, nil
	}

	providerCfg, catalogModel, ok := c.findModelProvider(modelID, providerOverride)
	if !ok {
		return Model{}, fmt.Errorf("model %q not found in any configured provider", modelID)
	}
	selModel := config.SelectedModel{Provider: providerCfg.ID, Model: modelID}
	m, err := c.buildModel(ctx, providerCfg, selModel, catalogModel, isSubAgent)
	if err != nil {
		return Model{}, err
	}

	c.subagentModelCache.Set(key, m)
	return m, nil
}

// buildAgent constructs a SessionAgent. sm carries the model-selection fields
// from subagent frontmatter (zero value for the coder/task agents): sm.Model is
// "" or "large" (global large), "small" (global small), or a specific model id
// resolved via resolveModelByID. sm.Effort is applied to the resolved primary,
// which is also the only large/specific model built — small always backs
// titles/summaries, so it is built unconditionally.
// agentModels resolves the models an agent runs on from the current
// config and credentials: its primary model as sm selects it, with sm's
// effort applied, and the small model. buildAgent builds with it, and a
// built agent is brought back up to date with it after the credentials
// or config it was built from changed.
func (c *coordinator) agentModels(ctx context.Context, sm subagentModel, isSubAgent bool) (primary, small Model, err error) {
	small, err = c.buildNamedModel(ctx, config.SelectedModelTypeSmall, true)
	if err != nil {
		return Model{}, Model{}, err
	}
	switch sm.Model {
	case subagents.ModelAliasSmall:
		primary = small
	case "", subagents.ModelAliasLarge:
		primary, err = c.buildNamedModel(ctx, config.SelectedModelTypeLarge, isSubAgent)
	default:
		primary, err = c.resolveModelByID(ctx, sm.Model, sm.Provider, isSubAgent)
	}
	if err != nil {
		return Model{}, Model{}, err
	}
	if subagents.EffortIgnored(sm.Effort, primary.CatalogCfg) {
		slog.Warn("Subagent effort ignored: model does not support reasoning",
			"model", primary.ModelCfg.Model, "effort", sm.Effort)
	}
	primary.ModelCfg = subagents.ApplyEffortToModel(sm.Effort, primary.ModelCfg, primary.CatalogCfg)
	return primary, small, nil
}

func (c *coordinator) buildAgent(ctx context.Context, prompt *prompt.Prompt, agent config.Agent, isSubAgent bool, sm subagentModel, wg *errgroup.Group, workspace *agentWorkspace) (SessionAgent, error) {
	primary, small, err := c.agentModels(ctx, sm, isSubAgent)
	if err != nil {
		return nil, err
	}

	workspace = c.resolveWorkspace(workspace)
	store, manager := workspace.store, workspace.manager
	primaryProviderCfg, _ := c.cfg.Config().Providers.Get(primary.ModelCfg.Provider)
	result := NewSessionAgent(SessionAgentOptions{
		Config:                store,
		LargeModel:            primary,
		SmallModel:            small,
		SystemPromptPrefix:    primaryProviderCfg.SystemPromptPrefix,
		SystemPrompt:          "",
		IsSubAgent:            isSubAgent,
		DisableAutoSummarize:  c.cfg.Config().Options.DisableAutoSummarize,
		AutoSummarizeRatio:    c.cfg.Config().Options.AutoSummarizeRatio,
		AutoSummarizeBuffer:   c.cfg.Config().Options.AutoSummarizeBuffer,
		InherentGoals:         c.cfg.Config().Options.InherentGoalsEnabled(),
		MaxRetries:            c.cfg.Config().Options.MaxRetries,
		Sessions:              c.sessions,
		Messages:              c.messages,
		Files:                 c.history,
		LSPManager:            manager,
		Tools:                 nil,
		Notify:                c.notify,
		RunComplete:           c.runComplete,
		Hooks:                 c.hooks,
		SkillActivation:       c.skillActivationConfig(isSubAgent),
		DirectoryInstructions: workspace.directories,
		// The live inbox is keyed by session, and only a session that can
		// dispatch (the coder today) ever has entries, so wiring it for
		// every agent is a no-op for children. The queue notifier is the
		// same shape: children are never waited on through the wait tool.
		SubagentInbox:   c,
		SubagentDiscard: c,
		QueueNotify:     c,
		// Only top-level agents speak for the process in the presence
		// registry; sub-agents still publish file activity through the
		// edit/write tools, which hold the registry directly.
		Presence: presenceFor(c.presence, isSubAgent),
	})

	// The readiness goroutines below perform one-time setup — building the
	// system prompt and the initial tool list — whose results the
	// coordinator needs for its whole lifetime, so they must survive the
	// caller's context being canceled. Several entry points build an agent
	// from a short-lived HTTP request context: the server's
	// InitAgent/UpdateAgent handlers, and UpdateModels -> buildTools ->
	// agentTool -> buildAgent for the sub-agent. The tool-list build reads
	// the MCP registry as it stands; servers still connecting are picked up
	// by later runs. WithoutCancel drops cancellation while keeping context
	// values; the work is local and always completes.
	initCtx := context.WithoutCancel(ctx)

	wg.Go(func() error {
		systemPrompt, err := prompt.Build(initCtx, primary.Model.Provider(), primary.Model.Model(), store)
		if err != nil {
			return err
		}
		result.SetSystemPrompt(systemPrompt)
		return nil
	})

	wg.Go(func() error {
		tools, err := c.buildTools(initCtx, agent, isSubAgent, workspace)
		if err != nil {
			return err
		}
		result.SetTools(tools)
		return nil
	})

	return result, nil
}

// presenceFor returns the registry an agent may speak through, or nil
// for sub-agents: only the process's top-level sessions mark the
// instance busy and own its published session identity.
func presenceFor(r *presence.Registry, isSubAgent bool) *presence.Registry {
	if isSubAgent {
		return nil
	}
	return r
}

// shouldExposeDispatcher reports whether the dispatcher agent tool should be
// included for an agent. Sub-agents never receive it — that prevents recursive
// delegation regardless of what their AllowedTools list contains.
func shouldExposeDispatcher(allowed []string, isSubAgent bool) bool {
	if isSubAgent {
		return false
	}
	return slices.Contains(allowed, AgentToolName)
}

// buildTools assembles the agent's tool set.
func (c *coordinator) buildTools(ctx context.Context, agent config.Agent, isSubAgent bool, workspace *agentWorkspace) ([]fantasy.AgentTool, error) {
	workspace = c.resolveWorkspace(workspace)
	store, manager := workspace.store, workspace.manager
	var allTools []fantasy.AgentTool
	if shouldExposeDispatcher(agent.AllowedTools, isSubAgent) {
		agentTool, err := c.agentTool(ctx)
		if err != nil {
			return nil, err
		}
		allTools = append(allTools, agentTool)
	}

	if slices.Contains(agent.AllowedTools, tools.ResearchToolName) {
		allTools = append(allTools, c.researchTool(nil))
	}

	if isSubAgent {
		// Cross-session messaging: sub-agents can message their
		// orchestrator mid-run. The inbox is drained into the dispatch
		// result by runSubAgent.
		allTools = append(allTools, &sendMessageTool{coord: c})
	}

	logFile := filepath.Join(c.cfg.Config().Options.DataDirectory, "logs", "harness.log")

	// The shell tool is only offered when a shell was actually
	// identified to run. Advertising one that cannot open would have the
	// agent reach for a terminal it does not have, and its description
	// could not name the shell to write for.
	if tools.ShellAvailable() {
		shellTool := tools.NewShellTool(store.WorkingDir(), agent.ID, c.questions, c.filetracker, c)
		if shellTool != nil {
			// Spread parallel shell calls across terminals: the first keeps
			// the stable default, the rest get their own, so several shell
			// calls in one step run concurrently instead of queuing on one.
			allTools = append(allTools, newShellSessionSpreadTool(shellTool))
		}
	} else {
		slog.Warn("No shell could be identified; the shell tool is not available this session")
	}

	allTools = append(
		allTools,
		tools.NewHarnessTool(store, manager, c.skillLists, c.skillTracker, c.extensions, logFile),
		tools.NewEditTool(manager, c.history, c.filetracker, c.presence, store.WorkingDir()),
		tools.NewFetchTool(nil),
		tools.NewWebSearchTool(nil),
		tools.NewViewTool(manager, c.filetracker, c.skillTracker, store.WorkingDir(), store.Config().Options.SkillsPaths...),
		tools.NewWriteTool(manager, c.history, c.filetracker, c.presence, store.WorkingDir()),
	)

	// One process speaks for one workspace, so the peer surface belongs to
	// the top-level agent: a sub-agent reports to its dispatcher, which
	// decides what the machine is told.
	if !isSubAgent {
		allTools = append(allTools, tools.NewPeerTool())
	}

	if len(c.cfg.Config().Verification.Rules) > 0 {
		verifier, err := c.verificationToolFor(store)
		if err != nil {
			return nil, err
		}
		allTools = append(allTools, verifier)
	}

	// Question tool is interactive-only and not available to sub-agents.
	if !isSubAgent && c.interactive {
		allTools = append(allTools, tools.NewQuestionTool(c.questions))
	}

	// Durable memory: surfaced to every agent whose AllowedTools list
	// includes it. The default task/fast agents resolve to a subagent tool
	// set that excludes it, so by default only the orchestrator writes
	// memory; a user-defined subagent opts in by listing the tool.
	if c.memoryEnabled() {
		allTools = append(allTools, tools.NewMemoryTool(c.memory))
	}

	// Add LSP tools if user has configured LSPs or auto_lsp is enabled (nil or true).
	if len(c.cfg.Config().LSP) > 0 || c.cfg.Config().Options.AutoLSPEnabled() {
		allTools = append(allTools, tools.NewLSPTool(manager, c.history, c.filetracker, c.presence, store.WorkingDir()))
	}

	if len(c.cfg.Config().MCP) > 0 {
		allTools = append(
			allTools,
			tools.NewMCPResourceTool(c.cfg),
		)
	}

	var filteredTools []fantasy.AgentTool
	for _, tool := range allTools {
		if slices.Contains(agent.AllowedTools, tool.Info().Name) {
			filteredTools = append(filteredTools, tool)
		}
	}
	if !isSubAgent {
		var prewarm *func(string)
		if slices.ContainsFunc(filteredTools, func(t fantasy.AgentTool) bool { return t.Info().Name == tools.ShellToolName }) {
			workingDir, agentID := store.WorkingDir(), agent.ID
			f := func(sessionID string) { tools.PrewarmShell(workingDir, agentID, sessionID, c.questions) }
			prewarm = &f
		}
		c.shellPrewarm.Store(prewarm)
	}

	// Tool search: servers whose tools are defer-loaded are hidden
	// behind a search tool instead of being expanded. Only the top-level
	// agent defers: sub-agents would have no way to load what they find
	// (their dispatch is one shot), and curated AllowedMCP lists already
	// bound the context cost.
	var deferredServers map[string]bool
	if !isSubAgent {
		deferredServers = c.deferredMCPServers(agent)
	}

	for _, tool := range tools.GetMCPTools(store, store.WorkingDir()) {
		if deferredServers[tool.MCP()] && !c.mcpToolExpanded(tool.MCP(), tool.MCPToolName()) {
			continue
		}
		if agent.AllowedMCP == nil {
			// No MCP restrictions
			filteredTools = append(filteredTools, tool)
			continue
		}
		if len(agent.AllowedMCP) == 0 {
			// No MCPs allowed
			slog.Debug("No MCPs allowed", "tool", tool.Name(), "agent", agent.Name)
			break
		}

		for mcp, tools := range agent.AllowedMCP {
			if mcp != tool.MCP() {
				continue
			}
			if len(tools) == 0 || slices.Contains(tools, tool.MCPToolName()) {
				filteredTools = append(filteredTools, tool)
				break
			}
			slog.Debug("MCP not allowed", "tool", tool.Name(), "agent", agent.Name)
		}
	}
	for _, server := range slices.Sorted(maps.Keys(deferredServers)) {
		filteredTools = append(filteredTools, &mcpSearchTool{server: server, coord: c})
	}

	// Extension tools bypass AllowedTools the same way MCP tools do:
	// their names are not knowable when an agent's allow list is
	// written, and an extension is user-authored config, so installing
	// one is the opt-in.
	filteredTools = append(filteredTools, c.extensions.Tools()...)

	// The timer and wait tools are plumbing: every agent, sub-agents
	// included, can arm a timer and wait for background work whatever its
	// allow list says, and their names are never written in one.
	filteredTools = append(filteredTools, tools.NewTimerTool(c), tools.NewWaitTool(c))

	// Skills defer the same way: only their names ride in the context,
	// behind a search that hands over a trigger and then the SKILL.md
	// itself. Sub-agents keep the inline <available_skills> list -- a
	// dispatch is one short run, usually pinned to its own skills, so a
	// search hop there would cost more than the list does.
	if !isSubAgent && c.modelInvocableSkillCount() > 0 {
		filteredTools = append(filteredTools, &skillSearchTool{coord: c})
	}

	// The list is complete here, and everything below it -- the sort, the
	// hook wrap, the deferral -- should
	// see only tools the provider will accept. MCP and extension names
	// are the ones that can be unusable; see validateToolNames.
	filteredTools = validateToolNames(filteredTools)

	slices.SortFunc(filteredTools, func(a, b fantasy.AgentTool) int {
		return strings.Compare(a.Info().Name, b.Info().Name)
	})

	// Wrap tools with hook interception for every agent, sub-agents
	// included: they call the same toolset as the top-level agent, so a
	// PreToolUse policy has to see their calls to mean anything. A hook
	// fired from inside a sub-agent sees the child session's ID, which is
	// what distinguishes the call in the payload.
	filteredTools = workspace.directories.WrapTools(filteredTools)
	// Innermost on purpose: a failed call becomes an error result the
	// model reads and corrects, and the hook wrap above sees that result
	// like any other.
	filteredTools = wrapToolsResilient(filteredTools)
	filteredTools = wrapToolsWithHooks(filteredTools, c.hooks, c.queueArrivalEpoch)

	// The long tail of built-in tools waits behind tool_search until the
	// model asks for it; see deferredBuiltinTools.
	filteredTools = c.deferBuiltinTools(filteredTools, isSubAgent)

	return filteredTools, nil
}

// TODO: when we support multiple agents we need to change this so that we pass in the agent specific model config
func (c *coordinator) buildAgentModels(ctx context.Context, isSubAgent bool) (Model, Model, error) {
	large, err := c.buildNamedModel(ctx, config.SelectedModelTypeLarge, isSubAgent)
	if err != nil {
		return Model{}, Model{}, err
	}
	small, err := c.buildNamedModel(ctx, config.SelectedModelTypeSmall, true)
	if err != nil {
		return Model{}, Model{}, err
	}
	return large, small, nil
}

func (c *coordinator) buildAnthropicProvider(baseURL, apiKey string, headers map[string]string, providerID catalog.InferenceProvider, disableHTTP2 bool) (fantasy.Provider, error) {
	var opts []anthropic.Option

	switch {
	case strings.HasPrefix(apiKey, "Bearer "):
		headers["Authorization"] = apiKey
	case providerID == catalog.InferenceProviderMiniMax || providerID == catalog.InferenceProviderMiniMaxChina:
		headers["Authorization"] = "Bearer " + apiKey
	case apiKey != "":
		// X-Api-Key header
		opts = append(opts, anthropic.WithAPIKey(apiKey))
	}

	if len(headers) > 0 {
		opts = append(opts, anthropic.WithHeaders(headers))
	}

	if baseURL != "" {
		opts = append(opts, anthropic.WithBaseURL(baseURL))
	}

	// Anthropic-compatible gateways speak the wire format, not every field
	// of it, so the per-tool flag goes only to Anthropic itself.
	if providerID == catalog.InferenceProviderAnthropic {
		opts = append(opts, anthropic.WithEagerToolInputStreaming())
	}

	opts = append(opts, anthropic.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug, disableHTTP2)))
	return anthropic.New(opts...)
}

func (c *coordinator) buildOpenaiProvider(baseURL, apiKey string, headers map[string]string, disableHTTP2 bool) (fantasy.Provider, error) {
	opts := []openai.Option{
		openai.WithAPIKey(apiKey),
		openai.WithUseResponsesAPI(),
	}
	opts = append(opts, openai.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug, disableHTTP2)))
	if len(headers) > 0 {
		opts = append(opts, openai.WithHeaders(headers))
	}
	if baseURL != "" {
		opts = append(opts, openai.WithBaseURL(baseURL))
	}
	return openai.New(opts...)
}

func (c *coordinator) buildOpenrouterProvider(_, apiKey string, headers map[string]string, disableHTTP2 bool) (fantasy.Provider, error) {
	opts := []openrouter.Option{
		openrouter.WithAPIKey(apiKey),
	}
	opts = append(opts, openrouter.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug, disableHTTP2)))
	if len(headers) > 0 {
		opts = append(opts, openrouter.WithHeaders(headers))
	}
	return openrouter.New(opts...)
}

func (c *coordinator) buildVercelProvider(_, apiKey string, headers map[string]string, disableHTTP2 bool) (fantasy.Provider, error) {
	opts := []vercel.Option{
		vercel.WithAPIKey(apiKey),
	}
	opts = append(opts, vercel.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug, disableHTTP2)))
	if len(headers) > 0 {
		opts = append(opts, vercel.WithHeaders(headers))
	}
	return vercel.New(opts...)
}

func (c *coordinator) buildOpenaiCompatProvider(baseURL, apiKey string, headers map[string]string, extraBody map[string]any, providerID catalog.InferenceProvider, wire catalog.Type, isSubAgent, disableHTTP2 bool) (fantasy.Provider, error) {
	opts := []openaicompat.Option{
		openaicompat.WithBaseURL(baseURL),
		openaicompat.WithAPIKey(apiKey),
	}
	if wire == catalog.TypeOpenAI {
		opts = append(opts, openaicompat.WithName(openai.Name))
	}

	// Set HTTP client based on provider and debug mode.
	var httpClient *http.Client
	switch {
	case providerID == catalog.InferenceProviderCopilot:
		opts = append(
			opts,
			openaicompat.WithUseResponsesAPI(),
			openaicompat.WithResponsesAPIFunc(catalog.ResponsesAPIRouter(catalog.InferenceProviderCopilot)),
		)
		httpClient = copilot.NewClient(isSubAgent, c.cfg.Config().Options.Debug)

	case wire == catalog.TypeOpenAI:
		opts = append(
			opts,
			openaicompat.WithUseResponsesAPI(),
			openaicompat.WithResponsesAPIFunc(func(string) bool { return true }),
		)
		fallthrough

	default:
		httpClient = log.NewProviderHTTPClient(c.cfg.Config().Options.Debug, disableHTTP2)
	}
	opts = append(opts, openaicompat.WithHTTPClient(httpClient))

	if len(headers) > 0 {
		opts = append(opts, openaicompat.WithHeaders(headers))
	}

	for extraKey, extraValue := range extraBody {
		opts = append(opts, openaicompat.WithSDKOptions(openaisdk.WithJSONSet(extraKey, extraValue)))
	}

	return openaicompat.New(opts...)
}

func (c *coordinator) buildAzureProvider(baseURL, apiKey string, headers map[string]string, options map[string]string, disableHTTP2 bool) (fantasy.Provider, error) {
	opts := []azure.Option{
		azure.WithBaseURL(baseURL),
		azure.WithAPIKey(apiKey),
		azure.WithUseResponsesAPI(),
	}
	opts = append(opts, azure.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug, disableHTTP2)))
	if apiVersion := options[config.ProviderParamAPIVersion]; apiVersion != "" {
		opts = append(opts, azure.WithAPIVersion(apiVersion))
	}
	if len(headers) > 0 {
		opts = append(opts, azure.WithHeaders(headers))
	}

	return azure.New(opts...)
}

func (c *coordinator) buildBedrockProvider(apiKey string, headers map[string]string, options map[string]string, disableHTTP2 bool) (fantasy.Provider, error) {
	opts := []bedrock.Option{
		bedrock.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug, disableHTTP2)),
	}
	if len(headers) > 0 {
		opts = append(opts, bedrock.WithHeaders(headers))
	}

	switch {
	case apiKey != "":
		opts = append(opts, bedrock.WithAPIKey(apiKey))
	case os.Getenv("AWS_BEARER_TOKEN_BEDROCK") != "":
		opts = append(opts, bedrock.WithAPIKey(os.Getenv("AWS_BEARER_TOKEN_BEDROCK")))
	default:
		// Skip, let the SDK do authentication.
	}

	if region := options[config.ProviderParamRegion]; region != "" {
		opts = append(opts, bedrock.WithRegion(region))
	}
	if profile := options[config.ProviderParamProfile]; profile != "" {
		opts = append(opts, bedrock.WithProfile(profile))
	}

	return bedrock.New(opts...)
}

func (c *coordinator) buildGoogleProvider(baseURL, apiKey string, headers map[string]string, disableHTTP2 bool) (fantasy.Provider, error) {
	opts := []google.Option{
		google.WithBaseURL(baseURL),
		google.WithAPIVersion(catalog.GeminiAPIVersion),
		google.WithGeminiAPIKey(apiKey),
		google.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug, disableHTTP2)),
	}
	if len(headers) > 0 {
		opts = append(opts, google.WithHeaders(headers))
	}
	return google.New(opts...)
}

func (c *coordinator) buildGoogleVertexProvider(headers map[string]string, options map[string]string, disableHTTP2 bool) (fantasy.Provider, error) {
	opts := []google.Option{
		google.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug, disableHTTP2)),
	}
	if len(headers) > 0 {
		opts = append(opts, google.WithHeaders(headers))
	}

	project := options[config.ProviderParamProject]
	location := options[config.ProviderParamLocation]

	opts = append(opts, google.WithVertex(project, location))

	return google.New(opts...)
}

// buildAnthropicVertexProvider builds the anthropic provider for Claude
// models served by Vertex AI, authenticated with the application default
// credentials for the project and location in options.
func (c *coordinator) buildAnthropicVertexProvider(headers map[string]string, options map[string]string, disableHTTP2 bool) (fantasy.Provider, error) {
	opts := []anthropic.Option{
		anthropic.WithVertex(options[config.ProviderParamProject], options[config.ProviderParamLocation]),
		anthropic.WithHTTPClient(log.NewProviderHTTPClient(c.cfg.Config().Options.Debug, disableHTTP2)),
	}
	if len(headers) > 0 {
		opts = append(opts, anthropic.WithHeaders(headers))
	}
	return anthropic.New(opts...)
}

// wireFamily names the protocol a call to modelID on providerCfg is sent
// in. buildProvider builds the fantasy provider for it and
// getProviderOptions writes the option format it reads, so the two always
// agree. It is the provider's type except where the provider serves the
// model over another protocol: a catalog model carrying its own Wire is
// served over that protocol, Vertex AI serves Claude models in the
// Anthropic format and the rest in Google's, and the known custom
// providers (litellm, llamacpp, lmstudio, ollama, omlx) speak
// OpenAI-compat.
func wireFamily(providerCfg config.ProviderConfig, modelID string) catalog.Type {
	if router := catalog.ResponsesAPIRouter(providerCfg.ID); router != nil && router(modelID) {
		return catalog.TypeOpenAI
	}

	if m, ok := findCatalogModel(providerCfg, modelID); ok && m.Wire != "" {
		return m.Wire
	}

	switch t := providerCfg.Type; {
	case t == catalog.TypeVertexAI:
		if strings.Contains(modelID, "anthropic") || strings.Contains(modelID, "claude") {
			return catalog.TypeAnthropic
		}
		return catalog.TypeGoogle
	case discover.IsKnownCustomProvider(string(t)):
		return catalog.TypeOpenAICompat
	default:
		return t
	}
}

func (c *coordinator) isAnthropicThinking(model config.SelectedModel) bool {
	if model.Think {
		return true
	}
	opts, err := anthropic.ParseOptions(model.ProviderOptions)
	return err == nil && opts.Thinking != nil
}

// buildNamedModel builds the large or small model selected in config. Errors
// distinguish the two so callers and tests can tell which model failed.
func (c *coordinator) buildNamedModel(ctx context.Context, modelType config.SelectedModelType, isSubAgent bool) (Model, error) {
	isSmall := modelType == config.SelectedModelTypeSmall
	selModel, ok := c.cfg.Config().Models[modelType]
	if !ok {
		if isSmall {
			return Model{}, errSmallModelNotSelected
		}
		return Model{}, errLargeModelNotSelected
	}
	providerCfg, ok := c.cfg.Config().Providers.Get(selModel.Provider)
	if !ok {
		if isSmall {
			return Model{}, errSmallModelProviderNotConfigured
		}
		return Model{}, errLargeModelProviderNotConfigured
	}
	catalogModel, ok := findCatalogModel(providerCfg, selModel.Model)
	if !ok {
		if isSmall {
			return Model{}, errSmallModelNotFound
		}
		return Model{}, errLargeModelNotFound
	}
	return c.buildModel(ctx, providerCfg, selModel, catalogModel, isSubAgent)
}

func (c *coordinator) buildProvider(providerCfg config.ProviderConfig, model config.SelectedModel, isSubAgent bool) (fantasy.Provider, error) {
	headers := maps.Clone(providerCfg.ExtraHeaders)
	if headers == nil {
		headers = make(map[string]string)
	}

	wire := wireFamily(providerCfg, model.Model)

	// handle special headers for anthropic
	if wire == catalog.TypeAnthropic && c.isAnthropicThinking(model) {
		if v, ok := headers["anthropic-beta"]; ok {
			headers["anthropic-beta"] = v + ",interleaved-thinking-2025-05-14"
		} else {
			headers["anthropic-beta"] = "interleaved-thinking-2025-05-14"
		}
	}

	if providerCfg.APIKeyResolutionError != nil {
		return nil, fmt.Errorf("failed to resolve API key for provider %s", providerCfg.ID)
	}
	apiKey := providerCfg.ResolvedAPIKey
	endpoint := providerCfg.BaseURL
	if m, ok := findCatalogModel(providerCfg, model.Model); ok && m.APIEndpoint != "" {
		endpoint = m.APIEndpoint
	}
	baseURL, err := c.cfg.Resolve(endpoint)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve base URL for provider %s: %w", providerCfg.ID, err)
	}

	switch wire {
	case openai.Name:
		if providerCfg.Type == catalog.TypeOpenAICompat {
			return c.buildOpenaiCompatProvider(baseURL, apiKey, headers, providerCfg.ExtraBody, providerCfg.ID, wire, isSubAgent, providerCfg.DisableHTTP2)
		}
		return c.buildOpenaiProvider(baseURL, apiKey, headers, providerCfg.DisableHTTP2)
	case anthropic.Name:
		switch providerCfg.Type {
		case catalog.TypeAnthropic:
		case catalog.TypeVertexAI:
			return c.buildAnthropicVertexProvider(headers, providerCfg.ExtraParams, providerCfg.DisableHTTP2)
		default:
			baseURL = strings.TrimSuffix(baseURL, "/v1")
		}
		return c.buildAnthropicProvider(baseURL, apiKey, headers, providerCfg.ID, providerCfg.DisableHTTP2)
	case openrouter.Name:
		return c.buildOpenrouterProvider(baseURL, apiKey, headers, providerCfg.DisableHTTP2)
	case vercel.Name:
		return c.buildVercelProvider(baseURL, apiKey, headers, providerCfg.DisableHTTP2)
	case azure.Name:
		return c.buildAzureProvider(baseURL, apiKey, headers, providerCfg.ExtraParams, providerCfg.DisableHTTP2)
	case bedrock.Name:
		return c.buildBedrockProvider(apiKey, headers, providerCfg.ExtraParams, providerCfg.DisableHTTP2)
	case google.Name:
		if providerCfg.Type == catalog.TypeVertexAI {
			return c.buildGoogleVertexProvider(headers, providerCfg.ExtraParams, providerCfg.DisableHTTP2)
		}
		return c.buildGoogleProvider(strings.TrimSuffix(baseURL, "/"+catalog.GeminiAPIVersion), apiKey, headers, providerCfg.DisableHTTP2)
	case openaicompat.Name:
		if catalog.IsZAI(providerCfg.ID) {
			// Clone before adding: providerCfg is a copy, but its map is
			// shared with the config store and with sub-agent builds
			// running in parallel.
			extra := maps.Clone(providerCfg.ExtraBody)
			if extra == nil {
				extra = map[string]any{}
			}
			extra["tool_stream"] = true
			providerCfg.ExtraBody = extra
		}
		return c.buildOpenaiCompatProvider(baseURL, apiKey, headers, providerCfg.ExtraBody, providerCfg.ID, wire, isSubAgent, providerCfg.DisableHTTP2)
	default:
		return nil, fmt.Errorf("provider type not supported: %q", providerCfg.Type)
	}
}

// BeginAccepted reserves an accept slot for sessionID on the active
// agent and returns the ownership handle. It is the fire-and-forget
// dispatch path's only way to mark a run as accepted-but-not-yet-active
// so a cancel arriving before the run registers in activeRequests is not
// lost.
func (c *coordinator) BeginAccepted(sessionID string) *AcceptedRun {
	return c.currentAgent.BeginAccepted(sessionID)
}

func (c *coordinator) Cancel(sessionID string) {
	c.subagentRuns.cancelDescendants(sessionID)
	// Background jobs belong to the session that started them: a
	// cancelled turn leaves no job running and nothing to collect.
	c.jobs.cancelSession(sessionID)
	// Primed timers belong to it too: a cancelled turn leaves none
	// armed to fire into it, and each keeps a result to collect.
	c.timers.cancelSession(sessionID)
	// Running subagents live on ad-hoc SessionAgents, invisible to
	// currentAgent's activeRequests — cancel them via the registry keyed by
	// child session ID. A child session has no queued or accepted state on
	// the coder agent, so there is nothing further to do for it.
	if c.subagentRuns.cancel(sessionID) {
		return
	}
	c.currentAgent.Cancel(sessionID)
}

func (c *coordinator) CancelAll() {
	// Running subagents live on ad-hoc SessionAgents, invisible to
	// currentAgent's activeRequests — cancel each one via the registry (a
	// snapshot, so this is safe against concurrent Del calls from finishing
	// runs) before falling through to the coder agent's own bookkeeping.
	c.subagentRuns.cancelAll()
	c.jobs.cancelAll()
	c.timers.cancelAll()
	c.currentAgent.CancelAll()
	// The cancelled background runs still finish on their own goroutines:
	// they record their result and an isolated one exports its worktree.
	// Wait for that, bounded by the export's own limit plus room for the
	// rest of the unwind, so a caller about to close the database does
	// not cut it off; a run stuck past that is not waited for forever.
	if !c.background.wait(backgroundUnwindTimeout) {
		slog.Warn("Background agents still unwinding after cancel; not waiting further", "waited", backgroundUnwindTimeout)
	}
}

// backgroundUnwindTimeout is how long CancelAll waits for cancelled
// background runs to finish unwinding.
const backgroundUnwindTimeout = worktreeFinishTimeout + 15*time.Second

func (c *coordinator) ClearQueue(sessionID string) {
	c.currentAgent.ClearQueue(sessionID)
}

func (c *coordinator) IsBusy() bool {
	return c.currentAgent.IsBusy()
}

func (c *coordinator) IsSessionBusy(sessionID string) bool {
	// Running subagents live on ad-hoc SessionAgents, invisible to
	// currentAgent's own request tracking — check the registry first,
	// mirroring Cancel's per-session lookup, so a caller polling a child
	// session's busy state (e.g. Backend.GetAgentSession) doesn't see it
	// reported idle while the subagent is still running.
	if c.subagentRuns.isRunning(sessionID) {
		return true
	}
	return c.currentAgent.IsSessionBusy(sessionID)
}

func (c *coordinator) Model() Model {
	return c.currentAgent.Model()
}

// fingerprint is an FNV-1a hash under construction. It gives the
// generation caches allocation-free keys over strings and small structs:
// modelToolGeneration folds the live inputs of the model and tool builds
// into one, and the media decode cache keys payloads by theirs.
type fingerprint uint64

const (
	fnvOffset64 uint64 = 14695981039346656037
	fnvPrime64  uint64 = 1099511628211
)

func newFingerprint() fingerprint { return fingerprint(fnvOffset64) }

func (f fingerprint) addString(s string) fingerprint {
	h := uint64(f)
	for i := 0; i < len(s); i++ {
		h = (h ^ uint64(s[i])) * fnvPrime64
	}
	return fingerprint(h)
}

func (f fingerprint) addUint64(v uint64) fingerprint {
	h := uint64(f)
	for range 8 {
		h = (h ^ (v & 0xff)) * fnvPrime64
		v >>= 8
	}
	return fingerprint(h)
}

func (f fingerprint) addInt(v int) fingerprint     { return f.addUint64(uint64(v)) }
func (f fingerprint) addInt64(v int64) fingerprint { return f.addUint64(uint64(v)) }

func (f fingerprint) addBool(b bool) fingerprint {
	if b {
		return f.addUint64(1)
	}
	return f.addUint64(0)
}

// modelToolGen captures every live input the UpdateModels rebuilds read,
// in one comparable value. cfg rides by pointer identity: the config
// store publishes copy-on-write Configs, so a swapped pointer means
// something changed and an unchanged pointer means nothing did. The two
// fingerprints cover state that lives outside that swap: provider
// credentials written in place into the shared Providers map, the MCP
// tool registry, the tool-search expansions, and the live subagent and
// skill sets. forceModelRebuild marks a provider whose credentials are
// refreshed by a command outside the config store, where no fingerprint
// can see the change.
type modelToolGen struct {
	cfg               *config.Config
	models            fingerprint
	tools             fingerprint
	forceModelRebuild bool
}

// modelToolGeneration fingerprints what the next model and tool rebuild
// would consume. It is called once per turn; every walk below is over
// small maps and slices, far cheaper than the provider builds and the
// palette assembly it lets UpdateModels skip.
func (c *coordinator) modelToolGeneration() modelToolGen {
	cfg := c.cfg.Config()
	gen := modelToolGen{cfg: cfg, models: newFingerprint()}

	// Models: the two selections plus the build inputs of the providers
	// they point at. Credentials are hashed rather than left to the
	// config pointer: OAuth refreshes and API-key re-resolutions write
	// them into the shared Providers map in place, which no config swap
	// announces. A provider whose aws_auth_refresh command rotates
	// credentials behind the store gets an unconditional rebuild.
	for _, modelType := range []config.SelectedModelType{
		config.SelectedModelTypeLarge,
		config.SelectedModelTypeSmall,
	} {
		sel, ok := cfg.Models[modelType]
		gen.models = gen.models.addSelectedModel(sel, ok)
		if !ok || cfg.Providers == nil {
			continue
		}
		if p, ok := cfg.Providers.Get(sel.Provider); ok {
			gen.models = gen.models.addProviderBuildInputs(p)
			gen.forceModelRebuild = gen.forceModelRebuild || p.AWSAuthRefresh != ""
		}
	}

	// Tool palette: everything buildTools composes from live state
	// rather than from the config snapshot.
	tools := newFingerprint()

	// The dispatcher tool bakes the subagent_type enum in at build time;
	// its lines are the same ones describeSubagentForEnum feeds it.
	var subagents strings.Builder
	for _, sa := range c.activeSubagentsList() {
		subagents.WriteString(describeSubagentForEnum(sa))
		subagents.WriteByte('\n')
	}
	tools = tools.addString(subagents.String())

	// The skill_search tool appears only when the live skill set has a
	// model-invocable entry.
	tools = tools.addInt(c.modelInvocableSkillCount())

	// MCP tools and the deferred-server set come from the registry,
	// which fills in asynchronously after the config is loaded.
	tools = c.fingerprintMCPRegistry(tools)

	// tool_search expansions unhide deferred tools on the next rebuild.
	tools = c.fingerprintExpandedTools(tools)

	// Extension tools join the palette from the live host.
	for _, tool := range c.extensions.Tools() {
		tools = tools.addString(tool.Info().Name)
	}
	gen.tools = tools

	return gen
}

// fingerprintMCPRegistry mixes the MCP registry's server and tool names
// into f. Names are sorted because the registry map iterates in random
// order; the fingerprint must not. Tool schemas ride by pointer to the
// live registry entry, so only the set of names can change composition.
func (c *coordinator) fingerprintMCPRegistry(f fingerprint) fingerprint {
	type serverTools struct {
		name  string
		tools []string
	}
	var servers []serverTools
	for name, list := range mcp.Tools() {
		st := serverTools{name: name, tools: make([]string, 0, len(list))}
		for _, tool := range list {
			st.tools = append(st.tools, tool.Name)
		}
		slices.Sort(st.tools)
		servers = append(servers, st)
	}
	slices.SortFunc(servers, func(a, b serverTools) int {
		return strings.Compare(a.name, b.name)
	})
	for _, st := range servers {
		f = f.addString(st.name)
		f = f.addInt(len(st.tools))
		for _, name := range st.tools {
			f = f.addString(name)
		}
	}
	return f
}

// fingerprintExpandedTools mixes the tool_search expansion state into f:
// which MCP servers have loaded tools, by name, and which deferred
// built-ins have been surfaced. Entries only ever grow, so a changed
// fingerprint means the palette would now include more.
func (c *coordinator) fingerprintExpandedTools(f fingerprint) fingerprint {
	type expandedServer struct {
		name  string
		tools []string
	}
	var servers []expandedServer
	for server, loaded := range c.expandedMCPTools.Seq2() {
		names := slices.Sorted(maps.Keys(loaded))
		servers = append(servers, expandedServer{name: server, tools: names})
	}
	slices.SortFunc(servers, func(a, b expandedServer) int {
		return strings.Compare(a.name, b.name)
	})
	for _, st := range servers {
		f = f.addString(st.name)
		f = f.addInt(len(st.tools))
		for _, name := range st.tools {
			f = f.addString(name)
		}
	}

	var builtins []string
	for name := range c.expandedBuiltins.Seq2() {
		builtins = append(builtins, name)
	}
	slices.Sort(builtins)
	for _, name := range builtins {
		f = f.addString(name)
	}
	return f
}

// addSelectedModel mixes a model selection into f.
func (f fingerprint) addSelectedModel(sel config.SelectedModel, ok bool) fingerprint {
	f = f.addBool(ok)
	if !ok {
		return f
	}
	f = f.addString(string(sel.Provider))
	f = f.addString(sel.Model)
	f = f.addString(sel.ReasoningEffort)
	f = f.addBool(sel.Think)
	f = f.addInt64(sel.MaxTokens)
	for _, key := range slices.Sorted(maps.Keys(sel.ProviderOptions)) {
		f = f.addString(key)
		f = f.addString(fmt.Sprint(sel.ProviderOptions[key]))
	}
	return f
}

// addProviderBuildInputs mixes the provider fields the provider build
// consumes into f.
func (f fingerprint) addProviderBuildInputs(p config.ProviderConfig) fingerprint {
	f = f.addString(string(p.ID))
	f = f.addString(string(p.Type))
	f = f.addString(p.APIKey)
	f = f.addString(p.ResolvedAPIKey)
	f = f.addBool(p.APIKeyResolutionError != nil)
	f = f.addString(p.BaseURL)
	f = f.addBool(p.DisableHTTP2)
	f = f.addBool(p.FlatRate)
	if p.OAuthToken != nil {
		f = f.addBool(true)
		f = f.addString(p.OAuthToken.AccessToken)
		f = f.addInt64(p.OAuthToken.ExpiresAt)
	} else {
		f = f.addBool(false)
	}
	for _, key := range slices.Sorted(maps.Keys(p.ExtraHeaders)) {
		f = f.addString(key)
		f = f.addString(p.ExtraHeaders[key])
	}
	for _, key := range slices.Sorted(maps.Keys(p.ExtraParams)) {
		f = f.addString(key)
		f = f.addString(p.ExtraParams[key])
	}
	for _, key := range slices.Sorted(maps.Keys(p.ExtraBody)) {
		f = f.addString(key)
		f = f.addString(fmt.Sprint(p.ExtraBody[key]))
	}
	return f
}

func (c *coordinator) UpdateModels(ctx context.Context) error {
	// Clear the subagent model cache so that any stale LanguageModel instances
	// (built against the old config) are not reused after a config reload.
	c.subagentModelCache.Reset(make(map[subagentModelKey]Model))

	// The two builds below are memoized per generation: a turn whose
	// config, provider credentials, MCP registry, subagent set and
	// tool-search expansions are all unchanged reuses the models and
	// palette already installed on the agent. The lock makes the
	// check-and-store one decision for concurrent callers (the turn path
	// and the server handlers): a loser waits out the winner's build and
	// then takes the shared result.
	gen := c.modelToolGeneration()

	c.rebuildGenMu.Lock()
	defer c.rebuildGenMu.Unlock()

	modelsStale := !c.rebuildGenValid || c.rebuildGen != gen || gen.forceModelRebuild
	toolsStale := !c.rebuildGenValid || c.rebuildGen != gen

	if modelsStale {
		// build the models again so we make sure we get the latest config
		large, small, err := c.buildAgentModels(ctx, false)
		if err != nil {
			return err
		}
		c.currentAgent.SetModels(large, small)
		c.rebuildLarge = large
		c.modelEpoch.Add(1)
	}

	if toolsStale {
		agentCfg, ok := c.cfg.Config().Agents[config.AgentCoder]
		if !ok {
			return errCoderAgentNotConfigured
		}

		tools, err := c.buildTools(ctx, agentCfg, false, nil)
		if err != nil {
			return err
		}
		c.currentAgent.SetTools(tools)
	}

	// Stored only after both builds succeed, so a failed turn rebuilds on
	// the next one instead of caching a half-updated state.
	c.rebuildGen = gen
	c.rebuildGenValid = true

	c.refreshCoderSystemPrompt(ctx, c.rebuildLarge)
	return nil
}

// refreshCoderSystemPrompt rebuilds the coder system prompt when the
// active subagent set or the durable-memory index changed since the
// prompt was last built, so the <available_subagents> block tracks
// Library reloads like the subagent_type enum (rebuilt by buildTools
// above) and the dispatch lookup already do, and the memory index tracks
// saves and deletes from earlier turns. UpdateModels runs at the start
// of every turn, and the rebuild is skipped when nothing changed, so the
// steady-state cost is two string compares (plus one small memory query).
// A rebuild failure keeps the previous prompt and only logs — matching
// the pre-refresh behavior of serving a stale snapshot.
func (c *coordinator) refreshCoderSystemPrompt(ctx context.Context, model Model) {
	xml := subagents.ToPromptXML(c.activeSubagentsList())
	memEnabled := c.memoryEnabled()
	memIndex := c.renderMemoryIndex(ctx)

	// The compare, the SetSystemPrompt and the store are one critical section.
	// Releasing the lock across the rebuild lets two concurrent refreshes both
	// see a difference and install their prompts in completion order: the older
	// subagent list can land last and then be recorded as current, so every
	// later call short-circuits on "unchanged" and never corrects it. The
	// serialized loser re-reads the stored value and returns immediately, so
	// the cost is one redundant wait rather than a duplicate build.
	c.subagentPromptXMLMu.Lock()
	defer c.subagentPromptXMLMu.Unlock()
	if xml == c.subagentPromptXML && memEnabled == c.memoryInPrompt && memIndex == c.memoryIndex {
		return
	}

	promptOpts := []prompt.Option{
		prompt.WithWorkingDir(c.cfg.WorkingDir()),
		prompt.WithAvailableSubagentsXML(xml),
	}
	if c.modelInvocableSkillCount() > 0 {
		promptOpts = append(promptOpts, prompt.WithSkillSearch(true))
	}
	if memEnabled {
		promptOpts = append(promptOpts, prompt.WithMemoryEnabled(true))
		if memIndex != "" {
			promptOpts = append(promptOpts, prompt.WithMemoryIndex(memIndex))
		}
	}
	pr, err := coderPrompt(promptOpts...)
	if err != nil {
		slog.Warn("Failed to rebuild coder prompt after subagent reload", "error", err)
		return
	}
	systemPrompt, err := pr.Build(ctx, model.Model.Provider(), model.Model.Model(), c.cfg)
	if err != nil {
		slog.Warn("Failed to rebuild coder system prompt after subagent reload", "error", err)
		return
	}
	c.currentAgent.SetSystemPrompt(systemPrompt)
	c.subagentPromptXML = xml
	c.memoryInPrompt = memEnabled
	c.memoryIndex = memIndex
}

// memoryEnabled reports whether the durable-memory feature is active.
// A nil service (no database wired, e.g. in tests) disables it regardless
// of config.
func (c *coordinator) memoryEnabled() bool {
	return c.memory != nil && c.cfg.Config().Options.Memory.IsEnabled()
}

// renderMemoryIndex loads the durable-memory index for the system
// prompt, honoring the configured character budget. Empty when the
// feature is off, the store is empty, or the query fails (logged; the
// memory block still renders with its empty-store notice while the
// feature is enabled).
func (c *coordinator) renderMemoryIndex(ctx context.Context) string {
	if !c.memoryEnabled() {
		return ""
	}
	budget := c.cfg.Config().Options.Memory.GetIndexBudget()
	index, err := c.memory.Index(ctx, budget)
	if err != nil {
		slog.Warn("Failed to load memory index", "error", err)
		return ""
	}
	return index
}

func (c *coordinator) QueuedPrompts(sessionID string) int {
	return c.currentAgent.QueuedPrompts(sessionID)
}

func (c *coordinator) QueuedPromptsList(sessionID string) []string {
	return c.currentAgent.QueuedPromptsList(sessionID)
}

func (c *coordinator) Summarize(ctx context.Context, sessionID, instructions string) error {
	providerCfg, ok := c.cfg.Config().Providers.Get(c.currentAgent.Model().ModelCfg.Provider)
	if !ok {
		return errModelProviderNotConfigured
	}

	if err := c.refreshTokenIfExpired(ctx, providerCfg); err != nil {
		slog.Error("Failed to refresh OAuth2 token before summarize. Proceeding with existing token.", "error", err)
	}

	// Auth failures during summarize flow through fantasy's OnAuthRefresh,
	// the same path used by regular turns.
	return c.currentAgent.Summarize(ctx, sessionID, withPromptCacheKey(sessionID, getProviderOptions(c.currentAgent.Model(), providerCfg)), c.makeAuthRefreshCallback(providerCfg), instructions)
}

// GenerateTitle generates a session title using the current agent.
func (c *coordinator) GenerateTitle(ctx context.Context, sessionID, prompt string) {
	if c.currentAgent == nil {
		return
	}
	c.currentAgent.GenerateTitle(ctx, sessionID, prompt)
}

// refreshTokenIfExpired proactively refreshes the OAuth token if it has expired.
func (c *coordinator) refreshTokenIfExpired(ctx context.Context, providerCfg config.ProviderConfig) error {
	if providerCfg.OAuthToken == nil || !providerCfg.OAuthToken.IsExpired() {
		return nil
	}
	slog.Debug("Token needs to be refreshed", "provider", providerCfg.ID)
	return c.refreshOAuth2Token(ctx, providerCfg)
}

// retryAfterUnauthorized attempts to refresh credentials after an auth error
// and returns nil if the request should be retried. For OAuth providers whose
// refresh token is revoked, and for Bedrock providers whose AWS SSO session
// has expired, it triggers interactive re-authentication and blocks until the
// user completes it (or the context is cancelled).
func (c *coordinator) retryAfterUnauthorized(ctx context.Context, providerCfg config.ProviderConfig) error {
	switch {
	case providerCfg.OAuthToken != nil:
		slog.Debug("Received 401. Refreshing token and retrying", "provider", providerCfg.ID)
		if err := c.refreshOAuth2Token(ctx, providerCfg); err != nil {
			// If the refresh token was revoked, trigger interactive
			// re-auth and wait for the user to complete it.
			var exchangeErr *oauth.TokenExchangeError
			if c.notify != nil && errors.As(err, &exchangeErr) && exchangeErr.IsRefreshTokenRevoked() {
				slog.Info("Refresh token revoked, waiting for re-authentication", "provider", providerCfg.ID)
				c.notify.Publish(pubsub.CreatedEvent, notify.Notification{
					Type:       notify.TypeReAuthenticate,
					ProviderID: providerCfg.ID,
				})
				return c.waitForInteractiveReauth(ctx, providerCfg.ID)
			}
			return err
		}
		return nil
	case providerCfg.AWSAuthRefresh != "":
		return c.refreshAWSCredentials(ctx, providerCfg)
	case strings.Contains(providerCfg.APIKey, "$"):
		slog.Debug("Received 401. Refreshing API Key template and retrying", "provider", providerCfg.ID)
		return c.refreshApiKeyTemplate(ctx, providerCfg)
	default:
		return nil
	}
}

// errNoInteractiveAuth is returned by an OnAuthRefresh callback when a
// provider needs interactive re-authentication but no notifier is available
// to drive it (e.g. headless runs). Returning it surfaces the original auth
// error rather than retrying.
var errNoInteractiveAuth = errors.New("interactive authentication unavailable")

// waitForInteractiveReauth blocks until interactive re-authentication for the
// provider completes (signalled via SignalAuthComplete) or the context is
// cancelled, then rebuilds models so the next attempt picks up fresh
// credentials. Returns nil when the caller should retry.
func (c *coordinator) waitForInteractiveReauth(ctx context.Context, providerID catalog.InferenceProvider) error {
	// Use a detached context with a generous timeout so the wait survives
	// agent run cancellation. The user needs time to complete browser-based
	// authentication.
	waitCtx, waitCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Minute)
	defer waitCancel()
	slog.Info("Blocking on WaitForTokenChange", "provider", providerID)
	if waitErr := c.cfg.WaitForTokenChange(waitCtx, providerID); waitErr != nil {
		slog.Info("WaitForTokenChange returned error", "provider", providerID, "error", waitErr)
		return waitErr
	}
	// If the original context was cancelled during the wait, fantasy's retry
	// would fail immediately, so surface the cancellation instead.
	if ctx.Err() != nil {
		slog.Warn("Original context cancelled during auth wait, cannot retry",
			"provider", providerID, "ctx_err", ctx.Err())
		return ctx.Err()
	}
	// Rebuild models so ModelProvider picks up the fresh credentials.
	if updateErr := c.UpdateModels(waitCtx); updateErr != nil {
		slog.Error("Failed to update models after re-authentication", "error", updateErr)
		return updateErr
	}
	slog.Info("Models updated, returning nil to retry", "provider", providerID)
	return nil
}

// isUnauthorized reports whether err is an HTTP 401 from a provider.
func isUnauthorized(err error) bool {
	var providerErr *fantasy.ProviderError
	return errors.As(err, &providerErr) && providerErr.StatusCode == http.StatusUnauthorized
}

// makeAuthRefreshCallback returns an OnAuthRefresh callback for fantasy that
// delegates to the coordinator's existing credential refresh logic. Returns
// nil if no refresh mechanism is configured for the provider.
func (c *coordinator) makeAuthRefreshCallback(providerCfg config.ProviderConfig) func(context.Context, *fantasy.ProviderError) error {
	if providerCfg.OAuthToken == nil &&
		!strings.Contains(providerCfg.APIKey, "$") &&
		providerCfg.AWSAuthRefresh == "" {
		return nil
	}
	return func(ctx context.Context, _ *fantasy.ProviderError) error {
		return c.retryAfterUnauthorized(ctx, providerCfg)
	}
}

func (c *coordinator) refreshOAuth2Token(ctx context.Context, providerCfg config.ProviderConfig) error {
	if err := c.cfg.RefreshOAuthToken(ctx, config.ScopeGlobal, providerCfg.ID); err != nil {
		slog.Error("Failed to refresh OAuth token after 401 error", "provider", providerCfg.ID, "error", err)
		return err
	}
	if err := c.UpdateModels(ctx); err != nil {
		return err
	}
	return nil
}

func (c *coordinator) refreshApiKeyTemplate(ctx context.Context, providerCfg config.ProviderConfig) error {
	newAPIKey, err := c.cfg.Resolve(providerCfg.APIKey)
	if err != nil {
		// A resolution error quotes the template the user wrote. That is
		// usually a reference ($ANTHROPIC_API_KEY, a command
		// substitution), but nothing stops a config from inlining the
		// credential itself, and the log outlives the session -- so it
		// is scrubbed on the way out.
		scrubbed, _ := memory.Scrub(err.Error())
		slog.Error("Failed to re-resolve API key after 401 error", "provider", providerCfg.ID, "error", scrubbed)
		return err
	}

	providerCfg.ResolvedAPIKey = newAPIKey
	providerCfg.APIKeyResolutionError = nil
	c.cfg.Config().Providers.Set(providerCfg.ID, providerCfg)

	if err := c.UpdateModels(ctx); err != nil {
		return err
	}
	return nil
}

// DefaultMaxConcurrentSubagents bounds simultaneous sub-agent runs when the
// user has not configured options.max_concurrent_subagents.
//
// The limit exists to stop a runaway dispatch from opening unbounded provider
// streams, not to ration ordinary fan-out — so it is set well above the width
// a real task reaches. A fan-out is usually one branch per changed file or per
// call site, and most of those branches run on the small model, where the cost
// of a wide wave is low and the wall-clock saving is the whole point. A limit
// that forced a 20-file survey into three waves would defeat that, so the
// default is high enough for a survey of that size to run in one.
const DefaultMaxConcurrentSubagents = 24

// maxConcurrentSubagents resolves the configured sub-agent concurrency limit,
// falling back to DefaultMaxConcurrentSubagents. Values below 1 are clamped to
// 1: zero would deadlock every dispatch, and disabling delegation is what
// options.disabled_tools is for.
func maxConcurrentSubagents(store *config.ConfigStore) int {
	if store == nil {
		return DefaultMaxConcurrentSubagents
	}
	opts := store.Config().Options
	if opts == nil || opts.MaxConcurrentSubagents == nil {
		return DefaultMaxConcurrentSubagents
	}
	return max(*opts.MaxConcurrentSubagents, 1)
}

// acquireDispatchSlot blocks until a sub-agent concurrency slot is free or ctx
// is done, returning a release func on success. A nil semaphore means no cap
// (the coordinator was built without one, as in tests), in which case the
// release func is a no-op.
func (c *coordinator) acquireDispatchSlot(ctx context.Context) (release func(), err error) {
	if c.dispatchSem == nil {
		return func() {}, nil
	}
	select {
	case c.dispatchSem <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-c.dispatchSem }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// subagentModel carries the model-selection fields from subagent frontmatter.
// The zero value selects the global large model.
type subagentModel struct {
	Effort   string
	Model    string
	Provider catalog.InferenceProvider
}

// subagentModelKey is the cache key for resolveModelByID results.
type subagentModelKey struct {
	modelID    string
	provider   catalog.InferenceProvider
	isSubAgent bool
}

// subAgentParams holds the parameters for running a sub-agent.
type subAgentParams struct {
	Agent SessionAgent
	// Models is how Agent's models were chosen, so they can be resolved
	// again when a credential refresh replaces the ones it holds.
	Models          subagentModel
	SessionID       string
	AgentMessageID  string
	ToolCallID      string
	Prompt          string
	SessionTitle    string
	AgentName       string
	AgentColor      string
	AgentModel      string
	WorkspaceRoot   string
	FinishWorkspace func(*fantasy.ToolResponse)
	// Resume marks a run that continues a child session instead of starting
	// one: Prompt is harness's own note, and the child's persisted
	// conversation is what gives the provider's cache something to hit.
	Resume bool
	// Background runs the child detached from the dispatching turn: the
	// dispatch tool call returns a handle immediately while the child runs
	// to completion on its own goroutine (see runSubAgentBackground).
	Background bool
	// SessionSetup is an optional callback invoked after session creation
	// but before agent execution, for custom session configuration.
	SessionSetup func(sessionID string)
}

// callTopK returns topK for use on fantasy.Call.TopK, suppressing it where
// topKInExtraBody puts it in the provider options instead: passing it here
// too makes Fantasy emit a spurious "top_k unsupported" warning for every
// turn.
func callTopK(providerCfg config.ProviderConfig, topK *int64) *int64 {
	if topKInExtraBody(providerCfg) {
		return nil
	}
	return topK
}

// runSubAgent runs a sub-agent and handles session management and cost accumulation.
// It creates a sub-session, runs the agent with the given prompt, and propagates
// the cost to the parent session. A blocking dispatch returns the child's final
// output as the tool response; a background dispatch returns a handle immediately
// (see runSubAgentBackground).
func (c *coordinator) runSubAgent(ctx context.Context, params subAgentParams) (resp fantasy.ToolResponse, _ error) {
	// Create sub-session
	agentToolSessionID := session.AgentToolSessionID(params.AgentMessageID, params.ToolCallID)
	session, err := c.sessions.CreateTaskSession(ctx, agentToolSessionID, params.SessionID, params.SessionTitle)
	if err != nil {
		// A tool-error response, not a bare error: dispatches run in
		// parallel batches, and a bare error from any one of them aborts
		// the whole step in fantasy, discarding the sibling dispatches'
		// results. As a tool error the model sees the failure and the
		// turn continues.
		resp = fantasy.NewTextErrorResponse(fmt.Sprintf("Failed to create subagent session: %v", err))
		if params.FinishWorkspace != nil {
			params.FinishWorkspace(&resp)
		}
		return resp, nil
	}

	// Call session setup function if provided
	if params.SessionSetup != nil {
		params.SessionSetup(session.ID)
	}

	if params.Background {
		return c.runSubAgentBackground(ctx, session, params)
	}

	// Make this run individually cancellable by child session ID (see
	// coordinator.Cancel): cancelling runCtx stops only this subagent while
	// the parent turn keeps running. Registered before the runtime announces
	// the child session so anyone who learns the ID can cancel immediately.
	runCtx, cancelRun := context.WithCancel(ctx)
	defer cancelRun()
	defer c.subagentRuns.register(session.ID, cancelRun)()

	// Register with the runtime tracker and finish on return. finalStatus is
	// captured by the deferred call and updated below based on the outcome;
	// it starts at failed so a panic in the run still clears the runtime
	// entry with a terminal status instead of reporting success.
	c.runtime.Register(params.SessionID, session.ID, params.AgentName, params.AgentColor, params.AgentModel)
	finalStatus := subagents.StatusFailed
	defer func() { c.runtime.Finish(session.ID, finalStatus) }()

	// resp is the named return so the deferred inbox drain and the
	// SubagentStop hook can annotate the response the orchestrator
	// actually receives — annotating a local would be copied over by the
	// return. ctx is detached from cancellation: by the time this runs the
	// parent turn (and its context) may already be gone, while each hook's
	// own timeout still bounds its runtime.
	defer func() {
		c.closeSubagentSteering(session.ID, &resp)
		// Inbox first: messages the sub-agent sent via send_message are
		// delivered with the result even when the run failed or was
		// cancelled — that guarantee is the tool's whole point.
		appendSubagentMessages(&resp, c.drainSubagentMessages(session.ID))
		// Ground the report: flag cited paths that do not exist before the
		// orchestrator acts on them.
		c.warnOnFabricatedPaths(params, &resp)
		c.fireSubagentStopHooks(context.WithoutCancel(ctx), session.ID, params.AgentName, finalStatus, &resp)
	}()

	resp, finalStatus = c.executeSubAgentRun(runCtx, ctx, session, params)
	return resp, nil
}

// executeSubAgentRun performs the child run shared by blocking and
// background dispatches: model and provider resolution, the run itself,
// cost accumulation, and output handling. It returns the dispatch response
// — an error response on failure, never a bare error, for the same
// parallel-batch reason as runSubAgent — and the final runtime status.
// runCtx is what cancels the child; parentCtx is used for work that must
// outlive the run (the cost update), so a background caller passes a
// detached context.
func (c *coordinator) executeSubAgentRun(runCtx, parentCtx context.Context, session session.Session, params subAgentParams) (response fantasy.ToolResponse, status subagents.RunStatus) {
	if params.FinishWorkspace != nil {
		defer func() { params.FinishWorkspace(&response) }()
	}
	defer tools.CloseTerminalSessionsOf(session.ID)
	// A child session is a conversation of its own: whatever it left
	// running when it died is picked up the same way a top-level
	// session's work is.
	c.autoResumeInterrupted(parentCtx, session.ID)
	// Get model configuration
	model := params.Agent.Model()
	providerCfg, ok := c.cfg.Config().Providers.Get(model.ModelCfg.Provider)
	if !ok {
		// A tool-error response, not a bare error: the provider set can
		// change under a running dispatch (config reload), and a bare error
		// would abort the whole parent turn where the parent agent could
		// otherwise report the failure and continue.
		return fantasy.NewTextErrorResponse(fmt.Sprintf("Failed to run subagent: %s", errModelProviderNotConfigured)), subagents.StatusFailed
	}

	// Surface a "retrying" status on the subagent while OnAuthRefresh
	// transparently refreshes credentials and fantasy retries the request.
	authRefresh := c.makeAuthRefreshCallback(providerCfg)
	if authRefresh != nil {
		inner := authRefresh
		authRefresh = func(ctx context.Context, pe *fantasy.ProviderError) error {
			c.runtime.SetStatus(session.ID, subagents.StatusRetrying)
			if err := inner(ctx, pe); err != nil {
				return err
			}
			// The refresh rebuilt the coordinator's models, not the ones
			// this child was built with; fantasy retries the request on
			// the child's models, so they are resolved again first.
			primary, small, err := c.agentModels(ctx, params.Models, true)
			if err != nil {
				return fmt.Errorf("refresh the %s agent's models after re-authenticating: %w", params.AgentName, err)
			}
			params.Agent.SetModels(primary, small)
			// Refreshed: fantasy retries the request, so the agent is
			// running again rather than retrying for the rest of its run.
			c.runtime.SetStatus(session.ID, subagents.StatusRunning)
			return nil
		}
	}

	call := newModelCall(model, providerCfg, c.cfg.Config().Options.GetToolStepReasoningEffort())
	call.SessionID = session.ID
	call.Prompt = params.Prompt
	if params.Resume {
		// The resume note is harness context, not something the user
		// typed: stored as a note row so it has a fixed place in the
		// history the provider caches, and never rendered.
		call.noteKind = message.ContextNoteResume
	}
	call.NonInteractive = true
	call.OnAuthRefresh = authRefresh
	result, err := params.Agent.Run(runCtx, call)
	c.notifyIfUnauthorized(err, model.ModelCfg.Provider)

	// What the child spent is the parent's however the run ended: a
	// cancelled or failed child paid for every step it took. The write
	// outlives a cancel of the run, and a failure to record it is not the
	// child's failure.
	if costErr := c.updateParentSessionCost(context.WithoutCancel(parentCtx), session.ID, params.SessionID); costErr != nil {
		slog.Warn(
			"Failed to update parent session cost",
			"child_session", session.ID,
			"parent_session", params.SessionID,
			"error", costErr,
		)
	}
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return fantasy.NewTextErrorResponse("Subagent cancelled by user"), subagents.StatusCancelled
		}
		return fantasy.NewTextErrorResponse(fmt.Sprintf("Failed to generate response: %s", err)), subagents.StatusFailed
	}

	output := subAgentOutput(result)
	if output == "" {
		return fantasy.NewTextErrorResponse("Sub-agent completed but produced no text output."), subagents.StatusCompleted
	}
	return fantasy.NewTextResponse(output), subagents.StatusCompleted
}

// runSubAgentBackground starts a background dispatch: the tool call returns
// immediately with a handle while the child runs to completion on its own
// goroutine. The child's context is detached from the dispatching turn (the
// turn's tool context dies as soon as the dispatch call returns), so only
// explicit cancellation or process exit ends it — a background agent
// survives the turn, and even the run, that started it.
//
// Messages the child sends via send_message go to the dispatching session's
// live inbox (folded into its next step by PrepareStep, and woken for the
// wait tool). The final response, annotated with any SubagentStop hook
// context, is stored on the run record for the wait tool to hand back.
func (c *coordinator) runSubAgentBackground(ctx context.Context, session session.Session, params subAgentParams) (fantasy.ToolResponse, error) {
	runCtx, cancelRun := context.WithCancel(context.WithoutCancel(ctx))
	run, unregister := c.subagentRuns.registerBackground(params.SessionID, session.ID, params.AgentName, cancelRun)
	run.setSpec(params.spec(dispatchResumable(params)))
	c.launchBackgroundRun(runCtx, cancelRun, unregister, session, params, run)

	return withBackgroundMetadata(fantasy.NewTextResponse(fmt.Sprintf(
		"Started background agent %q with handle %s. It runs independently of this tool call (queued until a concurrency slot frees): messages it sends you arrive as new user messages between your steps, and its result is collected by the %s tool, which returns as soon as any waited work finishes (wait_for: [%s]).",
		params.AgentName, run.handle, toolname.Wait, run.handle)), []*backgroundRun{run}), nil
}

// launchBackgroundRun runs a registered child on its own goroutine and
// returns at once. The caller owns the run's registration and passes the
// matching cleanup funcs.
func (c *coordinator) launchBackgroundRun(runCtx context.Context, cancelRun context.CancelFunc, unregister func(), child session.Session, params subAgentParams, run *backgroundRun) {
	c.runtime.Register(params.SessionID, child.ID, params.AgentName, params.AgentColor, params.AgentModel)

	c.background.add()
	go func() {
		defer c.background.done()
		// finalStatus defaults to failed so the deferred runtime cleanup
		// below still clears the entry when the run never reaches its own
		// terminal state — a panic mid-run would otherwise leave a spinner
		// running in the TUI forever.
		finalStatus := subagents.StatusFailed
		defer func() {
			unregister()
			cancelRun()
			c.runtime.Finish(child.ID, finalStatus)
		}()
		// A panic in the run or the hooks below must not kill the process
		// or strand the wait tool on this handle: recover, record a failed
		// result (finish is idempotent), and let the deferred cleanup run.
		defer crash.Recover("coordinator.runSubAgentBackground", func() {
			run.finish(subagents.StatusFailed, fantasy.NewTextErrorResponse(
				fmt.Sprintf("Background subagent %s panicked; see the panic log", params.AgentName)))
		})
		resp, status := c.runQueuedSubAgent(runCtx, context.WithoutCancel(runCtx), child, params, run)
		finalStatus = status
		c.closeSubagentSteering(child.ID, &resp)

		// A background child's send_message output goes to the live inbox
		// directly; forward anything that nonetheless landed in the
		// completion inbox so no message is stranded by a routing race.
		for _, msg := range c.drainSubagentMessages(child.ID) {
			if err := c.recordLiveSubagentMessage(run, msg); err != nil {
				slog.Warn("Dropping stranded subagent message", "child_session", child.ID, "error", err)
			}
		}
		c.warnOnFabricatedPaths(params, &resp)
		c.fireSubagentStopHooks(context.WithoutCancel(runCtx), child.ID, params.AgentName, finalStatus, &resp)
		run.finish(finalStatus, resp)
		c.notifySubagentInbox(params.SessionID)
	}()
}

// dispatchResumable reports whether a fresh dispatch's child session can be
// continued in place. A worktree dispatch cannot: its tree is discarded with
// the run.
func dispatchResumable(params subAgentParams) bool {
	return params.WorkspaceRoot == ""
}

// spec describes a dispatch to a resume: which agent runs it, what the strip
// shows for it, and whether continuing it is possible at all.
func (params subAgentParams) spec(resumable bool) dispatchSpec {
	return dispatchSpec{
		agentType: params.AgentName,
		color:     params.AgentColor,
		model:     params.AgentModel,
		resumable: resumable,
	}
}

func (c *coordinator) runQueuedSubAgent(runCtx, parentCtx context.Context, session session.Session, params subAgentParams, run *backgroundRun) (fantasy.ToolResponse, subagents.RunStatus) {
	release, err := c.acquireDispatchSlot(runCtx)
	if err != nil {
		resp := fantasy.NewTextErrorResponse("Subagent cancelled while queued for a concurrency slot")
		if params.FinishWorkspace != nil {
			params.FinishWorkspace(&resp)
		}
		return resp, subagents.StatusCancelled
	}
	defer release()
	run.markStarted()
	return c.executeSubAgentRun(runCtx, parentCtx, session, params)
}

// recordLiveSubagentMessage appends a message from a background child to its
// dispatcher's live inbox and wakes anyone waiting on that inbox.
func (c *coordinator) recordLiveSubagentMessage(run *backgroundRun, text string) error {
	if err := c.subagentRuns.inbox.record(run.parentSession, SubagentInboxMessage{
		AgentName:      run.agentName,
		Handle:         run.handle,
		ChildSessionID: run.childSession,
		Text:           text,
	}); err != nil {
		return err
	}
	c.subagentRuns.inbox.notify(run.parentSession)
	return nil
}

// notifySubagentInbox wakes waiters on a session's live inbox (a background
// run just finished).
func (c *coordinator) notifySubagentInbox(parentSessionID string) {
	c.subagentRuns.inbox.notify(parentSessionID)
}

// SteerSubagent implements Coordinator: it delivers a user message to a
// running sub-agent's own session. The message is persisted to the child
// session first, so the transcript shows it whether or not the run folds
// it in, then recorded on the child's live inbox; the child's next step
// drains it and injects it as user text (see PrepareStep's inbox fold —
// the Steering field makes that fold reuse the persisted message instead
// of creating a SubagentNote). Errors when the child is not running: a
// finished run never takes another step, so the message could not be
// delivered.
func (c *coordinator) SteerSubagent(ctx context.Context, childSessionID, text string) error {
	if !c.subagentRuns.inbox.isSteerable(childSessionID) {
		return errSubagentNotRunning
	}
	msg, err := c.messages.Create(ctx, childSessionID, message.CreateMessageParams{
		Role:  message.User,
		Parts: []message.ContentPart{message.TextContent{Text: text}},
	})
	if err != nil {
		return fmt.Errorf("persist steering message: %w", err)
	}
	if err := c.subagentRuns.inbox.recordSteering(childSessionID, SubagentInboxMessage{
		ChildSessionID: childSessionID,
		Text:           text,
		Steering:       &msg,
	}); err != nil {
		if deleteErr := c.messages.Delete(context.WithoutCancel(ctx), msg.ID); deleteErr != nil {
			return errors.Join(err, fmt.Errorf("remove undelivered steering message: %w", deleteErr))
		}
		return err
	}
	return nil
}

// closeSubagentSteering stops a finished child run from accepting
// steering and reports any steering it never read on resp, so a message
// that arrived after the run's last step is not silently dropped.
func (c *coordinator) closeSubagentSteering(childSessionID string, resp *fantasy.ToolResponse) {
	unread := c.subagentRuns.inbox.closeSteering(childSessionID)
	if len(unread) == 0 {
		return
	}
	var b strings.Builder
	b.WriteString("\n\n## Messages that arrived after this agent's last step (not read)\n")
	for i, msg := range unread {
		fmt.Fprintf(&b, "%d. %s\n", i+1, msg.Text)
	}
	resp.Content += b.String()
}

// NotifyQueueArrival implements QueueArrivalNotifier: a prompt was
// queued for a session whose agent is busy. It stamps the arrival (the
// epoch tool results compare) and wakes any wait parked on the session
// so the user's prompt is surfaced instead of sleeping to its timeout.
func (c *coordinator) NotifyQueueArrival(sessionID string) {
	c.queueArrivals.notify(sessionID)
}

// queueArrivalChan returns the session's queued-prompt wakeup channel
// for the wait tool's select loop.
func (c *coordinator) queueArrivalChan(sessionID string) chan struct{} {
	return c.queueArrivals.chanFor(sessionID)
}

// queueArrivalEpoch returns how many prompts have been queued for the
// session: hookedTool snapshots it around a run to report arrivals in
// the tool result.
func (c *coordinator) queueArrivalEpoch(sessionID string) uint64 {
	return c.queueArrivals.epoch(sessionID)
}

// liveInboxSignalChan returns the session's live-inbox wakeup channel for
// the wait tool's select loop.
func (c *coordinator) liveInboxSignalChan(parentSessionID string) chan struct{} {
	return c.subagentRuns.inbox.signalChan(parentSessionID)
}

// drainLiveInboxFrom takes the session's pending messages sent via the given
// handles, leaving messages from other handles for the step drain.
func (c *coordinator) drainLiveInboxFrom(parentSessionID string, handles map[string]bool) []SubagentInboxMessage {
	return c.subagentRuns.inbox.drainFrom(parentSessionID, handles)
}

// DrainSubagentInbox implements SubagentInboxSource for the dispatcher's
// SessionAgent: it takes every message background children have sent the
// session so PrepareStep can fold it into the next step.
func (c *coordinator) DrainSubagentInbox(sessionID string) []SubagentInboxMessage {
	return c.subagentRuns.inbox.drain(sessionID)
}

// RestoreSubagentInbox implements SubagentInboxSource.
func (c *coordinator) RestoreSubagentInbox(sessionID string, msgs []SubagentInboxMessage) {
	c.subagentRuns.inbox.restore(sessionID, msgs)
	c.subagentRuns.inbox.notify(sessionID)
}

// fireSubagentStopHooks fires SubagentStop after a dispatched sub-agent
// finished. status is the runtime status (completed, cancelled, failed).
// The event's decisions are informational, but context returned by hooks
// is appended to the tool response so the orchestrating model sees it.
func (c *coordinator) fireSubagentStopHooks(ctx context.Context, sessionID, agentName string, status subagents.RunStatus, resp *fantasy.ToolResponse) {
	if resp == nil || !c.hooks.Has(hooks.EventSubagentStop) {
		return
	}
	res, err := c.hooks.Run(ctx, hooks.EventContext{
		Event:        hooks.EventSubagentStop,
		SessionID:    sessionID,
		SubagentType: agentName,
		Message:      string(status),
	})
	if err != nil {
		slog.Warn("SubagentStop hook error", "error", err)
		return
	}
	if res.Context != "" {
		resp.Content = appendNote(resp.Content, res.Context)
	}
}

func subAgentOutput(result *fantasy.AgentResult) string {
	if result == nil {
		return ""
	}
	return result.Response.Content.Text()
}

// updateParentSessionCost accumulates the cost from a child session to its
// parent session. Uses the atomic AddCost update rather than a
// Get-then-Save round trip: the dispatcher tool is Parallel: true, so
// multiple subagents can finish and call this concurrently, and a
// fetch-modify-save of the whole parent Session would race with both those
// concurrent calls and with the parent turn's own in-flight session save
// (title/tokens/todos), silently losing whichever update saved last.
func (c *coordinator) updateParentSessionCost(ctx context.Context, childSessionID, parentSessionID string) error {
	childSession, err := c.sessions.Get(ctx, childSessionID)
	if err != nil {
		return fmt.Errorf("get child session: %w", err)
	}

	if err := c.sessions.AddCost(ctx, parentSessionID, childSession.Cost); err != nil {
		return fmt.Errorf("add cost to parent session: %w", err)
	}

	return nil
}

// discoverSkills is a thin fallback wrapper used only when no
// skills.Manager has been threaded through to the coordinator. All
// production call sites (backend.CreateWorkspace, setupLocalWorkspace)
// run discovery in advance and pass the results via the manager;
// reaching this path means a caller bypassed both. It deliberately does
// NOT publish to the package-level broker — there are no subscribers in
// that case, so doing so would be misleading without delivering the
// snapshot anywhere useful.
func discoverSkills(cfg *config.ConfigStore) (allSkills, activeSkills []*skills.Skill) {
	dc := SkillsDiscoveryConfig(cfg)
	allSkills, activeSkills, states := skills.DiscoverFromConfig(dc)
	logDiscoveryStats(states, dc.SkillsPaths, allSkills, activeSkills, dc.DisabledSkills)
	return allSkills, activeSkills
}

// logTurnSkillUsage emits a per-turn diagnostic line showing which skills
// (if any) were loaded during this turn and which looked relevant based on
// a cheap keyword match against the user prompt. The goal is to surface
// "should-have-loaded but didn't" situations for later analysis.
//
// Logged at Info level under component=skills; heavy fields are elided when
// there is nothing interesting to report.
func logTurnSkillUsage(
	sessionID string,
	prompt string,
	activeSkills []*skills.Skill,
	tracker *skills.Tracker,
	before []string,
) {
	if tracker == nil || len(activeSkills) == 0 {
		return
	}

	after := tracker.LoadedNames()

	beforeSet := make(map[string]bool, len(before))
	for _, n := range before {
		beforeSet[n] = true
	}
	var loadedThisTurn []string
	for _, n := range after {
		if !beforeSet[n] {
			loadedThisTurn = append(loadedThisTurn, n)
		}
	}

	slog.Info(
		"Skill turn summary",
		"component", "skills",
		"session_id", sessionID,
		"prompt_len", len(prompt),
		"active_total", len(activeSkills),
		"loaded_total", len(after),
		"loaded_this_turn", loadedThisTurn,
	)
}

// logDiscoveryStats emits a single structured log line summarising skill
// discovery for the current session. It is intentionally low-volume: one
// line per session start. Builtin vs user counts are derived from the
// SkillState.Path — builtin states use the "builtin/" embed prefix.
func logDiscoveryStats(
	states []*skills.SkillState,
	userPaths []string,
	allSkills, activeSkills []*skills.Skill,
	disabled []string,
) {
	var builtinOK, builtinErr, userOK, userErr int
	for _, s := range states {
		isBuiltin := strings.HasPrefix(s.Path, "builtin/")
		switch {
		case isBuiltin && s.State == skills.StateNormal:
			builtinOK++
		case isBuiltin && s.State == skills.StateError:
			builtinErr++
		case !isBuiltin && s.State == skills.StateNormal:
			userOK++
		case !isBuiltin && s.State == skills.StateError:
			userErr++
		}
	}

	activeNames := make([]string, 0, len(activeSkills))
	for _, s := range activeSkills {
		activeNames = append(activeNames, s.Name)
	}

	xml := skills.ToPromptXML(activeSkills)

	slog.Info(
		"Skill discovery complete",
		"component", "skills",
		"builtin_ok", builtinOK,
		"builtin_errors", builtinErr,
		"user_ok", userOK,
		"user_errors", userErr,
		"user_paths", len(userPaths),
		"deduped_total", len(allSkills),
		"active", len(activeSkills),
		"disabled", len(disabled),
		"prompt_bytes", len(xml),
		"prompt_tok_est", skills.ApproxTokenCount(xml),
		"active_names", activeNames,
	)
}

// SkillsDiscoveryConfig adapts a config store to the inputs
// skills.DiscoverFromConfig expects: the configured skill paths and
// disabled names, the workspace root and the store's variable resolver.
func SkillsDiscoveryConfig(cfg *config.ConfigStore) skills.DiscoveryConfig {
	dc := skills.DiscoveryConfig{
		WorkingDir: cfg.WorkingDir(),
		Resolver:   cfg.ResolverFunc(),
	}
	if opts := cfg.Config().Options; opts != nil {
		dc.SkillsPaths = opts.SkillsPaths
		dc.DisabledSkills = opts.DisabledSkills
	}
	return dc
}

// forgetDeletedSessions drops what the coordinator keeps per session -
// background runs and their results, the live inbox, timers and jobs -
// once the session is deleted, however it was deleted. The subscription
// is detached from ctx, which may be the request that initialised the
// agent, and ends when the session broker shuts down with the app.
func (c *coordinator) forgetDeletedSessions(ctx context.Context) {
	if c.sessions == nil {
		return
	}
	events := c.sessions.Subscribe(context.WithoutCancel(ctx))
	crash.Go("agent.forgetDeletedSessions", func() {
		for event := range events {
			if event.Type == pubsub.DeletedEvent {
				c.forgetSession(event.Payload.ID)
			}
		}
	})
}

// forgetSession drops everything the coordinator keeps for a session.
func (c *coordinator) forgetSession(sessionID string) {
	// Interrupted runs of a deleted session have no goroutine to clear their
	// runtime entry, so drop it here.
	for _, run := range c.subagentRuns.runsOf(sessionID) {
		c.runtime.Forget(run.childSession)
	}
	c.subagentRuns.forgetSession(sessionID)
	c.timers.forgetSession(sessionID)
	c.jobs.forgetSession(sessionID)
}
