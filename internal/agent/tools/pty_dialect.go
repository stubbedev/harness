package tools

import (
	"slices"

	"github.com/stubbedev/harness/internal/term"
)

// shellDialect is the session protocol for one family of shells: how to
// ask it for an exit code and a working directory, how to fence a
// command so a call only reports its own output, and how to quiet its
// history and install the prompt marker.
//
// There is a dialect rather than a POSIX-only path with an embedded
// interpreter standing in elsewhere, because the point of the tool is to
// hand the model the real shell the user launched from. The model is
// told which shell that is and already knows how to write for it; it is
// only this protocol plumbing that has to be translated.
//
// sentinelCmd, fenceCmd and the two patterns are format strings taking
// the session's random tag, so a literal percent must be doubled.
type shellDialect struct {
	sentinelCmd   string
	sentinelRe    string
	sentinelLoose string
	fenceCmd      string
	fenceRe       string
	historyOffCmd string
	setupCmd      string
	// promptHook is the line that installs the shell's prompt-state
	// hook (see ptyRunner.readPromptState): a function, run by the
	// shell's own before-each-prompt mechanism, writing one
	// ordinal-and-exit-code line to a side-channel file at every
	// prompt. Empty when the dialect carries the hook inside setupCmd
	// (PowerShell folds it into its prompt function) or has no hook to
	// install (cmd.exe); such a session runs without the side channel
	// and the reconciliations that read it.
	promptHook string
	// sourceCmd is the one line that runs a command block held in a
	// file: a format string over the quoted path. Blocks no single line
	// can carry - multiline commands, long ones that would soft-wrap -
	// are written to the session's scratch directory and run from
	// there, which delivers them byte for byte at any size. Empty means
	// the dialect has no answer and the block goes in as keystrokes.
	sourceCmd string
	// scriptPattern is the os.CreateTemp pattern a runner's command
	// file is named from. The extension is part of how the shell
	// chooses to run it, so it belongs to the dialect rather than the
	// delivery.
	scriptPattern string
}

// The exit marker and fence patterns are the same text in every dialect;
// only the command that prints them differs.
const (
	dialectSentinelRe    = `__exit_%s:(-?\d+)@(.*)__`
	dialectSentinelLoose = `__exit_%s:-?\d+@`
	dialectFenceRe       = `__begin_%s:ok__`
)

// The prompt-state hook is one mechanism shared by every dialect that
// has one, spelled once here and carried into both the setup and the
// shells' own hook points. The shell writes, at every prompt, one
// tab-separated line - the prompt's ordinal, the exit code of the
// command that just ended, and the directory it ended in - to the file
// named in HARNESS_PROMPT_STATE. The ordinal is what a wait orders two
// prompts by; the code and directory are what a completion nobody
// watched would otherwise have lost.
//
// The text is plain POSIX, parsed by every shell in the family even
// where parts of it are inert, because the setup reaches some of them
// through files they source whole: a line one shell cannot run must
// not stop it reading the ones after it. POSIX shells have no shared
// before-prompt hook, so the registration uses each shell's own:
// defining a function named precmd is zsh's oldest prompt hook, and
// PROMPT_COMMAND is bash's; the definition the other shell ignores is
// inert.
//
// The hook puts the prompt marker back at every prompt too. A prompt
// framework (starship, powerlevel10k, a theme) rewrites PS1 from its own
// precmd hook each time, and a prompt without the marker sends every
// command to the fallback detection, seconds per command instead of
// milliseconds. zsh runs the precmd function before the
// precmd_functions array the frameworks hook into, so the hook also
// keeps __harness_ps1 last in that array, where it runs after them; the
// array syntax is behind eval so the shells that only parse this line
// (dash, POSIX sh) never see it.
//
// The hook also re-asserts the session guard the sentinel carries (see
// posixDialect): a command whose completion is read from this file has
// no sentinel run after it, and the next command must still not inherit
// aliases or history settings it brought back.
//
// In zsh, __harness_ps1 also takes the terminal back (zshTakeTerminal).
const (
	posixPromptFunc = `__harness_ps1() { PS1=$'\033]133;A\007'; RPS1=; RPROMPT=; ` +
		`[ -n "$ZSH_VERSION" ] && eval '` + zshTakeTerminal + `'; }; ` +
		`__harness_prompt() { __harness_rc=$?; __harness_ps1; [ -n "$HARNESS_PROMPT_STATE" ] || return 0; ` +
		`__harness_seq=$((__harness_seq+1)); ` +
		`printf '%s\t%s\t%s\n' "$__harness_seq" "$__harness_rc" "$PWD" > "$HARNESS_PROMPT_STATE" 2>/dev/null; ` +
		`unalias -a 2>/dev/null; HISTFILE=/dev/null; }`
	posixPromptHook = posixPromptFunc + `; precmd() { __harness_prompt; ` +
		`[ -n "$ZSH_VERSION" ] && eval 'precmd_functions=(${precmd_functions:#__harness_ps1} __harness_ps1)'; }; ` +
		`PROMPT_COMMAND=__harness_prompt`

	// zshTakeTerminal makes zsh the terminal's foreground process group
	// again before it reads the next line. A precmd hook that starts a
	// subshell which backgrounds a child - atuin's `(atuin history end
	// ... &)` - hands the terminal to the subshell's group, and the
	// child keeps that group alive after the subshell exits, so zsh
	// never takes the terminal back. zle reclaims it before every read;
	// with zle off (see zshNoEditor) zsh reads from the background,
	// gets EIO, and exits as if at end of input. The shell's own group
	// and the terminal's foreground group are read from /proc/$$/stat
	// without a fork; when they differ, or /proc cannot answer, a
	// foreground subshell runs, and zsh reattaches the terminal to
	// itself when that job finishes. It runs inside eval, behind the
	// zsh check, so no other shell parses it.
	zshTakeTerminal = `local __harness_stat; { __harness_stat=$(</proc/$$/stat) } 2>/dev/null; ` +
		`local -a __harness_fields; __harness_fields=(${=${__harness_stat##*\)}}); ` +
		`[[ -n ${__harness_fields[3]} && ${__harness_fields[3]} == ${__harness_fields[6]} ]] || ( : )`
)

// posixDialect drives bash, zsh and the rest of the Bourne family.
//
// The sentinel's %%d/%%s keep the echoed command line from matching the
// parse pattern. The sentinel and the fence both re-assert the session
// guard: a command that re-sources the user's rc files (source
// ~/.zshrc, direnv, a nested shell) can bring aliases and history
// settings back, and the next command must not inherit them. The
// sentinel runs after every command and the fence only before a command
// that finds the session in an unknown state (see runCommand), so the
// sentinel is what carries the guard from one command to the next; its
// printf goes first, while $? is still the command's.
//
// Each switch in setupCmd is stderr-guarded so one line works across
// zsh (setopt/unalias -a), bash (shopt) and plain POSIX shells, where
// the unknown builtins just error on stderr while the rest of the line
// runs. One switch earns its absence: zsh treats an unknown option to
// its own `set` builtin as a parse error and refuses the WHOLE line, so
// no `set +o history` may appear here -- it would silently keep the
// prompt marker from ever installing.
var posixDialect = shellDialect{
	sentinelCmd:   `printf '__exit_%s:%%d@%%s__' "$?" "$PWD"; unalias -a 2>/dev/null; HISTFILE=/dev/null`,
	sentinelRe:    dialectSentinelRe,
	sentinelLoose: dialectSentinelLoose,
	fenceCmd:      `unalias -a 2>/dev/null; HISTFILE=/dev/null; printf '__begin_%s:%%s__' "ok"`,
	fenceRe:       dialectFenceRe,
	historyOffCmd: `HISTFILE=/dev/null`,
	setupCmd: `unalias -a 2>/dev/null; setopt no_aliases 2>/dev/null; shopt -u expand_aliases 2>/dev/null; ` +
		`HISTFILE=/dev/null; SAVEHIST=0; shopt -u histappend 2>/dev/null; ` +
		`unsetopt share_history inc_append_history inc_append_history_time append_history 2>/dev/null; ` +
		`PROMPT_COMMAND=""; RPS1=""; RPROMPT=""; PS2=""; PS1="$(printf '\033]133;A\007')"`,
	promptHook:    posixPromptHook,
	sourceCmd:     `. '%s'`,
	scriptPattern: "cmd-*.sh",
}

// powershellDialect drives Windows PowerShell and PowerShell Core.
//
// Exit codes need both of PowerShell's answers: $LASTEXITCODE is the
// code of the last native program and is null until one has run, while
// $? is a boolean covering cmdlets too. $? has to be captured first,
// because the assignment that reads $LASTEXITCODE sets it to true.
// The sentinel and the fence clear $LASTEXITCODE so a code left over
// from an earlier native command is never reported as this one's.
//
// Aliases are deliberately left alone, unlike POSIX. In PowerShell ls,
// cat and rm are shipped aliases for real cmdlets, so stripping them
// would make the shell less like the one the model expects, not more.
var powershellDialect = shellDialect{
	sentinelCmd: `$__ok = $?; $__hc = $LASTEXITCODE; ` +
		`if ($null -eq $__hc) { $__hc = $(if ($__ok) { 0 } else { 1 }) }; ` +
		`[Console]::Write("__exit_%s:$__hc@$($PWD.Path)__"); $global:LASTEXITCODE = $null`,
	sentinelRe:    dialectSentinelRe,
	sentinelLoose: dialectSentinelLoose,
	fenceCmd:      `$global:LASTEXITCODE = $null; [Console]::Write("__begin_%s:ok__")`,
	fenceRe:       dialectFenceRe,
	historyOffCmd: `if (Get-Command Set-PSReadLineOption -ErrorAction SilentlyContinue) { Set-PSReadLineOption -HistorySaveStyle SaveNothing }`,
	// The prompt function is PowerShell's before-each-prompt hook, so
	// the prompt-state write lives inside it: $? captured first (an
	// assignment that reads $LASTEXITCODE resets it), the marker
	// emitted only after the state file is written, so a marker seen on
	// the wire always has its ordinal already on disk.
	setupCmd: `function global:prompt { $__ok = $?; if ($env:HARNESS_PROMPT_STATE) { try { ` +
		`$__hc = $LASTEXITCODE; if ($null -eq $__hc) { $__hc = $(if ($__ok) { 0 } else { 1 }) }; ` +
		`$__n = 1; if ($null -ne $global:__harness_seq) { $__n = $global:__harness_seq + 1 }; $global:__harness_seq = $__n; ` +
		`[IO.File]::WriteAllText($env:HARNESS_PROMPT_STATE, (@($__n, $__hc, "$($PWD.Path)") -join [char]9)) } catch { } }; ` +
		`"$([char]27)]133;A$([char]7)" }`,
	sourceCmd:     `. '%s'`,
	scriptPattern: "cmd-*.ps1",
}

// cmdDialect drives cmd.exe. It is the thinnest of the three: cmd keeps
// no history file to sandbox and has no aliases to strip, and its PROMPT
// builtin spells an escape as $E, so the marker ends with ST rather than
// the BEL the other dialects use -- ptyPromptMarker accepts both.
var cmdDialect = shellDialect{
	sentinelCmd:   `echo __exit_%s:%%ERRORLEVEL%%@%%CD%%__`,
	sentinelRe:    dialectSentinelRe,
	sentinelLoose: dialectSentinelLoose,
	fenceCmd:      `echo __begin_%s:ok__`,
	fenceRe:       dialectFenceRe,
	historyOffCmd: "",
	setupCmd:      `prompt $E]133;A$E\`,
	sourceCmd:     `call "%s"`,
	scriptPattern: "cmd-*.bat",
}

// setupLines is the dialect's startup script as the lines to deliver:
// the setup command, then the prompt-state hook where the dialect has
// one, so every delivery - rc file or typed - carries both without the
// call sites spelling that pairing out.
func (d shellDialect) setupLines() []string {
	return slices.DeleteFunc([]string{d.setupCmd, d.promptHook}, func(s string) bool { return s == "" })
}

// dialectFor returns the protocol for the shell at path, defaulting to
// POSIX for a shell this package does not recognise: its sentinel is
// plain `printf` and works in more shells than any other guess would.
func dialectFor(path string) shellDialect {
	switch term.KindOf(path) {
	case term.KindPowerShell:
		return powershellDialect
	case term.KindCmd:
		return cmdDialect
	default:
		return posixDialect
	}
}
