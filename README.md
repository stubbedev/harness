# Harness

<p align="center">
    <a href="https://github.com/stubbedev/harness/releases"><img src="https://img.shields.io/github/release/stubbedev/harness" alt="Latest Release"></a>
    <a href="https://github.com/stubbedev/harness/actions"><img src="https://github.com/stubbedev/harness/actions/workflows/ci.yml/badge.svg" alt="Build Status"></a>
</p>

Harness is a terminal-based AI coding assistant, forked from
[Crush](https://github.com/charmbracelet/crush) and maintained independently.

## Features

- **Providers and models:** a catalog sourced from
  [models.dev](https://models.dev), custom OpenAI- and Anthropic-compatible
  providers, local model servers, and sign-in for GitHub Copilot and the
  OpenCode gateways.
- **Sessions and workspaces:** per-project sessions and history, a headless
  `harness server` that multiple clients can share, and peer messaging with
  other Harness and Claude Code sessions on the same machine.
- **Code intelligence:** language servers for diagnostics and context, plus a
  persistent shell tool with background jobs.
- **Extensibility:** MCP servers, Agent Skills, custom slash commands, shell
  hooks, Lua extensions, subagents, and durable agent memory.
- **No telemetry:** Harness sends no usage data. The only outbound traffic is
  to your model providers, the model catalog, your MCP servers, and tools you
  run.

## Installation

### Nix (recommended)

The flake builds Harness, its shell completions, and its manual page:

```bash
# Run it without installing.
nix run github:stubbedev/harness

# Or install it into your profile.
nix profile install github:stubbedev/harness
```

In a flake-based NixOS or Home Manager configuration:

```nix
{
  inputs.harness.url = "github:stubbedev/harness";

  # Then in your module:
  # environment.systemPackages = [ inputs.harness.packages.${pkgs.system}.default ];
}
```

CI builds every commit and pushes the closure to a binary cache, so you can
substitute it instead of compiling:

```nix
nix.settings.substituters = [ "https://xilos.dev/c/stubbedev/main" ];
```

The flake allows its unfree FSL-1.1-MIT license for its own package set. Using
the package with your own nixpkgs may require `allowUnfree`.

### Homebrew

```bash
brew install stubbedev/tap/harness
```

The formula installs the prebuilt release binary and updates with every
release.

### Go

```bash
go install github.com/stubbedev/harness@latest
```

On illumos, only native OS notifications are unavailable; terminal
notifications and the bell still work. On Oracle Solaris, use
`go install -tags sqlite3_dotlk github.com/stubbedev/harness@latest`.

Prebuilt binaries are attached to each
[GitHub release](https://github.com/stubbedev/harness/releases).

## Getting Started

Press <kbd>ctrl+l</kbd> to open the model picker, choose a provider, and paste
an API key. Harness stores the key in its machine-owned state file, not in
your config.

For providers that sign in instead of using a static key:

```bash
harness login copilot
harness login opencode-go
harness login opencode
```

`harness models` lists available models, `harness run "prompt"` runs a
non-interactive turn, and `harness --help` lists the rest.

## Configuration

Harness is configured with YAML. Configuration values go through Harness's
built-in shell at load time, so `${ANTHROPIC_API_KEY}`,
`${VAR:?required}` and `$(op read op://private/key)` all work on every
platform.

```yaml
providers:
  anthropic:
    api_key: ${ANTHROPIC_API_KEY}

models:
  large:
    provider: anthropic
    model: claude-sonnet-4-20250514
  small:
    provider: anthropic
    model: claude-haiku-4-20250514

options:
  tui:
    theme: charmtone
```

> [!WARNING]
> Your config is trusted code. Any `$(...)` in it runs at load time with your
> privileges, and hook commands run whenever their event fires. Do not launch
> Harness in a directory whose `harness.yaml` you have not reviewed.

### Where config lives

Harness merges everything it finds, with later entries winning:

| Order | Path | Who writes it |
| --- | --- | --- |
| 1 | `/etc/harness/config.yaml` (Unix only) | your administrator |
| 2 | `$XDG_CONFIG_HOME/harness/config.yaml` | you |
| 3 | `$XDG_DATA_HOME/harness/state.yaml` | Harness |
| 4 | `<project>/.mcp.json` | you |
| 5 | `<project>/harness.yaml` | you |
| 6 | `<project>/.harness.yaml` | you |
| 7 | `<data-directory>/state.yaml` | Harness |

On Windows the user config lives under `%XDG_CONFIG_HOME%\harness\config.yaml`
(falling back to `%USERPROFILE%\.config\harness\config.yaml`), and the global
data directory is under `%LOCALAPPDATA%\harness`. Project files are discovered
upward to the git root; deeper directories win. `.yml` works wherever `.yaml`
does, and loses to `.yaml` when both exist.

The `state.yaml` files are machine-owned: Harness writes pasted API keys,
OAuth tokens, model selections, and UI preferences there. They round-trip
through JSON, so comments in them do not survive. Files you author are never
rewritten. `harness dirs` prints the locations in use, and
`harness schema` prints the JSON Schema.

Use the schema in your editor for completion and validation:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/stubbedev/harness/main/schema.json
```

See the [config reference](./docs/config/README.md) for every field, and
[directory instructions](./docs/config/directory-instructions.md) for project
context files.

### Environment variables

Common overrides:

| Variable | Effect |
| --- | --- |
| `HARNESS_GLOBAL_CONFIG` | Directory holding the global `config.yaml` |
| `HARNESS_GLOBAL_DATA` | Global data directory (state, catalog, shared sessions) |
| `HARNESS_CACHE_DIR` | Global cache directory (logs and server sockets) |
| `HARNESS_CRASH_DIR` | Where crash reports are written |
| `HARNESS_SKILLS_DIR`, `HARNESS_SUBAGENTS_DIR`, `HARNESS_EXTENSIONS_DIR`, `HARNESS_COMMANDS_DIR` | Replace the corresponding global definition directories |
| `HARNESS_DISABLE_PROVIDER_AUTO_UPDATE` | Disable catalog refreshes |
| `MODELS_DEV_URL` | Use a different models.dev base URL |

The full list, including hook variables and service overrides, is in the
[config reference](./docs/config/README.md#environment-variables).

## Providers and Models

The default model catalog comes from
[models.dev](https://models.dev), refreshed at most once a day and cached in
the local SQLite database. New providers and models appear without a Harness
release once their API key is set.

Disable automatic catalog updates with:

```yaml
options:
  disable_provider_auto_update: true
```

or `HARNESS_DISABLE_PROVIDER_AUTO_UPDATE=1`. Refresh manually with
`harness update-providers` (optionally passing a URL or local JSON file).

Add a custom provider with a known type (`openai`, `openai-compat`,
`openrouter`, `vercel`, `anthropic`, `google`, `azure`, `bedrock`,
`google-vertex`) or a local discovery type (`ollama`, `lmstudio`, `llamacpp`,
`litellm`, `omlx`):

```yaml
providers:
  deepseek:
    type: openai-compat
    base_url: https://api.deepseek.com/v1
    api_key: ${DEEPSEEK_API_KEY:?set DEEPSEEK_API_KEY}
    models:
      - id: deepseek-chat
        name: DeepSeek Chat
        context_window: 64000
        default_max_tokens: 5000
```

- **Amazon Bedrock:** credentials come from the AWS SDK chain or
  `AWS_BEARER_TOKEN_BEDROCK`. Set `aws_auth_refresh` to a command such as
  `aws sso login --profile work` to refresh expired SSO credentials in place.
- **Vertex AI:** authenticate with `gcloud auth application-default login`
  and set `VERTEXAI_PROJECT` and `VERTEXAI_LOCATION`, or set `project` and
  `location` on the provider.
- **GitHub Copilot and OpenCode:** use the interactive picker or
  `harness login`; Harness refreshes their tokens automatically.

See the [provider reference](./docs/config/README.md#providers) for all fields.

## Language Servers

Harness auto-detects common language servers and uses them for diagnostics and
code intelligence. Add or override servers manually:

```yaml
lsp:
  go:
    command: gopls
    filetypes: [go, mod]
    options:
      gofumpt: true
  typescript:
    command: typescript-language-server
    args: [--stdio]
```

See [language server configuration](./docs/config/README.md#language-servers)
for all fields.

## MCP Servers

Harness supports MCP servers over `stdio`, `http`, and `sse`:

```yaml
mcp:
  filesystem:
    type: stdio
    command: npx
    args: [-y, "@modelcontextprotocol/server-filesystem", /tmp]

  github:
    type: http
    url: https://api.githubcopilot.com/mcp/
    headers:
      Authorization: Bearer ${GH_PAT}

  linear:
    type: http
    url: https://mcp.linear.app/mcp
    oauth: true
```

Project `.mcp.json` files are also read; native `mcp` entries win on a name
conflict. See [MCP configuration](./docs/config/README.md#mcp-servers) for
OAuth, pre-registered clients, and sessionless servers.

## Agent Skills and Commands

Skills are folders with a `SKILL.md` following the
[Agent Skills](https://agentskills.io) standard. They can carry frontmatter
for `user-invocable`, `argument-hint`, `disable-model-invocation`, and
deterministic `activation` rules:

```yaml
---
name: review
description: Review a pull request.
argument-hint: <pr-number> [focus]
---
Review pull request $ARGUMENTS.
```

Global skills are discovered in `$XDG_CONFIG_HOME/harness/skills`,
`$XDG_CONFIG_HOME/agents/skills`, `~/.agents/skills`, and `~/.claude/skills`
(plus the two `%LOCALAPPDATA%` equivalents on Windows). Project skills are
looked up from the git root and working directory in `.agents/skills`,
`.harness/skills`, `.claude/skills`, and `.cursor/skills`. Add more with
`options.skills_paths`, or hide built-ins and named skills with
`options.disabled_skills`.

Custom commands are Markdown files with optional `description` and
`argument-hint` frontmatter. `$ARGUMENTS` receives all typed arguments and
`$NAME` placeholders become named arguments. Global commands live in
`~/.config/harness/commands`, `~/.config/agents/commands`, `~/.harness/commands`,
and `~/.claude/commands`; project commands live in `.agents/commands`,
`.harness/commands`, and `.claude/commands` under the git root or working
directory. `HARNESS_COMMANDS_DIR` replaces the global list.

Type `/` in the editor for built-in commands, skills, and custom commands.
See [deterministic skill activation](./docs/skills/README.md) for activation
rules.

## Hooks

Hooks are shell commands that run on nine agent lifecycle events:
`PreToolUse`, `PostToolUse`, `UserPromptSubmit`, `SessionStart`, `Stop`,
`SubagentStop`, `Notification`, `PreCompact`, and `PostCompact`. They are
Claude Code-compatible and are the place to enforce tool policy; Harness has
no separate permission prompt layer.

```yaml
hooks:
  PreToolUse:
    - name: no-haskell
      matcher: ^shell$
      command: .harness/hooks/no-haskell.sh
      timeout: 10
```

Hooks can deny or rewrite tool calls, modify prompts, inject context, or halt a
turn. See the [hooks guide](./docs/hooks/README.md) for the event payloads,
exit codes, and environment variables.

## Lua Extensions

Extensions are Lua programs that run inside Harness and can register tools,
hook handlers, and commands. Each extension is a directory containing
`init.lua`:

- Global: `~/.config/harness/extensions/` and `~/.config/agents/extensions/`
- Project: `.harness/extensions/` and `.agents/extensions/` under the git
  root and working directory

See the [extension guide](./docs/extensions/README.md) for the API and
sandbox limits.

## Subagents, Memory and Peers

- **Subagents:** Harness ships `task` and `fast` subagents. Custom subagents
  are Markdown files discovered under `.agents/subagents` or
  `.harness/subagents` in projects, and under the global `subagents`
  directories; configure paths with `options.subagents_paths`. Mark a subagent
  with `isolation: worktree` to run it in its own git worktree; see
  [worktree isolation](./docs/config/worktree-isolation.md).
- **Memory:** the agent can keep durable notes in a shared SQLite database at
  `memory/memory.db` under the global data directory, scoped globally or per
  repository. Disable it with `options.memory.enabled: false`. See the
  [memory guide](./docs/memory/README.md).
- **Peers:** `harness peers list` lists other agent sessions on the machine,
  and `harness peers send <session> <message>` delivers a message to one.
  Harness sessions advertise themselves on Linux only; `harness peers` can
  still list and message Claude Code sessions elsewhere. See the
  [peers guide](./docs/peers/README.md).

## Context Files and Ignore Rules

Global context files are loaded from `~/.config/harness/HARNESS.md` and
`~/.config/AGENTS.md` by default; override them with
`options.global_context_paths`. Project instruction files such as `AGENTS.md`,
`HARNESS.md`, `CLAUDE.md`, `GEMINI.md`, `.cursorrules`, and
`.github/copilot-instructions.md` are discovered from the workspace root down
to the accessed path, along with any `options.context_paths` entries. Project
initialization writes a context file named by `options.initialize_as`
(default `AGENTS.md`).

Harness respects `.gitignore` and also reads `.harnessignore` files using the
same syntax, from the project root and subdirectories. Use
`options.disabled_tools` to hide built-in tools from the model.

## Logging, Crashes and Updates

Logs are written under the workspace data directory at `logs/harness.log`:

```bash
harness logs                # last 1000 lines
harness logs --tail 500
harness logs --follow
```

Enable debug logging with `--debug` or `options.debug: true` and LSP debug
logging with `options.debug_lsp: true`.

Panic reports are saved under `crashes/` in the global data directory (or
`HARNESS_CRASH_DIR`); `harness crashes` lists them and `harness crashes
<report>` prints one in full.

`harness update-providers [path-or-url]` refreshes the provider catalog.
`harness stats` shows local usage statistics.

## Multiclient and Multiplexer Integration

Multiple clients can share a workspace through `harness server`: clients with
the same resolved `--cwd` join the same workspace and share sessions, history,
LSP, and MCP state. Each invocation starts a fresh session by default; pick an
existing session in the session picker to join it. The first client to create a
workspace fixes its process-wide flags (including `--debug`).

Inside herdr or tmux, Harness reports `idle`, `working`, or `error` state via
the multiplexer's IPC, which status lines can display. See the tmux options
`@harness-state` and `@harness-session`.

## Contributing and License

Issues and pull requests are welcome at
[stubbedev/harness](https://github.com/stubbedev/harness).

Harness is released under [FSL-1.1-MIT](./LICENSE.md) and is a fork of
[Crush](https://github.com/charmbracelet/crush) by Charmbracelet, Inc.
