# Config

> [!NOTE]
> This document was designed for both humans and agents.

> [!TIP]
>
> Harness can configure itself via a builtin config skill. That is to say, you
> can generally just tell Harness what you want to configure using natural
> language.

Harness is configured with YAML. One format, one schema, one file to learn:

```yaml
# ~/.config/harness/config.yaml
providers:
  anthropic:
    api_key: ${ANTHROPIC_API_KEY}

models:
  large:
    provider: anthropic
    model: claude-sonnet-4-20250514

options:
  tui:
    theme: gruvbox-dark
```

Secrets never have to live in the file: values are expanded through the
embedded shell at load time, so `${ANTHROPIC_API_KEY}` and
`$(op read op://private/anthropic/key)` both work. See
[Environment interpolation](#environment-interpolation).

## Where config lives

Harness merges everything it finds, with later entries winning:

| Order | Path                                     | Who writes it       |
| ----- | ---------------------------------------- | ------------------- |
| 1     | `/etc/harness/config.yaml` (Unix only)   | your administrator  |
| 2     | `$XDG_CONFIG_HOME/harness/config.yaml`   | you                 |
| 3     | `$XDG_DATA_HOME/harness/state.yaml`      | Harness             |
| 4     | `<project>/.mcp.json`                    | you                 |
| 5     | `<project>/harness.yaml`                 | you                 |
| 6     | `<project>/.harness.yaml`                | you                 |
| 7     | `<data-directory>/state.yaml`            | Harness             |

On Windows the user config is `%XDG_CONFIG_HOME%\harness\config.yaml` (falling
back to `%USERPROFILE%\.config\harness\config.yaml`) and the state file lives
under `%LOCALAPPDATA%\harness`. `.yml` works everywhere `.yaml` does, and
loses to `.yaml` when both are present.

Project files are discovered from the current directory upward, stopping at the
git working tree root, so a stray `harness.yaml` above your project is never
adopted. Deeper directories win over shallower ones.

Two locations are **machine-owned**: `state.yaml` in the global data directory
and in the workspace data directory. The workspace data directory defaults to
a per-project folder under the global data root
(`~/.local/share/harness/workspaces/<hash>-<project>/` on Linux), so nothing
harness-owned is written inside your project; an explicit
`options.data_directory` overrides it. Harness writes
API keys you paste into the TUI, OAuth tokens, the selected and recently-used
models, and UI preferences there. Those writes round-trip through JSON, so
comments in a `state.yaml` will not survive. The files you author are never
rewritten — comments and layout in them are safe.

`harness dirs` prints the locations in use.

### Editor support

The config is described by a JSON Schema, which every YAML language server
consumes:

```yaml
# yaml-language-server: $schema=https://raw.githubusercontent.com/stubbedev/harness/main/schema.json
```

`harness schema` prints the schema from the running binary, which is handy for
a version-pinned local copy:

```bash
harness schema > ~/.config/harness/schema.json
```

## Security

The config is trusted input. Any `$(...)` in it runs at load time with your
privileges, before the UI appears, and hook commands run whenever their event
fires. Guard the file, and don't launch Harness in a directory whose
`harness.yaml` you haven't read.

## Providers

`providers` is a map keyed by provider ID. Known providers need only what you
want to override, which is usually the key:

```yaml
providers:
  anthropic:
    api_key: ${ANTHROPIC_API_KEY}
  openai:
    api_key: ${OPENAI_API_KEY}
    extra_headers:
      OpenAI-Organization: ${OPENAI_ORG_ID}
```

A header whose value resolves to the empty string — an unset variable, a
`$(...)` that prints nothing, a literal `""` — is dropped from the outgoing
request, which makes env-gated headers like the one above safe to leave in
place.

Unknown providers need a type and a base URL:

```yaml
providers:
  deepseek:
    type: openai-compat
    base_url: https://api.deepseek.com/v1
    api_key: ${DEEPSEEK_API_KEY:?set DEEPSEEK_API_KEY}

  ollama:
    type: ollama
    base_url: http://localhost:11434/v1
    discover_models: true
```

| Field                  | Meaning                                                        |
| ---------------------- | -------------------------------------------------------------- |
| `name`                 | Display name                                                   |
| `type`                 | `anthropic`, `openai`, `openai-compat`, `azure`, `bedrock`, `vertexai`, or a local type (`ollama`, `lmstudio`, `llamacpp`) |
| `base_url`             | API base URL                                                   |
| `api_key`              | API key; expanded at load time                                 |
| `disable`              | Keep the entry but stop using it                               |
| `flat_rate`            | Bill as flat rate rather than per token                        |
| `discover_models`      | Ask the endpoint what models it serves and merge them in       |
| `system_prompt_prefix` | Text prepended to the system prompt for this provider          |
| `extra_headers`        | Extra HTTP headers (map)                                       |
| `extra_body`           | Object merged into request bodies (**not** expanded)           |
| `provider_options`     | Provider-specific object merged into requests                  |
| `api_version`          | Azure OpenAI API version (defaults to `$AZURE_OPENAI_API_VERSION`) |
| `project`              | Vertex AI project (defaults to `$VERTEXAI_PROJECT`)            |
| `location`             | Vertex AI location (defaults to `$VERTEXAI_LOCATION`)          |
| `region`               | Bedrock AWS region (defaults to the AWS SDK's resolution)      |
| `profile`              | Bedrock AWS shared-config profile (defaults to `$AWS_PROFILE`) |
| `aws_auth_refresh`     | Command that refreshes AWS credentials                         |
| `models`               | Custom models offered by this provider                         |

`/configure_provider` in the TUI (also reachable as `/connect_provider`,
`/connect`, `/provider`, `/auth` and `/login`, or `ctrl+e` on a model in the
models dialog) lists every provider, sets up a new one, edits a configured
one and disconnects it. The form writes only the fields you change to the
global `state.yaml`, tests the connection before saving, never touches the
selected models, and shows secrets masked to their last four characters;
values that are `$VAR` or `$(command)` references are shown and written as
typed.

GitHub Copilot, OpenCode Go and OpenCode Zen connect by signing in instead
of with an API key: picking one opens a device-code sign-in (the OpenCode
gateways sign in to your OpenCode Console account, the same login as
`opencode auth login opencode`). `harness login copilot`, `harness login
opencode-go` and `harness login opencode` run the same sign-in from the
shell, and `harness logout <platform>` removes it. Harness refreshes the
token on its own and asks you to sign in again only when it is revoked.

### Custom models

```yaml
providers:
  work:
    type: openai-compat
    base_url: https://api.example.com/v1
    api_key: $(op read op://work/harness/key)
    models:
      - id: internal-large
        name: Internal Large
        context_window: 128000
        default_max_tokens: 8192
        can_reason: true
        reasoning_levels: [low, medium, high]
        supports_attachments: false
        cost_per_1m_in: 3.0
        cost_per_1m_out: 15.0
```

## Models

`models` picks which model fills each slot. `large` is the coding model;
`small` handles summarization and other cheap work.

```yaml
models:
  large:
    provider: anthropic
    model: claude-sonnet-4-20250514
    max_tokens: 16384
    think: true
    reasoning_effort: medium
  small:
    provider: anthropic
    model: claude-haiku-4-20250514
```

Besides `provider` and `model`: `max_tokens`, `think`, `reasoning_effort`
(models with reasoning levels only), `temperature`, `top_p`, `top_k`,
`frequency_penalty`, `presence_penalty`, and `provider_options`.

`harness models` lists available IDs in `provider/model` form. Model choices
made in the TUI are written to the state file, so the config only needs this
block when you want to pin a model for a project or a machine.

### Reasoning effort on tool steps

Most requests in a coding turn are the model reading a tool result and
choosing the next call. The request that answers your message runs at the
configured `reasoning_effort`; the ones that digest tool results mid-turn run
one level lower, so a model at `max` thinks at `high` between tool calls:

```yaml
options:
  tool_step_reasoning_effort: auto # auto | same | a level such as low
```

- `auto` (the default) steps down one of the model's own levels, and never
  below `low`: a model whose levels are `low`, `high` and `max` goes from
  `max` to `high` and from `high` to `low`, and one already at its lowest
  level stays there. Thinking is never switched off.
- `same` sends every request at the configured effort.
- A level name uses that level when the model has it and it is below the
  configured effort; otherwise `auto` applies.

A request also keeps the configured effort when a tool in the previous step
failed, and when a message you queued mid-turn is folded into it. Sub-agents
follow the same rule from their own effort.

`auto` leaves Claude and OpenAI models at the configured effort, wherever
they are served. Anthropic invalidates the cached conversation whenever the
effort or thinking settings change between requests, and OpenAI's reasoning
models carry the effort ahead of the cached prompt, so alternating efforts
would re-write the whole conversation into the cache twice a turn. Setting a
level explicitly applies it to them anyway. A `reasoning_effort` pinned in
`provider_options` applies to every request, tool steps included.

## MCP servers

```yaml
mcp:
  github:
    type: http
    url: https://api.githubcopilot.com/mcp/
    headers:
      Authorization: Bearer ${GH_PAT}

  filesystem:
    type: stdio
    command: node
    args: [/path/to/mcp-server.js]
    env:
      ROOT: ${HOME}/src
    timeout: 30
    disabled_tools: [write_file]
```

| Field                                                       | Meaning                                     |
| ----------------------------------------------------------- | ------------------------------------------- |
| `type`                                                      | `stdio`, `http`, or `sse`                   |
| `command`, `args`, `env`                                    | For `stdio` servers                         |
| `url`, `headers`                                            | For `http` and `sse` servers                |
| `timeout`                                                   | Seconds before the server is considered dead |
| `disabled`                                                  | Keep the entry, stop starting it            |
| `enabled_tools`, `disabled_tools`                           | Allow/deny individual tools                 |
| `sessionless`                                               | Treat the server as stateless               |
| `oauth`, `oauth_client_id`, `oauth_client_secret`, `oauth_callback_port` | OAuth flow for remote servers   |

Project `.mcp.json` files — the format Claude Code uses — are also read, so
a shared MCP config serves both tools. Its `mcpServers` map holds the same
fields, with `stdio` implied when `type` is omitted:

```json
{
  "mcpServers": {
    "filesystem": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-filesystem", "/tmp"]
    },
    "linear": {
      "type": "http",
      "url": "https://mcp.linear.app/mcp"
    }
  }
}
```

On a name conflict the native `mcp` map wins over `.mcp.json`, which wins
over the global config.

## Language servers

```yaml
lsp:
  go:
    command: gopls
    filetypes: [go, mod]
    env:
      GOPATH: ${HOME}/go
    options:
      gofumpt: true
      staticcheck: true

  typescript:
    command: typescript-language-server
    args: [--stdio]
```

Fields: `command`, `args`, `env`, `filetypes`, `language_ids`, `root_markers`,
`init_options` (sent in the LSP `initialize` request), `options` (server
settings), `timeout`, and `disabled`. Harness fills in defaults for servers it recognizes, so a bare
`command` is usually enough.

A `filetypes` entry matches a file whose name ends in `.<entry>` or is the
entry itself, so `justfile` and `makefile` cover files without an extension.

`language_ids` sets the `languageId` a server is told a file has. Keys match
the same way `filetypes` entries do, and the longest matching key wins, so
`tftest.hcl` beats `hcl`. A file no key matches gets Harness's built-in
detection, which knows common extensions only and sends an empty ID for the
rest. A `filetypes` entry may also name a language ID, configured or built in:

```yaml
lsp:
  terraformls:
    command: terraform-ls
    args: [serve]
    filetypes: [tf, tfvars, tftest.hcl]
    language_ids:
      tf: terraform
      tfvars: terraform-vars
      tftest.hcl: terraform-test
  docker:
    command: docker-language-server
    args: [start, --stdio]
    filetypes: [docker-bake.hcl, compose.yaml]
    language_ids:
      docker-bake.hcl: dockerbake
      compose.yaml: dockercompose
```

When [shell-lsp](https://github.com/stubbedev/shell-lsp) is on `PATH` (or
configured as `shell_lsp`), it handles shell scripts, Makefiles, justfiles and
Dockerfiles, and `bashls`, `shuck`, `just`, `dockerls` and
`docker_language_server` are not auto-started for the files it covers.

## Tools

```yaml
options:
  disabled_tools: [shell]
```

`options.disabled_tools` hides tools from the agent entirely: the agent never
sees them. There is no permission prompt to configure; a policy on what a tool
may do is a `PreToolUse` [hook](#hooks).

## Hooks

```yaml
hooks:
  PreToolUse:
    - name: no-haskell
      matcher: ^shell$
      command: .harness/hooks/no-haskell.sh
      timeout: 10
```

`matcher` is a regex against the tool name; omit it to match every tool.
`timeout` is in seconds and defaults to 30. Project hooks take precedence over
global ones, matching hooks are deduplicated by `command`, run in parallel, and
are aggregated in config order. See [Hooks](../hooks/README.md) for the
stdin/stdout contract.

## Options

Everything else about Harness's behavior:

```yaml
options:
  debug: false # verbose logging
  debug_lsp: false # log LSP traffic too
  auto_lsp: true # start language servers automatically
  progress: true # progress output in non-interactive runs
  initialize_as: AGENTS.md # filename written by the "init" command
  data_directory: "" # empty = per-project dir under the global data root
  notifications: auto # auto | native | osc | bell | disabled
  request_timeout: 60 # seconds of inactivity per model request; 0 disables it
  max_retries: 3 # retries for a failing request
  tool_step_reasoning_effort: auto # effort between tool calls; see Models

  # Context is kept in bounds between turns and never shows in the
  # transcript: old tool results are stubbed past half the window, the
  # oldest history is folded into a hidden rolling summary past three
  # quarters. The two thresholds below are the safety net inside a turn.
  disable_auto_summarize: false # turn all automatic compaction off
  auto_summarize_ratio: 0.2 # share of a <=200k window kept free (default 0.2)
  auto_summarize_buffer: 20000 # tokens kept free in a >200k window

  # inherent_goals: a turn that ends by declaring what it will do next
  # ("I will now run the tests") is continued automatically instead of
  # waiting for you to type continue. Capped at 3 chained continuations;
  # anything you queue while it runs takes precedence.
  inherent_goals: true

  disable_metrics: false
  disable_update_check: false
  disable_provider_auto_update: false # stop refreshing the provider catalog
  disable_default_providers: false # only use providers defined here
  disable_peer_registration: false # stop Claude Code sessions messaging this process

  context_paths: [.cursorrules] # extra per-project context files
  global_context_paths: [~/.config/harness/AGENTS.md]
  skills_paths: [./skills]
  disabled_skills: [harness-config]
  subagents_paths: [./agents]
  disabled_subagents: [reviewer]
  max_concurrent_subagents: 24 # sub-agents running at once; extras wait for a slot

  memory:
    enabled: true # durable agent notes across sessions
```

Custom subagents can opt into [worktree isolation](worktree-isolation.md) with
`isolation: worktree` in their Markdown frontmatter.

> [!IMPORTANT]
> These skill paths load by default — you do NOT need `skills_paths` for them:
> `.agents/skills`, `.harness/skills`, `.claude/skills`, `.cursor/skills`.

### TUI

```yaml
options:
  tui:
    theme: charmtone # charmtone | catppuccin-mocha | gruvbox-dark
    compact_mode: false # tool calls render as one-line rows only
    diff_mode: auto # auto | unified | split
    mouse: true # false lets the terminal or tmux own selection and copy
    scrollbar: default # default | always | never
    exit_banner: default # default | compact | none
    dialog_placement: bottom # bottom (which-key style) | top (noice.nvim style)
    git_status: true # branch and working-tree status in the header
    show_thinking: true # render reasoning blocks in the transcript
    textarea_min_height: 1 # collapsed height of the prompt; it grows to fit
    inline_images: true # draw images on kitty/Ghostty (and through tmux passthrough)
    inline_image_rows: 6 # most rows an image thumbnail takes
    icons: nerd # nerd | unicode | ascii
    animations: true # false renders static frames
    color: auto # auto | always | never
    keybinds:
      quit: ctrl+q # one key...
      editor.newline: [shift+enter, ctrl+j] # ...or a list
    completions:
      max_depth: 5
      max_items: 500
```

`compact_mode`, `diff_mode`, `icons`, `animations` and `color` each reach the
UI through one typed accessor on `TUIOptions` (`Compact()`, `Diff()`,
`IconSet()`, `AnimationsEnabled()`, `ColorMode()`), which applies the default
for an unset option. The UI reads them once at construction and again
whenever it replaces the transcript; an unknown value is dropped at load time
and reads as the default.

- `compact_mode` renders every tool call as a single line (`Compactable`'s
  `SetCompact`) instead of its full renderer. Tool groups still expand, but
  their children stay one-liners.
- `diff_mode` picks the diff layout: `auto` lets the terminal width choose
  between inline (`unified`) and side-by-side (`split`), `unified` always
  renders inline and `split` always side by side.
- `icons` picks the glyph set: `nerd` for Nerd Font icons (private-use
  glyphs), `unicode` for plain Unicode glyphs that an unpatched font still
  draws, `ascii` for 7-bit ASCII fallbacks.
- `animations: false` stops the spinners and sliding transitions, leaving a
  static frame that is easier to read with a screen reader or reduced
  motion.
- `color` decides whether the TUI emits colour: `auto` when the terminal
  supports it, `always` even where the terminal looks monochrome, `never`
  for plain text (logs, monochrome terminals, screen readers).

The theme picker (`ctrl+shift+t`) and the command palette's "Disable Mouse"
toggle write to the **global state file**. If a project config also sets
`theme` or `mouse`, the project wins on the
next launch (see [Where config lives](#where-config-lives)), so a toggle can
look like it silently reverted.

#### Keybinds

`options.tui.keybinds` rebinds TUI keys. Each entry maps a stable action name
to one key or a list of keys, using the same key spellings the help footer
shows (`ctrl+x`, `ctrl+shift+t`, `shift+enter`, `pgup`, `f1`, `@`, ...). Overrides
**merge over the defaults**: only the actions you list change, everything
else keeps its built-in binding. Changes apply at startup — restart the TUI
after editing.

An unknown action name or an empty key list is warned about in the log and
ignored; it never blocks startup. Chords (two-key sequences) are not
supported — every action is a single keypress.

Dialog keys are rebindable too. The five `dialog.*` actions at the top of
the table are shared by every dialog — rebinding `dialog.next` moves "next
item" in the model picker, the session list and the command palette at once
— and the `dialog.<name>.*` actions below them belong to one dialog each.

Not rebindable yet: the textarea's movement and editing keys (word-jump,
delete-word, ...) beyond `editor.line_start`.

`chat.cancel` counts presses made in the editor within a short window: the
second stops everything the session's agent is doing, the third opens the
rewind picker. `editor.escape` only leaves prompt-history browsing.

| Action | Default key(s) |
| --- | --- |
| `chat.background_tasks` | `ctrl+b` |
| `chat.cancel` | `esc` |
| `chat.clear_highlight` | `esc` |
| `chat.copy` | `c`, `y`, `C`, `Y` |
| `chat.details` | `ctrl+d` |
| `chat.dig_in` | `enter` |
| `chat.dismiss_finished` | `x` |
| `chat.down` | `down`, `ctrl+j`, `j` |
| `chat.down_one_item` | `shift+down`, `J` |
| `chat.end` | `G`, `end` |
| `chat.end_follow` | `ctrl+end` |
| `chat.expand` | `space` |
| `chat.half_page_down` | `d` |
| `chat.half_page_up` | `u` |
| `chat.home` | `g`, `home` |
| `chat.new_session` | `ctrl+n` |
| `chat.page_down` | `pgdown`, `f` |
| `chat.page_up` | `pgup`, `b` |
| `chat.resume_agent` | `r` |
| `chat.scroll_left` | `shift+left`, `H` |
| `chat.scroll_right` | `shift+right`, `L` |
| `chat.search` | `/` |
| `chat.search_next` | `n` |
| `chat.search_prev` | `N` |
| `chat.up` | `up`, `ctrl+k`, `k` |
| `chat.up_down` | `up`, `down` |
| `chat.up_down_one_item` | `shift+up`, `shift+down` |
| `chat.up_one_item` | `shift+up`, `K` |
| `commands` | `ctrl+p` |
| `completions.cancel` | `esc` |
| `completions.down` | `down` |
| `completions.insert_next` | `ctrl+n` |
| `completions.insert_previous` | `ctrl+p` |
| `completions.select` | `enter`, `tab`, `ctrl+y` |
| `completions.up` | `up` |
| `dialog.arguments.confirm` | `enter` |
| `dialog.arguments.next` | `down`, `tab` |
| `dialog.arguments.previous` | `up`, `shift+tab` |
| `dialog.close` | `esc` |
| `dialog.commands.shift_tab` | `shift+tab` |
| `dialog.commands.tab` | `tab` |
| `dialog.lightbox.next` | `right`, `l` |
| `dialog.lightbox.open` | `enter`, `o` |
| `dialog.lightbox.previous` | `left`, `h` |
| `dialog.lsp_servers.back` | `esc`, `backspace` |
| `dialog.lsp_servers.select` | `enter`, `tab`, `ctrl+y` |
| `dialog.mcp_auth.copy` | `c`, `u` |
| `dialog.mcp_auth.skip` | `s` |
| `dialog.mcp_servers.back` | `esc`, `backspace` |
| `dialog.mcp_servers.select` | `enter`, `tab`, `ctrl+y` |
| `dialog.models.connect` | `ctrl+g` |
| `dialog.models.edit` | `ctrl+e` |
| `dialog.models.toggle_type` | `tab`, `shift+tab` |
| `dialog.next` | `down`, `ctrl+n` |
| `dialog.oauth.copy` | `c` |
| `dialog.oauth.copy_url` | `u` |
| `dialog.previous` | `up`, `ctrl+p` |
| `dialog.providers.cancel_remove` | `n`, `esc` |
| `dialog.providers.confirm_remove` | `y`, `enter` |
| `dialog.providers.remove` | `ctrl+x` |
| `dialog.providers.save` | `ctrl+s` |
| `dialog.providers.test` | `ctrl+t` |
| `dialog.question.confirm` | `enter` |
| `dialog.question.down` | `down` |
| `dialog.question.left` | `left` |
| `dialog.question.newline` | `shift+enter`, `ctrl+j` |
| `dialog.question.next_tab` | `]`, `ctrl+right` |
| `dialog.question.no` | `n`, `N` |
| `dialog.question.note` | `ctrl+n` |
| `dialog.question.prev_tab` | `[`, `ctrl+left` |
| `dialog.question.right` | `right` |
| `dialog.question.toggle` | ` `, `space` |
| `dialog.question.up` | `up` |
| `dialog.question.yes` | `y`, `Y` |
| `dialog.rewind.back` | `esc`, `backspace` |
| `dialog.rewind.select` | `enter`, `tab`, `ctrl+y` |
| `dialog.select` | `enter`, `ctrl+y` |
| `dialog.sessions.cancel_delete` | `n`, `esc` |
| `dialog.sessions.cancel_rename` | `esc` |
| `dialog.sessions.confirm_delete` | `y`, `enter` |
| `dialog.sessions.confirm_rename` | `enter` |
| `dialog.sessions.delete` | `ctrl+x` |
| `dialog.sessions.keep_title` | `ctrl+k` |
| `dialog.sessions.rename` | `ctrl+r` |
| `dialog.sessions.select` | `enter`, `tab`, `ctrl+y` |
| `dismiss_error` | `ctrl+x` |
| `editor.commands` | `/`, `:` |
| `editor.complete_command` | `tab` |
| `editor.copy_selection` | `ctrl+shift+c` |
| `editor.cut_selection` | `ctrl+shift+x` |
| `editor.delete_word_backward` | `ctrl+backspace`, `ctrl+w` |
| `editor.escape` | `esc` |
| `editor.history_next` | `down` |
| `editor.history_prev` | `up` |
| `editor.history_search` | `ctrl+r` |
| `editor.images` | `ctrl+shift+i` |
| `editor.line_start` | `home`, `ctrl+a` |
| `editor.mention_file` | `@` |
| `editor.newline` | `shift+enter`, `ctrl+j` |
| `editor.open_editor` | `ctrl+o` |
| `editor.paste` | `ctrl+v`, `ctrl+shift+v` |
| `editor.select_all` | `ctrl+shift+a` |
| `editor.select_line_down` | `shift+down` |
| `editor.select_line_up` | `shift+up` |
| `editor.send_message` | `enter` |
| `editor.shell_mode` | `!` |
| `export_conversation` | `ctrl+shift+e` |
| `help` | `ctrl+g` |
| `models` | `ctrl+m`, `ctrl+l` |
| `parent_session` | `ctrl+up` |
| `quit` | `ctrl+c` |
| `sessions` | `ctrl+s` |
| `shift_tab` | `shift+tab` |
| `suspend` | `ctrl+z` |
| `tab` | `tab` |
| `themes` | `ctrl+shift+t` |

> [!NOTE]
> Several keys are intentionally shared across scopes (e.g. `enter` sends in
> the editor and digs in within the chat, `ctrl+v` pastes text and an image
> attachment from both). Rebinding an action only affects that action; if two
> actions end up on the same key, the first handler in the editor/chat
> dispatch order wins.

### Memory

The agent keeps durable notes across sessions (user preferences, feedback,
non-obvious project facts, references) in a store shared by every workspace on
the machine, globally or per repository, and loads a compact index of them into
every session. See
[the memory docs](../memory/README.md) for how it works.

```yaml
options:
  memory:
    enabled: true # turn the memory tool and index injection off with false
    max_memories: 500 # per scope; least-used unpinned memories are deleted beyond this
    index_budget: 4000 # characters of index injected into the system prompt
```

## Environment interpolation

Selected string fields are expanded through Harness's embedded POSIX shell
(`mvdan.cc/sh`, the one hooks run in) at load time:

| Surface                                                         | Expansion                          |
| --------------------------------------------------------------- | ---------------------------------- |
| Provider `api_key`, `base_url`, `api_endpoint`, `extra_headers` | yes                                |
| Provider `api_version`, `project`, `location`, `region`, `profile` | yes                             |
| Provider `extra_body`                                           | **no** (passed through verbatim)   |
| MCP `command`, `args`, `env`, `headers`, `url`                  | yes                                |
| MCP `oauth_client_id`, `oauth_client_secret`                    | yes                                |
| LSP `command`, `args`, `env`                                    | yes                                |
| Top-level `env`                                                 | yes                                |
| Hook `command`                                                  | runs via `sh -c`, not the resolver |

Supported constructs: `$VAR`, `${VAR}`, `${VAR:-default}`, `${VAR:+alt}`,
`${VAR:?message}`, and `$(command)`. An unset variable expands to empty, so use
`${VAR:?message}` for anything required and the load fails loudly instead of
authenticating with an empty key. A failing `$(command)` is always a hard
error.

The top-level `env` block is applied before providers are configured, so it can
feed credential chains that read the environment directly:

```yaml
env:
  AWS_PROFILE: work
  ANTHROPIC_API_KEY: $(op read op://private/anthropic/key)
```

### YAML quoting

`${VAR}` and `$(cmd)` need no quotes. Quote when a value starts with `*`, `&`,
`%`, `@`, or a backtick, when it contains `: ` or ` #`, and when you want a
string that YAML would otherwise read as a number, a boolean, or null —
`yes`, `no`, `on`, `off`, and `null` included:

```yaml
providers:
  example:
    extra_headers:
      X-Flag: "no" # without quotes this is the boolean false
```

## Composing configs

YAML has no `include`, and that is deliberate: the layering does the composing.
Put what you want everywhere in `~/.config/harness/config.yaml` and let each
project's `harness.yaml` override it. Within a project, `.harness.yaml` wins
over `harness.yaml`, which is a convenient place for personal settings you
keep out of version control.

Merging is per key and deep: a map in a later file merges into the earlier
one, and a list is appended to the earlier one rather than replacing it. So a
project that sets `context_paths` adds to whatever the user config listed. To
drop something a lower layer defined, override it in place — disable a
provider rather than trying to unset it:

```yaml
providers:
  openai:
    disable: true
```


## Environment variables

These configure Harness from the environment. Boolean variables take `1`,
`true` or `false`.

| Variable | Effect |
| --- | --- |
| `HARNESS_GLOBAL_CONFIG` | Directory the global `config.yaml` lives in. |
| `HARNESS_GLOBAL_DATA` | Global data directory: state, model catalog, and sessions of projects without a data directory of their own. |
| `HARNESS_CACHE_DIR` | Global cache directory: logs and server sockets. |
| `HARNESS_CRASH_DIR` | Where crash reports are written. |
| `HARNESS_SCRATCH_DIR` | Root of the per-session scratch directories. |
| `HARNESS_SKILLS_DIR` | Replaces the global skill directories. |
| `HARNESS_SUBAGENTS_DIR` | Replaces the global subagent directories. |
| `HARNESS_EXTENSIONS_DIR` | Replaces the global extension directories. |
| `HARNESS_COMMANDS_DIR` | Replaces the global custom-command directories. |
| `HARNESS_SKIP_DATADIR_LOCK` | Skips the lock that keeps two instances off one data directory. |
| `HARNESS_DISABLE_PROVIDER_AUTO_UPDATE` | Same as `options.disable_provider_auto_update`. |
| `HARNESS_DISABLE_DEFAULT_PROVIDERS` | Same as `options.disable_default_providers`. |
| `HARNESS_DISABLE_PEER_REGISTRATION` | Same as `options.disable_peer_registration`. |
| `HARNESS_DISABLE_ANTHROPIC_CACHE` | Stops marking Anthropic prompt-cache breakpoints. |
| `HARNESS_DISABLE_PROMPT_CACHE_KEY` | Stops sending the per-session `prompt_cache_key` to OpenAI-style APIs. |
| `HARNESS_CORE_UTILS` | Forces the built-in Go coreutils on or off (on by default on Windows only). |
| `HARNESS_PTY_ROWS`, `HARNESS_PTY_COLS` | Size new terminal sessions open with. |
| `HARNESS_PTY_TERM` | `TERM` terminal sessions run with. |
| `HARNESS_PROMPT_STATE` | Set into terminal sessions: the file the shell's prompt hook writes its per-prompt account to. Not for users; do not set. |
| `HARNESS_SHELL_MEMORY_MAX` | Memory a terminal session's processes may hold between them, in systemd `MemoryMax` syntax (`75%` of RAM by default, `16G`, ...). Each session runs in a systemd scope of its own, so a command the kernel kills for running out of memory takes neither Harness nor the terminal around it down; `infinity` keeps the scope without a cap, `off` runs shells without one. Linux with a systemd user manager only. |
| `HARNESS_LSP_MCP_MEMORY_MAX` | Memory each language server and stdio MCP server may hold, in systemd `MemoryMax` syntax (`50%` of RAM by default, `8G`, ...). Each server runs in a systemd scope of its own, so a server the kernel kills for running out of memory takes neither Harness nor the terminal around it down: the server is reported failed and starts again when next needed. `infinity` keeps the scopes without a cap, `off` runs servers without one. Linux with a systemd user manager only. |
| `HARNESS_CLIENT_SERVER` | Runs the TUI against a Harness server process. |
| `HARNESS_SERVER_IDLE_TIMEOUT` | Seconds a server with no clients lingers before exiting; `0` exits at once. |
| `HARNESS_SERVER_DETACH_GRACE` | Seconds a workspace outlives its last client detaching. |
| `HARNESS_SERVER_READY_TIMEOUT` | How long to wait for a started server to answer, as a positive Go duration (`10s`); any other value is an error. |
| `HARNESS_PROFILE` | Serves pprof on `localhost:6060`. |
| `HARNESS_UI_DEBUG` | Paints a changing block on every TUI redraw. |

Hooks receive their own `HARNESS_*` variables describing the event; see
[Hooks](../hooks/README.md).
