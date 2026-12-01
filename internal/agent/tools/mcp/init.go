// Package mcp provides functionality for managing Model Context Protocol (MCP)
// clients within the Harness application.
package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stubbedev/harness/internal/config"
	"github.com/stubbedev/harness/internal/crash"
	"github.com/stubbedev/harness/internal/csync"
	"github.com/stubbedev/harness/internal/home"
	"github.com/stubbedev/harness/internal/oauth"
	mcpoauth "github.com/stubbedev/harness/internal/oauth/mcp"
	"github.com/stubbedev/harness/internal/procscope"
	"github.com/stubbedev/harness/internal/pubsub"
	"github.com/stubbedev/harness/internal/version"
	"golang.org/x/oauth2"
)

// parseLevel converts an MCP logging level string to a slog.Level. The
// entire MCP logging feature is deprecated per SEP-2577 but remains
// functional; servers may still send log notifications during the
// deprecation window.
func parseLevel(level string) slog.Level {
	switch level {
	case "info":
		return slog.LevelInfo
	case "notice":
		return slog.LevelInfo
	case "warning":
		return slog.LevelWarn
	default:
		return slog.LevelDebug
	}
}

// ClientSession wraps an mcp.ClientSession with a context cancel function so
// that the context created during session establishment is properly cleaned up
// on close.
type ClientSession struct {
	*mcp.ClientSession
	cancel       context.CancelFunc
	oauthHandler *mcpoauth.Handler
	// scope is the systemd scope a stdio server runs in, nil for a
	// remote server or one run uncontained (see scopedTransport).
	scope *procscope.Scope
}

// Close cancels the session context and then closes the underlying session.
// A stdio server's scope is killed last, so nothing the server started
// outlives the session, even after the server itself has died.
func (s *ClientSession) Close() error {
	s.cancel()
	if s.oauthHandler != nil {
		s.oauthHandler.Close()
	}
	defer s.scope.Kill()
	return s.ClientSession.Close()
}

var (
	sessions = csync.NewMap[string, *ClientSession]()
	states   = csync.NewMap[string, ClientInfo]()
	authURLs = csync.NewMap[string, *mcpoauth.Handler]()
	broker   = pubsub.NewBroker[Event]()
	initOnce sync.Once
	initDone = make(chan struct{})

	// initStarted records whether Initialize has been armed. WaitForInit only
	// blocks once initialization is expected; coordinators built outside app
	// startup never arm it and so must not wait forever. initArmedAt anchors
	// WaitForInitBudget's deadline: the budget is measured from arming, not
	// from each call, so sequential waiters share one deadline instead of
	// stacking fresh budgets.
	initMu      sync.Mutex
	initStarted bool
	initArmedAt time.Time

	// renewMus serializes lazy session renewals per server so concurrent tool
	// calls cannot race to rebuild the same session.
	renewMusMu sync.Mutex
	renewMus   = map[string]*sync.Mutex{}

	// sessionDisabled records servers disabled at runtime for the rest
	// of the process. Reconciliation skips them so a later config write
	// does not resurrect a server the user turned off; the mark is
	// cleared by reconnecting, by the server leaving config, or by
	// process exit.
	sessionDisabled = csync.NewMap[string, bool]()

	// gens hands out a per-server generation number. teardown bumps a
	// server's generation; an init goroutine captures it at launch and only
	// commits its session if the generation is still current. A config
	// change that restarts a server mid-connect thus invalidates the
	// in-flight attempt instead of letting it register a stale session.
	gens = csync.NewMap[string, uint64]()

	// suppressMus serializes browser-suppression per server so only one
	// remote (server-driven) OAuth flow is active for a server at a time.
	suppressMus = csync.NewMap[string, *sync.Mutex]()

	// newSession creates a client session. It is a seam so tests can exercise
	// renewal concurrency without spawning a real transport.
	newSession = createSession
)

// suppressBrowserKey marks a context as requesting the OAuth handler not
// open a local browser; the caller surfaces the authorization URL itself.
type suppressBrowserKey struct{}

// ArmInit marks that MCP initialization is expected so WaitForInit blocks
// until it completes. Call this synchronously before launching Initialize in a
// goroutine; otherwise WaitForInit could observe the not-yet-started state and
// return early, letting the tool list be read before MCP tools register.
func ArmInit() {
	initMu.Lock()
	initStarted = true
	initArmedAt = time.Now()
	initMu.Unlock()
}

// DisarmInit undoes ArmInit so WaitForInit stops blocking and returns
// immediately. It exists for tests in other packages that arm the gate
// without ever running Initialize and must not leak a permanently-blocking
// gate into the rest of the test binary. Production code never needs it.
func DisarmInit() {
	initMu.Lock()
	initStarted = false
	initMu.Unlock()
}

// renewLock returns the per-server mutex used to serialize session renewals,
// creating it on first use.
func renewLock(name string) *sync.Mutex {
	renewMusMu.Lock()
	defer renewMusMu.Unlock()
	mu, ok := renewMus[name]
	if !ok {
		mu = &sync.Mutex{}
		renewMus[name] = mu
	}
	return mu
}

// State represents the current state of an MCP client
type State int

const (
	StateDisabled State = iota
	StateStarting
	StateConnected
	StateError
	StateNeedsAuth
)

func (s State) String() string {
	switch s {
	case StateDisabled:
		return "disabled"
	case StateStarting:
		return "starting"
	case StateConnected:
		return "connected"
	case StateError:
		return "error"
	case StateNeedsAuth:
		return "needs auth"
	default:
		return "unknown"
	}
}

// EventType represents the type of MCP event
type EventType uint

const (
	EventStateChanged EventType = iota
	EventToolsListChanged
	EventPromptsListChanged
	EventResourcesListChanged
	// EventChannelMessage is published when a channel server pushes a
	// notifications/claude/channel event. ChannelMessage carries the rendered,
	// escaped <channel> element ready for injection into the session.
	EventChannelMessage
)

// Event represents an event in the MCP system
type Event struct {
	Type   EventType
	Name   string
	State  State
	Error  error
	Counts Counts
	// ChannelMessage is set only for EventChannelMessage: the fully rendered
	// and escaped <channel>...</channel> element to inject into the session.
	ChannelMessage string
}

// Counts number of available tools, prompts, etc.
type Counts struct {
	Tools     int
	Prompts   int
	Resources int
}

// String renders the non-zero capability counts, e.g. "2 tools · 3
// prompts"; empty when the server has none.
func (c Counts) String() string {
	var parts []string
	if c.Tools > 0 {
		parts = append(parts, fmt.Sprintf("%d tools", c.Tools))
	}
	if c.Prompts > 0 {
		parts = append(parts, fmt.Sprintf("%d prompts", c.Prompts))
	}
	if c.Resources > 0 {
		parts = append(parts, fmt.Sprintf("%d resources", c.Resources))
	}
	return strings.Join(parts, " · ")
}

// ClientInfo holds information about an MCP client's state.
type ClientInfo struct {
	Name        string
	State       State
	Error       error
	Client      *ClientSession
	Counts      Counts
	ConnectedAt time.Time

	// Config is the configuration the server last successfully connected
	// with. Reconcile compares it against the live config to decide whether
	// a connected server needs a restart. It is recorded by updateState on
	// StateConnected and cleared on StateDisabled, so it never has to be
	// synced by hand.
	Config config.MCPConfig

	// PendingConfig is the configuration an in-flight initialization is
	// connecting with. It is set on StateStarting so a config change that
	// arrives mid-connect is compared against the attempt actually in
	// progress rather than the last successful one, which would leave the
	// server skipped as "starting" and never restarted for the new config.
	PendingConfig *config.MCPConfig
}

// StatusText returns the human-readable status of the client: the one
// line a server listing shows next to the server name.
func (i ClientInfo) StatusText() string {
	switch i.State {
	case StateStarting:
		return "starting…"
	case StateConnected:
		return "connected"
	case StateError:
		if i.Error != nil {
			return "error: " + i.Error.Error()
		}
		return "error"
	case StateNeedsAuth:
		return "needs authentication"
	case StateDisabled:
		return "disabled"
	default:
		return i.State.String()
	}
}

// SubscribeEvents returns a channel for MCP events.
//
// Channel message events (EventChannelMessage) are excluded: they carry no
// workspace or session identity, and the MCP broker is process-global. Without
// this filter, every workspace that calls SubscribeEvents would receive every
// other workspace's channel events — a cross-workspace injection path. Channel
// delivery requires workspace-scoped routing, which is deferred to a later PR;
// until then, channel events must not flow through the shared event fan-out.
func SubscribeEvents(ctx context.Context) <-chan pubsub.Event[Event] {
	raw := broker.Subscribe(ctx)
	filtered := make(chan pubsub.Event[Event], 64)
	go func() {
		defer close(filtered)
		defer crash.Recover("mcp.eventFilter", nil)
		for ev := range raw {
			if ev.Payload.Type == EventChannelMessage {
				continue
			}
			select {
			case filtered <- ev:
			case <-ctx.Done():
				return
			}
		}
	}()
	return filtered
}

// GetStates returns the current state of all MCP clients
func GetStates() map[string]ClientInfo {
	return states.Copy()
}

// GetState returns the state of a specific MCP client
func GetState(name string) (ClientInfo, bool) {
	return states.Get(name)
}

// Close closes all MCP clients. This should be called during application shutdown.
func Close(ctx context.Context) error {
	var wg sync.WaitGroup
	for name, session := range sessions.Seq2() {
		wg.Go(func() {
			done := make(chan error, 1)
			go func() {
				done <- session.Close()
			}()
			select {
			case err := <-done:
				if err != nil &&
					!errors.Is(err, io.EOF) &&
					!errors.Is(err, context.Canceled) &&
					err.Error() != "signal: killed" {
					slog.Warn("Failed to shutdown MCP client", "name", name, "error", err)
				}
			case <-ctx.Done():
			}
		})
	}
	wg.Wait()
	// Clean up any remaining OAuth handlers.
	for _, h := range authURLs.Seq2() {
		h.Close()
	}
	broker.Shutdown()
	return nil
}

// Initialize initializes MCP clients based on the provided configuration.
func Initialize(ctx context.Context, cfg *config.ConfigStore) {
	ArmInit()
	slog.Info("Initializing MCP clients")
	start := time.Now()

	var wg sync.WaitGroup
	// Initialize states for all configured MCPs
	for name, m := range cfg.Config().MCP {
		if m.Disabled {
			updateState(name, StateDisabled, nil, nil, Counts{})
			slog.Debug("Skipping disabled MCP", "name", name)
			continue
		}

		// Set initial starting state
		wg.Add(1)
		goInitClient(ctx, cfg, name, m, &wg)
	}
	wg.Wait()
	initOnce.Do(func() { close(initDone) })
	// Non-interactive runs wait for this to finish before sending a prompt, so
	// the total is the floor on their startup latency. Interactive runs do not
	// wait, but the total still explains when late-arriving tools show up.
	slog.Debug("Finished initializing MCP clients", "duration", time.Since(start).Truncate(time.Millisecond).String())
}

// WaitForInit blocks until MCP initialization is complete, i.e. until
// Initialize has finished and closed initDone. If initialization was never
// armed (ArmInit was not called, e.g. a coordinator built outside app
// startup), there is nothing to wait for and this returns nil immediately
// rather than blocking until ctx is cancelled.
func WaitForInit(ctx context.Context) error {
	initMu.Lock()
	started := initStarted
	initMu.Unlock()
	if !started {
		return nil
	}
	select {
	case <-initDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// InitWaitBudget bounds how long a message turn waits for MCP
// initialization before proceeding without the servers that have not
// finished. It is generously above a healthy stdio server's startup
// (uv/npx take a few seconds) but far below the per-server handshake
// timeouts (15s-120s): a server that wedges mid-handshake — e.g. one
// that never answers the SEP-2575 server/discover probe — must not
// make the whole app look dead while its timeout runs out.
const InitWaitBudget = 10 * time.Second

// WaitForInitBudget blocks like WaitForInit, but only until the budget —
// measured from when initialization was armed, not from this call —
// elapses. Anchoring the deadline at arming means the several sequential
// waiters on a turn's path (readyWg's tool build, then the turn itself)
// share one deadline instead of each stacking a fresh budget while a
// server is wedged, and turns arriving after the deadline don't wait at
// all. It returns nil both when initialization completed and when the
// budget elapsed first — in the latter case the caller proceeds with
// whatever servers have registered so far, and stragglers appear on a
// later turn once they finish. The caller's own context ending is still
// reported as an error.
func WaitForInitBudget(ctx context.Context, budget time.Duration) error {
	initMu.Lock()
	started := initStarted
	armedAt := initArmedAt
	initMu.Unlock()
	if !started {
		return nil
	}
	waitCtx, cancel := context.WithDeadline(ctx, armedAt.Add(budget))
	defer cancel()
	if err := WaitForInit(waitCtx); err == nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	slog.Warn("MCP initialization still pending after wait budget; continuing without unfinished servers", "budget", budget)
	return nil
}

// AuthenticateMCP initiates the OAuth flow for an MCP server that is in
// StateNeedsAuth. It creates the OAuth handler (which starts a local
// callback server), connects to the server (which triggers the browser
// auth flow on 401), and transitions to StateConnected on success.
func AuthenticateMCP(ctx context.Context, cfg *config.ConfigStore, name string) error {
	m, err := mcpConfigFor(cfg, name)
	if err != nil {
		return err
	}
	if err := requireMCPOAuth(name, m); err != nil {
		return err
	}

	updateState(name, StateStarting, nil, nil, Counts{}, withPending(m))

	// This is the user-initiated flow, so permit the interactive browser
	// authorization the handler otherwise withholds during startup.
	ctx = mcpoauth.WithInteractive(ctx)

	// The OAuth handler persists the token automatically as it is
	// exchanged, so a successful connection has already saved it.
	err = connectAndRegister(ctx, cfg, name, m, currentGen(name), cfg.Resolver(), channelEnabled(cfg.Overrides().EnabledChannels, name))
	if err != nil {
		return err
	}
	return nil
}

// PendingAuthServer describes an MCP server awaiting OAuth.
type PendingAuthServer struct {
	Name string
	URL  string
}

// MCPAuthURL returns the current OAuth authorization URL for the named
// MCP, or empty if none is in progress.
func MCPAuthURL(name string) string {
	h, ok := authURLs.Get(name)
	if !ok || h == nil {
		return ""
	}
	return h.AuthURL()
}

// PendingAuthMCPs returns MCP servers in StateNeedsAuth with their URLs.
func PendingAuthMCPs(cfg *config.ConfigStore) []PendingAuthServer {
	var pending []PendingAuthServer
	for name, info := range states.Seq2() {
		if info.State == StateNeedsAuth {
			url := ""
			if m, ok := cfg.Config().MCP[name]; ok {
				url = m.URL
			}
			pending = append(pending, PendingAuthServer{Name: name, URL: url})
		}
	}
	slices.SortFunc(pending, func(a, b PendingAuthServer) int {
		return strings.Compare(a.Name, b.Name)
	})
	return pending
}

// BeginAuth starts the OAuth flow for a server in StateNeedsAuth but
// suppresses opening a local browser; the caller is responsible for
// surfacing the authorization URL (via [MCPAuthURL]) to the user. It returns
// a finish function to call once with the request context: finish blocks
// until the flow completes and returns the result.
//
// Only one browser-suppressed flow per server may be in progress. The
// returned cancel function aborts the flow without waiting and is safe to
// call at any point, any number of times: before finish it releases the
// server for the next flow, so a caller may cancel instead of finishing.
func BeginAuth(cfg *config.ConfigStore, name string) (finish func(ctx context.Context) error, cancel context.CancelFunc, err error) {
	m, err := mcpConfigFor(cfg, name)
	if err != nil {
		return nil, nil, err
	}
	if err := requireMCPOAuth(name, m); err != nil {
		return nil, nil, err
	}

	lock := suppressLock(name)
	if !lock.TryLock() {
		return nil, nil, fmt.Errorf("mcp '%s' already has an authentication in progress", name)
	}

	flowCtx, flowCancel := context.WithCancel(context.Background())
	flowCtx = mcpoauth.WithInteractive(flowCtx)
	flowCtx = context.WithValue(flowCtx, suppressBrowserKey{}, true)

	// Whichever of finish and cancel claims the flow first owns the
	// lock's release: finish releases it when the flow ends, and a cancel
	// that finds finish never ran releases it itself, so a caller that
	// only cancels does not lock the server out of authenticating again.
	var claimed atomic.Bool
	cancel = func() {
		flowCancel()
		if claimed.CompareAndSwap(false, true) {
			lock.Unlock()
		}
	}
	finish = func(ctx context.Context) error {
		if !claimed.CompareAndSwap(false, true) {
			return fmt.Errorf("mcp '%s' authentication already finished or cancelled", name)
		}
		defer lock.Unlock()
		defer flowCancel()

		done := make(chan error, 1)
		go func() {
			done <- runAuthFlow(flowCtx, cfg, name, m)
		}()

		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			flowCancel()
			<-done
			return ctx.Err()
		}
	}
	return finish, cancel, nil
}

// runAuthFlow executes the OAuth connect for BeginAuth with browser
// suppression enabled on the freshly created handler.
func runAuthFlow(ctx context.Context, cfg *config.ConfigStore, name string, m config.MCPConfig) error {
	updateState(name, StateStarting, nil, nil, Counts{}, withPending(m))
	err := connectAndRegister(ctx, cfg, name, m, currentGen(name), cfg.Resolver(), channelEnabled(cfg.Overrides().EnabledChannels, name))
	return err
}

// suppressLock returns the per-server mutex used to serialize
// browser-suppressed OAuth flows, creating it on first use.
func suppressLock(name string) *sync.Mutex {
	mu, _ := suppressMus.LoadOrStore(name, &sync.Mutex{})
	return mu
}

// initClient initializes a single MCP client with the given configuration.
// gen is the server generation captured when the attempt was launched; the
// resulting session is only committed if the generation is still current, so
// a config change that restarts the server mid-connect discards this attempt.
func initClient(ctx context.Context, cfg *config.ConfigStore, name string, m config.MCPConfig, gen uint64, resolver config.VariableResolver) error {
	// OAuth MCPs without a usable cached token require user interaction
	// (browser auth). If a cached token exists with an access token
	// (even if expired), try connecting first so the SDK can attempt a
	// silent refresh. Only defer to the UI if no token is available at
	// all or the token is structurally invalid (empty access token).
	if m.UsesOAuthFlow() && !hasUsableToken(m.OAuthToken) {
		if m.OAuthToken != nil {
			clearOAuthToken(cfg, name)
		}
		updateState(name, StateNeedsAuth, nil, nil, Counts{})
		clearMCPData(name)
		slog.Info("MCP server requires OAuth authentication", "name", name)
		return nil
	}

	updateState(name, StateStarting, nil, nil, Counts{}, withPending(m))
	err := connectAndRegister(ctx, cfg, name, m, gen, resolver, channelEnabled(cfg.Overrides().EnabledChannels, name))
	if err != nil {
		// If an OAuth MCP fails because the saved token is no longer
		// valid (e.g. refresh token expired or revoked) or no token
		// could be obtained, clear the stale token and prompt the user
		// to re-authenticate instead of leaving the server stuck in
		// StateError.
		if m.UsesOAuthFlow() && isOAuthInitErr(err) && currentGen(name) == gen {
			if m.OAuthToken != nil {
				clearOAuthToken(cfg, name)
			}
			updateState(name, StateNeedsAuth, nil, nil, Counts{})
			slog.Info("MCP OAuth token is no longer valid, re-authentication required", "name", name, "error", err)
			return nil
		}
		return err
	}
	return nil
}

// connectAndRegister creates a session and commits it (see commitSession).
//
// gen is the generation captured when this attempt was launched. If the
// server was torn down since (generation bumped), the freshly built session
// is closed and discarded instead of being registered over whatever the
// newer attempt is doing, and its failure is not published either. This is
// what makes a config change that lands mid-connect converge on the latest
// config rather than a stale one.
func connectAndRegister(ctx context.Context, cfg *config.ConfigStore, name string, m config.MCPConfig, gen uint64, resolver config.VariableResolver, channelOptIn bool) error {
	session, err := createSession(ctx, cfg, name, m, resolver, channelOptIn)
	if err != nil {
		failIfCurrent(name, gen, err)
		return err
	}
	return commitSession(ctx, cfg, name, m, gen, session)
}

// failIfCurrent publishes StateError for a failed attempt that owns no
// registered session, but only while its generation is still current: a
// stale attempt's failure must not overwrite a newer attempt's state.
func failIfCurrent(name string, gen uint64, err error) {
	if currentGen(name) == gen {
		updateState(name, StateError, err, nil, Counts{})
	}
}

// commitSession lists everything a fresh session exposes, then registers
// it all and transitions to StateConnected. Nothing is written to the
// shared registries until every listing has succeeded and the generation
// is confirmed current, so a failed or stale attempt leaves no partial
// registrations behind. On any failure the session is closed.
func commitSession(ctx context.Context, cfg *config.ConfigStore, name string, m config.MCPConfig, gen uint64, session *ClientSession) error {
	if currentGen(name) != gen {
		slog.Debug("Discarding stale MCP session after config change", "name", name)
		closeSession(name, session)
		return context.Canceled
	}

	l, err := fetchListings(ctx, session)
	if err != nil {
		slog.Error("Error listing MCP capabilities", "name", name, "error", err)
		closeSession(name, session)
		failIfCurrent(name, gen, err)
		return err
	}

	if currentGen(name) != gen {
		slog.Debug("Discarding stale MCP session after config change", "name", name)
		closeSession(name, session)
		return context.Canceled
	}

	counts := l.register(cfg, name)
	sessions.Set(name, session)
	updateState(name, StateConnected, nil, session, counts, withConfig(m))
	return nil
}

// listings is everything a session exposes to the agent.
type listings struct {
	tools     []*Tool
	prompts   []*Prompt
	resources []*Resource
}

func fetchListings(ctx context.Context, session *ClientSession) (listings, error) {
	var (
		l   listings
		err error
	)
	if l.tools, err = getTools(ctx, session); err != nil {
		return l, fmt.Errorf("listing tools: %w", err)
	}
	if l.prompts, err = getPrompts(ctx, session); err != nil {
		return l, fmt.Errorf("listing prompts: %w", err)
	}
	if l.resources, err = getResources(ctx, session); err != nil {
		return l, fmt.Errorf("listing resources: %w", err)
	}
	return l, nil
}

// register writes the listings into the shared registries and returns
// the counts that registered, after any configured tool filtering.
func (l listings) register(cfg *config.ConfigStore, name string) Counts {
	updatePrompts(name, l.prompts)
	return Counts{
		Tools:     updateTools(cfg, name, l.tools),
		Prompts:   len(l.prompts),
		Resources: updateResources(name, l.resources),
	}
}

// persistOAuthToken saves the OAuth token from a session to the global
// config so it survives restarts.

// DisableSingle disables and closes a single MCP client by name.
func DisableSingle(cfg *config.ConfigStore, name string) error {
	// teardown bumps the generation, invalidating any in-flight connect, and
	// the StateDisabled transition clears the recorded config so a later
	// re-enable (even with an unchanged config) is seen as new and restarts.
	teardown(name)
	updateState(name, StateDisabled, nil, nil, Counts{})
	slog.Info("Disabled mcp client", "name", name)
	return nil
}

// ReconnectSingle restarts a single MCP server by name: any running
// session is torn down and a fresh connection attempt launches in the
// background, publishing state events as it progresses. A
// session-scoped disable is cleared first, which makes this also the
// enable path for servers disabled at runtime. A server disabled in
// configuration is refused; the config itself has to enable it.
func ReconnectSingle(ctx context.Context, cfg *config.ConfigStore, name string) error {
	m, err := mcpConfigFor(cfg, name)
	if err != nil {
		return err
	}
	if m.Disabled {
		return fmt.Errorf("mcp '%s' is disabled in configuration", name)
	}

	sessionDisabled.Del(name)
	teardown(name)
	updateState(name, StateStarting, nil, nil, Counts{}, withPending(m))
	goInitClient(ctx, cfg, name, m, nil)
	slog.Info("Reconnecting MCP server", "name", name)
	return nil
}

// DisableSingleForSession disables a server for the rest of the
// process without touching its configuration: the session is torn
// down, the state becomes StateDisabled, and the name is marked so
// config reconciliation leaves it alone until it is reconnected or
// the process exits.
func DisableSingleForSession(cfg *config.ConfigStore, name string) error {
	if _, err := mcpConfigFor(cfg, name); err != nil {
		return err
	}

	sessionDisabled.Set(name, true)
	teardown(name)
	updateState(name, StateDisabled, nil, nil, Counts{})
	slog.Info("Disabled MCP server for this session", "name", name)
	return nil
}

// goInitClient launches initClient in a goroutine with panic recovery.
// Shared by Initialize and Reinitialize so the panic-to-state policy
// lives in one place. wg, if non-nil, is Done when the attempt finishes
// (success or failure); Initialize uses it to await startup. The goroutine
// captures the server's generation at launch so a concurrent teardown
// invalidates its result rather than letting it register a stale session.
func goInitClient(ctx context.Context, cfg *config.ConfigStore, name string, m config.MCPConfig, wg *sync.WaitGroup) {
	gen := currentGen(name)
	go func() {
		if wg != nil {
			defer wg.Done()
		}
		defer func() {
			if r := recover(); r != nil {
				var err error
				switch v := r.(type) {
				case error:
					err = v
				case string:
					err = fmt.Errorf("panic: %s", v)
				default:
					err = fmt.Errorf("panic: %v", v)
				}
				failIfCurrent(name, gen, err)
				slog.Error("Panic in MCP client initialization", "error", err, "name", name)
			}
		}()
		start := time.Now()
		err := initClient(ctx, cfg, name, m, gen, cfg.Resolver())
		slog.Debug(
			"MCP client initialization finished",
			"name", name,
			"duration", time.Since(start).Truncate(time.Millisecond).String(),
			"error", err,
		)
	}()
}

// currentGen returns a server's current generation without bumping it.
func currentGen(name string) uint64 {
	g, _ := gens.Get(name)
	return g
}

// teardown closes a server's session and clears its tools, prompts,
// resources, and auth state, then bumps the server's generation so any
// in-flight initialization for it is discarded on commit. It leaves the
// states entry intact; callers decide whether to delete or update it.
// Shared by DisableSingle, removeServer, and the restart path in
// Reinitialize.
func teardown(name string) {
	g, _ := gens.Get(name)
	gens.Set(name, g+1)
	if session, ok := sessions.Take(name); ok {
		closeSession(name, session)
	}
	clearMCPData(name)
}

// mcpConfigFor returns the configured MCP server entry for name, or an
// error listing the configured names when it does not exist. Single
// source for the per-command lookup guards.
func mcpConfigFor(cfg *config.ConfigStore, name string) (config.MCPConfig, error) {
	m, ok := cfg.Config().MCP[name]
	if !ok {
		return config.MCPConfig{}, fmt.Errorf("mcp '%s' not found in configuration; available: %s", name, configuredServerNames(cfg))
	}
	return m, nil
}

// requireMCPOAuth rejects configurations the interactive OAuth flow
// cannot serve: only HTTP servers with OAuth enabled qualify.
func requireMCPOAuth(name string, m config.MCPConfig) error {
	if !m.UsesOAuthFlow() {
		return fmt.Errorf("mcp '%s' does not use OAuth authentication", name)
	}
	return nil
}

// configuredServerNames renders the configured MCP server names for error
// messages so a caller that used an invented name can see what exists.
func configuredServerNames(cfg *config.ConfigStore) string {
	names := make([]string, 0, len(cfg.Config().MCP))
	for name := range cfg.Config().MCP {
		names = append(names, name)
	}
	if len(names) == 0 {
		return "none are configured"
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

func getOrRenewClient(ctx context.Context, cfg *config.ConfigStore, name string) (*ClientSession, error) {
	m, err := mcpConfigFor(cfg, name)
	if err != nil {
		return nil, err
	}
	if m.Disabled {
		return nil, fmt.Errorf("mcp '%s' is disabled", name)
	}
	timeout := mcpTimeout(m)

	// Fast path: reuse a healthy session without taking the renewal lock.
	if sess, ok := sessions.Get(name); ok {
		if err := pingSession(ctx, sess, timeout); err == nil {
			return sess, nil
		}
	}

	// Serialize renewals per server. Two concurrent tool calls can both
	// observe a dead session and race to rebuild it: one may close the
	// session the other just registered, or overwrite and leak a live
	// replacement. Under this lock only the first arrival rebuilds; later
	// arrivals re-check and reuse the healthy result.
	mu := renewLock(name)
	mu.Lock()
	defer mu.Unlock()

	// Under the lock the map is stable: any in-flight renewal has finished and
	// either re-registered its session or failed and left none. A renewal
	// removes the session transiently (StateError takes it before rebuilding),
	// so this check must happen here rather than before the lock — otherwise a
	// caller arriving mid-renewal sees no session and wrongly reports the
	// server unavailable.
	sess, ok := sessions.Get(name)
	if !ok {
		state, hasState := states.Get(name)
		switch {
		case !hasState:
			return nil, fmt.Errorf("mcp '%s' not available", name)
		case state.State == StateNeedsAuth:
			return nil, fmt.Errorf("mcp '%s' requires authentication before it can be used", name)
		default:
			return nil, fmt.Errorf("mcp '%s' not available (state: %s)", name, state.State)
		}
	}

	// A concurrent goroutine may have already renewed the session while we
	// waited for the lock. Reuse it if it is now healthy.
	pingErr := pingSession(ctx, sess, timeout)
	if pingErr == nil {
		return sess, nil
	}

	state, _ := states.Get(name)
	// StateError closes the dead session and clears its tools, prompts, and
	// resources from the registry. Report the failure against the exact
	// session that failed the ping so only that session is torn down.
	updateState(name, StateError, maybeTimeoutErr(pingErr, timeout), sess, state.Counts)

	// Capture the generation so a reconcile teardown that lands mid-renewal
	// invalidates this rebuild instead of letting it clobber the newer one.
	gen := currentGen(name)
	newSess, err := newSession(ctx, cfg, name, m, cfg.Resolver(), channelEnabled(cfg.Overrides().EnabledChannels, name))
	if err != nil {
		if currentGen(name) == gen {
			clearMCPData(name)
		}
		// If an OAuth MCP fails to reconnect because the token is no
		// longer valid, clear the stale token and prompt the user to
		// re-authenticate instead of leaving it in an error state.
		if m.UsesOAuthFlow() && currentGen(name) == gen {
			if m.OAuthToken != nil && isOAuthInitErr(err) {
				clearOAuthToken(cfg, name)
			}
			updateState(name, StateNeedsAuth, nil, nil, Counts{})
			slog.Info("MCP OAuth session expired, re-authentication required", "name", name, "error", err)
			return nil, err
		}
		failIfCurrent(name, gen, err)
		return nil, err
	}

	// StateError cleared this server's tools, prompts, and resources from the
	// registry; committing re-lists and re-registers them all on the fresh
	// session, so the agent does not reconnect to empty registries.
	if err := commitSession(ctx, cfg, name, m, gen, newSess); err != nil {
		return nil, err
	}
	return newSess, nil
}

const statelessProtocolVersion = "2026-07-28"

func pingSession(ctx context.Context, s *ClientSession, timeout time.Duration) error {
	pingCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if s.InitializeResult().ProtocolVersion >= statelessProtocolVersion {
		_, err := s.Discover(pingCtx, nil)
		return err
	}
	return s.Ping(pingCtx, nil)
}

// closeSession closes an MCP session, logging only unexpected errors. EOF,
// context cancellation, and a killed child are the ordinary result of tearing
// a session down and are not worth surfacing.
func closeSession(name string, s *ClientSession) {
	if err := s.Close(); err != nil &&
		!errors.Is(err, io.EOF) &&
		!errors.Is(err, context.Canceled) &&
		err.Error() != "signal: killed" {
		slog.Warn("Error closing MCP session", "name", name, "error", err)
	}
}

// stateOpt mutates the ClientInfo a transition is about to publish. Config
// recording is opt-in: only the sites that actually own a config (the connect
// and starting paths) pass one, so the many error and count-refresh call sites
// can't accidentally clobber the recorded config by passing a zero value.
type stateOpt func(*ClientInfo)

// withConfig records the config now in effect. Used on StateConnected.
func withConfig(m config.MCPConfig) stateOpt {
	return func(i *ClientInfo) {
		i.Config = m
		i.PendingConfig = nil
	}
}

// withPending records the config an in-flight attempt is connecting with.
// Used on StateStarting.
func withPending(m config.MCPConfig) stateOpt {
	return func(i *ClientInfo) {
		mc := m
		i.PendingConfig = &mc
	}
}

// updateState updates the state of an MCP client and publishes an event.
//
// Config bookkeeping is split between the caller and the state machine:
//   - Callers that own a config opt in via withConfig (StateConnected) or
//     withPending (StateStarting). Everyone else leaves the recorded config
//     untouched, so an error or count refresh can't wipe it.
//   - The state machine owns the transitions with fixed semantics:
//     StateDisabled clears both so a later re-enable with an unchanged config
//     is seen as new rather than skipped as already initialized.
func updateState(name string, state State, err error, client *ClientSession, counts Counts, opts ...stateOpt) {
	prev, _ := states.Get(name)
	info := prev
	info.Name = name
	info.State = state
	info.Error = err
	info.Client = client
	info.Counts = counts
	for _, opt := range opts {
		opt(&info)
	}
	switch state {
	case StateConnected:
		// Count refreshes republish StateConnected for the same session;
		// only a new connection restarts the "connected for" clock.
		if prev.State != StateConnected || prev.Client != client {
			info.ConnectedAt = time.Now()
		}
	case StateDisabled:
		info.Config = config.MCPConfig{}
		info.PendingConfig = nil
	case StateError:
		// A session that has errored is dead to us: close it so the child
		// process and its stdio pipes are released, and clear its registry
		// entries so the agent stops advertising capabilities it can no
		// longer call (without that, harness_info / the `/mcp` menu and the
		// tool list handed to the LLM diverge). Crucially, close exactly the
		// session that errored (the client argument): if the registry
		// already holds a DIFFERENT session — a newer, healthy one another
		// path installed — leave it and its registrations alone. Closing
		// "whatever is in the map" here let a stale error transition (e.g. a
		// refresh that raced a renewal) tear down the healthy replacement.
		//
		// A nil client is a failed attempt that never registered anything
		// (connects commit only on success), so there is nothing of its to
		// close; whatever is registered belongs to someone else.
		if client != nil {
			if cur, ok := sessions.Get(name); ok && cur == client {
				sessions.Del(name)
				allTools.Del(name)
				allPrompts.Del(name)
				allResources.Del(name)
			}
			closeSession(name, client)
		}
		// Never publish a dead session on the state.
		info.Client = nil
	default:
	}
	states.Set(name, info)

	// Publish state change event
	broker.Publish(pubsub.UpdatedEvent, Event{
		Type:   EventStateChanged,
		Name:   name,
		State:  state,
		Error:  err,
		Counts: counts,
	})
}

func createSession(ctx context.Context, cfg *config.ConfigStore, name string, m config.MCPConfig, resolver config.VariableResolver, channelOptIn bool) (*ClientSession, error) {
	timeout := mcpTimeout(m)
	mcpCtx, cancel := context.WithCancel(ctx)
	cancelTimer := time.AfterFunc(timeout, cancel)

	transport, oauthHandler, err := createTransport(mcpCtx, cfg, name, m, resolver)
	if err != nil {
		slog.Error("Error creating MCP client", "error", err, "name", name)
		cancel()
		cancelTimer.Stop()
		return nil, err
	}

	// If the caller requested a browser-suppressed flow (server-driven
	// remote auth), suppress the handler's local browser open; the caller
	// surfaces MCPAuthURL(name) to the user on their own machine.
	if oauthHandler != nil {
		if suppress, _ := ctx.Value(suppressBrowserKey{}).(bool); suppress {
			oauthHandler.SetBrowserSuppress(true)
		}
	}

	// A stdio server runs in a scope of its own, so the kernel killing it
	// for running out of memory leaves Harness standing.
	var scoped *scopedTransport
	if ct, ok := transport.(*mcp.CommandTransport); ok {
		scoped = newScopedTransport(name, ct)
		transport = scoped
	}

	// Wrap the transport so channel notifications can be intercepted. The
	// gate starts undecided: notifications that arrive during capability
	// negotiation are buffered. After Connect resolves, the gate is opened
	// (and the buffer drained) only when the server declares the channel
	// capability AND was opted in via --channels; otherwise it is closed
	// (buffer discarded). This prevents early notifications from being lost.
	channelGate := newChannelGate()
	transport = &channelTransport{inner: transport, name: name, gate: channelGate}

	// When the server is marked Sessionless, the tools/prompts/resources
	// list-changed handlers are omitted. The go-sdk opens a SEP-2575
	// "subscriptions/listen" stream whenever any of those handlers is set
	// (client.go), and sessionless streamable-HTTP servers such as GitHub MCP
	// answer that POST with 404 ("session not found"), which the SDK treats
	// as fatal and tears the connection down. Setting the flag lets those
	// servers connect at the cost of live list-changed notifications.
	opts := &mcp.ClientOptions{
		LoggingMessageHandler: func(ctx context.Context, req *mcp.LoggingMessageRequest) {
			level := parseLevel(string(req.Params.Level))
			slog.Log(ctx, level, "MCP log", "name", name, "logger", req.Params.Logger, "data", req.Params.Data)
		},
	}
	// Advertise elicitation only when someone can actually answer: the
	// handler routes server questions to the user via the question
	// service (see SetElicitationHandler).
	if elicit := currentElicitationHandler(name); elicit != nil {
		opts.ElicitationHandler = elicit
	}
	if !m.IsSessionless() {
		opts.ToolListChangedHandler = func(context.Context, *mcp.ToolListChangedRequest) {
			broker.Publish(pubsub.UpdatedEvent, Event{
				Type: EventToolsListChanged,
				Name: name,
			})
		}
		opts.PromptListChangedHandler = func(context.Context, *mcp.PromptListChangedRequest) {
			broker.Publish(pubsub.UpdatedEvent, Event{
				Type: EventPromptsListChanged,
				Name: name,
			})
		}
		opts.ResourceListChangedHandler = func(context.Context, *mcp.ResourceListChangedRequest) {
			broker.Publish(pubsub.UpdatedEvent, Event{
				Type: EventResourcesListChanged,
				Name: name,
			})
		}
	}
	client := mcp.NewClient(
		&mcp.Implementation{
			Name:    "harness",
			Version: version.Version,
			Title:   "Harness",
		},
		opts,
	)

	session, err := client.Connect(mcpCtx, transport, nil)
	if err != nil {
		err = maybeStdioErr(err, transport)
		err = maybeTimeoutErr(err, timeout)
		slog.Error("MCP client failed to initialize", "error", err, "name", name)
		cancel()
		cancelTimer.Stop()
		return nil, err
	}

	cancelTimer.Stop()
	slog.Debug("MCP client initialized", "name", name)

	// Resolve the channel gate: open only for a server that both declares
	// the claude/channel capability and was opted in via --channels.
	// Otherwise close it (fail closed). Resolving drains buffered messages
	// that arrived during negotiation so a fast server does not lose early
	// events.
	if channelOptIn && hasChannelCapability(session.InitializeResult()) {
		buffered := channelGate.resolve(true)
		for _, raw := range buffered {
			publishChannelMessage(mcpCtx, name, raw)
		}
		slog.Info("MCP channel enabled", "name", name, "buffered", len(buffered))
	} else {
		channelGate.resolve(false)
	}

	var scope *procscope.Scope
	if scoped != nil {
		scope = scoped.serverScope()
	}
	return &ClientSession{
		ClientSession: session,
		cancel:        cancel,
		oauthHandler:  oauthHandler,
		scope:         scope,
	}, nil
}

// transportWrapper is implemented by every transport decorator harness layers
// around a base transport, so diagnostics that need the innermost transport
// can reach it without knowing which decorators are in play.
type transportWrapper interface {
	unwrapTransport() mcp.Transport
}

// unwrapTransport peels every decorator off a transport and returns the
// innermost one.
func unwrapTransport(transport mcp.Transport) mcp.Transport {
	for {
		w, ok := transport.(transportWrapper)
		if !ok {
			return transport
		}
		transport = w.unwrapTransport()
	}
}

// maybeStdioErr if a stdio mcp prints an error in non-json format, it'll fail
// to parse, and the cli will then close it, causing the EOF error.
// so, if we got an EOF err, and the transport is STDIO, we try to exec it
// again with a timeout and collect the output so we can add details to the
// error.
// this happens particularly when starting things with npx, e.g. if node can't
// be found or some other error like that.
func maybeStdioErr(err error, transport mcp.Transport) error {
	if !errors.Is(err, io.EOF) {
		return err
	}
	// The transport is wrapped in one or more decorators before Connect (the
	// channel gate today); the stdio transport we're probing for is the
	// innermost one. Unwrap all of them — without this the assertion below
	// never matches and stdio startup failures report a bare EOF instead of
	// the child's actual output. Every wrapper must implement
	// unwrapTransport or it will hide this diagnostic again.
	transport = unwrapTransport(transport)
	ct, ok := transport.(*mcp.CommandTransport)
	if !ok {
		return err
	}
	if err2 := stdioCheck(ct.Command); err2 != nil {
		err = errors.Join(err, err2)
	}
	return err
}

func maybeTimeoutErr(err error, timeout time.Duration) error {
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("timed out after %s", timeout)
	}
	return err
}

func createTransport(ctx context.Context, cfg *config.ConfigStore, name string, m config.MCPConfig, resolver config.VariableResolver) (mcp.Transport, *mcpoauth.Handler, error) {
	switch m.Type {
	case config.MCPStdio:
		command, err := resolver.ResolveValue(m.Command)
		if err != nil {
			return nil, nil, fmt.Errorf("invalid mcp command: %w", err)
		}
		if strings.TrimSpace(command) == "" {
			return nil, nil, fmt.Errorf("mcp stdio config requires a non-empty 'command' field")
		}
		args, err := m.ResolvedArgs(resolver)
		if err != nil {
			return nil, nil, err
		}
		envs, err := m.ResolvedEnv(resolver)
		if err != nil {
			return nil, nil, err
		}
		cmd := exec.CommandContext(ctx, home.Long(command), args...)
		cmd.Env = append(os.Environ(), envs...)
		// Run the child in its own process group and kill the whole group when
		// the session context is cancelled. A stdio server often spawns its own
		// children (signal-mcp launches signal-cli); os/exec's default
		// cancellation kills only the direct child, orphaning the rest with
		// PPID 1 — production accumulated 15+ such zombies over two days.
		configureStdioProcess(cmd)
		return &mcp.CommandTransport{
			Command: cmd,
		}, nil, nil
	case config.MCPHttp, config.MCPSSE:
		return createRemoteTransport(ctx, cfg, name, m, resolver)
	default:
		return nil, nil, fmt.Errorf("unsupported mcp type: %s", m.Type)
	}
}

// createRemoteTransport builds the HTTP or SSE transport. Configured
// headers apply to both, with or without OAuth.
func createRemoteTransport(ctx context.Context, cfg *config.ConfigStore, name string, m config.MCPConfig, resolver config.VariableResolver) (mcp.Transport, *mcpoauth.Handler, error) {
	url, err := m.ResolvedURL(resolver)
	if err != nil {
		return nil, nil, err
	}
	if strings.TrimSpace(url) == "" {
		return nil, nil, fmt.Errorf("mcp %s config requires a non-empty 'url' field", m.Type)
	}
	headers, err := m.ResolvedHeaders(resolver)
	if err != nil {
		return nil, nil, err
	}

	var (
		roundTripper http.RoundTripper = &headerRoundTripper{headers: headers}
		oauthHandler *mcpoauth.Handler
	)
	if m.OAuth {
		oauthHandler, err = newOAuthHandler(ctx, cfg, name, m, url, resolver)
		if err != nil {
			return nil, nil, err
		}
	}

	if m.Type == config.MCPHttp {
		transport := &mcp.StreamableClientTransport{
			Endpoint:   url,
			HTTPClient: &http.Client{Transport: roundTripper},
		}
		if oauthHandler != nil {
			transport.OAuthHandler = oauthHandler
		}
		return transport, oauthHandler, nil
	}

	// SSE transports don't support the SDK's OAuthHandler natively, so the
	// HTTP transport is wrapped with a round-tripper that injects bearer
	// tokens and handles 401-triggered authorization. Based on Bruno
	// Krugel's oauthRoundTripper from PR #3396.
	if oauthHandler != nil {
		roundTripper = newOAuthRoundTripper(oauthHandler, roundTripper)
	}
	return &mcp.SSEClientTransport{
		Endpoint:   url,
		HTTPClient: &http.Client{Transport: roundTripper},
	}, oauthHandler, nil
}

// oauthTokenKey is the config field an MCP server's OAuth token lives in.
func oauthTokenKey(name string) string {
	return config.MCPFieldPath(name, "oauth_token")
}

// newOAuthHandler builds the OAuth handler for a remote server and
// publishes it for MCPAuthURL. The handler persists the token (and the
// client registration and endpoints needed to refresh it) on every
// exchange and refresh.
func newOAuthHandler(ctx context.Context, cfg *config.ConfigStore, name string, m config.MCPConfig, url string, resolver config.VariableResolver) (*mcpoauth.Handler, error) {
	tokenSaver := func(tok *oauth.Token) {
		if err := cfg.SetConfigField(config.ScopeGlobal, oauthTokenKey(name), tok); err != nil {
			slog.Warn("Failed to persist MCP OAuth token", "name", name, "error", err)
		} else {
			slog.Info("Persisted MCP OAuth token", "name", name)
		}
	}

	// A pre-registered client is required for servers that do not support
	// dynamic client registration (e.g. GitHub, Slack). Resolve the
	// credentials through the shell like other config values so $VAR and
	// $(cmd) work.
	var preregistered *oauth.OAuthClient
	if strings.TrimSpace(m.OAuthClientID) != "" {
		clientID, err := resolver.ResolveValue(m.OAuthClientID)
		if err != nil {
			return nil, fmt.Errorf("oauth_client_id: %w", err)
		}
		clientSecret, err := resolver.ResolveValue(m.OAuthClientSecret)
		if err != nil {
			return nil, fmt.Errorf("oauth_client_secret: %w", err)
		}
		preregistered = &oauth.OAuthClient{
			ClientID:     strings.TrimSpace(clientID),
			ClientSecret: strings.TrimSpace(clientSecret),
		}
	}

	// Normalize trailing slash for PRM discovery compatibility.
	normalizedURL := strings.TrimSuffix(url, "/")
	handler, err := mcpoauth.NewHandler(name, normalizedURL, m.OAuthToken, preregistered, tokenSaver, mcpoauth.IsInteractive(ctx), m.OAuthCallbackPort)
	if err != nil {
		return nil, fmt.Errorf("failed to create OAuth handler for mcp %q: %w", name, err)
	}
	authURLs.Set(name, handler)
	return handler, nil
}

type headerRoundTripper struct {
	headers map[string]string
}

func (rt headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	for k, v := range rt.headers {
		req.Header.Set(k, v)
	}
	return http.DefaultTransport.RoundTrip(req)
}

// oauthRoundTripper wraps an HTTP transport with OAuth bearer token
// injection and 401-triggered authorization. Used for SSE transports
// that don't support the SDK's OAuthHandler natively. Based on Bruno
// Krugel's implementation from PR #3396.
type oauthRoundTripper struct {
	base    http.RoundTripper
	handler auth.OAuthHandler
}

func newOAuthRoundTripper(handler auth.OAuthHandler, base http.RoundTripper) *oauthRoundTripper {
	return &oauthRoundTripper{base: base, handler: handler}
}

func (rt *oauthRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := rt.doRequestWithToken(req)
	if err != nil {
		return nil, err
	}

	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		if authErr := rt.handler.Authorize(req.Context(), req, resp); authErr != nil {
			// Authorization could not be completed; hand the 401 back so the
			// caller sees the server's refusal rather than a transport error.
			return resp, nil //nolint:nilerr // hand the server's 401 back rather than a transport error
		}
		resp.Body.Close()
		return rt.doRequestWithToken(req.Clone(req.Context()))
	}

	return resp, nil
}

func (rt *oauthRoundTripper) doRequestWithToken(req *http.Request) (*http.Response, error) {
	ts, err := rt.handler.TokenSource(req.Context())
	if err != nil {
		return nil, fmt.Errorf("oauth token source: %w", err)
	}
	if ts != nil {
		token, err := ts.Token()
		if err == nil && token != nil {
			req.Header.Set("Authorization", "Bearer "+token.AccessToken)
		}
	}
	return rt.base.RoundTrip(req)
}

func mcpTimeout(m config.MCPConfig) time.Duration {
	if m.Timeout > 0 {
		return time.Duration(m.Timeout) * time.Second
	}
	// OAuth flows require user interaction in a browser, so use a
	// generous default to avoid timing out mid-auth.
	if m.OAuth {
		return 30 * time.Second
	}
	return 10 * time.Second
}

// hasUsableToken returns true if the saved OAuth token has an access
// token that can be used or refreshed. A token with an empty access
// token is structurally invalid and should be treated as missing.
func hasUsableToken(tok *oauth.Token) bool {
	return tok != nil && tok.AccessToken != ""
}

// isOAuthInitErr returns true if the error indicates the OAuth token
// is missing, no longer valid, or cannot be refreshed. This covers:
//   - invalid_grant: expired or revoked refresh tokens
//   - invalid_client: deleted or deactivated client registrations
//   - "no token available": the handler had no cached token to use
//   - interactive authorization was required but withheld during startup
func isOAuthInitErr(err error) bool {
	if errors.Is(err, mcpoauth.ErrInteractiveAuthRequired) {
		return true
	}
	if rErr, ok := errors.AsType[*oauth2.RetrieveError](err); ok {
		return rErr.ErrorCode == "invalid_grant" || rErr.ErrorCode == "invalid_client"
	}
	msg := err.Error()
	return strings.Contains(msg, "invalid_grant") ||
		strings.Contains(msg, "invalid_client") ||
		strings.Contains(msg, "no token available")
}

// clearOAuthToken removes the persisted OAuth token for a named MCP
// server from the global config so subsequent startups don't retry
// with a known-bad refresh token.
func clearOAuthToken(cfg *config.ConfigStore, name string) {
	key := oauthTokenKey(name)
	if err := cfg.RemoveConfigField(config.ScopeGlobal, key); err != nil {
		slog.Warn("Failed to clear stale MCP OAuth token", "name", name, "error", err)
	}
}

// clearMCPData removes a stale MCP server's tools, prompts,
// resources, and auth handlers from global state so they are not
// served to the agent.
func clearMCPData(name string) {
	allTools.Del(name)
	allPrompts.Del(name)
	allResources.Del(name)
	if h, ok := authURLs.Get(name); ok {
		h.Close()
		authURLs.Del(name)
	}
}

func stdioCheck(old *exec.Cmd) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()
	// old.Args includes argv0 as the first element; exec.CommandContext
	// prepends old.Path as argv0, so we must skip it to avoid duplication
	// (e.g. "npx npx -y pkg" instead of "npx -y pkg").
	args := old.Args
	if len(args) > 0 {
		args = args[1:]
	}
	// The re-run is contained like the server it stands in for.
	name, argv, scope := procscope.Servers.Command("mcp-check", old.Path, args)
	defer scope.Kill()
	cmd := exec.CommandContext(ctx, name, argv...)
	cmd.Env = old.Env
	out, err := cmd.CombinedOutput()
	if err == nil || errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil
	}
	return fmt.Errorf("%w: %s", err, string(out))
}
