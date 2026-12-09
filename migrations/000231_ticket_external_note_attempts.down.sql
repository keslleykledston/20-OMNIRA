-- Rollback of 000231. With real data the path is a FORWARD FIX, not this down: the rows are the only record of who sent which note to which CRM ticket and whether the
-- outcome is still uncertain. So the down REFUSES while any attempt exists, and only runs on a database where nothing used it yet.
DO $guard$
BEGIN
  IF EXISTS (SELECT 1 FROM ticket_external_note_attempts) THEN
    RAISE EXCEPTION '000231 down: notes were sent to CRM tickets (ticket_external_note_attempts); use a forward fix instead';
  END IF;
END $guard$;

DROP TABLE IF EXISTS ticket_external_note_attempts;
