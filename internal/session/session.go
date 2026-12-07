package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"github.com/google/uuid"
	"github.com/stubbedev/harness/internal/db"
	"github.com/stubbedev/harness/internal/pubsub"
	"github.com/zeebo/xxh3"
)

type TodoStatus string

const (
	TodoStatusPending    TodoStatus = "pending"
	TodoStatusInProgress TodoStatus = "in_progress"
	TodoStatusCompleted  TodoStatus = "completed"
)

// HashID returns the XXH3 hash of a session ID (UUID) as a hex string.
func HashID(id string) string {
	h := xxh3.New()
	h.WriteString(id)
	return fmt.Sprintf("%x", h.Sum(nil))
}

// FilterHashPrefix returns the sessions whose ID hash equals id or
// starts with it. Callers try a direct UUID lookup first, so id is
// typically a full or partial hash. Single-source for the CLI's
// session-resolution paths (sessions, run, workspace).
func FilterHashPrefix[T any](sessions []T, id string, idOf func(T) string) []T {
	if id == "" {
		return nil
	}
	var matches []T
	for _, s := range sessions {
		if strings.HasPrefix(HashID(idOf(s)), id) {
			matches = append(matches, s)
		}
	}
	return matches
}

type Todo struct {
	Content    string     `json:"content"`
	Status     TodoStatus `json:"status"`
	ActiveForm string     `json:"active_form"`
}

type Session struct {
	ID               string
	ParentSessionID  string
	Title            string
	MessageCount     int64
	PromptTokens     int64
	CompletionTokens int64
	EstimatedUsage   bool
	SummaryMessageID string
	// CompactionSummary stands in for every message up to and including
	// CompactionBoundaryID when the session is sent to the model; the
	// messages after it go verbatim. CompactionAgedID marks the message up
	// to which tool results are sent as stubs rather than in full. None of
	// this shows in the transcript: the rows stay, only the request changes.
	CompactionSummary    string
	CompactionBoundaryID string
	CompactionAgedID     string
	Cost                 float64
	Todos                []Todo
	// Goal is the completion condition the agent works toward, nil
	// when none was set. See Goal.
	Goal      *Goal
	CreatedAt int64
	UpdatedAt int64
}

// Usage is one request's contribution to a session's counters.
type Usage struct {
	// CostDelta is added to the session's cost.
	CostDelta float64
	// PromptTokens and CompletionTokens replace the stored counters; zero
	// leaves a counter as it is.
	PromptTokens     int64
	CompletionTokens int64
	// Estimated, when non-nil, records whether the counters above were
	// measured by the provider or estimated locally.
	Estimated *bool
}

// Compaction is the set of pointers a session's compaction state keeps.
type Compaction struct {
	Summary          string
	BoundaryID       string
	AgedID           string
	SummaryMessageID string
}

// CompactionOf returns s's compaction pointers.
func CompactionOf(s Session) Compaction {
	return Compaction{
		Summary:          s.CompactionSummary,
		BoundaryID:       s.CompactionBoundaryID,
		AgedID:           s.CompactionAgedID,
		SummaryMessageID: s.SummaryMessageID,
	}
}

// TokenCounts sets a session's token counters outright.
type TokenCounts struct {
	Prompt     int64
	Completion int64
	Estimated  bool
}

// ErrBusy means a request is refused because an agent run is in flight
// for the session. It is the one busy sentinel: the agent, the workspace
// and the wire all return it, so errors.Is matches it in-process and
// across the client/server boundary alike.
var ErrBusy = errors.New("the agent is running in this session")

type Service interface {
	pubsub.Subscriber[Session]
	Create(ctx context.Context, title string) (Session, error)
	CreateTaskSession(ctx context.Context, toolCallID, parentSessionID, title string) (Session, error)
	Get(ctx context.Context, id string) (Session, error)
	GetLast(ctx context.Context) (Session, error)
	List(ctx context.Context) ([]Session, error)
	// ListChildSessions returns the direct child sessions (task/subagent
	// sessions created via CreateTaskSession) of parentSessionID. It does
	// not recurse into grandchildren.
	ListChildSessions(ctx context.Context, parentSessionID string) ([]Session, error)
	// Tree returns the IDs of id and of every session below it, in no
	// particular order. A missing session yields sql.ErrNoRows.
	Tree(ctx context.Context, id string) ([]string, error)
	// Save overwrites every mutable column from session. It races any
	// concurrent writer of those columns, so production code uses the
	// narrow updates below; Save is for seeding state wholesale.
	Save(ctx context.Context, session Session) (Session, error)
	// RecordUsage applies one request's usage in a single statement: the
	// cost is added, the measured token counters replace the stored ones.
	RecordUsage(ctx context.Context, sessionID string, usage Usage) (Session, error)
	// SetCompaction writes the compaction pointers and, when tokens is
	// non-nil, the token counters the compacted session now stands at.
	SetCompaction(ctx context.Context, sessionID string, compaction Compaction, tokens *TokenCounts) (Session, error)
	// SetGoal stores a session's goal, or clears it when goal is nil.
	// Save leaves the goal untouched.
	SetGoal(ctx context.Context, sessionID string, goal *Goal) error
	// UpdateTitleAndCost sets a session's title and adds costDelta to its
	// cost in one statement, leaving the token counters untouched.
	UpdateTitleAndCost(ctx context.Context, sessionID, title string, costDelta float64) error
	// AddCost atomically adds delta to a session's cost, e.g. accumulating a
	// completed subagent's cost onto its parent session, without a
	// fetch-modify-save race against other concurrent updates to that
	// session (title, tokens, todos).
	AddCost(ctx context.Context, sessionID string, delta float64) error
	Rename(ctx context.Context, id string, title string) error
	Delete(ctx context.Context, id string) error
}

type service struct {
	*pubsub.Broker[Session]
	db *sql.DB
	q  *db.Queries

	// Estimated usage stays in memory so fetch-modify-save paths (e.g.,
	// updating todos or parent-session cost) do not rebuild a session from
	// SQLite and incorrectly clear the UI "~" marker.
	estimatedUsageMu sync.RWMutex
	estimatedUsage   map[string]bool
}

func (s *service) Create(ctx context.Context, title string) (Session, error) {
	return s.createSession(ctx, db.CreateSessionParams{
		ID:    uuid.New().String(),
		Title: title,
	})
}

func (s *service) CreateTaskSession(ctx context.Context, toolCallID, parentSessionID, title string) (Session, error) {
	return s.createSession(ctx, db.CreateSessionParams{
		ID:              toolCallID,
		ParentSessionID: sql.NullString{String: parentSessionID, Valid: true},
		Title:           title,
	})
}

// createSession inserts a session row, converts it, and publishes the
// created event.
func (s *service) createSession(ctx context.Context, params db.CreateSessionParams) (Session, error) {
	dbSession, err := s.q.CreateSession(ctx, params)
	if err != nil {
		return Session{}, err
	}
	session := s.fromDBItem(dbSession)
	s.Publish(pubsub.CreatedEvent, session)
	return session, nil
}

func (s *service) Delete(ctx context.Context, id string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("beginning transaction: %w", err)
	}
	defer tx.Rollback() //nolint:errcheck

	qtx := s.q.WithTx(tx)

	dbSession, err := qtx.GetSessionByID(ctx, id)
	if err != nil {
		return err
	}
	// Child (task) sessions have no foreign key to their parent, so they
	// go explicitly or they are orphaned: hidden from every listing, yet
	// holding their messages forever. Messages, files and checkpoints
	// cascade from each session row.
	ids, err := qtx.ListSessionTree(ctx, dbSession.ID)
	if err != nil {
		return fmt.Errorf("listing the session tree of %s: %w", id, err)
	}
	if err = qtx.DeleteSessions(ctx, ids); err != nil {
		return fmt.Errorf("deleting the session tree of %s: %w", id, err)
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("committing transaction: %w", err)
	}

	session := s.fromDBItem(dbSession)
	for _, deleted := range ids {
		s.clearEstimatedUsageState(deleted)
	}
	s.Publish(pubsub.DeletedEvent, session)
	return nil
}

// Tree returns the IDs of id and of every session below it, in no
// particular order. A missing session yields sql.ErrNoRows.
func (s *service) Tree(ctx context.Context, id string) ([]string, error) {
	ids, err := s.q.ListSessionTree(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("listing the session tree of %s: %w", id, err)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("listing the session tree of %s: %w", id, sql.ErrNoRows)
	}
	return ids, nil
}

func (s *service) Get(ctx context.Context, id string) (Session, error) {
	dbSession, err := s.q.GetSessionByID(ctx, id)
	if err != nil {
		return Session{}, err
	}
	session := s.fromDBItem(dbSession)
	s.applyEstimatedUsageState(&session)
	return session, nil
}

func (s *service) GetLast(ctx context.Context) (Session, error) {
	dbSession, err := s.q.GetLastSession(ctx)
	if err != nil {
		return Session{}, err
	}
	session := fromListItem(dbSession)
	s.applyEstimatedUsageState(&session)
	return session, nil
}

func (s *service) Save(ctx context.Context, session Session) (Session, error) {
	todosJSON, err := marshalTodos(session.Todos)
	if err != nil {
		return Session{}, err
	}

	dbSession, err := s.q.UpdateSession(ctx, db.UpdateSessionParams{
		ID:                   session.ID,
		Title:                session.Title,
		PromptTokens:         session.PromptTokens,
		CompletionTokens:     session.CompletionTokens,
		SummaryMessageID:     nullStr(session.SummaryMessageID),
		Cost:                 session.Cost,
		Todos:                nullStr(todosJSON),
		CompactionSummary:    nullStr(session.CompactionSummary),
		CompactionBoundaryID: nullStr(session.CompactionBoundaryID),
		CompactionAgedID:     nullStr(session.CompactionAgedID),
	})
	if err != nil {
		return Session{}, err
	}
	estimatedUsage := session.EstimatedUsage
	s.setEstimatedUsageState(session.ID, estimatedUsage)
	session = s.fromDBItem(dbSession)
	session.EstimatedUsage = estimatedUsage
	s.Publish(pubsub.UpdatedEvent, session)
	return session, nil
}

func (s *service) RecordUsage(ctx context.Context, sessionID string, usage Usage) (Session, error) {
	dbSession, err := s.q.RecordSessionUsage(ctx, db.RecordSessionUsageParams{
		ID:               sessionID,
		CostDelta:        usage.CostDelta,
		PromptTokens:     sql.NullInt64{Int64: usage.PromptTokens, Valid: usage.PromptTokens != 0},
		CompletionTokens: sql.NullInt64{Int64: usage.CompletionTokens, Valid: usage.CompletionTokens != 0},
	})
	if err != nil {
		return Session{}, err
	}
	if usage.Estimated != nil {
		s.setEstimatedUsageState(sessionID, *usage.Estimated)
	}
	session := s.fromDBItem(dbSession)
	s.applyEstimatedUsageState(&session)
	s.Publish(pubsub.UpdatedEvent, session)
	return session, nil
}

func (s *service) SetCompaction(ctx context.Context, sessionID string, compaction Compaction, tokens *TokenCounts) (Session, error) {
	params := db.UpdateSessionCompactionParams{
		ID:                   sessionID,
		CompactionSummary:    nullStr(compaction.Summary),
		CompactionBoundaryID: nullStr(compaction.BoundaryID),
		CompactionAgedID:     nullStr(compaction.AgedID),
		SummaryMessageID:     nullStr(compaction.SummaryMessageID),
	}
	if tokens != nil {
		params.PromptTokens = sql.NullInt64{Int64: tokens.Prompt, Valid: true}
		params.CompletionTokens = sql.NullInt64{Int64: tokens.Completion, Valid: true}
	}
	dbSession, err := s.q.UpdateSessionCompaction(ctx, params)
	if err != nil {
		return Session{}, err
	}
	if tokens != nil {
		s.setEstimatedUsageState(sessionID, tokens.Estimated)
	}
	session := s.fromDBItem(dbSession)
	s.applyEstimatedUsageState(&session)
	s.Publish(pubsub.UpdatedEvent, session)
	return session, nil
}

// UpdateTitleAndCost sets the title and adds costDelta to the cost
// atomically. The token counters are left alone: they hold the context
// size of the session's coding requests, which a titling request is not.
func (s *service) UpdateTitleAndCost(ctx context.Context, sessionID, title string, costDelta float64) error {
	if err := s.q.UpdateSessionTitleAndCost(ctx, db.UpdateSessionTitleAndCostParams{
		ID:    sessionID,
		Title: title,
		Cost:  costDelta,
	}); err != nil {
		return err
	}
	s.publishSessionUpdate(ctx, sessionID)
	return nil
}

// AddCost atomically adds delta to a session's cost, leaving title, tokens,
// and todos untouched. This is safer than fetching, modifying, and saving the
// entire session, which would race against and clobber other concurrent
// updates to those other fields.
func (s *service) AddCost(ctx context.Context, sessionID string, delta float64) error {
	rows, err := s.q.AddSessionCost(ctx, db.AddSessionCostParams{
		ID:   sessionID,
		Cost: delta,
	})
	if err != nil {
		return err
	}
	if rows == 0 {
		return sql.ErrNoRows
	}
	s.publishSessionUpdate(ctx, sessionID)
	return nil
}

// Rename updates only the title of a session without touching updated_at or
// usage fields. A missing session yields sql.ErrNoRows.
func (s *service) Rename(ctx context.Context, id string, title string) error {
	rows, err := s.q.RenameSession(ctx, db.RenameSessionParams{
		ID:    id,
		Title: title,
	})
	if err != nil {
		return fmt.Errorf("renaming session %s: %w", id, err)
	}
	if rows == 0 {
		return fmt.Errorf("renaming session %s: %w", id, sql.ErrNoRows)
	}
	s.publishSessionUpdate(ctx, id)
	return nil
}

func (s *service) List(ctx context.Context) ([]Session, error) {
	dbSessions, err := s.q.ListSessions(ctx)
	if err != nil {
		return nil, err
	}
	return s.convertListRows(dbSessions), nil
}

// ListChildSessions returns the direct child sessions of parentSessionID.
// It does not recurse into grandchildren.
func (s *service) ListChildSessions(ctx context.Context, parentSessionID string) ([]Session, error) {
	dbSessions, err := s.q.ListChildSessions(ctx, sql.NullString{String: parentSessionID, Valid: true})
	if err != nil {
		return nil, err
	}
	return s.convertList(dbSessions), nil
}

// convertList converts DB rows and applies the in-memory
// estimated-usage state.
func (s *service) convertList(dbSessions []db.Session) []Session {
	sessions := make([]Session, len(dbSessions))
	for i, dbSession := range dbSessions {
		sessions[i] = s.fromDBItem(dbSession)
		s.applyEstimatedUsageState(&sessions[i])
	}
	return sessions
}

// convertListRows converts the projected rows of the session-list
// queries and applies the in-memory estimated-usage state.
func (s *service) convertListRows[R db.ListSessionsRow | db.GetLastSessionRow](rows []R) []Session {
	sessions := make([]Session, len(rows))
	for i, row := range rows {
		sessions[i] = fromListItem(row)
		s.applyEstimatedUsageState(&sessions[i])
	}
	return sessions
}

// fromListItem converts one projected session-list row, which carries
// only the columns a list needs; the compaction summary, todos and goal
// are left empty and read through Get when a caller wants them.
func fromListItem[R db.ListSessionsRow | db.GetLastSessionRow](item R) Session {
	row := db.ListSessionsRow(item)
	return Session{
		ID:               row.ID,
		ParentSessionID:  row.ParentSessionID.String,
		Title:            row.Title,
		MessageCount:     row.MessageCount,
		PromptTokens:     row.PromptTokens,
		CompletionTokens: row.CompletionTokens,
		Cost:             row.Cost,
		CreatedAt:        row.CreatedAt,
		UpdatedAt:        row.UpdatedAt,
	}
}

// publishSessionUpdate re-fetches a session and publishes an UpdatedEvent so
// that UI subscribers reflect title or usage changes.
func (s *service) publishSessionUpdate(ctx context.Context, sessionID string) {
	session, err := s.Get(ctx, sessionID)
	if err != nil {
		slog.Error("Failed to re-fetch session for event publish", "error", err, "sessionID", sessionID)
		return
	}
	s.Publish(pubsub.UpdatedEvent, session)
}

func (s *service) applyEstimatedUsageState(session *Session) {
	s.estimatedUsageMu.RLock()
	session.EstimatedUsage = s.estimatedUsage[session.ID]
	s.estimatedUsageMu.RUnlock()
}

func (s *service) setEstimatedUsageState(sessionID string, estimatedUsage bool) {
	s.estimatedUsageMu.Lock()
	defer s.estimatedUsageMu.Unlock()
	if estimatedUsage {
		s.estimatedUsage[sessionID] = true
		return
	}
	delete(s.estimatedUsage, sessionID)
}

func (s *service) clearEstimatedUsageState(sessionID string) {
	s.estimatedUsageMu.Lock()
	delete(s.estimatedUsage, sessionID)
	s.estimatedUsageMu.Unlock()
}

func (s *service) fromDBItem(item db.Session) Session {
	todos, err := unmarshalTodos(item.Todos.String)
	if err != nil {
		slog.Error("Failed to unmarshal todos", "session_id", item.ID, "error", err)
	}
	goal, err := unmarshalGoal(item.Goal.String)
	if err != nil {
		slog.Error("Failed to unmarshal goal", "session_id", item.ID, "error", err)
	}
	return Session{
		ID:                   item.ID,
		ParentSessionID:      item.ParentSessionID.String,
		Title:                item.Title,
		MessageCount:         item.MessageCount,
		PromptTokens:         item.PromptTokens,
		CompletionTokens:     item.CompletionTokens,
		SummaryMessageID:     item.SummaryMessageID.String,
		CompactionSummary:    item.CompactionSummary.String,
		CompactionBoundaryID: item.CompactionBoundaryID.String,
		CompactionAgedID:     item.CompactionAgedID.String,
		Cost:                 item.Cost,
		Todos:                todos,
		Goal:                 goal,
		CreatedAt:            item.CreatedAt,
		UpdatedAt:            item.UpdatedAt,
	}
}

// nullStr wraps a string as a nullable column value: empty means NULL.
// Single source for the Save/fromDBItem conversion pattern.
func nullStr(s string) sql.NullString {
	return sql.NullString{String: s, Valid: s != ""}
}

func marshalTodos(todos []Todo) (string, error) {
	if len(todos) == 0 {
		return "", nil
	}
	data, err := json.Marshal(todos)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

func unmarshalTodos(data string) ([]Todo, error) {
	if data == "" {
		return []Todo{}, nil
	}
	var todos []Todo
	if err := json.Unmarshal([]byte(data), &todos); err != nil {
		return []Todo{}, err
	}
	return todos, nil
}

func NewService(q *db.Queries, conn *sql.DB) Service {
	broker := pubsub.NewBroker[Session]()
	return &service{
		Broker:         broker,
		db:             conn,
		q:              q,
		estimatedUsage: make(map[string]bool),
	}
}

// agentToolSessionSep joins the two halves of an agent tool session ID.
const agentToolSessionSep = "$$"

// AgentToolSessionID is the ID of the child session a sub-agent dispatch
// runs in: the dispatching message and tool call, joined. It is a pure
// function of its inputs, so every process derives the same ID.
func AgentToolSessionID(messageID, toolCallID string) string {
	return messageID + agentToolSessionSep + toolCallID
}

// ParseAgentToolSessionID splits an ID made by AgentToolSessionID into the
// dispatching message and tool call. ok is false for any other ID.
func ParseAgentToolSessionID(sessionID string) (messageID string, toolCallID string, ok bool) {
	messageID, toolCallID, ok = strings.Cut(sessionID, agentToolSessionSep)
	if !ok || strings.Contains(toolCallID, agentToolSessionSep) {
		return "", "", false
	}
	return messageID, toolCallID, true
}

// IsAgentToolSession reports whether sessionID was made by
// AgentToolSessionID.
func IsAgentToolSession(sessionID string) bool {
	_, _, ok := ParseAgentToolSessionID(sessionID)
	return ok
}
