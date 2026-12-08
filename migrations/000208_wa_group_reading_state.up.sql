-- ADR-0015 addendum (reading state): `enabled=false` used to mean two different things — "nobody has decided
-- about this group yet" (autodiscovery, migration 000189, and every group the tenant's number simply belongs
-- to) and "an administrator turned this group off". Intake could not tell them apart, so the first message of
-- every new group was lost, and classifying/linking a group auto-enabled it whenever it was off — re-enabling
-- groups an administrator had deliberately excluded.
--
-- reading_state makes the three states explicit:
--   pending  — nobody decided yet. Messages are dropped exactly as before, unless the company has the
--              group_pending_capture entitlement (internal/entitlements, DEFAULT OFF), in which case intake
--              stores them so the history is there when someone classifies the group. Every consumer (AI
--              observer, intelligence jobs, group copilot, media/vision, SLA alert channel, external API)
--              keeps reading `enabled` groups only.
--   enabled  — an administrator enabled it (or classified/linked a pending group): stored and consumed.
--   excluded — an administrator turned it off: always dropped, never auto-enabled again by classify/link.
--
-- `enabled` stays (every existing reader uses it) and is kept coherent by a trigger instead of by every writer:
--   * a write that changes reading_state derives enabled = (reading_state = 'enabled');
--   * a legacy write that changes only enabled derives reading_state (true -> enabled, false -> excluded,
--     because the only code path that writes enabled=false is an administrator's disable);
--   * the CHECK below makes any incoherent row impossible, whatever the writer.
-- RLS is untouched: same table, same FORCE RLS policies (migration 000057).

ALTER TABLE wa_groups ADD COLUMN reading_state TEXT;

-- Backfill. 'excluded' needs proof that a person turned the group off: it was enabled at some point
-- (enabled_by is set only by an administrator's enable, the same guard migration 000197 relied on) or the
-- audit log has a group.disabled event for it (survives the enabling user being deleted, which nulls
-- enabled_by). Anything else that is off is 'pending' — which, with the entitlement OFF, behaves exactly
-- like today's disabled group.
UPDATE wa_groups g SET reading_state = CASE
    WHEN g.enabled THEN 'enabled'
    WHEN g.enabled_by IS NOT NULL THEN 'excluded'
    WHEN EXISTS (
      SELECT 1 FROM audit_events a
      WHERE a.tenant_id = g.tenant_id AND a.resource_type = 'wa_group' AND a.resource_id = g.id::text
        AND a.action = 'group.disabled'
    ) THEN 'excluded'
    ELSE 'pending'
  END;

-- SET NOT NULL fails the migration (instead of silently defaulting) if the backfill above did not see a row.
ALTER TABLE wa_groups
  ALTER COLUMN reading_state SET DEFAULT 'pending',
  ALTER COLUMN reading_state SET NOT NULL,
  ADD CONSTRAINT wa_groups_reading_state_values CHECK (reading_state IN ('pending', 'enabled', 'excluded')),
  ADD CONSTRAINT wa_groups_reading_state_matches_enabled CHECK ((reading_state = 'enabled') = enabled);

CREATE OR REPLACE FUNCTION wa_groups_sync_reading_state() RETURNS trigger
  LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    IF NEW.enabled THEN
      NEW.reading_state := 'enabled';
    ELSIF NEW.reading_state = 'enabled' THEN
      NEW.enabled := true;
    END IF;
    RETURN NEW;
  END IF;
  IF NEW.reading_state IS DISTINCT FROM OLD.reading_state THEN
    NEW.enabled := (NEW.reading_state = 'enabled');
  ELSIF NEW.enabled IS DISTINCT FROM OLD.enabled THEN
    NEW.reading_state := CASE WHEN NEW.enabled THEN 'enabled' ELSE 'excluded' END;
  END IF;
  RETURN NEW;
END;
$$;

CREATE TRIGGER wa_groups_sync_reading_state BEFORE INSERT OR UPDATE OF enabled, reading_state ON wa_groups
  FOR EACH ROW EXECUTE FUNCTION wa_groups_sync_reading_state();
