package history

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/stubbedev/harness/internal/db"
	"github.com/stubbedev/harness/internal/pubsub"
)

const (
	InitialVersion = 0
)

type File struct {
	ID        string
	SessionID string
	Path      string
	Content   string
	Version   int64
	CreatedAt int64
	UpdatedAt int64
}

// FileMetadata is one version of a path's history without the content
// blob. A session-file listing compares the first and last version of
// each path, so it reads the metadata of every version and the content
// only of those two.
type FileMetadata struct {
	ID        string
	SessionID string
	Path      string
	Version   int64
	CreatedAt int64
	UpdatedAt int64
}

// Service manages file versions and history for sessions.
type Service interface {
	pubsub.Subscriber[File]
	Create(ctx context.Context, sessionID, path, content string) (File, error)

	// CreateVersion creates a new version of a file.
	CreateVersion(ctx context.Context, sessionID, path, content string) (File, error)

	Get(ctx context.Context, id string) (File, error)
	// GetMany returns the versions with the given ids in one query, so a
	// caller that picked rows out of the metadata does not read their
	// bodies one round trip at a time.
	GetMany(ctx context.Context, ids []string) ([]File, error)
	GetByPathAndSession(ctx context.Context, path, sessionID string) (File, error)
	// ListBySessionWithChildren returns the per-version metadata of the
	// file history for sessionID plus its direct child (subagent)
	// sessions in a single query.
	ListBySessionWithChildren(ctx context.Context, sessionID string) ([]FileMetadata, error)
}

type service struct {
	*pubsub.Broker[File]
	q *db.Queries
}

func NewService(q *db.Queries) Service {
	return &service{
		Broker: pubsub.NewBroker[File](),
		q:      q,
	}
}

// Create stores the initial version of a file for the session. When the
// session already holds that version it stores the path's next version
// instead, the way a concurrent writer that got there first requires.
func (s *service) Create(ctx context.Context, sessionID, path, content string) (File, error) {
	dbFile, err := s.q.CreateFile(ctx, db.CreateFileParams{
		ID:        uuid.New().String(),
		SessionID: sessionID,
		Path:      path,
		Content:   content,
		Version:   InitialVersion,
	})
	if errors.Is(err, sql.ErrNoRows) {
		return s.CreateVersion(ctx, sessionID, path, content)
	}
	if err != nil {
		return File{}, err
	}
	return s.created(dbFile), nil
}

// CreateVersion stores content as the path's next version, the initial
// one when the path has none. The version is computed by the insert
// itself, so concurrent writers cannot collide on it.
func (s *service) CreateVersion(ctx context.Context, sessionID, path, content string) (File, error) {
	dbFile, err := s.q.CreateFileNextVersion(ctx, db.CreateFileNextVersionParams{
		ID:        uuid.New().String(),
		SessionID: sessionID,
		Path:      path,
		Content:   content,
	})
	if err != nil {
		return File{}, err
	}
	return s.created(dbFile), nil
}

func (s *service) created(dbFile db.File) File {
	file := s.fromDBItem(dbFile)
	s.Publish(pubsub.CreatedEvent, file)
	return file
}

func (s *service) GetMany(ctx context.Context, ids []string) ([]File, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	dbFiles, err := s.q.GetFilesByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("reading %d file versions: %w", len(ids), err)
	}
	out := make([]File, 0, len(dbFiles))
	for _, dbFile := range dbFiles {
		out = append(out, s.fromDBItem(dbFile))
	}
	return out, nil
}

func (s *service) Get(ctx context.Context, id string) (File, error) {
	dbFile, err := s.q.GetFile(ctx, id)
	if err != nil {
		return File{}, err
	}
	return s.fromDBItem(dbFile), nil
}

func (s *service) GetByPathAndSession(ctx context.Context, path, sessionID string) (File, error) {
	dbFile, err := s.q.GetFileByPathAndSession(ctx, db.GetFileByPathAndSessionParams{
		Path:      path,
		SessionID: sessionID,
	})
	if err != nil {
		return File{}, err
	}
	return s.fromDBItem(dbFile), nil
}

// ListBySessionWithChildren returns the per-version metadata of the file
// history for sessionID plus the file history of its direct child
// (subagent) sessions, in a single query instead of one round trip per
// child. The content blob is left out; callers that need it read a
// version back by id.
func (s *service) ListBySessionWithChildren(ctx context.Context, sessionID string) ([]FileMetadata, error) {
	rows, err := s.q.ListFilesBySessionWithChildren(ctx, db.ListFilesBySessionWithChildrenParams{
		SessionID:       sessionID,
		ParentSessionID: sql.NullString{String: sessionID, Valid: true},
	})
	if err != nil {
		return nil, err
	}
	files := make([]FileMetadata, len(rows))
	for i, row := range rows {
		files[i] = FileMetadata{
			ID:        row.ID,
			SessionID: row.SessionID,
			Path:      row.Path,
			Version:   row.Version,
			CreatedAt: row.CreatedAt,
			UpdatedAt: row.UpdatedAt,
		}
	}
	return files, nil
}

func (s *service) fromDBItem(item db.File) File {
	return File{
		ID:        item.ID,
		SessionID: item.SessionID,
		Path:      item.Path,
		Content:   item.Content,
		Version:   item.Version,
		CreatedAt: item.CreatedAt,
		UpdatedAt: item.UpdatedAt,
	}
}
