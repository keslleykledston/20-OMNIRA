-- Reconciliation ACTION for a stuck external (ERP) ticket create attempt (docs/product/AUDIT-CRM-AUTOMATION-INSTALL-API.md, priority 1;
-- ADR-0013 addendum). An attempt whose provider write may have happened (outcome_unknown, or in_flight long after any provider call could
-- still be running) blocks a new external create for the same local ticket (000048) and nothing but a database edit could clear it. A
-- person with ticket.reconcile now records what they verified in the ERP: the ticket exists (confirmed_success + the external id they
-- typed) or it was not created (confirmed_failure, which 000048 already excludes, so a new attempt is allowed). Never a re-send.
--
-- Who/when/why/how lives on the row itself (and in audit_events). reconciliation_key is the Idempotency-Key of the ACTION: one key, one
-- action, tenant-wide, so a replay is recognised and a different action under the same key is refused. reconciliation_request_hash is the
-- SHA-256 of the canonical request (resolution, external id, note): the same key with any other body is refused, not replayed.
ALTER TABLE ticket_external_create_attempts
  ADD COLUMN reconciled_by UUID REFERENCES users(id) ON DELETE RESTRICT,
  ADD COLUMN reconciled_at TIMESTAMPTZ,
  ADD COLUMN reconciled_from_state TEXT CHECK (reconciled_from_state IN ('in_flight', 'outcome_unknown')),
  ADD COLUMN reconciliation_key TEXT CHECK (reconciliation_key ~ '^[A-Za-z0-9._:-]{8,128}$'),
  ADD COLUMN reconciliation_verified BOOLEAN,
  ADD COLUMN reconciliation_request_hash TEXT CHECK (reconciliation_request_hash ~ '^[0-9a-f]{64}$'),
  ADD COLUMN reconciliation_note TEXT CHECK (char_length(reconciliation_note) <= 500),
  ADD CONSTRAINT ticket_external_create_attempts_reconciliation_complete CHECK (
    (reconciled_at IS NULL AND reconciled_by IS NULL AND reconciled_from_state IS NULL AND reconciliation_key IS NULL AND reconciliation_verified IS NULL
     AND reconciliation_request_hash IS NULL)
    OR (reconciled_at IS NOT NULL AND reconciled_by IS NOT NULL AND reconciled_from_state IS NOT NULL AND reconciliation_key IS NOT NULL
        AND reconciliation_verified IS NOT NULL AND reconciliation_request_hash IS NOT NULL AND state IN ('confirmed_success', 'confirmed_failure')));

CREATE UNIQUE INDEX ticket_external_create_attempts_reconciliation_key_uq
  ON ticket_external_create_attempts(tenant_id, reconciliation_key) WHERE reconciliation_key IS NOT NULL;

-- Operational signal (worker /metrics): how many attempts are stuck right now, across every tenant, as counts only — never a tenant, ticket
-- or conversation id. Runs with the owner's rights because the worker has no tenant session; returns aggregates and nothing else.
CREATE FUNCTION ticket_create_attempts_stuck(p_stale INTERVAL, OUT outcome_unknown BIGINT, OUT in_flight_stale BIGINT, OUT oldest_seconds DOUBLE PRECISION)
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
AS $$ SELECT count(*) FILTER (WHERE state = 'outcome_unknown'),
              count(*) FILTER (WHERE state = 'in_flight' AND updated_at < now() - p_stale),
              COALESCE(EXTRACT(EPOCH FROM now() - min(updated_at) FILTER (WHERE state = 'outcome_unknown' OR (state = 'in_flight' AND updated_at < now() - p_stale))), 0)
         FROM ticket_external_create_attempts WHERE state IN ('in_flight', 'outcome_unknown') $$;
REVOKE ALL ON FUNCTION ticket_create_attempts_stuck(INTERVAL) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION ticket_create_attempts_stuck(INTERVAL) TO omnira_app;
