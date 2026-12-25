-- Rollback of 000254. Evidence links, classifications and demand targets are the team's own records: with real rows the path is a FORWARD FIX, so the down REFUSES while
-- any of them exists. The rollback of the code alone is safe and loses nothing: the new columns and the table are ignored by the previous version.
DO $guard$
BEGIN
  IF EXISTS (SELECT 1 FROM service_case_message_links) THEN
    RAISE EXCEPTION '000254 down: service_case_message_links holds rows; use a forward fix instead';
  END IF;
  IF EXISTS (SELECT 1 FROM service_cases WHERE classification IS NOT NULL) THEN
    RAISE EXCEPTION '000254 down: occurrences carry a classification; use a forward fix instead';
  END IF;
  IF EXISTS (SELECT 1 FROM sla_policies WHERE demand_seconds IS NOT NULL) THEN
    RAISE EXCEPTION '000254 down: sla_policies carry a demand target; use a forward fix instead';
  END IF;
END $guard$;
SET LOCAL lock_timeout = '5s';
DROP TRIGGER IF EXISTS service_cases_subject_realtime_trg ON service_cases;
DROP TRIGGER IF EXISTS service_cases_classification_guard_trg ON service_cases;
DROP TRIGGER IF EXISTS group_reply_obligations_scope_trg ON group_reply_obligations;
DROP TABLE IF EXISTS service_case_message_links;
DROP FUNCTION IF EXISTS service_case_message_links_guard();
DROP FUNCTION IF EXISTS service_case_message_links_realtime();
DROP FUNCTION IF EXISTS service_cases_subject_realtime();
DROP FUNCTION IF EXISTS service_cases_classification_guard();
DROP FUNCTION IF EXISTS group_reply_obligations_scope();
DROP FUNCTION IF EXISTS service_case_message_in_scope(UUID, UUID, UUID);
DROP FUNCTION IF EXISTS group_case_sla_policy(UUID, UUID);
DROP FUNCTION IF EXISTS topic_in_conversation(UUID, UUID, UUID);
DROP FUNCTION IF EXISTS service_case_in_conversation(UUID, UUID, UUID);
ALTER TABLE service_cases DROP COLUMN IF EXISTS classification;
ALTER TABLE sla_policies DROP CONSTRAINT IF EXISTS sla_policies_one_metric_check;
ALTER TABLE sla_policies DROP COLUMN IF EXISTS demand_seconds;
ALTER TABLE sla_policies ADD CONSTRAINT sla_policies_check1
  CHECK (first_response_seconds IS NOT NULL OR queue_wait_seconds IS NOT NULL OR assignment_seconds IS NOT NULL OR resolution_seconds IS NOT NULL);
-- the switch list goes back to the three keys of 000253 (a company's decision on group_case_subjects stays in tenant_entitlements, ignored)
CREATE OR REPLACE FUNCTION group_ops_flag(p_tenant UUID, p_key TEXT) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_key IN ('inbox_group_views', 'group_reply_obligations', 'group_lifecycle_policy')
     AND COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = p_tenant AND e.capability = p_key), false)
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant))
$$;
