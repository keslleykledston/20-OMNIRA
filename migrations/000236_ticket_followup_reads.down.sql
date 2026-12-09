-- Rollback of 000236. The rows are the record of which CRM item a person confirmed as theirs (who, when). With such a decision the path is a FORWARD FIX, so the
-- down REFUSES while any row records a confirmation; the readings themselves (a verdict and a candidate) are reproducible by reading the CRM again.
DO $guard$
BEGIN
  IF EXISTS (SELECT 1 FROM ticket_external_followup_reads WHERE confirmed_at IS NOT NULL) THEN
    RAISE EXCEPTION '000236 down: a person confirmed a probable CRM match (ticket_external_followup_reads); use a forward fix instead';
  END IF;
END $guard$;

DROP TABLE IF EXISTS ticket_external_followup_reads;
