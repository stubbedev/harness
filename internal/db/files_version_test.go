package db

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestCreateFileNextVersionIsScopedToTheSession proves that two sessions
// editing one path each keep their own version sequence: the next version is
// the max over the writing session, not over every session that ever touched
// the path.
func TestCreateFileNextVersionIsScopedToTheSession(t *testing.T) {
	t.Parallel()

	_, q, _ := newRoutedQueries(t)
	ctx := t.Context()
	for _, id := range []string{"s1", "s2"} {
		_, err := q.CreateSession(ctx, CreateSessionParams{ID: id, Title: id})
		require.NoError(t, err)
	}

	next := func(sessionID, id, content string) int64 {
		file, err := q.CreateFileNextVersion(ctx, CreateFileNextVersionParams{
			ID:        id,
			SessionID: sessionID,
			Path:      "/a.go",
			Content:   content,
		})
		require.NoError(t, err)
		return file.Version
	}

	require.EqualValues(t, 0, next("s1", "f1a", "a0"))
	require.EqualValues(t, 1, next("s1", "f1b", "a1"))
	require.EqualValues(t, 0, next("s2", "f2a", "b0"), "the second session starts its own sequence")
	require.EqualValues(t, 1, next("s2", "f2b", "b1"))
	require.EqualValues(t, 2, next("s1", "f1c", "a2"), "the first session's sequence is untouched")
}
