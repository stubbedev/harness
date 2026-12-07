# UI Development Instructions

## General Guidelines

- Never use commands to send messages when you can directly mutate children
  or state.
- Keep things simple; do not overcomplicate.
- Create files if needed to separate logic; do not nest models.
- Never do IO or expensive work in `Update`; always use a `tea.Cmd`.
- Never change the model state inside of a command. Use messages and update
  the state in the main `Update` loop.
- Use the `github.com/charmbracelet/x/ansi` package for any string
  manipulation that might involve ANSI codes. Do not manipulate ANSI strings
  at byte level! Some useful functions:
  - `ansi.Cut`
  - `ansi.StringWidth`
  - `ansi.Strip`
  - `ansi.Truncate`

## Architecture

### Rendering Pipeline

The UI uses a **hybrid rendering** approach:

1. **Screen-based (Ultraviolet)**: The top-level `UI` model creates a
   `uv.ScreenBuffer`, and components draw into sub-regions using
   `uv.NewStyledString(str).Draw(scr, rect)`. Layout is rectangle-based via
   a `uiLayout` struct with fields like `layout.header`, `layout.main`,
   `layout.editor`, `layout.tasks`, `layout.status`.
2. **String-based**: Sub-components like `list.List` and `completions` render
   to strings, which are painted onto the screen buffer.
3. **`View()`** creates the screen buffer, calls `Draw()`, then
   `canvas.Render()` flattens it to a string for Bubble Tea.

### Main Model (`model/ui.go`)

The `UI` struct is the top-level Bubble Tea model. Key fields:

- `width`, `height` — terminal dimensions
- `layout uiLayout` — computed layout rectangles
- `state uiState` — `uiLanding | uiChat`
- `focus uiFocusState` — `uiFocusNone | uiFocusEditor | uiFocusMain`
- `chat *Chat` — wraps `list.List` for the message view
- `textarea textarea.Model` — the input editor
- `dialog *dialog.Overlay` — stacked dialog system
- `completions` — sub-components

Keep most logic and state here. This is where:

- Message routing happens (giant `switch msg.(type)` in `Update`)
- Focus and UI state is managed
- Layout calculations are performed
- Dialogs are orchestrated

### Centralized Message Handling

The `UI` model is the **sole Bubble Tea model**. Sub-components (`Chat`,
`List`, `Completions`, etc.) do not participate in the
standard Elm architecture message loop. They are stateful structs with
imperative methods that the main model calls directly:

- **`Chat`** and **`List`** have no `Update` method at all. The main model
  calls targeted methods like `HandleMouseDown()`, `ScrollBy()`,
  `SetMessages()`, `Animate()`.
- **`Completions`** has a non-standard `Update` signature (returning
  `bool` for "consumed") that acts as a guard, not as a full Bubble Tea
  model.
- **Background tasks strip** (subagents and background jobs) is not its
  own model: it renders from `m.agentTasks` and `m.jobTasks` in
  `model/tasks.go`.

When writing new components, follow this pattern:

- Expose imperative methods for state changes (not `Update(tea.Msg)`).
- Return `tea.Cmd` from methods when side effects are needed.
- Handle rendering via `Render(width int) string` or
  `Draw(scr uv.Screen, area uv.Rectangle)`.
- Let the main `UI.Update()` decide when and how to call into the component.

### Chat View (`model/chat.go`)

The `Chat` struct wraps a `list.List` with an ID-to-index map, mouse
tracking (drag, double/triple click), animation management, and a `follow`
flag for auto-scroll. It bridges screen-based and string-based rendering:

```go
func (m *Chat) Draw(scr uv.Screen, area uv.Rectangle) {
    uv.NewStyledString(m.list.Render()).Draw(scr, area)
}
```

Individual chat items in `chat/` should be simple renderers that cache their
output and invalidate when data changes (see `cachedMessageItem` in
`chat/messages.go`).

## Key Patterns

### Composition Over Inheritance

Use struct embedding for shared behaviors. See `chat/messages.go` for
examples of reusable embedded structs for highlighting, caching, and focus.

### Interface Hierarchy

The chat message system uses layered interface composition:

- **`list.Item`** — base: `Render(width int) string`
- **`MessageItem`** — extends `list.Item` + `list.RawRenderable` +
  `Identifiable`
- **`ToolMessageItem`** — extends `MessageItem` with tool call/result/status
  methods
- **Opt-in capabilities**: `Focusable`, `Highlightable`, `Expandable`,
  `Animatable`, `Compactable`, `KeyEventHandler`

Key interface locations:

- List item interfaces: `list/item.go`
- Chat message interfaces: `chat/messages.go`
- Tool message interfaces: `chat/tools.go`
- Dialog interface: `dialog/dialog.go`

### Tool Renderers

Each tool has a dedicated renderer in `chat/`. The `ToolRenderer` interface
requires:

```go
RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string
```

`NewToolMessageItem` in `chat/tools.go` is the central factory that routes
tool names to specific types. A renderer reports what a call produced
through `ToolOutcome` and `toolHeaderWith`, never by formatting its own
badges: the wording, order and formatting of an outcome (exit code, HTTP
status, bytes, lines, results, files, duration) live in that one type. A
truncated body names its hidden lines through `hiddenLinesHint`, which is
also the only wording and placement the transcript uses. Renderers label a file through
`ToolRenderOpts.ShortPath`, never by shortening it themselves: the path
then reads relative to the workspace (`common.ShortPath`) and falls back
to home-shortening outside it. The workspace root reaches items through
`ItemEnv.WorkingDir`, so a live row and a transcript rebuilt from
history label the same file identically.

| File                  | Tools rendered                                 |
| --------------------- | ---------------------------------------------- |
| `chat/shell_tool.go`  | Shell                                          |
| `chat/file.go`        | View, Write, Edit                              |
| `chat/fetch.go`       | Fetch, Web Search                              |
| `chat/question.go`    | Question                                       |
| `chat/toolgroup.go`   | Collapsed groups of consecutive tool calls     |
| `chat/diagnostics.go` | The lsp tool and its diagnostics action        |
| `chat/references.go`, `definition.go`, `symbols.go` | Find References, Find Definition, List Symbols |
| `chat/rename.go`, `replace_symbol.go`, `call_hierarchy.go`, `lsp_restart.go` | The remaining lsp actions |
| `chat/wait_tool.go`   | Wait, and historical dispatcher waits          |
| `chat/timer_tool.go`  | Timer                                          |
| `chat/agent_control_tool.go` | Subagent message and cancel             |
| `chat/mcp.go`         | MCP tools (`mcp_` prefix)                      |
| `chat/generic.go`     | Fallback for unrecognized tools                |
| `chat/assistant.go`   | Assistant messages (thinking, content, errors) |
| `chat/user.go`        | User messages (input + attachments)            |

Consecutive tool calls are folded into one `ToolGroupMessageItem`
(`chat/toolgroup.go`): while collapsed it is exactly one header line that
names the run and, as width allows, its failures, kinds of call, changed
files, diff stat and duration (`Ran (6 calls · 1 failed · Shell ×3,
Edit ×2 · 4 files · +120 -31 · 41s)`). `runSummary` is the single
summariser, and the per-file patches stay behind expansion: expanding
first shows the one-liners
- status glyph, tool name, argument summary, diff stat, settled duration
- and then to the calls' full renderers. Children are
never list items of their own — `Chat.ToolItem` resolves through groups.
Subagent dispatches (`agent`, `research`) never render in the
transcript; they live in the background tasks strip (`model/tasks.go`)
between the chat and the editor. From the main session the strip is a
header counting the agents and jobs (`Agents · 4 running · 1
retrying · 2 jobs`, or `Jobs · 2 running` when only jobs run), a
window of up to `tasksWindowSize` rows, and, whenever rows are out of
view, a footer saying how many sit above and below (it stays while the
window scrolls, so the strip never changes height under the cursor).
Each row is one line of aligned columns — accent robot icon, the agent
type, the description (the child session's generated title, falling
back to the dispatch-prompt excerpt), its current step (the latest
call in its session, labeled like a tool group's one-liner, or
thinking/writing), elapsed time and tokens — with no fold-out; a
narrow strip drops tokens, then the step. The step is read from every
child message event, and the elapsed column ticks on the strip
spinner through `refreshTasksView`, which re-renders without a
relayout. Enter or click on a row switches the
transcript into that agent's session: the switch is atomic (the old
view keeps painting until the fetched transcript replaces it, then one
retrace folds in events that raced the fetch). Every transcript
comes back as the user left it: `Chat.SetMessages` takes the session
the transcript belongs to and saves/restores each session's view state
(expansion levels by item ID, selection and group sub-cursor, scroll
anchor, follow) around every replacement (`model/chat_view_state.go`).
Expansion lives only behind `Expandable.SetExpansionLevel`, which both
the toggles and the restore go through. In an agent's session
the editor steers the agent via `Workspace.SteerAgent`; a pinned `Main
Agent` row and escape switch back. A run that completes leaves the
strip; one that ends without completing (failed, cancelled, interrupted)
keeps its row so it cannot vanish unannounced and can still be resumed,
and every such row is dismissable: escape drops the row under the cursor
and `x` drops them all. The rule is one predicate, `RunStatus.IsLive`;
a row that is not live is a row the user can get rid of. A background
shell job gets a row of
its own after the dispatch rows, in the same columns — job icon, the
type `job`, the command and the elapsed time — fed by `Workspace.RunningJobs` and reaped when the feed
reports a terminal state; it is not a session, so activating it does
nothing. Both feeds are reconciled on the same interval from the
spinner tick (`maybeReconcileSpinningTasks`), since no event settles a
job. Background work is collected by the `wait` tool, which
renders through `chat/wait_tool.go` under a progressive label
(`Waiting everything outstanding` / `Waited job-1, timer-2`); a
historical dispatcher call with no prompt renders through the same
file (live count via `chat.ItemEnv`), which is where the old
"Waiting for N agents" state lives. The `timer` tool renders through
`chat/timer_tool.go` with its armed length. What renders
on screen is decided once by `chat.RendersInTranscript`, shared by
extraction and export so the two cannot drift.

Clickable transcript items (tool calls, groups and assistant messages
with thinking) implement `list.Hoverable`: the transcript marks the
item under the pointer and it draws its bar with
`Messages.ToolCallHovered` / `Messages.AssistantHovered`, so a click
target is visible before it is clicked. Mouse reporting therefore
requests `MouseModeAllMotion` whenever mouse support is enabled; a
pointer move that changes no mark is marked scroll-only so the
memoized frame is reused. The background tasks strip does the same,
resolving its hover from the pointer's strip-relative line so reaped
agents cannot leave the mark on another row.

### Styling

- All styles are defined in `styles/styles.go` (massive `Styles` struct with
  nested groups for Header, Dialog, Help, etc.).
- Access styles via `*common.Common` passed to components.
- Use semantic color fields rather than hardcoded colors.

### Dialogs

- Implement the `Dialog` interface in `dialog/dialog.go`:
  `ID()`, `HandleMsg()` returning an `Action`, `Draw()` onto `uv.Screen`.
- A list dialog is built on the shared picker (`drawPicker` with
  `pickerState`): click, hover, wheel, the double-click target, the
  "No matches." empty state and the up/down binding all come from it. A
  picker that hand-rolls any of those is a bug, not a variation.
- `Overlay` manages a stack of dialogs with push/pop/contains operations.
- Dialogs draw last and overlay everything else.
- Position via `DrawCenterCursor`/`DrawCenter` — never center by hand. They
  anchor horizontally centered, vertically per `options.tui.dialog_placement`:
  bottom edge (which-key style, the default) or top edge (noice.nvim style).
- Use `RenderContext` from `dialog/common.go` for consistent layout (title
  gradients, width, gap, cursor offset helpers).

#### Question forms

The question form (`dialog/question_*.go`) is not a dialog: it replaces
the editor's textarea, so it draws in the editor's content rectangle and
is bound to it by the same width rules. Every question type shares one
layout grid (`question_layout.go`), so switching steps does not move the
text:

    ?    Which stores should the service use?
         Pick one or more.
    ┃ ○  PostgreSQL
    ┃    Relational, mature, what the rest of the stack already runs.

- `questionTextColumn` is where every line of prose starts: the title, a
  description, an option's label and an option's description. The `?`
  glyph hangs in the gutter; the cursor bar and the option marker fill
  the columns before it.
- A component only builds rows (`questionBodyBuilder`) and hands them to
  `questionViewport.draw`, which caps the width, reserves a scrollbar
  column when the body overflows, scrolls to keep the focused editor's
  cursor in view and answers hit tests from the frame it last drew. Never
  draw a question row by row and compute its height separately: the two
  drift.
- A batch renders its questions as a step line of names with a state
  glyph in a fixed slot (`✓` answered, `▸` current, blank open), so the
  line says where you are without relying on colour, and ends with a
  review step summarising the answers and flagging the unanswered ones.
- A step consumes a key first (`handleKey` returns whether it was
  consumed and whether the step is done); the form closes the batch only
  when nothing consumed the close key. Adding a step means implementing
  that contract, not adding a key case to the form.

#### Dialog rendering rules

These prevent the wrapping/overflow bugs that recur whenever a new dialog
is copy-pasted from an old one. In lipgloss v2 `Width(n)` is the **total**
box width — border and padding live *inside* it.

- Size content to the dialog's **content area**, not the outer width:
  `innerWidth := m.width - t.Dialog.View.GetHorizontalFrameSize()`. Sizing a
  block to the full `m.width` makes it 1–2 cols too wide, so the dialog
  frame re-wraps it (the classic "last few chars wrap" bug).
- Inset text with **`Padding`, never `Margin`**. Margin sits outside the
  width and pushes the block past the frame; padding is inside the width
  and applies to every wrapped line.
- Render styled text segments **individually** and concatenate the results
  (`styleA.Render(x) + styleB.Render(y)`), rather than concatenating raw
  strings and wrapping the whole thing in one style. An inner segment's
  reset code drops the outer color for everything after it.
- Use the shared helpers instead of re-deriving widths:
  - text inputs → `dialogInputTextWidth(t, input, innerWidth)` (accounts
    for the `"> "` prompt);
  - titles → `common.DialogTitle` (truncates instead of wrapping);
  - list + scrollbar → `joinScrollbar`;
  - hiding a crowded info column → `applyInfoColumnVisibility`.

### Frame composition

`View` goes through `frameContent`, which memoizes the regions under the
dialog stack (header, chat, tasks, editor) keyed by
`{width, height, dialog, RenderState}` and composites the live stack over
them, re-rendering only the rows the stack touched. A dialog therefore no
longer disables the cache: a message a dialog consumes without asking for
anything is marked scroll-only. Anything drawn outside that key must
invalidate the frame, or it will be served stale for one TTL.

### Keybind hints

The status bar's bottom row is the single hint surface: it shows the
help of whatever owns the keyboard (front dialog, inline editor, or the
main view) via the `help.KeyMap` implementations. Dialogs must not
render their own hint row, and rendered labels (header, palette
shortcuts) must come from `binding.Help().Key`, never a hardcoded key
string, so an `options.tui.keybinds` rebind moves every hint. Hints must
be gated on the state where the key is actually routed — a binding shown
where it is inert is a bug. The keys package tests enforce that every
binding carries help text, so any hint is always renderable.
- Clamp width/height to the drawable `area` (`max(0, min(maxW, area.Dx()-frame))`)
  so dialogs stay inside small terminals.

### Shared Context

The `common.Common` struct holds `*app.App` and `*styles.Styles`. Thread it
through all components that need access to app state or styles.

## File Organization

- `model/` — Main UI model and major sub-models (chat, background tasks, header,
  status, session, onboarding, keys, etc.)
- `chat/` — Chat message item types and tool renderers
- `dialog/` — Dialog implementations (models, sessions, commands,
  permissions, API key, OAuth, filepicker, reasoning, quit)
- `list/` — Generic lazy-rendered scrollable list with viewport tracking
- `common/` — Shared `Common` struct, layout helpers, markdown rendering,
  diff rendering, scrollbar
- `completions/` — Autocomplete popup with filterable list
- `styles/` — All style definitions, color tokens, icons
- `diffview/` — Unified and split diff rendering with syntax highlighting
- `anim/` — Animated spinnner
- `logo/` — Logo rendering
- `util/` — Small shared utilities and message types

## Common Gotchas

- Always account for padding/borders in width calculations.
- Use `tea.Batch()` when returning multiple commands.
- Pass `*common.Common` to components that need styles or app access.
- When writing tea.Cmd's prefer creating methods in the model instead of writing inline functions.
- The `list.List` only renders visible items (lazy) and memoizes each
  item's render, keyed by width and the item's version (`renderItemEntry`);
  a `Finished()` item is frozen and never re-rendered. An item that changes
  must bump its version, or the list keeps drawing the old render.
- Rendering is the chat's hot path; a few invariants keep resize/scroll fast
  on large conversations:
  - Syntax highlighting and diff formatting build the chroma style from the
    theme, which is expensive — it is memoized in `common.ChromaStyle`, and
    lexer lookups in `xchroma.MatchLexer`. Don't call
    `chroma.MustNewStyle` / `lexers.Match` directly on a render path.
  - `list.TotalHeight` renders **every** item; it's only for exact scrollbar
    geometry. For "does it overflow?" use the bounded `list.Overflows`. Never
    call `TotalHeight` per frame during a resize — the chat suppresses the
    scrollbar mid-drag and warms the cache incrementally (`list.Prewarm`)
    on settle instead.
- Markdown code blocks are highlighted by harness, not glamour
  (`common/markdown_codeblock.go`): every renderer is built through
  `newMarkdownRenderer`, chroma's registries are written only in `init`
  (they are unlocked maps, so a runtime registration is a data race),
  and a block's margin renders as concealed cells.
- What a selection holds is decided by one rule, `list.copiedText`,
  which both copying and painting follow: concealed cells are left out,
  except the concealed codespan padding (`styles.CodespanPaddingMarkup`),
  which copies as its backtick. Conceal layout that must look like
  whitespace but is not content, and a mouse copy will leave it out.
- Dialog messages are intercepted first in `Update` before other routing.
- Focus state determines key event routing: `uiFocusEditor` sends keys to
  the textarea, `uiFocusMain` sends them to the chat list.

## Styling System

The styling system lives in `internal/ui/styles/` and is organized into
three layers:

- **`quickstyle.go`**: The stable base theme builder. `quickStyle(opts)`
  constructs a `Styles` struct from `quickStyleOpts` — a palette of
  design tokens (primary, secondary, fgBase, bgBase, success, error, etc.).
  `quickStyle` must be fully token-driven: never hardcode specific
  `charmtone.*` colors here (except Chroma syntax highlighting, which is
  pending tokenization). This lets any theme reuse the base without
  inheriting Charmtone-specific colors.
- **`themes.go`**: Defines concrete themes. Each theme function (e.g.
  `CharmtonePantera`) calls `quickStyle` with its palette, then applies
  theme-specific overrides as needed.
- **`styles.go`**: Defines the `Styles` struct and its documentation —
  the shape of what `quickStyle` produces.

**Adding theme-specific overrides**: When a style genuinely needs a
color that doesn't fit the token model (e.g. the bang prompt uses
Salt/Hazy/Larple), keep `quickStyle` on the closest semantic token and
override only the differing colors in the theme function:

```go
func CharmtonePantera() Styles {
	s := quickStyle(quickStyleOpts{ /* palette */ })

	// Override only the colors that differ from the token defaults.
	s.Editor.PromptBangIconFocused = s.Editor.PromptBangIconFocused.
		Foreground(charmtone.Salt).
		Background(charmtone.Hazy)

	return s
}
```

**Adding a new theme**: Add a palette function in `themes.go` that
returns a `quickStyleOpts` (plus an overrides function when the theme
needs colors outside the token model), then register both in the
`builtinThemes` / `builtinThemeOverrides` maps. Users select the theme
via `options.tui.theme`, or the theme picker (ctrl+shift+t) which writes it; a
configured theme wins over the provider-based `ThemeForProvider`
mapping.
