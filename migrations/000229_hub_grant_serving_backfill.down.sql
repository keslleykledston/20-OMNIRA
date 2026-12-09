-- Rollback of 000229: back to the schema of 000228 with the SAME access. A grant whose keys are still exactly what the backfill wrote gets '{}' back
-- (the Hub inbox serves it as before: it never looked at keys); a grant whose keys a person wrote afterwards keeps them (an explicit decision:
-- every write by the panel, hubctl or the review clears serving_backfilled_keys, even when it lands on the same keys).
UPDATE effective_access_grants SET permissions = '{}', grant_version = grant_version + 1, updated_at = now()
 WHERE serving_backfilled_keys IS NOT NULL AND permissions = serving_backfilled_keys;
DROP FUNCTION tenant_internal_contact_ids(UUID);
DROP FUNCTION hub_backfill_legacy_serving();
DROP FUNCTION hub_panel_mode_keys(BOOLEAN);
DROP FUNCTION hub_legacy_serving_keys(BOOLEAN);
ALTER TABLE effective_access_grants
  DROP COLUMN serving_backfilled_keys,
  DROP COLUMN serving_review_marked_at,
  DROP COLUMN serving_review_withheld,
  DROP COLUMN serving_review_pending;
