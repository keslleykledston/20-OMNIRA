-- Refused while a reconciliation is recorded: dropping the columns would erase who decided what about a provider write.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM ticket_external_create_attempts WHERE reconciled_at IS NOT NULL) THEN
    RAISE EXCEPTION '000223 down refused: reconciled ticket create attempts exist (their who/when/why would be lost)';
  END IF;
END $$;
DROP FUNCTION IF EXISTS ticket_create_attempts_stuck(INTERVAL);
DROP INDEX IF EXISTS ticket_external_create_attempts_reconciliation_key_uq;
ALTER TABLE ticket_external_create_attempts
  DROP CONSTRAINT IF EXISTS ticket_external_create_attempts_reconciliation_complete,
  DROP COLUMN IF EXISTS reconciliation_note,
  DROP COLUMN IF EXISTS reconciliation_request_hash,
  DROP COLUMN IF EXISTS reconciliation_verified,
  DROP COLUMN IF EXISTS reconciliation_key,
  DROP COLUMN IF EXISTS reconciled_from_state,
  DROP COLUMN IF EXISTS reconciled_at,
  DROP COLUMN IF EXISTS reconciled_by;
