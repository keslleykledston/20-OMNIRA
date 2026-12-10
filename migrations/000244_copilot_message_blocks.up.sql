-- CP.09: structured parts of an assistant answer (ticket, ticket list, media analysis), built by the SERVER from what its tools returned (never from the model's text, never HTML),
-- validated against a closed schema before storing and again when read (internal/copilot/domain/blocks.go). Additive; old rows read as no blocks.
ALTER TABLE copilot_messages ADD COLUMN blocks JSONB NOT NULL DEFAULT '[]'::jsonb CHECK (pg_column_size(blocks) <= 16384);
