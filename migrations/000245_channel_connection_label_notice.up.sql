-- ADR-0063 (fatias 2 e 3): a company tells its channels apart by a label of its own, and a connection remembers WHY it was stopped when
-- a different WhatsApp number was paired on it (the number a connection was first paired with is its identity: history and groups hang
-- from it). Additive; existing rows read as no label and no notice. No policy change: both columns ride the row's existing tenant/hub
-- policies (migrations 000010 and 000103).
ALTER TABLE channel_connections
    ADD COLUMN label  TEXT NOT NULL DEFAULT '' CHECK (char_length(label) <= 60),
    ADD COLUMN notice TEXT NOT NULL DEFAULT '' CHECK (notice IN ('', 'number_mismatch'));
