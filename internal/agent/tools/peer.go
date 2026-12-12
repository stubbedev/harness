package tools

import (
	"cmp"
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/stubbedev/harness/internal/claudesession"
	"github.com/stubbedev/harness/internal/toolname"

	"charm.land/fantasy"
)

//go:embed peer.md
var peerDescription string

// PeerToolName is the wire name of the tool that lists the agent sessions
// on this machine and messages them.
const PeerToolName = toolname.Peer

// peerActions are the tool's actions, spelled once so the schema, the
// dispatch and the description cannot disagree.
const (
	peerActionList = "list"
	peerActionSend = "send"
)

// PeerParams is the tool's input.
type PeerParams struct {
	Action  string `json:"action" description:"What to do: list the agent sessions on this machine, or send one of them a message."`
	Address string `json:"address,omitempty" description:"The session to message, for action send: its name, pid, inbox socket path, or a unique substring of its name or working directory."`
	Message string `json:"message,omitempty" description:"The message body, for action send."`
}

// NewPeerTool builds the tool an agent reaches the other agent sessions on
// the machine with: harness instances and anything else that publishes a
// peer record, which is one listing on one transport.
func NewPeerTool() fantasy.AgentTool {
	return fantasy.NewParallelAgentTool(
		PeerToolName,
		peerDescription,
		func(ctx context.Context, params PeerParams, _ fantasy.ToolCall) (fantasy.ToolResponse, error) {
			switch strings.ToLower(strings.TrimSpace(params.Action)) {
			case peerActionList:
				return listPeers()
			case peerActionSend:
				return sendToPeer(ctx, params)
			case "":
				return fantasy.NewTextErrorResponse("an action is required: list or send"), nil
			default:
				return fantasy.NewTextErrorResponse(fmt.Sprintf("unknown action %q: use list or send", params.Action)), nil
			}
		},
	)
}

func listPeers() (fantasy.ToolResponse, error) {
	sessions, err := claudesession.Discover()
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	if len(sessions) == 0 {
		return fantasy.NewTextResponse("No other agent sessions are live on this machine."), nil
	}
	var b strings.Builder
	b.WriteString("Agent sessions live on this machine:\n")
	for _, s := range sessions {
		b.WriteString("- ")
		b.WriteString(peerLabel(s))
		b.WriteString(" (")
		b.WriteString(peerKind(s))
		b.WriteString(")")
		if s.Status != "" {
			b.WriteString(", ")
			b.WriteString(s.Status)
		}
		if s.CWD != "" {
			b.WriteString(" in ")
			b.WriteString(s.CWD)
		}
		b.WriteString("\n")
	}
	b.WriteString("Address one by name, pid or a unique part of its name or directory.")
	return fantasy.NewTextResponse(b.String()), nil
}

// peerLabel is how a session is named in the listing, falling back to the
// one identifier every record carries.
func peerLabel(s claudesession.Session) string {
	return cmp.Or(s.Name, fmt.Sprintf("pid %d", s.PID))
}

// peerKind says what a record belongs to: this package publishes harness
// instances, and anything else in the listing is another agent.
func peerKind(s claudesession.Session) string {
	switch {
	case s.IsHarness():
		return "harness"
	case s.Version == "":
		return "another agent"
	default:
		return "another agent " + s.Version
	}
}

func sendToPeer(ctx context.Context, params PeerParams) (fantasy.ToolResponse, error) {
	text := strings.TrimSpace(params.Message)
	if text == "" {
		return fantasy.NewTextErrorResponse("a message is required to send"), nil
	}
	sessions, err := claudesession.Discover()
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	session, err := claudesession.Match(sessions, params.Address)
	if err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	// The sender names itself with its own inbox address when it has one,
	// so the addressee answers in one call.
	if err := claudesession.Send(ctx, session.Socket, claudesession.Message{
		From:      cmp.Or(claudesession.SelfAddress(), "harness"),
		Text:      text,
		SessionID: session.SessionID,
		Token:     claudesession.SelfToken(),
	}); err != nil {
		return fantasy.NewTextErrorResponse(err.Error()), nil
	}
	return fantasy.NewTextResponse(fmt.Sprintf("Delivered to %s in %s.", peerLabel(session), session.CWD)), nil
}
