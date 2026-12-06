package chat

import (
	"encoding/json"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/agent/tools"
	"github.com/stubbedev/harness/internal/message"
)

// shellCallResult builds the result of a finished shell call with the
// given exit code and output. The agent builds the result content as its
// notes, then the output; the test mirrors that so the renderer is
// exercised against the shape it really receives.
func shellCallResult(t *testing.T, exitCode int, note, output string) *message.ToolResult {
	t.Helper()

	meta, err := json.Marshal(tools.ShellResponseMetadata{
		Output:   output,
		ExitCode: &exitCode,
		Outcome:  tools.ShellOutcomeExited,
	})
	require.NoError(t, err)

	content := output
	if note != "" {
		content = note + "\n" + output
	}
	return &message.ToolResult{ToolCallID: "t1", Name: "shell", Content: content, Metadata: string(meta)}
}

func renderShellCall(t *testing.T, result *message.ToolResult, expanded bool) string {
	t.Helper()

	sty := groupStyles()
	item := NewToolMessageItem(sty, "msg", message.ToolCall{
		ID: "t1", Name: "shell", Input: `{"command":"go build ./..."}`, Finished: true,
	}, result, false)
	if expanded {
		item.SetExpansionLevel(2)
	}
	return ansi.Strip(item.Render(100))
}

func TestShellHeaderReportsNonZeroExit(t *testing.T) {
	t.Parallel()

	rendered := renderShellCall(t, shellCallResult(t, 1, "[exit 1]", "boom"), false)
	require.Contains(t, rendered, "exit 1")
}

func TestShellHeaderOmitsZeroExit(t *testing.T) {
	t.Parallel()

	rendered := renderShellCall(t, shellCallResult(t, 0, "", "ok"), false)
	require.NotContains(t, rendered, "exit 0")
}

// TestShellBodyKeepsAgentNotes pins that the agent's notes about a call
// survive into the transcript: they are built into the result content
// ahead of the command's output, and the renderer used to drop them
// whenever the output was non-empty.
func TestShellBodyKeepsAgentNotes(t *testing.T) {
	t.Parallel()

	rendered := renderShellCall(t, shellCallResult(t, 1, "[exit 1]\nnote for the model", "boom"), true)
	require.Contains(t, rendered, "note for the model")
	require.Contains(t, rendered, "boom")
}

// TestShellBodyDropsDirectoryTag pins that the working-directory tag the
// agent appends for the model is not printed as if it were output.
func TestShellBodyDropsDirectoryTag(t *testing.T) {
	t.Parallel()

	result := shellCallResult(t, 0, "", "ok")
	result.Content += "\n\n<cwd>/tmp/project</cwd>"
	rendered := renderShellCall(t, result, true)
	require.Contains(t, rendered, "ok")
	require.NotContains(t, rendered, "<cwd>")
}
