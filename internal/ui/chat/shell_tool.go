package chat

import (
	"encoding/json"
	"strings"

	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/ui/common"
	"github.com/stubbedev/harness/internal/ui/styles"
)

// -----------------------------------------------------------------------------
// Shell Tool
// -----------------------------------------------------------------------------

// shellStreamOutput reads the live tail of a running shell call; it is a
// variable so a test can drive the renderer without a terminal session.
var shellStreamOutput = tools.ShellStreamOutput

// ShellToolRenderContext renders shell tool messages.
type ShellToolRenderContext struct {
	// live is the tail of a running command's output, rebuilt from the
	// tool's bounded stream snapshot whenever its version moves. It
	// exists only while the call is pending; the settled result is
	// rendered from the result, never from here.
	live        *ShellItem
	liveID      string
	liveVersion uint64
	liveSet     bool
}

// RenderTool implements the [ToolRenderer] interface.
func (b *ShellToolRenderContext) RenderTool(sty *styles.Styles, width int, opts *ToolRenderOpts) string {
	if opts.IsPending() {
		var pending tools.ShellParams
		_ = json.Unmarshal([]byte(opts.ToolCall.Input), &pending)
		// The command shows as the model types it.
		cmd, _ := partialStringField(opts.ToolCall.Input, "command")
		if pending.Command != "" {
			cmd = pending.Command
		}
		if pending.RunInBackground || partialBoolField(opts.ToolCall.Input, "run_in_background") {
			// The job id only exists once the call returns; until then
			// the header still names the call as a job, not a session.
			return backgroundShellView(sty, width, opts, cmd, "")
		}
		if strings.TrimSpace(cmd) != "" {
			header := pendingToolView(sty, opts, opts.Name, common.StripShellDisplayPrefix(cmd), width)
			if body := b.liveOutput(sty, opts, cmd, width); body != "" {
				return joinToolParts(header, body)
			}
			return header
		}
		return pendingToolView(sty, opts, opts.Name, "", width)
	}

	var params tools.ShellParams
	if err := json.Unmarshal([]byte(opts.ToolCall.Input), &params); err != nil {
		params.Command = "failed to parse command"
	}

	var meta tools.ShellResponseMetadata
	if opts.HasResult() {
		_ = json.Unmarshal([]byte(opts.Result.Metadata), &meta)
	}

	if params.RunInBackground || meta.Background {
		return backgroundShellView(sty, width, opts, params.Command, meta.JobID)
	}

	// Whatever was typed at the session, or a poll.
	cmd := params.Command
	if cmd == "" {
		cmd = "(poll session)"
	}
	cmd = shellCommandDisplay(sty, cmd)
	// The header reports the call's outcome: a non-zero exit and how long
	// it ran. Both come from the same badge formatter as every other tool.
	header := toolHeaderWith(sty, opts.Name, width, opts, ToolOutcome{
		ExitCode: meta.ExitCode,
		Duration: opts.Elapsed,
	}, cmd)
	if opts.Compact {
		return header
	}

	if earlyState, ok := toolEarlyStateContent(sty, opts, width); ok {
		return joinToolParts(header, earlyState)
	}

	if !opts.HasResult() {
		return header
	}

	output := shellDisplayOutput(opts.Result.Content, meta.Output)
	if output == "" {
		return header
	}

	body := toolOutputTerminalContent(sty, output, width, opts.ExpandedContent)
	return joinToolParts(header, body)
}

// shellDisplayOutput returns what a shell call shows: the agent's notes
// about the call (a dead shell, the out-of-memory note, a non-zero exit)
// followed by the command's own output. The agent builds both into the
// result content, so the notes are recovered from the part that precedes
// the output, and the trailing working-directory tag is left out: the
// header already says where the call ran.
func shellDisplayOutput(content, output string) string {
	body, _, _ := strings.Cut(content, "\n\n<cwd>")
	if output == "" || output == tools.ShellNoOutput {
		return body
	}
	notes, ok := strings.CutSuffix(body, output)
	if !ok {
		return output
	}
	return notes + output
}

// backgroundShellView renders a call that started a background job
// instead of typing into a terminal session. The header names the job
// and carries the command, so the call never reads as a session
// command; the start acknowledgement is already summarised by the
// header, so it only shows once the call is expanded.
func backgroundShellView(sty *styles.Styles, width int, opts *ToolRenderOpts, cmd, jobID string) string {
	label := "Job"
	if jobID != "" {
		label += " " + jobID
	}
	toolParams := []string{shellCommandDisplay(sty, cmd)}
	if badge := ToolDurationBadge(opts.Elapsed); badge != "" {
		toolParams = append(toolParams, "", badge)
	}
	header := strings.TrimSuffix(toolHeader(sty, label, width, opts, toolParams...), " ")
	if opts.Compact {
		return header
	}
	if earlyState, ok := toolEarlyStateContent(sty, opts, width); ok {
		return joinToolParts(header, earlyState)
	}
	if !opts.HasResult() || !opts.ExpandedContent || opts.Result.Content == "" {
		return header
	}
	return joinToolParts(header, toolOutputTerminalContent(sty, opts.Result.Content, width, opts.ExpandedContent))
}

// liveOutput renders the tail of a running command's output, or "" when
// the call has no live stream (the row then renders exactly as it did
// before streaming existed). A snapshot that only extends the previous one
// is folded in through the append path, so a live update processes its new
// bytes rather than the whole retained window; any other change rebuilds
// from the snapshot, so a dropped or restarted stream cannot duplicate
// lines and the settled result remains the single source of truth.
func (b *ShellToolRenderContext) liveOutput(sty *styles.Styles, opts *ToolRenderOpts, cmd string, width int) string {
	if opts.Compact {
		return ""
	}
	output, version, ok := shellStreamOutput(opts.ToolCall.ID)
	if !ok || output == "" {
		return ""
	}
	if b.live == nil || b.liveID != opts.ToolCall.ID {
		b.live = NewPendingShellItem(sty, opts.Display, cmd)
		b.liveID = opts.ToolCall.ID
		b.liveSet = false
	}
	if !b.liveSet || b.liveVersion != version {
		b.live.setOutputSnapshot(output)
		b.liveVersion = version
		b.liveSet = true
	}
	return b.live.OutputBody(width)
}

// shellCommandDisplay renders a command for a header: the display
// prefix peeled and the remainder highlighted as bash.
func shellCommandDisplay(sty *styles.Styles, cmd string) string {
	cmd = common.StripShellDisplayPrefix(cmd)
	if highlighted, err := common.SyntaxHighlightLexerName(sty, cmd, "bash", nil); err == nil {
		return highlighted
	}
	return cmd
}

// joinToolParts joins header and body directly: the body's own padding
// provides the visual indent, with no blank separator line.
func joinToolParts(header, body string) string {
	if body == "" {
		return header
	}
	return header + "\n" + body
}
