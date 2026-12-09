-- Rollback of 000235. With real data the path is a FORWARD FIX, not this down: the rows are the only record of which files were sent to which CRM follow-up
-- and whether the outcome is still uncertain. So the down REFUSES while any file row, or any attempt that carries files or a person's decision, exists.
DO $guard$
BEGIN
  IF EXISTS (SELECT 1 FROM ticket_external_followup_files) THEN
    RAISE EXCEPTION '000235 down: files were sent to CRM follow-ups (ticket_external_followup_files); use a forward fix instead';
  END IF;
  IF EXISTS (SELECT 1 FROM ticket_external_note_attempts WHERE attachment_count > 0 OR message_count > 0 OR manual_resolution IS NOT NULL) THEN
    RAISE EXCEPTION '000235 down: follow-up attempts carry files, selected messages or a manual resolution; use a forward fix instead';
  END IF;
END $guard$;

DROP TABLE IF EXISTS ticket_external_followup_files;
ALTER TABLE ticket_external_note_attempts
  DROP CONSTRAINT IF EXISTS ticket_external_note_attempts_resolution_chk,
  DROP COLUMN IF EXISTS resolved_at,
  DROP COLUMN IF EXISTS resolved_by_user_id,
  DROP COLUMN IF EXISTS manual_resolution,
  DROP COLUMN IF EXISTS attachment_count,
  DROP COLUMN IF EXISTS message_count;
