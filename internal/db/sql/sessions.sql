-- name: CreateSession :one
INSERT INTO sessions (
    id,
    parent_session_id,
    title,
    message_count,
    prompt_tokens,
    completion_tokens,
    cost,
    summary_message_id,
    updated_at,
    created_at
) VALUES (
    ?,
    ?,
    ?,
    ?,
    ?,
    ?,
    ?,
    null,
    strftime('%s', 'now'),
    strftime('%s', 'now')
) RETURNING *;

-- name: GetSessionByID :one
SELECT *
FROM sessions
WHERE id = ? LIMIT 1;

-- name: GetLastSession :one
-- Projects only the columns a session list needs: the summary, todos and
-- goal blobs are read through GetSessionByID when a caller wants them.
SELECT
    id,
    parent_session_id,
    title,
    message_count,
    prompt_tokens,
    completion_tokens,
    cost,
    updated_at,
    created_at
FROM sessions
WHERE parent_session_id IS NULL
ORDER BY updated_at DESC, id DESC
LIMIT 1;

-- name: ListSessions :many
-- Every top-level session: the session picker lists and filters all of
-- them, and ID-prefix resolution matches against all of them. Projects
-- only the columns a list needs; the summary, todos and goal blobs are
-- read through GetSessionByID when a caller wants them.
SELECT
    id,
    parent_session_id,
    title,
    message_count,
    prompt_tokens,
    completion_tokens,
    cost,
    updated_at,
    created_at
FROM sessions
WHERE parent_session_id IS NULL
ORDER BY updated_at DESC, id DESC;

-- name: ListChildSessions :many
SELECT *
FROM sessions
WHERE parent_session_id = ?
ORDER BY updated_at DESC, id DESC;

-- name: ListSessionTree :many
-- The session and every session below it. UNION rather than UNION ALL
-- ends the walk should a parent link ever form a cycle.
WITH RECURSIVE tree(id) AS (
    SELECT sessions.id FROM sessions WHERE sessions.id = sqlc.arg(id)
    UNION
    SELECT child.id FROM sessions child JOIN tree ON child.parent_session_id = tree.id
)
SELECT tree.id FROM tree;

-- name: UpdateSession :one
UPDATE sessions
SET
    title = ?,
    prompt_tokens = ?,
    completion_tokens = ?,
    summary_message_id = ?,
    cost = ?,
    todos = ?,
    compaction_summary = ?,
    compaction_boundary_id = ?,
    compaction_aged_id = ?,
    updated_at = strftime('%s', 'now')
WHERE id = ?
RETURNING *;

-- name: RecordSessionUsage :one
-- Adds a step's cost and replaces whichever token counter the step
-- measured (NULL leaves a counter alone), in one statement so a concurrent
-- rename or sub-agent cost roll-up is never overwritten.
UPDATE sessions
SET
    cost = cost + sqlc.arg(cost_delta),
    prompt_tokens = COALESCE(sqlc.narg(prompt_tokens), prompt_tokens),
    completion_tokens = COALESCE(sqlc.narg(completion_tokens), completion_tokens),
    updated_at = strftime('%s', 'now')
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: UpdateSessionCompaction :one
-- Writes the compaction pointers, and the token counters when given,
-- leaving title, cost and todos to their own writers.
UPDATE sessions
SET
    compaction_summary = sqlc.narg(compaction_summary),
    compaction_boundary_id = sqlc.narg(compaction_boundary_id),
    compaction_aged_id = sqlc.narg(compaction_aged_id),
    summary_message_id = sqlc.narg(summary_message_id),
    prompt_tokens = COALESCE(sqlc.narg(prompt_tokens), prompt_tokens),
    completion_tokens = COALESCE(sqlc.narg(completion_tokens), completion_tokens),
    updated_at = strftime('%s', 'now')
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: UpdateSessionTitleAndCost :exec
-- Sets the title and adds the titling request's cost, leaving the token
-- counters to the coding requests whose context size they measure.
UPDATE sessions
SET
    title = ?,
    cost = cost + ?,
    updated_at = strftime('%s', 'now')
WHERE id = ?;

-- name: AddSessionCost :execrows
UPDATE sessions
SET
    cost = cost + ?,
    updated_at = strftime('%s', 'now')
WHERE id = ?;


-- name: RenameSession :execrows
UPDATE sessions
SET
    title = ?
WHERE id = ?;

-- name: DeleteSessions :exec
DELETE FROM sessions
WHERE id IN (sqlc.slice(ids));
-- name: UpdateSessionGoal :execrows
UPDATE sessions
SET goal = ?
WHERE id = ?;
