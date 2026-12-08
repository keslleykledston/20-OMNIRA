DROP TABLE IF EXISTS ticket_external_status_events;
DROP POLICY IF EXISTS tickets_insert_case_delegated ON tickets;
DROP FUNCTION IF EXISTS case_in_conversation(UUID, UUID, UUID);
DROP TRIGGER IF EXISTS tickets_service_case_frozen ON tickets;
DROP FUNCTION IF EXISTS tickets_service_case_frozen();
DROP INDEX IF EXISTS tickets_service_case_uq;
ALTER TABLE tickets DROP CONSTRAINT IF EXISTS tickets_service_case_topic_scoped;
ALTER TABLE tickets DROP CONSTRAINT IF EXISTS tickets_service_case_fk;
ALTER TABLE tickets DROP COLUMN IF EXISTS service_case_id;
