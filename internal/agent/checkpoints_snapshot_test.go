package agent

import (
	"context"
	"os/exec"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/stubbedev/harness/internal/checkpoints"
	"github.com/stubbedev/harness/internal/db"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/session"
)

// TestCreateUserMessage_SnapshotRunsOffTheSubmissionPath pins the fix:
// createUserMessage returns while the checkpoint snapshot is still
// walking the tree, and the checkpoint still lands, bound to the message
// the prompt created, once git finishes.
func TestCreateUserMessage_SnapshotRunsOffTheSubmissionPath(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}

	workingDir := t.TempDir()
	dataDir := t.TempDir()
	conn, err := db.Connect(t.Context(), tempDBDir(t))
	require.NoError(t, err)
	t.Cleanup(func() { conn.Close() })

	q := db.New(conn)
	sessions := session.NewService(q, conn)
	messages := message.NewService(q)

	// Hold the staging command until the test releases it, so the
	// submission returning proves it did not wait for git.
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	cps := checkpoints.NewService(q, workingDir, dataDir, messages, sessions,
		checkpoints.WithGitRunner(func(ctx context.Context, dir string, env []string, args ...string) ([]byte, error) {
			if slices.Contains(args, "add") {
				once.Do(func() { close(started) })
				select {
				case <-release:
				case <-ctx.Done():
					return nil, ctx.Err()
				}
				return nil, nil
			}
			switch {
			case slices.Contains(args, "write-tree"):
				return []byte("1111111111111111111111111111111111111111\n"), nil
			case slices.Contains(args, "commit-tree"):
				return []byte("2222222222222222222222222222222222222222\n"), nil
			default:
				return nil, nil
			}
		}))

	sa := NewSessionAgent(SessionAgentOptions{
		Sessions:    sessions,
		Messages:    messages,
		Checkpoints: cps,
	}).(*sessionAgent)
	t.Cleanup(sa.CancelAll)

	sess, err := sessions.Create(t.Context(), "test")
	require.NoError(t, err)

	msg, err := sa.createUserMessage(t.Context(), SessionAgentCall{
		SessionID: sess.ID,
		Prompt:    "hello",
	})
	require.NoError(t, err, "the submission must return without waiting on git")

	// It is back, and git is still held at staging.
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("snapshot never reached git")
	}
	_, err = cps.Get(t.Context(), msg.ID)
	require.Error(t, err, "no checkpoint exists until the snapshot lands")

	close(release)
	require.NoError(t, sa.checkpoints.WaitSnapshot(sess.ID))

	cp, err := cps.Get(t.Context(), msg.ID)
	require.NoError(t, err)
	require.Equal(t, msg.ID, cp.MessageID, "the checkpoint belongs to the prompt's message")
}
