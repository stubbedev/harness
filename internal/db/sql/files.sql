-- name: GetFile :one
SELECT *
FROM files
WHERE id = ? LIMIT 1;

-- name: GetFilesByIDs :many
-- Reads the bodies of versions a caller picked out of the per-version
-- metadata, in one round trip rather than one query per version.
SELECT *
FROM files
WHERE id IN (sqlc.slice(ids));

-- name: GetFileByPathAndSession :one
SELECT *
FROM files
WHERE path = ? AND session_id = ?
ORDER BY version DESC, created_at DESC
LIMIT 1;

-- name: ListFilesBySessionWithChildren :many
-- Projects the per-version metadata only: the content blob of every
-- version is fetched by id where it is genuinely needed, so a session
-- switch does not read back megabytes of file bodies.
SELECT
    id,
    session_id,
    path,
    version,
    created_at,
    updated_at
FROM files
WHERE session_id = ?
   OR session_id IN (SELECT id FROM sessions WHERE parent_session_id = ?)
ORDER BY version ASC, created_at ASC;

-- name: CreateFile :one
-- A version the session already holds for the path inserts nothing and
-- returns no row, which callers read as a conflict.
INSERT INTO files (
    id,
    session_id,
    path,
    content,
    version,
    created_at,
    updated_at
) VALUES (
    ?, ?, ?, ?, ?, strftime('%s', 'now'), strftime('%s', 'now')
)
ON CONFLICT (path, session_id, version) DO NOTHING
RETURNING *;

-- name: CreateFileNextVersion :one
-- Inserts the path's next version, computed in the same statement so a
-- concurrent writer cannot take it in between.
INSERT INTO files (
    id,
    session_id,
    path,
    content,
    version,
    created_at,
    updated_at
)
SELECT
    sqlc.arg(id),
    sqlc.arg(session_id),
    sqlc.arg(path),
    sqlc.arg(content),
    COALESCE(MAX(f.version) + 1, 0),
    strftime('%s', 'now'),
    strftime('%s', 'now')
FROM files f
WHERE f.session_id = sqlc.arg(session_id)
  AND f.path = sqlc.arg(path)
RETURNING *;
