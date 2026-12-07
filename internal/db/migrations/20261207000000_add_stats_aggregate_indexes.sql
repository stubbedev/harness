-- +goose Up
-- +goose StatementBegin
-- Stats aggregates read the assistant rows only. The usage-by-model
-- query groups them by model and provider; the response-time query
-- averages finished_at - created_at over those that finished. Both
-- indexes are partial on the assistant rows, so they hold a fraction of
-- the table and inserts of user messages do not touch them.
--
-- role stays out of the usage index columns: the partial predicate
-- already restricts the index to assistant rows, and leaving it out lets
-- (model, provider) order the GROUP BY so no temp B-tree is needed.
CREATE INDEX IF NOT EXISTS idx_messages_assistant_model_provider
ON messages (model, provider) WHERE role = 'assistant';

-- Every column the response-time average reads is in the index, so the
-- aggregate is answered from the index and never fetches a row.
CREATE INDEX IF NOT EXISTS idx_messages_assistant_finished
ON messages (finished_at, created_at) WHERE role = 'assistant' AND finished_at IS NOT NULL;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
DROP INDEX IF EXISTS idx_messages_assistant_model_provider;
DROP INDEX IF EXISTS idx_messages_assistant_finished;
-- +goose StatementEnd
