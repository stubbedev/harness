package claudesession

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
)

const (
	userFrameType = "user"
	authFrameType = "auth"

	// maxLineBytes bounds one frame. A Claude Code inbox drops the whole
	// connection when a line grows past its own limit of one mebibyte, so
	// a peer refuses the message itself before writing anything.
	maxLineBytes = 1 << 20

	// deliverTimeout bounds one delivery when the caller's context
	// carries no deadline.
	deliverTimeout = 10 * time.Second
)

// Message is one peer message addressed at a Claude Code session.
type Message struct {
	From      string
	Text      string
	SessionID string

	// Token authenticates the sender to the inbox, which a Claude Code
	// session hands its hooks and Bash commands as [SelfTokenEnv]. Empty
	// sends no auth line.
	Token string
}

type frame struct {
	Type      string       `json:"type"`
	From      string       `json:"from,omitempty"`
	SessionID string       `json:"session_id,omitempty"`
	MsgID     string       `json:"msg_id,omitempty"`
	Message   frameContent `json:"message"`
}

type frameContent struct {
	Content string `json:"content"`
}

type authFrame struct {
	Type  string `json:"type"`
	Token string `json:"token"`
}

// Send delivers msg to the inbox socket at socket.
//
// The connection opens only once every byte of the message is ready,
// because a Claude Code inbox closes a connection that has not sent a
// complete line within 30 seconds. When msg carries a peer token, the
// auth line goes first.
func Send(ctx context.Context, socket string, msg Message) error {
	if strings.TrimSpace(msg.Text) == "" {
		return errors.New("refusing to send an empty message")
	}

	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, deliverTimeout)
		defer cancel()
	}

	payload, err := encode(frame{
		Type:      userFrameType,
		From:      normalizeSender(msg.From),
		SessionID: msg.SessionID,
		MsgID:     uuid.NewString(),
		Message:   frameContent{Content: msg.Text},
	})
	if err != nil {
		return err
	}
	if msg.Token != "" {
		auth, err := encode(authFrame{Type: authFrameType, Token: msg.Token})
		if err != nil {
			return err
		}
		payload = append(auth, payload...)
	}

	conn, err := dial(ctx, socket)
	if err != nil {
		return fmt.Errorf("failed to connect to the peer inbox %s: %w", socket, err)
	}
	defer conn.Close()

	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if _, err := conn.Write(payload); err != nil {
		return fmt.Errorf("failed to write to Claude Code inbox %s: %w", socket, err)
	}
	if closer, ok := conn.(interface{ CloseWrite() error }); ok {
		_ = closer.CloseWrite()
	}
	return nil
}

func encode(f any) ([]byte, error) {
	line, err := json.Marshal(f)
	if err != nil {
		return nil, fmt.Errorf("failed to encode frame: %w", err)
	}
	if len(line) > maxLineBytes {
		return nil, fmt.Errorf("message is %d bytes, over the %d byte limit a Claude Code inbox accepts", len(line), maxLineBytes)
	}
	return append(line, '\n'), nil
}
