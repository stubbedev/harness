package app

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/stubbedev/harness/internal/db"
	"github.com/stubbedev/harness/internal/history"
	"github.com/stubbedev/harness/internal/session"
)

// newTestAppWithHistory wires a real session.Service and history.Service
// against the same sqlite connection, so that session IDs created via one
// are valid foreign keys for file records created via the other.
func newTestAppWithHistory(t *testing.T) *App {
	t.Helper()

	dataDir := t.TempDir()
	t.Cleanup(func() {
		require.NoError(t, db.Release(dataDir))
		db.ResetPool()
	})

	conn, err := db.Connect(t.Context(), dataDir)
	require.NoError(t, err)

	q := db.New(conn)
	return &App{
		Sessions: session.NewService(q, conn),
		History:  history.NewService(q),
	}
}

func TestApp_ListSessionHistory_AggregatesDirectChildFiles(t *testing.T) {
	app := newTestAppWithHistory(t)

	parent, err := app.Sessions.Create(t.Context(), "parent title")
	require.NoError(t, err)

	child, err := app.Sessions.CreateTaskSession(t.Context(), "tool-call-1", parent.ID, "child title")
	require.NoError(t, err)

	parentFile, err := app.History.Create(t.Context(), parent.ID, "parent.go", "parent content")
	require.NoError(t, err)

	childFile, err := app.History.Create(t.Context(), child.ID, "child.go", "child content")
	require.NoError(t, err)

	files, err := app.ListSessionHistory(t.Context(), parent.ID)
	require.NoError(t, err)
	require.Len(t, files, 2)

	paths := []string{files[0].Path, files[1].Path}
	require.ElementsMatch(t, []string{parentFile.Path, childFile.Path}, paths)
}

// TestApp_ListSessionHistory_AggregatesMultipleChildren exercises the exact
// shape the N+1 fix targets: several subagent dispatches under one parent.
// ListSessionHistory must aggregate every child's files via the single
// ListFilesBySessionWithChildren query rather than one round trip per child.
func TestApp_ListSessionHistory_AggregatesMultipleChildren(t *testing.T) {
	app := newTestAppWithHistory(t)

	parent, err := app.Sessions.Create(t.Context(), "parent title")
	require.NoError(t, err)

	var wantPaths []string
	parentFile, err := app.History.Create(t.Context(), parent.ID, "parent.go", "parent content")
	require.NoError(t, err)
	wantPaths = append(wantPaths, parentFile.Path)

	const numChildren = 5
	for i := range numChildren {
		child, err := app.Sessions.CreateTaskSession(t.Context(), fmt.Sprintf("tool-call-%d", i), parent.ID, "child title")
		require.NoError(t, err)
		f, err := app.History.Create(t.Context(), child.ID, fmt.Sprintf("child-%d.go", i), "child content")
		require.NoError(t, err)
		wantPaths = append(wantPaths, f.Path)
	}

	files, err := app.ListSessionHistory(t.Context(), parent.ID)
	require.NoError(t, err)
	require.Len(t, files, numChildren+1)

	var gotPaths []string
	for _, f := range files {
		gotPaths = append(gotPaths, f.Path)
	}
	require.ElementsMatch(t, wantPaths, gotPaths)
}

func TestApp_ListSessionHistory_NoChildren(t *testing.T) {
	app := newTestAppWithHistory(t)

	parent, err := app.Sessions.Create(t.Context(), "parent title")
	require.NoError(t, err)

	file1, err := app.History.Create(t.Context(), parent.ID, "one.go", "one content")
	require.NoError(t, err)

	file2, err := app.History.Create(t.Context(), parent.ID, "two.go", "two content")
	require.NoError(t, err)

	files, err := app.ListSessionHistory(t.Context(), parent.ID)
	require.NoError(t, err)
	require.Len(t, files, 2)

	paths := []string{files[0].Path, files[1].Path}
	require.ElementsMatch(t, []string{file1.Path, file2.Path}, paths)
}

// TestApp_ListSessionHistory_ReadsFirstAndLastContent pins the metadata
// path: a session switch returns the first and last version of each path
// with their content, which is all the versions diff is drawn from, and
// does not read the body of the versions in between.
func TestApp_ListSessionHistory_ReadsFirstAndLastContent(t *testing.T) {
	app := newTestAppWithHistory(t)

	parent, err := app.Sessions.Create(t.Context(), "parent title")
	require.NoError(t, err)

	first := "line 1\nline 2\n"
	last := "line 1\nline 4\n"
	_, err = app.History.Create(t.Context(), parent.ID, "a.go", first)
	require.NoError(t, err)
	_, err = app.History.CreateVersion(t.Context(), parent.ID, "a.go", "line 1\nline 3\n")
	require.NoError(t, err)
	_, err = app.History.CreateVersion(t.Context(), parent.ID, "a.go", last)
	require.NoError(t, err)

	files, err := app.ListSessionHistory(t.Context(), parent.ID)
	require.NoError(t, err)
	require.Len(t, files, 2)
	require.EqualValues(t, 0, files[0].Version)
	require.Equal(t, first, files[0].Content)
	require.EqualValues(t, 2, files[1].Version)
	require.Equal(t, last, files[1].Content)
}

func TestApp_ListSessionHistory_DoesNotRecurseGrandchildren(t *testing.T) {
	app := newTestAppWithHistory(t)

	parent, err := app.Sessions.Create(t.Context(), "parent title")
	require.NoError(t, err)

	child, err := app.Sessions.CreateTaskSession(t.Context(), "tool-call-1", parent.ID, "child title")
	require.NoError(t, err)

	grandchild, err := app.Sessions.CreateTaskSession(t.Context(), "tool-call-2", child.ID, "grandchild title")
	require.NoError(t, err)

	_, err = app.History.Create(t.Context(), parent.ID, "parent.go", "parent content")
	require.NoError(t, err)

	_, err = app.History.Create(t.Context(), child.ID, "child.go", "child content")
	require.NoError(t, err)

	_, err = app.History.Create(t.Context(), grandchild.ID, "grandchild.go", "grandchild content")
	require.NoError(t, err)

	files, err := app.ListSessionHistory(t.Context(), parent.ID)
	require.NoError(t, err)
	require.Len(t, files, 2)

	for _, f := range files {
		require.NotEqual(t, "grandchild.go", f.Path)
	}
}

// countingHistory counts the round trips ListSessionHistory makes. Only the
// methods it drives are implemented; the embedded interface stands in for
// the rest so the fake cannot accidentally become a second implementation.
type countingHistory struct {
	history.Service
	metas     []history.FileMetadata
	versions  map[string]history.File
	getCalls  int
	metaCalls int
}

func (h *countingHistory) ListBySessionWithChildren(_ context.Context, _ string) ([]history.FileMetadata, error) {
	h.metaCalls++
	return h.metas, nil
}

func (h *countingHistory) Get(_ context.Context, id string) (history.File, error) {
	h.getCalls++
	return h.versions[id], nil
}

func (h *countingHistory) GetMany(_ context.Context, ids []string) ([]history.File, error) {
	out := make([]history.File, 0, len(ids))
	for _, id := range ids {
		out = append(out, h.versions[id])
	}
	return out, nil
}

// TestApp_ListSessionHistory_ReadsBodiesInOneQuery pins the round trips: the
// metadata query plus one batch read of the first and last version of every
// path, however many paths there are. A regression to one read per version
// would make a session switch scale with the number of edits.
func TestApp_ListSessionHistory_ReadsBodiesInOneQuery(t *testing.T) {
	t.Parallel()

	const paths, versions = 4, 3
	h := &countingHistory{versions: make(map[string]history.File, paths*versions)}
	var wantLast []string
	for p := range paths {
		path := fmt.Sprintf("file-%d.go", p)
		for v := range versions {
			id := fmt.Sprintf("%s-v%d", path, v)
			h.metas = append(h.metas, history.FileMetadata{ID: id, Path: path, Version: int64(v)})
			h.versions[id] = history.File{ID: id, Path: path, Version: int64(v), Content: "body"}
			wantLast = append(wantLast, id)
		}
	}

	app := &App{History: h}
	files, err := app.ListSessionHistory(t.Context(), "s1")
	require.NoError(t, err)

	require.Equal(t, 1, h.metaCalls, "one metadata query")
	require.Zero(t, h.getCalls, "no per-version read")
	require.Len(t, files, paths*2, "the first and last version of every path")
	for p := range paths {
		first, last := files[2*p], files[2*p+1]
		require.Equal(t, fmt.Sprintf("file-%d.go", p), first.Path, "paths keep the order they were first seen in")
		require.Equal(t, int64(0), first.Version, "the pair starts at the first version")
		require.Equal(t, int64(versions-1), last.Version, "and ends at the last")
	}
}
