package config

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/stubbedev/harness/internal/toolname"

	"github.com/stubbedev/harness/internal/catalog"
	"github.com/stubbedev/harness/internal/csync"
	"github.com/stubbedev/harness/internal/oauth"
	"github.com/stubbedev/harness/internal/oauth/copilot"
	"github.com/stubbedev/harness/internal/verification"
)

const (
	appName              = "harness"
	defaultDataDirectory = ".harness"
	defaultInitializeAs  = "AGENTS.md"
)

var defaultContextPaths = []string{
	".github/copilot-instructions.md",
	".cursorrules",
	".cursor/rules/",
	"CLAUDE.md",
	"CLAUDE.local.md",
	"GEMINI.md",
	"gemini.md",
	"harness.md",
	"harness.local.md",
	"Harness.md",
	"Harness.local.md",
	"HARNESS.md",
	"HARNESS.local.md",
	"AGENTS.md",
	"agents.md",
	"Agents.md",
}

type SelectedModelType string

// String returns the string representation of the [SelectedModelType].
func (s SelectedModelType) String() string {
	return string(s)
}

const (
	SelectedModelTypeLarge SelectedModelType = "large"
	SelectedModelTypeSmall SelectedModelType = "small"
)

const (
	AgentCoder string = "coder"
	AgentTask  string = "task"
	// AgentFast is the task agent's cheap twin: same tool set, run on the
	// small model. It exists so fanning work out in parallel has a
	// zero-config target that does not cost a large-model call per branch.
	AgentFast string = "fast"
)

type SelectedModel struct {
	// The model id as used by the provider API.
	// Required.
	Model string `json:"model" jsonschema:"required,description=The model ID as used by the provider API,example=gpt-4o"`
	// The model provider, same as the key/id used in the providers config.
	// Required.
	Provider catalog.InferenceProvider `json:"provider" jsonschema:"required,description=The model provider ID that matches a key in the providers config,example=openai"`

	// Only used by models that use the openai provider and need this set.
	ReasoningEffort string `json:"reasoning_effort,omitempty" jsonschema:"description=Reasoning effort level for OpenAI models that support it,enum=low,enum=medium,enum=high"`

	// Used by anthropic models that can reason to indicate if the model should think.
	Think bool `json:"think,omitempty" jsonschema:"description=Enable thinking mode for Anthropic models that support reasoning"`

	// Overrides the default model configuration.
	MaxTokens        int64    `json:"max_tokens,omitempty" jsonschema:"description=Maximum tokens for model responses; reserved from the same context window as the prompt so a high value shrinks the usable input budget,maximum=200000,example=4096"`
	Temperature      *float64 `json:"temperature,omitempty" jsonschema:"description=Sampling temperature,minimum=0,maximum=1,example=0.7"`
	TopP             *float64 `json:"top_p,omitempty" jsonschema:"description=Top-p (nucleus) sampling parameter,minimum=0,maximum=1,example=0.9"`
	TopK             *int64   `json:"top_k,omitempty" jsonschema:"description=Top-k sampling parameter"`
	FrequencyPenalty *float64 `json:"frequency_penalty,omitempty" jsonschema:"description=Frequency penalty to reduce repetition"`
	PresencePenalty  *float64 `json:"presence_penalty,omitempty" jsonschema:"description=Presence penalty to increase topic diversity"`

	// Override provider specific options.
	ProviderOptions map[string]any `json:"provider_options,omitempty" jsonschema:"description=Additional provider-specific options for the model"`
}

// Equal reports whether both selections point at the same provider model.
// SelectedModel itself cannot be compared with == because it carries a map.
func (m SelectedModel) Equal(other SelectedModel) bool {
	return m.Provider == other.Provider && m.Model == other.Model
}

type ProviderConfig struct {
	// The provider's id.
	ID catalog.InferenceProvider `json:"id,omitempty" jsonschema:"description=Unique identifier for the provider,example=openai"`
	// The provider's name, used for display purposes.
	Name string `json:"name,omitempty" jsonschema:"description=Human-readable name for the provider,example=OpenAI"`
	// The provider's API endpoint.
	BaseURL string `json:"base_url,omitempty" jsonschema:"description=Base URL for the provider's API,format=uri,example=https://api.openai.com/v1"`
	// The provider type, e.g. "openai", "anthropic", etc. if empty it defaults to openai.
	Type catalog.Type `json:"type,omitempty" jsonschema:"description=Provider type that determines the API format,default=openai"`
	// The configured API key template.
	APIKey string `json:"api_key,omitempty" jsonschema:"description=API key for authentication with the provider,example=$OPENAI_API_KEY"`
	// ResolvedAPIKey is the credential currently used to build provider clients.
	ResolvedAPIKey string `json:"-" jsonschema:"-"`
	// APIKeyResolutionError prevents a provider from being built with a silently dropped credential.
	APIKeyResolutionError error `json:"-" jsonschema:"-"`
	// OAuthToken for providers that use OAuth2 authentication.
	OAuthToken *oauth.Token `json:"oauth,omitempty" jsonschema:"description=OAuth2 token for authentication with the provider"`
	// Marks the provider as disabled.
	Disable bool `json:"disable,omitempty" jsonschema:"description=Whether this provider is disabled,default=false"`

	// Custom system prompt prefix.
	SystemPromptPrefix string `json:"system_prompt_prefix,omitempty" jsonschema:"description=Custom prefix to add to system prompts for this provider"`

	// Extra headers to send with each request to the provider. Values
	// run through shell expansion at config-load time, so $VAR and
	// $(cmd) work the same way they do in MCP headers. A header whose
	// value resolves to the empty string (unset bare $VAR under
	// lenient nounset, $(echo), or literal "") is omitted from the
	// outgoing request rather than sent as "Header:".
	ExtraHeaders map[string]string `json:"extra_headers,omitempty" jsonschema:"description=Additional HTTP headers to send with requests"`
	// ExtraBody is merged verbatim into OpenAI-compatible request
	// bodies. String values are NOT shell-expanded: this is a plain
	// JSON passthrough so that arbitrary provider-extension fields
	// (numbers, nested objects, booleans) round-trip without a
	// recursive walker guessing at intent. If you need an env-var-
	// driven value at request time, put it in extra_headers, or in
	// the provider's top-level api_key / base_url, all of which do
	// expand.
	ExtraBody map[string]any `json:"extra_body,omitempty" jsonschema:"description=Additional fields to include in request bodies\\, only works with openai-compatible providers"`

	// DisableHTTP2 forces HTTP/1.1 for this provider. Needed for gateways
	// that are broken only on their HTTP/2 path -- ai.eu.corti.app answers
	// 413 to any body over ~64KB over HTTP/2 while serving the same body
	// fine over HTTP/1.1, which makes it reject every Harness turn.
	DisableHTTP2 bool `json:"disable_http2,omitempty" jsonschema:"description=Force HTTP/1.1 for this provider - for gateways that mishandle HTTP/2 request bodies,default=false"`

	ProviderOptions map[string]any `json:"provider_options,omitempty" jsonschema:"description=Additional provider-specific options for this provider"`

	// Used to pass extra parameters to the provider.
	ExtraParams map[string]string `json:"-"`

	APIVersion string `json:"api_version,omitempty" jsonschema:"description=Azure OpenAI API version (Azure only); falls back to $AZURE_OPENAI_API_VERSION,example=2025-01-01-preview"`
	Project    string `json:"project,omitempty" jsonschema:"description=Google Cloud project (Vertex AI only); falls back to $VERTEXAI_PROJECT"`
	Location   string `json:"location,omitempty" jsonschema:"description=Google Cloud location (Vertex AI only); falls back to $VERTEXAI_LOCATION,example=us-east5"`
	Region     string `json:"region,omitempty" jsonschema:"description=AWS region (Bedrock only); falls back to the AWS SDK's own resolution,example=us-east-1"`
	Profile    string `json:"profile,omitempty" jsonschema:"description=AWS shared config profile (Bedrock only); falls back to $AWS_PROFILE"`

	// AWSAuthRefresh is a shell command run when Bedrock returns a
	// credential error. Output is discarded to avoid corrupting the TUI.
	AWSAuthRefresh string `json:"aws_auth_refresh,omitempty" jsonschema:"description=Shell command to run when AWS credentials expire (Bedrock only)."`

	// Skip cost accumulation for this provider when using subscription or flat rate billing.
	FlatRate bool `json:"flat_rate,omitempty" jsonschema:"description=Flat-rate mode for this provider"`

	// AutoDiscoverModels controls model discovery via /v1/models endpoint.
	// When Models is empty and this is nil or true, Harness auto-discovers
	// models. When true and Models is non-empty, discovered models are
	// merged in (user-specified models take precedence). When false,
	// only explicitly listed models are used.
	AutoDiscoverModels *bool `json:"discover_models,omitempty" jsonschema:"description=Auto-discover models from /v1/models endpoint. When true with existing models they are merged (yours win),default=true"`

	// The provider models
	Models []catalog.Model `json:"models,omitempty" jsonschema:"description=List of models available from this provider"`
}

// ToProvider converts the [ProviderConfig] to a [catalog.Provider].
func (c *ProviderConfig) ToProvider() catalog.Provider {
	return catalog.Provider{
		Name:   c.Name,
		ID:     c.ID,
		Models: slices.Clone(c.Models),
	}
}

// UseOAuthToken makes token the provider's credential: its access token
// is the key and its headers, and Copilot's when the provider is Copilot,
// join the extra headers. The headers are written into a copy:
// ProviderConfig is copied by value, so the map may be shared with a
// published Config that request code is reading concurrently.
func (c *ProviderConfig) UseOAuthToken(token *oauth.Token) {
	c.OAuthToken = token
	c.ResolvedAPIKey = token.AccessToken
	c.APIKeyResolutionError = nil
	headers := maps.Clone(c.ExtraHeaders)
	if headers == nil {
		headers = make(map[string]string)
	}
	if c.ID == catalog.InferenceProviderCopilot {
		maps.Copy(headers, copilot.Headers())
	}
	maps.Copy(headers, token.Headers)
	c.ExtraHeaders = headers
}

type MCPType string

const (
	MCPStdio MCPType = "stdio"
	MCPSSE   MCPType = "sse"
	MCPHttp  MCPType = "http"
)

type MCPConfig struct {
	Command       string            `json:"command,omitempty" jsonschema:"description=Command to execute for stdio MCP servers,example=npx"`
	Env           map[string]string `json:"env,omitempty" jsonschema:"description=Environment variables to set for the MCP server"`
	Args          []string          `json:"args,omitempty" jsonschema:"description=Arguments to pass to the MCP server command"`
	Type          MCPType           `json:"type" jsonschema:"required,description=Type of MCP connection,enum=stdio,enum=sse,enum=http,default=stdio"`
	URL           string            `json:"url,omitempty" jsonschema:"description=URL for HTTP or SSE MCP servers,format=uri,example=http://localhost:3000/mcp"`
	Disabled      bool              `json:"disabled,omitempty" jsonschema:"description=Whether this MCP server is disabled,default=false"`
	DisabledTools []string          `json:"disabled_tools,omitempty" jsonschema:"description=List of tools from this MCP server to disable,example=get-library-doc"`
	EnabledTools  []string          `json:"enabled_tools,omitempty" jsonschema:"description=Allow list of tools from this MCP server,example=get-library-doc"`
	Timeout       int               `json:"timeout,omitempty" jsonschema:"description=Timeout in seconds for MCP server connections,default=10,example=30,example=60,example=120"`

	// ToolSearch defer-loads this server's tools behind a search tool
	// instead of expanding every tool schema into the model's context.
	// nil means the default, which is to defer; false opts the server
	// back into eager loading. See DeferToolSearch.
	ToolSearch *bool `json:"tool_search,omitempty" jsonschema:"description=Defer-load this server's tools behind a search tool instead of expanding every schema into context (default true; set false to load eagerly)"`

	// Sessionless marks a server that does not maintain an MCP session (it
	// never issues a Mcp-Session-Id). When true, Harness omits the
	// tools/prompts/resources list-changed handlers: the go-sdk opens a
	// SEP-2575 "subscriptions/listen" stream whenever any of those handlers
	// is set, and sessionless streamable-HTTP servers answer that POST
	// with 404 ("session not found"), which the SDK treats as fatal. The
	// cost is no live list-changed notifications from this server.
	//
	// Set it explicitly on servers that behave this way.
	Sessionless *bool `json:"sessionless,omitempty" jsonschema:"description=Mark a sessionless MCP server (no Mcp-Session-Id) so Harness skips the subscriptions/listen stream it would otherwise reject.,default=false"`

	// Headers are HTTP headers for HTTP/SSE MCP servers. Values run
	// through shell expansion at MCP startup, so $VAR and $(cmd)
	// work. A header whose value resolves to the empty string (unset
	// bare $VAR under lenient nounset, $(echo), or literal "") is
	// omitted from the outgoing request rather than sent as
	// "Header:".
	Headers map[string]string `json:"headers,omitempty" jsonschema:"description=HTTP headers for HTTP/SSE MCP servers"`

	// OAuth enables the MCP OAuth 2.1 authorization flow for HTTP
	// transport servers. When true, the client uses dynamic client
	// registration and opens a browser for the user to authorize.
	// Tokens are persisted automatically. Only supported for type=http.
	OAuth bool `json:"oauth,omitempty" jsonschema:"description=Enable OAuth 2.1 authorization flow for this MCP server (HTTP transport only),default=false"`

	// OAuthClientID is an optional pre-registered OAuth client ID. Set
	// it for servers that do not support dynamic client registration
	// (e.g. GitHub, Slack) and instead issue client credentials when you
	// register an OAuth app. Values run through shell expansion, so
	// $VAR and $(cmd) work.
	OAuthClientID string `json:"oauth_client_id,omitempty" jsonschema:"description=Pre-registered OAuth client ID for servers without dynamic client registration"`

	// OAuthClientSecret is the optional secret paired with
	// OAuthClientID for confidential clients. Values run through shell
	// expansion, so $VAR and $(cmd) work.
	OAuthClientSecret string `json:"oauth_client_secret,omitempty" jsonschema:"description=Pre-registered OAuth client secret paired with oauth_client_id"`

	// OAuthCallbackPort pins the localhost port used for the OAuth
	// redirect listener. Set this when the OAuth provider requires an
	// exact-match callback URL (e.g. GitHub OAuth Apps). When omitted,
	// Harness picks the first free port from its default range.
	OAuthCallbackPort int `json:"oauth_callback_port,omitempty" jsonschema:"description=Fixed localhost port for the OAuth callback, required by providers that enforce exact-match redirect URIs"`

	// OAuthToken is the persisted OAuth token for this server. It is
	// managed internally and stored in the global data config.
	OAuthToken *oauth.Token `json:"oauth_token,omitempty" jsonschema:"-"`
}

// isOrphanedToken reports whether this entry is a leftover OAuth token
// with no real server config.
func (m MCPConfig) isOrphanedToken() bool {
	return m.Type == "" && m.Command == "" && m.URL == "" && m.OAuthToken != nil
}

type LSPConfig struct {
	Disabled    bool              `json:"disabled,omitempty" jsonschema:"description=Whether this LSP server is disabled,default=false"`
	Command     string            `json:"command,omitempty" jsonschema:"description=Command to execute for the LSP server,example=gopls"`
	Args        []string          `json:"args,omitempty" jsonschema:"description=Arguments to pass to the LSP server command"`
	Env         map[string]string `json:"env,omitempty" jsonschema:"description=Environment variables to set to the LSP server command"`
	FileTypes   []string          `json:"filetypes,omitempty" jsonschema:"description=File types this LSP server handles,example=go,example=mod,example=rs,example=c,example=js,example=ts"`
	LanguageIDs LanguageIDs       `json:"language_ids,omitempty" swaggertype:"object,string" jsonschema:"description=languageId sent to this server per file pattern. Keys match like filetypes (an exact file name or a .<key> suffix) and the longest matching key wins. Files no key matches use the built-in detection"`
	RootMarkers []string          `json:"root_markers,omitempty" jsonschema:"description=Files or directories that indicate the project root,example=go.mod,example=package.json,example=Cargo.toml"`
	InitOptions map[string]any    `json:"init_options,omitempty" jsonschema:"description=Initialization options passed to the LSP server during initialize request"`
	Options     map[string]any    `json:"options,omitempty" jsonschema:"description=LSP server-specific settings passed during initialization"`
	Timeout     int               `json:"timeout,omitempty" jsonschema:"description=Timeout in seconds for LSP server initialization,default=30,example=60,example=120"`
}

type TUIOptions struct {
	// CompactMode renders every tool call in the transcript as one line
	// instead of its full renderer. Readers go through Compact.
	CompactMode bool `json:"compact_mode,omitempty" jsonschema:"description=Render every tool call in the transcript as a one-line row instead of its full renderer,default=false"`
	// DiffMode picks the diff layout. Readers go through Diff.
	DiffMode string `json:"diff_mode,omitempty" jsonschema:"description=How file diffs render in the transcript: auto picks split or unified to fit the terminal\\, unified always renders inline\\, split always renders side by side,enum=auto,enum=unified,enum=split,default=auto"`
	Theme    string `json:"theme,omitempty" jsonschema:"description=Color theme for the TUI. Overrides the provider-based default theme,example=charmtone,example=catppuccin-mocha,example=gruvbox-dark"`

	// Icons picks the glyph set. Readers go through IconSet.
	Icons string `json:"icons,omitempty" jsonschema:"description=Glyph set the TUI draws with: nerd font icons\\, plain Unicode glyphs\\, or 7-bit ASCII fallbacks,enum=nerd,enum=unicode,enum=ascii,default=nerd"`
	// Animations runs the TUI's spinners and transitions. Readers go
	// through AnimationsEnabled.
	Animations *bool `json:"animations,omitempty" jsonschema:"description=Animate spinners and transitions in the TUI. Disabling renders static frames for reduced-motion setups and screen readers,default=true"`
	// Color says when the TUI emits colour. Readers go through ColorMode.
	Color string `json:"color,omitempty" jsonschema:"description=When the TUI emits colour: auto when the terminal supports it\\, always even where it looks unsupported\\, never for plain text,enum=auto,enum=always,enum=never,default=auto"`

	Completions       Completions `json:"completions,omitzero" jsonschema:"description=Completions UI options"`
	Scrollbar         string      `json:"scrollbar,omitempty" jsonschema:"description=Chat scrollbar visibility,enum=default,enum=always,enum=never,default=default"`
	Mouse             *bool       `json:"mouse,omitempty" jsonschema:"description=Enable terminal mouse capture for selection\\, clicks\\, and scrolling in the TUI. Disable to let the terminal emulator or tmux handle text selection and copy/paste,default=true"`
	ExitBanner        ExitBanner  `json:"exit_banner,omitempty" jsonschema:"description=Exit banner style after quitting Harness,enum=default,enum=compact,enum=none,default=default"`
	DialogPlacement   string      `json:"dialog_placement,omitempty" jsonschema:"description=Where floating dialogs (command palette\\, sessions\\, models\\, themes\\, ...) anchor on screen: the bottom edge like which-key popups\\, or the top like noice.nvim,enum=bottom,enum=top,default=bottom"`
	GitStatus         *bool       `json:"git_status,omitempty" jsonschema:"description=Show git branch and working-tree status in the compact header,default=true"`
	ShowThinking      *bool       `json:"show_thinking,omitempty" jsonschema:"description=Render model reasoning (thinking) blocks in the transcript. Reasoning is still requested\\, streamed and stored when disabled - only the rendering is suppressed,default=true"`
	TextareaMinHeight *int        `json:"textarea_min_height,omitempty" jsonschema:"description=Minimum height of the prompt textarea in rows. The textarea grows to fit content\\, so this only sets the collapsed floor. Values below 1 are clamped to 1.,default=1,example=1,example=3,example=5"`
	InlineImages      *bool       `json:"inline_images,omitempty" jsonschema:"description=Draw images in the transcript and the editor when the terminal supports a graphics protocol (kitty or Ghostty\\, also inside tmux with allow-passthrough on). Disable on terminals that draw them badly; images then show as their alt text.,default=true"`
	InlineImageRows   *int        `json:"inline_image_rows,omitempty" jsonschema:"description=Most rows an inline image thumbnail takes in the transcript and above the editor. Values below 1 are clamped to 1.,default=6,example=4,example=10"`

	// Keybinds rebinds TUI keys. Keys are stable action names (e.g.
	// "editor.send_message"); values are one key or a list of keys. Overrides
	// merge over the built-in defaults: only the listed actions change.
	Keybinds map[string]KeybindList `json:"keybinds,omitempty" jsonschema:"description=Rebind TUI keys. Maps a stable action name (e.g. editor.send_message or chat.copy) to one key or a list of keys. Only listed actions change; everything else keeps its default binding"`
}

// KeybindOverrides returns the user's key overrides as plain string slices.
// The nil receiver and the unset map both mean "all defaults".
func (t *TUIOptions) KeybindOverrides() map[string][]string {
	if t == nil || len(t.Keybinds) == 0 {
		return nil
	}
	overrides := make(map[string][]string, len(t.Keybinds))
	for action, keys := range t.Keybinds {
		overrides[action] = keys
	}
	return overrides
}

// ShowGitStatus reports whether the compact header includes the git branch
// and working-tree status segment. The nil receiver and the unset pointer
// both mean enabled.
func (t *TUIOptions) ShowGitStatus() bool {
	return t == nil || t.GitStatus == nil || *t.GitStatus
}

// ShouldShowThinking reports whether reasoning (thinking) blocks render in
// the transcript. The nil receiver and the unset pointer both mean enabled.
func (t *TUIOptions) ShouldShowThinking() bool {
	return t == nil || t.ShowThinking == nil || *t.ShowThinking
}

// Compact reports whether the transcript renders tool calls as one-line
// rows (options.tui.compact_mode). The nil receiver and the unset value
// both mean [CompactOff]. Callers must use this instead of reading the
// field: TUI may be nil, and a raw bool at the call site is what left the
// option unused.
func (t *TUIOptions) Compact() CompactMode {
	return CompactMode(t != nil && t.CompactMode)
}

// Diff returns the diff layout in effect (options.tui.diff_mode). An
// unset or unrecognised value means [DiffModeAuto]. Callers must use this
// instead of reading the field: TUI may be nil.
func (t *TUIOptions) Diff() DiffMode {
	if t == nil || t.DiffMode == "" {
		return DiffModeAuto
	}
	return DiffMode(t.DiffMode)
}

// IconSet returns the glyph set in effect (options.tui.icons). The nil
// receiver and the unset value both mean [IconSetNerd]. Callers must use
// this instead of reading the field: TUI may be nil.
func (t *TUIOptions) IconSet() IconSet {
	if t == nil || t.Icons == "" {
		return IconSetNerd
	}
	return IconSet(t.Icons)
}

// AnimationsEnabled reports whether the TUI animates (options.tui.animations).
// The nil receiver and the unset pointer both mean enabled.
func (t *TUIOptions) AnimationsEnabled() bool {
	return t == nil || t.Animations == nil || *t.Animations
}

// ColorMode returns when the TUI emits colour (options.tui.color). The nil
// receiver and the unset value both mean [ColorAuto]. Callers must use
// this instead of reading the field: TUI may be nil.
func (t *TUIOptions) ColorMode() ColorMode {
	if t == nil || t.Color == "" {
		return ColorAuto
	}
	return ColorMode(t.Color)
}

// Dialog anchor placements: "bottom" anchors floating dialogs to the
// bottom edge of the screen (which-key style), "top" floats them at the
// top (noice.nvim style).
const (
	DialogPlacementBottom = "bottom"
	DialogPlacementTop    = "top"
)

// DialogsAnchorTop reports whether floating dialogs anchor to the top of
// the screen. The nil receiver and every value other than "top" mean the
// bottom-anchored default.
func (t *TUIOptions) DialogsAnchorTop() bool {
	return t != nil && t.DialogPlacement == DialogPlacementTop
}

// InlineImagesEnabled reports whether images are drawn where the terminal
// supports it (options.tui.inline_images). The nil receiver and the unset
// pointer both mean enabled.
func (t *TUIOptions) InlineImagesEnabled() bool {
	return t == nil || t.InlineImages == nil || *t.InlineImages
}

// DefaultInlineImageRows is the thumbnail row cap when
// options.tui.inline_image_rows is unset.
const DefaultInlineImageRows = 6

// ImageRows returns the thumbnail row cap, at least one row.
func (t *TUIOptions) ImageRows() int {
	if t == nil || t.InlineImageRows == nil {
		return DefaultInlineImageRows
	}
	return max(1, *t.InlineImageRows)
}

// DefaultTextareaMinHeight is the prompt textarea's minimum height in rows
// when options.tui.textarea_min_height is unset.
const DefaultTextareaMinHeight = 1

// MinTextareaHeight returns the prompt textarea's minimum height in rows.
// Unset values fall back to DefaultTextareaMinHeight; values below one are
// clamped to one so the prompt never collapses to zero rows.
func (t *TUIOptions) MinTextareaHeight() int {
	if t == nil || t.TextareaMinHeight == nil {
		return DefaultTextareaMinHeight
	}
	return max(1, *t.TextareaMinHeight)
}

// Placement returns the dialog placement (see the DialogPlacement*
// constants), defaulting to the bottom-anchored panel. Callers must use
// this instead of reading the field: TUI may be nil.
func (t *TUIOptions) Placement() string {
	if t == nil || t.DialogPlacement == "" {
		return DialogPlacementBottom
	}
	return t.DialogPlacement
}

// ScrollbarMode returns the chat scrollbar visibility setting; the nil
// receiver means the default ("" - decide from content). Callers must
// use this instead of reading the field: TUI may be nil.
func (t *TUIOptions) ScrollbarMode() string {
	if t == nil {
		return ""
	}
	return t.Scrollbar
}

// Banner returns the exit banner style; the nil receiver means the
// default. Callers must use this instead of reading the field: TUI may
// be nil.
func (t *TUIOptions) Banner() ExitBanner {
	if t == nil {
		return ExitBannerDefault
	}
	return t.ExitBanner
}

// ThemeName returns the configured theme name; the nil receiver means
// no theme override. Callers must use this instead of reading the
// field: TUI may be nil.
func (t *TUIOptions) ThemeName() string {
	if t == nil {
		return ""
	}
	return t.Theme
}

// Completions defines options for the completions UI.
type Completions struct {
	MaxDepth *int `json:"max_depth,omitempty" jsonschema:"description=Maximum directory depth the @-mention file picker lists (0 means unlimited),default=0,example=10"`
	MaxItems *int `json:"max_items,omitempty" jsonschema:"description=Maximum number of files the @-mention file picker lists (0 means unlimited),default=1000,example=100"`
}

// Completion defaults. TestOptionDefaultsMatchSchema holds the schema's
// default for each field to these.
const (
	DefaultCompletionMaxDepth = 0
	DefaultCompletionMaxItems = 1000
)

// Limits returns the completion limits in effect: the configured ones, or
// the defaults. Zero means unlimited.
func (c Completions) Limits() (depth, items int) {
	return ptrValOr(c.MaxDepth, DefaultCompletionMaxDepth), ptrValOr(c.MaxItems, DefaultCompletionMaxItems)
}

// CompletionLimits returns the configured completion limits, nil-safe:
// a missing options.tui section means nothing is pinned, so callers
// apply their own built-in caps. Callers must go through this method,
// never read Options.TUI.Completions directly - TUI may be nil.
func (t *TUIOptions) CompletionLimits() (depth, items int) {
	if t == nil {
		return 0, 0
	}
	return t.Completions.Limits()
}

// MemoryOptions configures the agent's durable cross-session memory.
type MemoryOptions struct {
	Enabled *bool `json:"enabled,omitempty" jsonschema:"description=Let the agent keep durable notes across sessions and load their index into every session,default=true"`
	// MaxMemories caps how many memories each scope keeps: the global
	// ones, and each repository's. When exceeded, the least-used
	// unpinned memories of that scope are reaped.
	MaxMemories *int `json:"max_memories,omitempty" jsonschema:"description=Maximum memories to keep per scope (global and each repository). Beyond this the least-used unpinned memories of the scope are deleted,minimum=1,default=500,example=100"`
	// IndexBudget bounds the character size of the memory index injected
	// into the system prompt.
	IndexBudget *int `json:"index_budget,omitempty" jsonschema:"description=Character budget for the memory index injected into the system prompt,minimum=200,default=4000,example=2000"`
}

// IsEnabled reports whether agent memory is active. The nil receiver and
// the unset pointer both mean enabled.
func (m *MemoryOptions) IsEnabled() bool {
	return m == nil || m.Enabled == nil || *m.Enabled
}

// DefaultMaxMemories is the memory cap when options.memory.max_memories
// is unset.
const DefaultMaxMemories = 500

// DefaultMemoryIndexBudget is the system-prompt character budget for the
// memory index when options.memory.index_budget is unset.
const DefaultMemoryIndexBudget = 4000

// GetMaxMemories returns the memory cap. Unset falls back to
// DefaultMaxMemories; values below one are clamped to one.
func (m *MemoryOptions) GetMaxMemories() int {
	if m == nil || m.MaxMemories == nil {
		return DefaultMaxMemories
	}
	return max(1, *m.MaxMemories)
}

// GetIndexBudget returns the memory index character budget. Unset falls
// back to DefaultMemoryIndexBudget; values below 200 are clamped to 200
// so the index stays useful.
func (m *MemoryOptions) GetIndexBudget() int {
	if m == nil || m.IndexBudget == nil {
		return DefaultMemoryIndexBudget
	}
	return max(200, *m.IndexBudget)
}

// DiffMode says how a file diff renders in the transcript.
type DiffMode string

// Diff mode values. They are untyped so a config field holding the raw
// string compares to them directly; readers take the typed form from
// [TUIOptions.Diff].
const (
	// DiffModeAuto picks split or unified to fit the terminal width. It is
	// also what an unset option means.
	DiffModeAuto = "auto"
	// DiffModeUnified renders diffs inline, one file at a time.
	DiffModeUnified = "unified"
	// DiffModeSplit renders diffs side by side.
	DiffModeSplit = "split"
)

// CompactMode says how the transcript renders a tool call.
type CompactMode bool

const (
	// CompactOff renders a tool call with its full renderer.
	CompactOff CompactMode = false
	// CompactOn renders a tool call as a single-line row.
	CompactOn CompactMode = true
)

// IconSet names the glyph set the TUI draws with, so a terminal without a
// Nerd Font - or a screen reader - gets glyphs it can show.
type IconSet string

// Icon set values; readers take the typed form from [TUIOptions.IconSet].
const (
	// IconSetNerd is Nerd Font icons, private-use glyphs included. The
	// default.
	IconSetNerd = "nerd"
	// IconSetUnicode is plain Unicode: no private-use glyphs, so an
	// unpatched font still draws every icon.
	IconSetUnicode = "unicode"
	// IconSetASCII is 7-bit ASCII only, for terminals and readers that
	// cannot render the others.
	IconSetASCII = "ascii"
)

// ColorMode says when the TUI emits colour.
type ColorMode string

// Colour values; readers take the typed form from [TUIOptions.ColorMode].
const (
	// ColorAuto emits colour when the terminal supports it. The default.
	ColorAuto = "auto"
	// ColorAlways emits colour even where the terminal looks like it
	// does not support it.
	ColorAlways = "always"
	// ColorNever emits no colour at all: plain text for monochrome
	// terminals, logs and screen readers.
	ColorNever = "never"
)

// Scrollbar visibility options.
const (
	ScrollbarDefault = "default" // Auto-hide after 2 seconds
	ScrollbarAlways  = "always"  // Always show when content exceeds viewport
	ScrollbarNever   = "never"   // Never show scrollbar
)

// Notification styles.
const (
	NotificationsAuto     = "auto"
	NotificationsNative   = "native"
	NotificationsOSC      = "osc"
	NotificationsBell     = "bell"
	NotificationsDisabled = "disabled"
)

// ExitBanner selects what Harness prints after the TUI exits.
type ExitBanner string

const (
	// ExitBannerDefault renders the full ASCII art logo with padding. It is
	// also what the zero value and any unrecognized value fall back to.
	ExitBannerDefault ExitBanner = "default"
	// ExitBannerCompact renders only the session and resume lines, with no
	// logo and no padding. With no active session it renders nothing at all,
	// so Harness exits silently.
	ExitBannerCompact ExitBanner = "compact"
	// ExitBannerNone renders nothing.
	ExitBannerNone ExitBanner = "none"
)

type Options struct {
	ContextPaths         []string       `json:"context_paths,omitempty" jsonschema:"description=Paths to files containing context information for the AI,example=.cursorrules,example=HARNESS.md"`
	GlobalContextPaths   []string       `json:"global_context_paths,omitempty" jsonschema:"description=Paths to files containing global context information for the AI,default=~/.config/harness/HARNESS.md,default=~/.config/AGENTS.md"`
	SkillsPaths          []string       `json:"skills_paths,omitempty" jsonschema:"description=Paths to directories containing Agent Skills (folders with SKILL.md files),example=~/.config/harness/skills,example=./skills"`
	ExtensionsPaths      []string       `json:"extensions_paths,omitempty" jsonschema:"description=Paths to directories containing Lua extensions (folders with an init.lua),example=~/.config/harness/extensions,example=./.harness/extensions"`
	TUI                  *TUIOptions    `json:"tui,omitempty" jsonschema:"description=Terminal user interface options"`
	Memory               *MemoryOptions `json:"memory,omitempty" jsonschema:"description=Durable agent memory options"`
	Debug                bool           `json:"debug,omitempty" jsonschema:"description=Enable debug logging,default=false"`
	DebugLSP             bool           `json:"debug_lsp,omitempty" jsonschema:"description=Enable debug logging for LSP servers,default=false"`
	DisableAutoSummarize bool           `json:"disable_auto_summarize,omitempty" jsonschema:"description=Disable automatic conversation summarization,default=false"`
	// InherentGoals continues a turn that ended by declaring next steps
	// ("I will now run the tests") instead of ending and waiting for
	// the user to say continue. Chained continuations are capped; a
	// queued user prompt always takes precedence.
	InherentGoals *bool `json:"inherent_goals,omitempty" jsonschema:"description=Continue a turn that ended by declaring next steps instead of waiting for the user to say continue,default=true"`
	MaxRetries    *int  `json:"max_retries,omitempty" jsonschema:"description=Maximum retries for failed model requests. Unset uses the Fantasy default of 3.,minimum=0,default=3"`
	// AutoSummarizeRatio is the share of a context window of up to 200k
	// tokens that is kept free before the session is summarized. Zero keeps
	// the default of 0.2.
	AutoSummarizeRatio float64 `json:"auto_summarize_ratio,omitempty" jsonschema:"description=Share of a context window of up to 200k tokens kept free before the session is summarized (default 0.2),minimum=0,exclusiveMaximum=1,example=0.3"`
	// AutoSummarizeBuffer is the number of tokens kept free in a context
	// window above 200k tokens before the session is summarized. Zero keeps
	// the default of 20000.
	AutoSummarizeBuffer int64 `json:"auto_summarize_buffer,omitempty" jsonschema:"description=Tokens kept free in a context window above 200k tokens before the session is summarized (default 20000),minimum=0,example=40000"`
	// DataDirectory is where Harness keeps per-workspace machine-owned
	// state such as the SQLite database, logs and workspace overrides.
	// It defaults to a per-workspace directory under the global data
	// root, so nothing harness-owned is written inside the project.
	// Relative paths are resolved against the working directory;
	// absolute paths are used verbatim. After defaulting the stored
	// value is always absolute.
	DataDirectory             string   `json:"data_directory,omitempty" jsonschema:"description=Directory for storing application data. Defaults to a per-workspace directory under the global data root. Relative paths are resolved against the working directory; absolute paths are used as-is."`
	DisabledTools             []string `json:"disabled_tools,omitempty" jsonschema:"description=List of built-in tools to disable and hide from the agent,example=shell,example=web_search"`
	DisableProviderAutoUpdate bool     `json:"disable_provider_auto_update,omitempty" jsonschema:"description=Disable providers auto-update,default=false"`
	DisableDefaultProviders   bool     `json:"disable_default_providers,omitempty" jsonschema:"description=Ignore all default/embedded providers. When enabled\\, providers must be fully specified in the config file with base_url\\, models\\, and api_key - no merging with defaults occurs,default=false"`
	DisablePeerRegistration   bool     `json:"disable_peer_registration,omitempty" jsonschema:"description=Stop advertising this process to the Claude Code sessions on the machine so they cannot message it; the peers command still lists and messages them,default=false"`
	DisableMetrics            bool     `json:"disable_metrics,omitempty" jsonschema:"description=Disable sending metrics,default=false"`
	InitializeAs              string   `json:"initialize_as,omitempty" jsonschema:"description=Name of the context file to create/update during project initialization,default=AGENTS.md,example=AGENTS.md,example=HARNESS.md,example=CLAUDE.md,example=docs/LLMs.md"`
	AutoLSP                   *bool    `json:"auto_lsp,omitempty" jsonschema:"description=Automatically setup LSPs based on root markers,default=true"`
	Progress                  *bool    `json:"progress,omitempty" jsonschema:"description=Show indeterminate progress updates during long operations,default=true"`
	Notifications             string   `json:"notifications,omitempty" jsonschema:"description=Notification style to use. Options: auto (default)\\, native\\, osc\\, bell\\, disabled. Auto selects based on environment: native for local sessions\\, osc for SSH (with automatic OSC 99/777 detection).,enum=auto,enum=native,enum=osc,enum=bell,enum=disabled,default=auto"`
	DisabledSkills            []string `json:"disabled_skills,omitempty" jsonschema:"description=List of skill names to disable and hide from the agent,example=harness-config"`
	DisabledExtensions        []string `json:"disabled_extensions,omitempty" jsonschema:"description=List of Lua extension names to disable,example=jira"`
	DisableUpdateCheck        bool     `json:"disable_update_check,omitempty" jsonschema:"description=Disable the startup check for Harness updates - useful when the binary is managed externally (nix\\, package manager),default=false"`
	RequestTimeout            *int     `json:"request_timeout,omitempty" jsonschema:"description=Timeout in seconds for each LLM API request. Streaming responses are aborted only after this much inactivity\\, so slow but active streams are never killed. 0 disables it\\, negative values are invalid.,default=60,example=120,example=300,example=0"`
	SubagentsPaths            []string `json:"subagents_paths,omitempty" jsonschema:"description=Paths to directories containing subagent definition files (*.md files with YAML frontmatter)"`
	DisabledSubagents         []string `json:"disabled_subagents,omitempty" jsonschema:"description=List of subagent names to disable and hide from the agent"`
	// MaxConcurrentSubagents bounds how many dispatched sub-agents run at
	// once. Dispatches beyond the limit wait for a slot instead of failing.
	MaxConcurrentSubagents *int `json:"max_concurrent_subagents,omitempty" jsonschema:"description=Maximum sub-agents running at once. Dispatches beyond the limit wait for a free slot rather than failing. Values below 1 are clamped to 1.,minimum=1,default=24,example=8,example=48"`
	// ToolStepReasoningEffort is the reasoning effort of the steps that
	// digest tool results in the middle of a turn. The step answering a
	// user message always runs at the model's configured effort. See
	// ToolStepReasoningEffortAuto and ToolStepReasoningEffortSame.
	ToolStepReasoningEffort string `json:"tool_step_reasoning_effort,omitempty" jsonschema:"description=Reasoning effort for the steps that process tool results mid-turn. auto (default) runs them one level below the configured effort where that does not cost the prompt cache (not Claude or OpenAI models); same keeps the configured effort; a level name uses that level when the model supports it and it is below the configured one.,enum=auto,enum=same,enum=none,enum=minimal,enum=low,enum=medium,enum=high,enum=xhigh,enum=max,default=auto"`
}

const (
	// ToolStepReasoningEffortAuto runs tool-result steps one reasoning
	// level below the configured effort, unless changing the effort
	// between requests would invalidate the provider's prompt cache.
	ToolStepReasoningEffortAuto = "auto"
	// ToolStepReasoningEffortSame runs tool-result steps at the
	// configured effort, which turns the adaptation off.
	ToolStepReasoningEffortSame = "same"
)

// GetToolStepReasoningEffort returns the configured tool-step reasoning
// effort, defaulting to ToolStepReasoningEffortAuto. The nil receiver is
// the default too, so callers can ask without unwrapping Options.
func (o *Options) GetToolStepReasoningEffort() string {
	if o == nil || o.ToolStepReasoningEffort == "" {
		return ToolStepReasoningEffortAuto
	}
	return o.ToolStepReasoningEffort
}

// DefaultRequestTimeout bounds each LLM API request when the user has not
// configured a timeout. Slow or unreachable providers fail after it instead
// of blocking a session forever; streamed responses are only aborted after
// this much inactivity, and users running slow local models can raise or
// disable it via options.request_timeout.
const DefaultRequestTimeout = time.Minute

// GetRequestTimeout returns the per-request timeout for LLM API calls (a
// hard deadline for non-streaming requests and an idle timeout for
// streams), or zero when disabled. The nil receiver and the unset field
// both mean DefaultRequestTimeout, so callers can ask without unwrapping
// either.
func (o *Options) GetRequestTimeout() time.Duration {
	if o == nil || o.RequestTimeout == nil {
		return DefaultRequestTimeout
	}
	if *o.RequestTimeout <= 0 {
		return 0
	}
	return time.Duration(*o.RequestTimeout) * time.Second
}

type MCPs map[string]MCPConfig

type MCP struct {
	Name string    `json:"name"`
	MCP  MCPConfig `json:"mcp"`
}

func (m MCPs) Sorted() []MCP {
	sorted := make([]MCP, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		sorted = append(sorted, MCP{Name: k, MCP: m[k]})
	}
	return sorted
}

type LSPs map[string]LSPConfig

type LSP struct {
	Name string    `json:"name"`
	LSP  LSPConfig `json:"lsp"`
}

func (l LSPs) Sorted() []LSP {
	sorted := make([]LSP, 0, len(l))
	for _, k := range slices.Sorted(maps.Keys(l)) {
		sorted = append(sorted, LSP{Name: k, LSP: l[k]})
	}
	return sorted
}

// ResolvedEnv returns m.Env with every value expanded through the
// given resolver. The returned slice is of the form "KEY=value" sorted
// by key so callers get deterministic output; the receiver's Env map is
// not mutated. On the first resolution failure it returns nil and an
// error that identifies the offending key; the inner resolver error is
// already sanitized by ResolveValue and is wrapped with %w so
// errors.Is/As continues to work. Callers are expected to surface it
// (for MCP, via StateError on the status card) rather than silently
// spawn the server with an empty credential.
//
// The resolver choice matters: in server mode pass the shell resolver
// so $VAR / $(cmd) expand; in client mode pass IdentityResolver so the
// template is forwarded verbatim and expansion happens on the server.
func (m MCPConfig) ResolvedEnv(r VariableResolver) ([]string, error) {
	return resolveEnvs(m.Env, r)
}

// ResolvedArgs returns m.Args with every element expanded through the
// given resolver. A fresh slice is allocated; m.Args is never mutated.
// On the first resolution failure it returns nil and an error
// identifying the offending positional index; the inner resolver error
// is already sanitized by ResolveValue and is wrapped with %w so
// errors.Is/As continues to work.
//
// See ResolvedEnv for guidance on picking a resolver.
func (m MCPConfig) ResolvedArgs(r VariableResolver) ([]string, error) {
	return resolveSlice(m.Args, r)
}

// ResolvedURL returns m.URL expanded through the given resolver. The
// receiver is not mutated. Errors from the resolver are already
// sanitized by ResolveValue and are wrapped with %w for errors.Is/As.
//
// URLs run through the same shell-expansion pipeline as the other
// fields, so a literal '$' (e.g. OData query strings containing
// $filter/$select) must be escaped as '\$' or '${DOLLAR:-$}' to avoid
// being interpreted as a variable reference. Same constraint already
// applies to command, args, env, and headers.
//
// See ResolvedEnv for guidance on picking a resolver.
func (m MCPConfig) ResolvedURL(r VariableResolver) (string, error) {
	if m.URL == "" {
		return "", nil
	}
	v, err := r.ResolveValue(m.URL)
	if err != nil {
		return "", fmt.Errorf("url: %w", err)
	}
	return v, nil
}

// IsSessionless reports whether the server should be treated as
// sessionless: only an explicit Sessionless value opts in.
func (m MCPConfig) IsSessionless() bool {
	return m.Sessionless != nil && *m.Sessionless
}

// DeferToolSearch reports whether this server's tools should be
// defer-loaded behind a search tool instead of expanding every tool
// schema into the model's context.
//
// Deferring is the default for every MCP server. A tool's full schema —
// description, parameter docs, examples — is only needed once the model
// has decided to call it, but expanding it eagerly spends context on
// every session whether the server is used or not, and the bill grows
// with each server connected. The search tool lists the server's tool
// names instead, which is what the model needs to know a capability
// exists, and loads the schemas on demand.
//
// tool_search: false opts a server back into eager loading, for a server
// whose tools should be in reach without the extra hop.
func (m MCPConfig) DeferToolSearch() bool {
	if m.ToolSearch != nil {
		return *m.ToolSearch
	}
	return true
}

// ResolvedHeaders returns m.Headers with every value expanded through
// the given resolver. A fresh map is allocated; m.Headers is never
// mutated. On the first resolution failure it returns nil and an error
// identifying the offending header name; the inner resolver error is
// already sanitized by ResolveValue and is wrapped with %w so
// errors.Is/As continues to work.
//
// A header whose value resolves to the empty string (unset bare $VAR
// under lenient nounset, $(echo), or literal "") is omitted from the
// returned map — sending "X-Auth:" with an empty value is rejected by
// some providers and the user's intent in "optional, env-gated
// header" is clearly "absent when the var isn't set."
//
// See ResolvedEnv for guidance on picking a resolver.
func (m MCPConfig) ResolvedHeaders(r VariableResolver) (map[string]string, error) {
	return resolveHeaders(m.Headers, r)
}

// resolveHeaders is the header contract shared by MCP servers and
// providers: a failing value is an error naming the header, and a value
// that resolves to the empty string is dropped.
func resolveHeaders(headers map[string]string, r VariableResolver) (map[string]string, error) {
	return resolveMap(headers, r, "header %s", true)
}

// ResolvedArgs returns l.Args with every element expanded through the
// given resolver. A fresh slice is allocated; l.Args is never mutated.
// On the first resolution failure it returns nil and an error
// identifying the offending positional index; the inner resolver error
// is already sanitized by ResolveValue and is wrapped with %w so
// errors.Is/As continues to work.
//
// Empty resolved values are kept (a deliberate "empty positional arg"
// like --flag "" is sometimes valid), matching MCPConfig.ResolvedArgs.
//
// The resolver choice matters: in server mode pass the shell resolver
// so $VAR / $(cmd) expand; in client mode pass IdentityResolver so the
// template is forwarded verbatim.
func (l LSPConfig) ResolvedArgs(r VariableResolver) ([]string, error) {
	return resolveSlice(l.Args, r)
}

// ResolvedEnv returns l.Env with every value expanded through the
// given resolver. A fresh map is allocated; l.Env is never mutated.
// On the first resolution failure it returns nil and an error that
// identifies the offending key; the inner resolver error is already
// sanitized by ResolveValue and is wrapped with %w so errors.Is/As
// continues to work.
//
// Empty resolved values are kept ("FOO=" is a legitimate request;
// opt out via ${VAR:+...}), matching MCPConfig.ResolvedEnv.
//
// Shape note: this returns map[string]string rather than the []string
// shape MCPConfig.ResolvedEnv uses because the consumer
// (powernap.ClientConfig.Environment in internal/lsp/client.go) takes
// a map directly — returning a []string here would only force a
// round-trip back to a map at the call site.
//
// See ResolvedArgs for guidance on picking a resolver.
func (l LSPConfig) ResolvedEnv(r VariableResolver) (map[string]string, error) {
	return resolveMap(l.Env, r, "env %q", false)
}

type Agent struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	// This is the id of the system prompt used by the agent
	Disabled bool `json:"disabled,omitempty"`

	Model SelectedModelType `json:"model" jsonschema:"required,description=The model type to use for this agent,enum=large,enum=small,default=large"`

	// The available tools for the agent
	//  if this is nil, all tools are available
	AllowedTools []string `json:"allowed_tools,omitempty"`

	// this tells us which MCPs are available for this agent
	//  if this is empty all mcps are available
	//  the string array is the list of tools from the AllowedMCP the agent has available
	//  if the string array is nil, all tools from the AllowedMCP are available
	AllowedMCP map[string][]string `json:"allowed_mcp,omitempty"`

	// Overrides the context paths for this agent
	ContextPaths []string `json:"context_paths,omitempty"`
}

// HookConfig defines a user-configured shell command that fires on a hook
// event (e.g. PreToolUse). This is a pure-data struct: matcher compilation
// is owned by hooks.Runner so a JSON round-trip, merge, or reload can't
// silently drop compiled state.
type HookConfig struct {
	// Friendly display name shown in the TUI. Falls back to Command when empty.
	Name string `json:"name,omitempty" jsonschema:"description=Friendly display name shown in the TUI for this hook"`
	// Regex pattern tested against the tool name. Empty means match all.
	Matcher string `json:"matcher,omitempty" jsonschema:"description=Regex pattern tested against the tool name. Empty means match all tools."`
	// Shell command to execute.
	Command string `json:"command" jsonschema:"required,description=Shell command to execute when the hook fires"`
	// Timeout in seconds. Default 30.
	Timeout int `json:"timeout,omitempty" jsonschema:"description=Timeout in seconds for the hook command,default=30"`
}

// CompileMatcher compiles a hook event matcher pattern. Single source
// for the matcher consumers (config validation, the shell-hook Runner,
// Lua extensions) so a change to the matcher semantics cannot be
// applied to one path only. Error policy stays with the caller:
// validation fails the load, the Runner skips the hook with a warning,
// and Lua registration raises a Lua error.
//
// Successful compilations are cached by pattern: the Runner is rebuilt
// per hook event and extensions re-register per dispatch, so the same
// handful of configured patterns would otherwise be recompiled on
// every tool call. Regexp values are immutable and safe for concurrent
// use.
func CompileMatcher(pattern string) (*regexp.Regexp, error) {
	if re, ok := matcherCache.Load(pattern); ok {
		return re.(*regexp.Regexp), nil
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return nil, err
	}
	matcherCache.Store(pattern, re)
	return re, nil
}

var matcherCache sync.Map

// DisplayName returns the hook name for display purposes. It returns Name
// when set, otherwise falls back to Command.
func (h *HookConfig) DisplayName() string {
	if h.Name != "" {
		return h.Name
	}
	return h.Command
}

// TimeoutDuration returns the hook timeout as a time.Duration, defaulting
// to 30s.
func (h *HookConfig) TimeoutDuration() time.Duration {
	if h.Timeout <= 0 {
		return 30 * time.Second
	}
	return time.Duration(h.Timeout) * time.Second
}

// Config holds the configuration for harness.
type Config struct {
	Schema string `json:"$schema,omitempty"`

	// We currently only support large/small as values here.
	Models map[SelectedModelType]SelectedModel `json:"models,omitempty" jsonschema:"description=Model configurations for different model types,example={\"large\":{\"model\":\"gpt-4o\",\"provider\":\"openai\"}}"`

	// Recently used models stored in the data directory config.
	RecentModels map[SelectedModelType][]SelectedModel `json:"recent_models,omitempty" jsonschema:"-"`

	// ReasoningEfforts remembers manual reasoning effort choices per
	// model, keyed by "provider/model", so switching models and back
	// restores each model's own effort instead of leaking the current
	// one. Stored in the data directory config.
	ReasoningEfforts map[string]string `json:"reasoning_efforts,omitempty" jsonschema:"-"`

	// The providers that are configured
	Providers *csync.Map[catalog.InferenceProvider, ProviderConfig] `json:"providers,omitempty" jsonschema:"description=AI provider configurations"`

	MCP MCPs `json:"mcp,omitempty" jsonschema:"description=Model Context Protocol server configurations"`

	LSP LSPs `json:"lsp,omitempty" jsonschema:"description=Language Server Protocol configurations"`

	Options *Options `json:"options,omitempty" jsonschema:"description=General application options"`

	Hooks map[string][]HookConfig `json:"hooks,omitempty" jsonschema:"description=User-defined shell commands that fire on hook events (e.g. PreToolUse)"`

	Verification verification.VerificationConfig `json:"verification,omitzero" jsonschema:"description=Explicit configured verification rules and optional completion gate"`

	// Env is a map of environment variables set on startup.
	Env map[string]string `json:"env,omitempty" jsonschema:"description=Environment variables to set on startup"`

	Agents map[string]Agent `json:"-"`

	// LargeFallback is true when models.large was set but did not resolve
	// against the catalog. Interactive TUI still uses the default; harness
	// run refuses to start unless -m / --model overrides.
	LargeFallback bool `json:"large_fallback,omitempty" jsonschema:"-"`

	// LargeConfigured is the models.large value before fallback.
	LargeConfigured SelectedModel `json:"large_configured" jsonschema:"-"`
}

// ModelReasoningKey builds the ReasoningEfforts map key for a model.
func ModelReasoningKey(provider catalog.InferenceProvider, model string) string {
	return string(provider) + "/" + model
}

// cloneForWrite returns a copy of c that the store's typed field mutators
// may modify without racing readers of the currently published Config.
//
// Reads of a published Config take no lock beyond the pointer load, so a
// mutator must never write through the live pointer. Instead it clones,
// mutates the clone, and atomically swaps it in. The clone gives fresh
// copies of every field a typed mutator touches in place — Models,
// RecentModels, MCP, and Options (with its nested TUI pointer). Providers
// is a *csync.Map (internally synchronized) and is shared by reference;
// the remaining fields are immutable after load from the mutators'
// standpoint and are likewise shared.
func (c *Config) cloneForWrite() *Config {
	nc := *c
	nc.Models = maps.Clone(c.Models)
	nc.RecentModels = maps.Clone(c.RecentModels)
	nc.ReasoningEfforts = maps.Clone(c.ReasoningEfforts)
	nc.MCP = maps.Clone(c.MCP)
	if c.Options != nil {
		opts := *c.Options
		if c.Options.TUI != nil {
			tui := *c.Options.TUI
			if c.Options.TUI.Keybinds != nil {
				tui.Keybinds = make(map[string]KeybindList, len(c.Options.TUI.Keybinds))
				for action, keys := range c.Options.TUI.Keybinds {
					tui.Keybinds[action] = slices.Clone(keys)
				}
			}
			opts.TUI = &tui
		}
		if c.Options.Memory != nil {
			mem := *c.Options.Memory
			opts.Memory = &mem
		}
		nc.Options = &opts
	}
	return &nc
}

// ensureTUI returns c.Options.TUI, allocating Options and TUI as needed so
// callers can assign TUI fields without nil checks.
func (c *Config) ensureTUI() *TUIOptions {
	if c.Options == nil {
		c.Options = &Options{}
	}
	if c.Options.TUI == nil {
		c.Options.TUI = &TUIOptions{}
	}
	return c.Options.TUI
}

func (c *Config) EnabledProviders() []ProviderConfig {
	var enabled []ProviderConfig
	for p := range c.Providers.Seq() {
		if !p.Disable {
			enabled = append(enabled, p)
		}
	}
	return enabled
}

// IsConfigured  return true if at least one provider is configured
func (c *Config) IsConfigured() bool {
	return len(c.EnabledProviders()) > 0
}

func (c *Config) GetModel(provider catalog.InferenceProvider, model string) *catalog.Model {
	if providerConfig, ok := c.Providers.Get(provider); ok {
		for _, m := range providerConfig.Models {
			if m.ID == model {
				return &m
			}
		}
	}
	return nil
}

// ValidateReasoningEffort checks that effort is a reasoning level the
// given provider/model supports. It returns an error listing the accepted
// levels when the model cannot use it.
func (c *Config) ValidateReasoningEffort(provider catalog.InferenceProvider, modelID, effort string) error {
	model := c.GetModel(provider, modelID)
	if model == nil {
		return fmt.Errorf("model %q not found for provider %q", modelID, provider)
	}
	if len(model.ReasoningLevels) == 0 {
		return fmt.Errorf("model %q does not support reasoning effort", modelID)
	}
	if slices.Contains(model.ReasoningLevels, effort) {
		return nil
	}
	return fmt.Errorf(
		"model %q does not support reasoning effort %q, accepted values: %s",
		modelID, effort, strings.Join(model.ReasoningLevels, ", "),
	)
}

// IsModelAvailable returns true if the provider is enabled and the model
// exists in its catalog. Unlike GetModel, it rejects disabled providers.
func (c *Config) IsModelAvailable(provider catalog.InferenceProvider, model string) bool {
	providerConfig, ok := c.Providers.Get(provider)
	return ok && !providerConfig.Disable && c.GetModel(provider, model) != nil
}

// IsKnownModelID reports whether modelID matches the ID of any model offered
// by any provider in the config. Walks every provider since model IDs are
// unique per provider but callers identifying a model by ID alone do not have
// provider context.
func (c *Config) IsKnownModelID(modelID string) bool {
	if modelID == "" {
		return false
	}
	for p := range c.Providers.Seq() {
		for _, m := range p.Models {
			if m.ID == modelID {
				return true
			}
		}
	}
	return false
}

// IsKnownModel reports whether the given model is offered by the given
// provider. When provider is empty, it scans all providers (equivalent to
// IsKnownModelID).
func (c *Config) IsKnownModel(provider catalog.InferenceProvider, modelID string) bool {
	if provider == "" {
		return c.IsKnownModelID(modelID)
	}
	return c.GetModel(provider, modelID) != nil
}

func (c *Config) GetProviderForModel(modelType SelectedModelType) *ProviderConfig {
	model, ok := c.Models[modelType]
	if !ok {
		return nil
	}
	if providerConfig, ok := c.Providers.Get(model.Provider); ok {
		return &providerConfig
	}
	return nil
}

func (c *Config) GetModelByType(modelType SelectedModelType) *catalog.Model {
	model, ok := c.Models[modelType]
	if !ok {
		return nil
	}
	return c.GetModel(model.Provider, model.Model)
}

// ResolvedLargeLine is the default-verbosity model pin for headless harness run.
// Missing or zero-value large selection prints "harness run: model unresolved"
// rather than "harness run: /".
func (c *Config) ResolvedLargeLine() string {
	if c == nil {
		return "harness run: model unresolved"
	}
	m, ok := c.Models[SelectedModelTypeLarge]
	if !ok || m.Provider == "" || m.Model == "" {
		return "harness run: model unresolved"
	}
	return fmt.Sprintf("harness run: %s/%s", m.Provider, m.Model)
}

const maxRecentModelsPerType = 5

// AllToolNames returns every built-in tool name an agent's AllowedTools may
// contain. MCP tools are not included: they bypass AllowedTools entirely and
// are gated by AllowedMCP instead (see the agent coordinator's buildTools).
// Exported so callers that accept user-authored tool allowlists — subagent
// `tools:` / `disallowedTools:` frontmatter — can reject unknown names instead
// of silently intersecting them away to nothing.
func AllToolNames() []string {
	return toolname.Allowlistable()
}

func resolveAllowedTools(allTools []string, disabledTools []string) []string {
	if disabledTools == nil {
		return allTools
	}
	// filter out disabled tools (exclude mode)
	return filterSlice(allTools, disabledTools, false)
}

func resolveSubagentTools(tools []string) []string {
	// A dispatched agent gets the shell too: it is how it finds anything
	// at all now that the ls/glob/grep tools are gone. Each dispatch
	// runs the shell in its own session (keyed by agent plus dispatch
	// session), which it can background but not share with a sibling
	// dispatch. Specialized agents are unaffected — they build their own
	// allowlist in frontmatter.
	subagentTools := toolname.SubagentDefaults()
	// filter to only include tools that are in allowedtools (include mode)
	return filterSlice(tools, subagentTools, true)
}

func filterSlice(data []string, mask []string, include bool) []string {
	var filtered []string
	for _, s := range data {
		// if include is true, we include items that ARE in the mask
		// if include is false, we include items that are NOT in the mask
		if include == slices.Contains(mask, s) {
			filtered = append(filtered, s)
		}
	}
	return filtered
}

func (c *Config) SetupAgents() {
	allowedTools := resolveAllowedTools(AllToolNames(), c.Options.DisabledTools)

	agents := map[string]Agent{
		AgentCoder: {
			ID:           AgentCoder,
			Name:         "Coder",
			Description:  "An agent that helps with executing coding tasks.",
			Model:        SelectedModelTypeLarge,
			ContextPaths: c.Options.ContextPaths,
			AllowedTools: allowedTools,
		},

		AgentTask: {
			ID:           AgentTask,
			Name:         "Task",
			Description:  "An agent that helps with searching for context and finding implementation details.",
			Model:        SelectedModelTypeLarge,
			ContextPaths: c.Options.ContextPaths,
			AllowedTools: resolveSubagentTools(allowedTools),
			// NO MCPs or LSPs by default
			AllowedMCP: map[string][]string{},
		},

		AgentFast: {
			ID:           AgentFast,
			Name:         "Fast",
			Description:  "A small-model agent for a substantial, independent piece of work. Dispatch is the exception: single lookups and quick searches are faster done directly.",
			Model:        SelectedModelTypeSmall,
			ContextPaths: c.Options.ContextPaths,
			AllowedTools: resolveSubagentTools(allowedTools),
			// NO MCPs or LSPs by default, same as the task agent.
			AllowedMCP: map[string][]string{},
		},
	}
	c.Agents = agents
}

// resolveEnvs expands every value in envs through the given resolver
// and returns a fresh "KEY=value" slice sorted by key. The input map is
// not mutated. On the first resolution failure it returns nil and an
// error identifying the offending variable; the inner resolver error is
// already sanitized by ResolveValue and is wrapped with %w.
func resolveEnvs(envs map[string]string, r VariableResolver) ([]string, error) {
	resolved, err := resolveMap(envs, r, "env %s", false)
	if err != nil || len(resolved) == 0 {
		return nil, err
	}
	res := make([]string, 0, len(resolved))
	for _, k := range slices.Sorted(maps.Keys(resolved)) {
		res = append(res, k+"="+resolved[k])
	}
	return res, nil
}

// resolveSlice expands every element of values through r into a fresh
// slice; values is never mutated. Empty results are kept, since a
// deliberate empty positional argument is sometimes valid. The error
// names the offending index and wraps the (already sanitized) resolver
// error.
func resolveSlice(values []string, r VariableResolver) ([]string, error) {
	if len(values) == 0 {
		return nil, nil
	}
	out := make([]string, len(values))
	for i, v := range values {
		resolved, err := r.ResolveValue(v)
		if err != nil {
			return nil, fmt.Errorf("arg %d: %w", i, err)
		}
		out[i] = resolved
	}
	return out, nil
}

// resolveMap expands every value of m through r into a fresh map; m is
// never mutated. Keys are visited in sorted order so that, when more than
// one value would fail, the reported failure is deterministic. keyFormat
// formats the offending key into the error (e.g. "header %s"). dropEmpty
// omits entries that resolve to the empty string.
func resolveMap(m map[string]string, r VariableResolver, keyFormat string, dropEmpty bool) (map[string]string, error) {
	out := make(map[string]string, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		v, err := r.ResolveValue(m[k])
		if err != nil {
			return nil, fmt.Errorf(keyFormat+": %w", k, err)
		}
		if v == "" && dropEmpty {
			continue
		}
		out[k] = v
	}
	return out, nil
}

// Defaults of the optional boolean options, read through the nil-safe
// accessors below rather than spelled out at each reader.
const (
	DefaultProgress      = true
	DefaultAutoLSP       = true
	DefaultInherentGoals = true
	DefaultMouse         = true
)

// ProgressEnabled reports whether progress output is on.
func (o *Options) ProgressEnabled() bool {
	if o == nil {
		return DefaultProgress
	}
	return ptrValOr(o.Progress, DefaultProgress)
}

// AutoLSPEnabled reports whether language servers are set up from root
// markers.
func (o *Options) AutoLSPEnabled() bool {
	if o == nil {
		return DefaultAutoLSP
	}
	return ptrValOr(o.AutoLSP, DefaultAutoLSP)
}

// InherentGoalsEnabled reports whether a turn that ended by declaring
// next steps continues on its own.
func (o *Options) InherentGoalsEnabled() bool {
	if o == nil {
		return DefaultInherentGoals
	}
	return ptrValOr(o.InherentGoals, DefaultInherentGoals)
}

// MouseEnabled reports whether the TUI captures the mouse.
func (t *TUIOptions) MouseEnabled() bool {
	if t == nil {
		return DefaultMouse
	}
	return ptrValOr(t.Mouse, DefaultMouse)
}

func ptrValOr[T any](t *T, el T) T {
	if t == nil {
		return el
	}
	return *t
}

// UsableContextWindow returns the part of a model's context window that a
// request's input may occupy: the window minus the output reservation.
//
// Providers that enforce prompt + max_tokens <= context_window spend the
// output budget from the same window as the prompt, so planning against
// the raw number overstates what will actually be accepted — and the
// overstatement grows with max_tokens, which is the opposite of what
// raising it looks like it should do. Everything that measures how full
// the context is, in the agent and in the UI alike, measures against this.
//
// A window of 0 means unknown and stays 0, so callers can tell "no budget
// information" from "no budget left". A max_tokens at or above the whole
// window is a misconfiguration rather than an instruction to leave no room
// for input, and is ignored.
func UsableContextWindow(catalogCfg catalog.Model, modelCfg SelectedModel) int64 {
	cw := catalogCfg.ContextWindow
	if cw <= 0 {
		return 0
	}
	maxTokens := catalogCfg.DefaultMaxTokens
	if modelCfg.MaxTokens != 0 {
		maxTokens = modelCfg.MaxTokens
	}
	if maxTokens <= 0 || maxTokens >= cw {
		return cw
	}
	return cw - maxTokens
}

// UsableContextWindowFor resolves the model selected for modelType and
// returns its usable input budget, or 0 when the model or its window is
// unknown. The UI's context meter uses it so "70% full" means 70% of what
// the provider will accept rather than 70% of a number no request can
// reach.
func (c *Config) UsableContextWindowFor(modelType SelectedModelType) int64 {
	modelCfg, ok := c.Models[modelType]
	if !ok {
		return 0
	}
	catalogCfg := c.GetModel(modelCfg.Provider, modelCfg.Model)
	if catalogCfg == nil {
		return 0
	}
	return UsableContextWindow(*catalogCfg, modelCfg)
}
