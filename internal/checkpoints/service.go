// Package checkpoints implements per-turn workspace snapshots on top
// of a shadow git repository, so a session can be rewound to an
// earlier turn: the conversation, the files on disk, or both.
//
// The shadow repository is a private GIT_DIR stored inside the
// workspace data directory, pointed at the user's working tree. It
// never touches the user's own git history, index, or refs, and it
// honors the project's .gitignore files, so ignored files (build
// output, node_modules) are neither snapshotted nor removed by a
// restore. Files untracked at snapshot time but not ignored are
// captured, because a restore that skips them would not be a restore.
package checkpoints

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/stubbedev/harness/internal/db"
	"github.com/stubbedev/harness/internal/message"
	"github.com/stubbedev/harness/internal/session"
)

// Mode selects what a rewind restores.
type Mode string

const (
	// ModeConversation rewinds the transcript: the selected user
	// message and everything after it is deleted, so the session
	// continues as if the turn had never been sent.
	ModeConversation Mode = "conversation"
	// ModeFiles rewinds the working tree to the snapshot taken when
	// the selected prompt was submitted.
	ModeFiles Mode = "files"
	// ModeBoth rewinds the transcript and the working tree.
	ModeBoth Mode = "both"
)

// ParseMode converts a wire string into a Mode. An empty string selects
// ModeBoth.
func ParseMode(s string) (Mode, error) {
	switch Mode(s) {
	case "":
		return ModeBoth, nil
	case ModeConversation, ModeFiles, ModeBoth:
		return Mode(s), nil
	default:
		return "", fmt.Errorf("invalid rewind mode %q", s)
	}
}

func (m *Mode) UnmarshalText(text []byte) error {
	parsed, err := ParseMode(string(text))
	if err != nil {
		return err
	}
	*m = parsed
	return nil
}

// Checkpoint maps a user message to the git commit that snapshots the
// working tree at the moment the prompt was submitted.
type Checkpoint struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	MessageID string `json:"message_id"`
	CommitSHA string `json:"commit_sha"`
	CreatedAt int64  `json:"created_at"`
}

// SnapshotTimeout bounds how long a concurrent snapshot may run. A cold
// snapshot of a large tree takes a fraction of a second; the bound exists
// only so a wedged git can never hold a turn open forever.
const SnapshotTimeout = 2 * time.Minute

// SnapshotJob is a snapshot running off the prompt path. Wait blocks
// until it finishes and reports its error; a snapshot that failed is
// reported there rather than dropped.
type SnapshotJob struct {
	done chan struct{}
	err  error
}

// Wait blocks until the snapshot finishes and returns its error. A nil
// job waits on nothing and reports no error.
func (j *SnapshotJob) Wait() error {
	if j == nil {
		return nil
	}
	<-j.done
	return j.err
}

// Option configures a Service.
type Option func(*Service)

// WithGitRunner replaces the git command runner. It exists for tests
// that need to observe or delay a snapshot; production never sets it.
func WithGitRunner(run GitRunner) Option {
	return func(s *Service) { s.runGit = run }
}

// Service snapshots and restores the working tree, records the
// snapshot refs in the database, and rewinds sessions. A nil Service
// (or one constructed where git is unavailable) disables checkpoints:
// Snapshot becomes a no-op and List stays empty.
type Service struct {
	q          db.Querier
	workingDir string
	dataDir    string
	messages   message.Service
	sessions   session.Service
	enabled    bool
	runGit     GitRunner

	// mu guards pending, the newest snapshot in flight per session. A
	// snapshot chains onto the one before it, so two snapshots of the
	// same shadow repository never run git at once, and waiting on the
	// newest transitively waits on every older one.
	mu      sync.Mutex
	pending map[string]*SnapshotJob
}

// NewService builds a checkpoints service. The messages and sessions
// services are used to truncate the transcript on rewind. When git
// is not executable the service disables itself: snapshots become
// no-ops and rewinds stay available in conversation-only form.
func NewService(q db.Querier, workingDir, dataDir string, messages message.Service, sessions session.Service, opts ...Option) *Service {
	s := &Service{
		q:          q,
		workingDir: workingDir,
		dataDir:    dataDir,
		messages:   messages,
		sessions:   sessions,
		enabled:    true,
		runGit:     runGitCommand,
		pending:    make(map[string]*SnapshotJob),
	}
	for _, opt := range opts {
		opt(s)
	}
	if _, err := exec.LookPath("git"); err != nil {
		slog.Info("Git not found; file checkpoints are disabled")
		s.enabled = false
	}
	return s
}

// Enabled reports whether snapshots can be taken.
func (s *Service) Enabled() bool {
	return s != nil && s.enabled
}

// BeginSnapshot starts a snapshot of the working tree for sessionID
// under messageID and returns at once, so the prompt path never waits on
// git. The returned job belongs to the turn that created it: wait on it
// (WaitSnapshot) before the turn ends, which is before the session can be
// rewound, so the rewind point exists by the time anyone can use it and
// the snapshot never outlives its turn or writes after the session moved
// on. A failed snapshot surfaces through Wait, not by being dropped.
//
// The snapshot runs on a context detached from ctx with SnapshotTimeout,
// so canceling the turn still records the state the prompt was submitted
// into. Snapshots for the same session run one at a time, in submission
// order, chained through the newest pending job.
func (s *Service) BeginSnapshot(ctx context.Context, sessionID, messageID string) *SnapshotJob {
	job := &SnapshotJob{done: make(chan struct{})}
	if s == nil || !s.enabled {
		close(job.done)
		return job
	}

	s.mu.Lock()
	prev := s.pending[sessionID]
	s.pending[sessionID] = job
	s.mu.Unlock()

	snapCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), SnapshotTimeout)
	go func() {
		defer cancel()
		defer close(job.done)
		// Git commands against one shadow repository must not overlap:
		// wait for the snapshot submitted before this one.
		if prev != nil {
			_ = prev.Wait()
		}
		job.err = s.Snapshot(snapCtx, sessionID, messageID)
	}()
	return job
}

// WaitSnapshot blocks until every snapshot started for sessionID has
// finished and returns the first failure among them. It is the turn-end
// join: call it before the session goes idle. A nil Service or a session
// with no snapshot returns nil at once.
func (s *Service) WaitSnapshot(sessionID string) error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	job := s.pending[sessionID]
	s.mu.Unlock()
	err := job.Wait()
	s.mu.Lock()
	if s.pending[sessionID] == job {
		delete(s.pending, sessionID)
	}
	s.mu.Unlock()
	return err
}

// Snapshot records the working tree for sessionID under messageID. It
// is the synchronous body of a checkpoint; the prompt path calls
// BeginSnapshot instead. The snapshot is the state the prompt was
// submitted into, taken before any tool has run. Errors are returned to
// the caller, which treats a failed snapshot as non-fatal: the turn
// proceeds, only without a rewind point.
func (s *Service) Snapshot(ctx context.Context, sessionID, messageID string) error {
	if s == nil || !s.enabled {
		return nil
	}
	sha, err := s.commitTree(ctx, sessionID, messageID)
	if err != nil {
		return err
	}
	_, err = s.q.CreateCheckpoint(ctx, db.CreateCheckpointParams{
		ID:        uuid.New().String(),
		SessionID: sessionID,
		MessageID: messageID,
		CommitSha: sha,
	})
	if err != nil {
		return fmt.Errorf("recording checkpoint: %w", err)
	}
	return nil
}

// List returns every checkpoint recorded for a session, oldest first.
func (s *Service) List(ctx context.Context, sessionID string) ([]Checkpoint, error) {
	if s == nil {
		return nil, nil
	}
	rows, err := s.q.ListCheckpointsBySession(ctx, sessionID)
	if err != nil {
		return nil, err
	}
	out := make([]Checkpoint, len(rows))
	for i, row := range rows {
		out[i] = Checkpoint{
			ID:        row.ID,
			SessionID: row.SessionID,
			MessageID: row.MessageID,
			CommitSHA: row.CommitSha,
			CreatedAt: row.CreatedAt,
		}
	}
	return out, nil
}

// Get returns the checkpoint recorded for a single message.
func (s *Service) Get(ctx context.Context, messageID string) (Checkpoint, error) {
	if s == nil {
		return Checkpoint{}, fmt.Errorf("checkpoints are unavailable")
	}
	row, err := s.q.GetCheckpointByMessage(ctx, messageID)
	if err != nil {
		return Checkpoint{}, err
	}
	return Checkpoint{
		ID:        row.ID,
		SessionID: row.SessionID,
		MessageID: row.MessageID,
		CommitSHA: row.CommitSha,
		CreatedAt: row.CreatedAt,
	}, nil
}

// Rewind restores the session to the state it was in just before the
// given user message was sent. Conversation mode deletes the message
// and everything after it; files mode restores the snapshot committed
// at submit time. Conversation-and-files mode degrades to
// conversation-only when no snapshot backs the turn (checkpoints were
// unavailable or the snapshot failed), since the transcript rewind is
// still possible. Rewinding while the session is busy is the caller's
// responsibility to prevent.
func (s *Service) Rewind(ctx context.Context, sessionID, messageID string, mode Mode) error {
	if s == nil {
		return fmt.Errorf("checkpoints are unavailable")
	}
	if mode != ModeConversation {
		cp, err := s.Get(ctx, messageID)
		switch {
		case errors.Is(err, sql.ErrNoRows) && mode == ModeBoth:
			slog.Info("No snapshot backs this turn; rewinding conversation only", "messageID", messageID)
		case err != nil:
			return fmt.Errorf("no snapshot for this turn, try conversation-only rewind: %w", err)
		default:
			if err := s.restore(ctx, sessionID, cp.CommitSHA); err != nil {
				return fmt.Errorf("restoring files: %w", err)
			}
		}
	}
	if mode == ModeFiles {
		return nil
	}
	return s.truncateConversation(ctx, sessionID, messageID)
}

// truncateConversation deletes messageID and every message after it in
// one statement, so a failure cannot leave a half-truncated transcript.
// The same statement clears the session pointers into the deleted
// messages (see the clear_session_pointers_on_message_delete trigger);
// the cleared pointers are then written back through the session
// service so its subscribers learn of them.
func (s *Service) truncateConversation(ctx context.Context, sessionID, messageID string) error {
	before, err := s.sessions.Get(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("reading session %s before rewind: %w", sessionID, err)
	}
	doomed, err := s.messages.DeleteFrom(ctx, sessionID, messageID)
	if err != nil {
		return fmt.Errorf("deleting messages from %s: %w", messageID, err)
	}
	if len(doomed) == 0 {
		return fmt.Errorf("message %s not found in session %s", messageID, sessionID)
	}

	after, err := s.sessions.Get(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("reading session %s after rewind: %w", sessionID, err)
	}
	cleared := session.CompactionOf(after)
	if cleared == session.CompactionOf(before) {
		return nil
	}
	if _, err := s.sessions.SetCompaction(ctx, sessionID, cleared, nil); err != nil {
		return fmt.Errorf("publishing the session pointers rewinding %s cleared: %w", sessionID, err)
	}
	return nil
}

// DeleteSession removes the snapshot objects a session accumulated.
// Checkpoint rows are removed by the sessions foreign key; this only
// reclaims the shadow repository on disk.
func (s *Service) DeleteSession(sessionID string) {
	if s == nil {
		return
	}
	// Join any snapshot still in flight before the repository goes away,
	// so it cannot write its checkpoint after the session was deleted.
	_ = s.WaitSnapshot(sessionID)
	if err := removeShadow(s.dataDir, sessionID); err != nil {
		slog.Warn("Failed to remove checkpoint objects for session", "sessionID", sessionID, "error", err)
	}
}
