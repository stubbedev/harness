package cmd

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/charmtone"
	"github.com/spf13/cobra"
	"github.com/stubbedev/harness/internal/claudesession"
)

const (
	peerSendTimeout = 15 * time.Second
	peerCWDWidth    = 60
)

var (
	peersListJSON bool
	peersSendFrom string
	peersSendSelf bool
	peersSendJSON bool
)

var peersCmd = &cobra.Command{
	Use:     "peers",
	Aliases: []string{"peer"},
	Short:   "List and message the other agent sessions on this machine",
	Long: `List the agent sessions running on this machine, harness instances and
Claude Code sessions alike, and deliver peer messages to them over their
inbox sockets.

A message arrives in the target session as text from another agent, not
as a prompt from you: it cannot approve anything on that session's
behalf, and commands inside it do not run. Use --self from a Claude Code
hook or Bash command to answer the session that ran you.`,
	Example: `
# List the Claude Code sessions running on this machine
harness peers list

# Tell a session that a migration it depends on landed
harness peers send api-worker "The schema migration finished; rebasing on main is safe now"

# Reply to the session whose process exported the inbox socket
harness peers send --self "Done: the failing test now passes"`,
}

var peersListCmd = &cobra.Command{
	Use:     "list",
	Aliases: []string{"ls"},
	Short:   "List the agent sessions on this machine",
	Long:    "List the live agent sessions on this machine, harness instances and Claude Code sessions alike. Use --json for machine-readable output.",
	Args:    cobra.NoArgs,
	RunE:    runPeersList,
}

var peersSendCmd = &cobra.Command{
	Use:   "send <session> <message>",
	Short: "Send a message to an agent session",
	Long: `Send a message to an agent session on this machine.

The session is named by its session name, its PID, its inbox socket path,
or a unique substring of either its name or its working directory. With no
message argument the text is read from stdin. Use --self to send to the
session whose inbox socket the environment carries.`,
	Args: cobra.MinimumNArgs(1),
	RunE: runPeersSend,
}

func init() {
	peersListCmd.Flags().BoolVar(&peersListJSON, "json", false, "Output machine-readable JSON")

	peersSendCmd.Flags().StringVar(&peersSendFrom, "from", "", "Name the receiving session sees as the sender (default: this process's own peer address)")
	peersSendCmd.Flags().BoolVar(&peersSendSelf, "self", false, "Send to the session whose inbox socket is in the environment")
	peersSendCmd.Flags().BoolVar(&peersSendJSON, "json", false, "Output machine-readable JSON")

	peersCmd.AddCommand(peersListCmd, peersSendCmd)
}

func runPeersList(cmd *cobra.Command, _ []string) error {
	sessions, err := claudesession.Discover()
	if err != nil {
		return err
	}

	if peersListJSON {
		if sessions == nil {
			sessions = []claudesession.Session{}
		}
		return newJSONEncoder(cmd.OutOrStdout()).Encode(sessions)
	}

	if len(sessions) == 0 {
		cmd.Println("No live agent sessions found on this machine.")
		return nil
	}

	out := cmd.OutOrStdout()
	nameStyle := lipgloss.NewStyle().Foreground(charmtone.Malibu)
	statusStyle := lipgloss.NewStyle().Foreground(charmtone.Damson)
	kindStyle := lipgloss.NewStyle().Foreground(charmtone.Salt)
	cwdStyle := lipgloss.NewStyle().Foreground(charmtone.Squid)

	for _, s := range sessions {
		name := s.Name
		if name == "" {
			name = fmt.Sprintf("pid-%d", s.PID)
		}
		status := s.Status
		if status == "" {
			status = "unknown"
		}
		if _, err := fmt.Fprintf(out, "%s %s %s %s\n",
			nameStyle.Render(name),
			statusStyle.Render(ansi.Truncate(status, 10, "…")),
			kindStyle.Render(peerKindLabel(s)),
			cwdStyle.Render(ansi.Truncate(s.CWD, peerCWDWidth, "…")),
		); err != nil {
			return err
		}
	}
	return nil
}

// peerKindLabel says which implementation a record belongs to, so one
// listing reads as one table: harness instances and the other agents that
// publish a record on the same transport.
func peerKindLabel(s claudesession.Session) string {
	if s.IsHarness() {
		return "harness"
	}
	return "agent"
}

func runPeersSend(cmd *cobra.Command, args []string) error {
	text, err := peerMessageText(cmd, args[1:])
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(cmd.Context(), peerSendTimeout)
	defer cancel()

	msg := claudesession.Message{From: senderAddress(), Text: text, Token: claudesession.SelfToken()}
	target := args[0]

	if peersSendSelf {
		socket := os.Getenv(claudesession.SelfSocketEnv)
		if socket == "" {
			return fmt.Errorf("--self needs %s in the environment, which only a Claude Code session sets", claudesession.SelfSocketEnv)
		}
		if err := claudesession.Send(ctx, socket, msg); err != nil {
			return err
		}
		return peerSendResult(cmd, "self", socket)
	}

	sessions, err := claudesession.Discover()
	if err != nil {
		return err
	}
	session, err := claudesession.Match(sessions, target)
	if err != nil {
		return err
	}
	msg.SessionID = session.SessionID

	if err := claudesession.Send(ctx, session.Socket, msg); err != nil {
		return err
	}
	return peerSendResult(cmd, session.Name, session.CWD)
}

// senderAddress is how the receiving session sees this sender: the name
// --from gives, and this process's own peer address otherwise, so the
// recipient answers in one call. A process that publishes no record falls
// back to the name a peer lists it under by default.
func senderAddress() string {
	return cmp.Or(peersSendFrom, claudesession.SelfAddress(), "harness")
}

func peerMessageText(cmd *cobra.Command, parts []string) (string, error) {
	if text := strings.TrimSpace(strings.Join(parts, " ")); text != "" {
		return text, nil
	}
	if stdinIsTTY() {
		return "", errors.New("no message given")
	}
	raw, err := io.ReadAll(cmd.InOrStdin())
	if err != nil {
		return "", fmt.Errorf("failed to read the message from stdin: %w", err)
	}
	text := strings.TrimSpace(string(raw))
	if text == "" {
		return "", errors.New("no message given")
	}
	return text, nil
}

func peerSendResult(cmd *cobra.Command, name, where string) error {
	if peersSendJSON {
		return newJSONEncoder(cmd.OutOrStdout()).Encode(map[string]any{
			"delivered": true,
			"session":   name,
			"target":    where,
		})
	}
	cmd.Printf("Delivered to %s (%s)\n", name, where)
	return nil
}
