-- Rollback of 000230. With real data the path is a FORWARD FIX, not this down (docs/architecture/K3G-CRM-INTEGRATION.md §6): the column ties CRM
-- tickets to their demands and the events table is the history the timeline shows; dropping them would silently lose both. So the down REFUSES while
-- any ticket belongs to a demand or any CRM status change was recorded, and only runs on a database where nothing used them yet.
DO $guard$
BEGIN
  IF EXISTS (SELECT 1 FROM tickets WHERE service_case_id IS NOT NULL) THEN
    RAISE EXCEPTION '000230 down: tickets belong to demands (service_case_id); use a forward fix instead';
  END IF;
  IF EXISTS (SELECT 1 FROM ticket_external_status_events) THEN
    RAISE EXCEPTION '000230 down: CRM status changes were recorded (ticket_external_status_events); use a forward fix instead';
  END IF;
END $guard$;

DROP INDEX IF EXISTS tickets_external_poll_due_idx;
ALTER TABLE tickets DROP COLUMN IF EXISTS external_poll_next_at;
ALTER TABLE tickets DROP COLUMN IF EXISTS external_poll_failures;
DROP TABLE IF EXISTS ticket_external_status_events;
DROP POLICY IF EXISTS tickets_insert_case_delegated ON tickets;
DROP FUNCTION IF EXISTS case_in_conversation(UUID, UUID, UUID);
DROP TRIGGER IF EXISTS tickets_service_case_frozen ON tickets;
DROP FUNCTION IF EXISTS tickets_service_case_frozen();
DROP INDEX IF EXISTS tickets_service_case_uq;
ALTER TABLE tickets DROP CONSTRAINT IF EXISTS tickets_service_case_topic_scoped;
ALTER TABLE tickets DROP CONSTRAINT IF EXISTS tickets_service_case_fk;
ALTER TABLE tickets DROP COLUMN IF EXISTS service_case_id;
