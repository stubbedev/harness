package db

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// statsAggregateIndexes are the indexes the stats aggregates rely on,
// named as the migration creates them.
var statsAggregateIndexes = []string{
	"idx_messages_assistant_model_provider",
	"idx_messages_assistant_finished",
}

// seedStatsMessages inserts n messages into one session, alternating the
// role as a real history does, each carrying two tool calls. It writes in
// one transaction so a test can afford the 30 000 rows the issue cites.
func seedStatsMessages(tb testing.TB, conn *sql.DB, n int) {
	tb.Helper()
	_, err := conn.ExecContext(tb.Context(),
		"INSERT INTO sessions (id, title, updated_at, created_at) VALUES ('s1', 'seed', strftime('%s', 'now'), strftime('%s', 'now'))")
	require.NoError(tb, err)

	parts := `[{"type":"text","data":{"text":"hi"}},` +
		`{"type":"tool_call","data":{"name":"bash","input":"ls"}},` +
		`{"type":"tool_call","data":{"name":"view","input":"x"}}]`
	now := time.Now().Unix()

	tx, err := conn.BeginTx(tb.Context(), nil)
	require.NoError(tb, err)
	defer func() { _ = tx.Rollback() }()
	stmt, err := tx.PrepareContext(tb.Context(),
		`INSERT INTO messages (id, session_id, role, parts, model, provider, created_at, updated_at, finished_at)
		 VALUES (?, 's1', ?, ?, 'gpt', 'openai', ?, ?, ?)`)
	require.NoError(tb, err)
	defer stmt.Close()
	for i := range n {
		role := "user"
		if i%2 == 0 {
			role = "assistant"
		}
		created := now - int64(i)
		_, err := stmt.ExecContext(tb.Context(), fmt.Sprintf("m%d", i), role, parts, created, now, created+2)
		require.NoError(tb, err)
	}
	require.NoError(tb, tx.Commit())
}

// statsAggregateQueries are the aggregates that the partial indexes make
// index-only, with the index each is expected to be served by.
var statsAggregateQueries = []struct {
	name  string
	query string
	index string
}{
	{"GetUsageByModel", getUsageByModel, "idx_messages_assistant_model_provider"},
	{"GetAverageResponseTime", getAverageResponseTime, "idx_messages_assistant_finished"},
}

// timeQuery runs query to completion and returns how long it took.
func timeQuery(tb testing.TB, conn *sql.DB, query string) time.Duration {
	tb.Helper()
	start := time.Now()
	rows, err := conn.QueryContext(tb.Context(), query)
	require.NoError(tb, err)
	defer rows.Close()
	for rows.Next() {
	}
	require.NoError(tb, rows.Err())
	return time.Since(start)
}

// TestStatsAggregatesUseTheirIndexes records the plan and timing of each
// aggregate on a 30 000-message table before and after the partial
// indexes, pinning that the indexes are what turns the table scans into
// index lookups.
//
//nolint:tparallel // its subtests share one connection and the indexes on it
func TestStatsAggregatesUseTheirIndexes(t *testing.T) {
	t.Parallel()
	conn, _, _ := newRoutedQueries(t)
	seedStatsMessages(t, conn, 30000)

	// Capture the indexes the migration created, then drop them to
	// reproduce the schema these queries ran on before this change.
	ddl := make(map[string]string, len(statsAggregateIndexes))
	for _, name := range statsAggregateIndexes {
		var sql string
		require.NoError(t, conn.QueryRowContext(t.Context(),
			"SELECT sql FROM sqlite_master WHERE type = 'index' AND name = ?", name).Scan(&sql))
		require.NotEmpty(t, sql, "migration did not create %s", name)
		ddl[name] = sql
		require.NoError(t, dropIndex(t, conn, name))
	}

	// The subtests share one connection and the indexes on it, so they run
	// in order: one dropping an index while another reads a plan would
	// measure the wrong schema.
	for _, tc := range statsAggregateQueries {
		t.Run("before/"+tc.name, func(t *testing.T) {
			plan := strings.Join(queryPlan(t, conn, tc.query), "\n")
			require.Contains(t, plan, "SCAN messages", "expected a full scan without the index:\n%s", plan)
			t.Logf("before %s: %v\n%s", tc.name, timeQuery(t, conn, tc.query), plan)
		})
	}

	for name, sql := range ddl {
		_, err := conn.ExecContext(t.Context(), sql)
		require.NoError(t, err, name)
	}

	for _, tc := range statsAggregateQueries {
		t.Run("after/"+tc.name, func(t *testing.T) {
			details := queryPlan(t, conn, tc.query)
			plan := strings.Join(details, "\n")
			requireNoFullScan(t, details)
			require.Contains(t, plan, tc.index, "aggregate is not served by its index:\n%s", plan)
			t.Logf("after %s: %v\n%s", tc.name, timeQuery(t, conn, tc.query), plan)
		})
	}
}

func dropIndex(tb testing.TB, conn *sql.DB, name string) error {
	tb.Helper()
	_, err := conn.ExecContext(tb.Context(), "DROP INDEX IF EXISTS "+name)
	return err
}

// TestGetToolUsageRemainsAScan pins the deliberate decision to leave
// GetToolUsage scanning messages. It reads tool calls out of the parts
// JSON through json_each, which no index can serve; a role filter that
// routes the message side through the assistant index measured no
// faster, so the scan stays.
func TestGetToolUsageRemainsAScan(t *testing.T) {
	t.Parallel()
	conn, _, _ := newRoutedQueries(t)
	seedStatsMessages(t, conn, 30000)

	details := queryPlan(t, conn, getToolUsage)
	plan := strings.Join(details, "\n")
	require.Contains(t, plan, "SCAN messages", "GetToolUsage no longer scans; update the decision:"+"\n%s", plan)
	require.Contains(t, plan, "SCAN json_each", "the JSON walk is what cannot be indexed:"+"\n%s", plan)
	t.Logf("GetToolUsage: %v\n%s", timeQuery(t, conn, getToolUsage), plan)
}

// BenchmarkStatsAggregates measures the aggregates on a seeded
// 30 000-message table, so a change that loses the indexes shows up as a
// jump here as well as in the plan test.
func BenchmarkStatsAggregates(b *testing.B) {
	conn, _, _ := newRoutedQueries(b)
	seedStatsMessages(b, conn, 30000)
	bench := func(name, query string) {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				timeQuery(b, conn, query)
			}
		})
	}
	for _, tc := range statsAggregateQueries {
		bench(tc.name, tc.query)
	}
	bench("GetToolUsage", getToolUsage)
}
