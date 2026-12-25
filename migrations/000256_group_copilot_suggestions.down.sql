-- Rollback of 000256. A suggestion is the team's own review trail (accepted / rejected / superseded): with real rows the path is a FORWARD FIX, so the down REFUSES while any
-- suggestion exists. The rollback of the code alone is safe and loses nothing: the new tables are ignored by the previous version. The queue and the watermark are
-- reproducible (the next message queues a job; a missing watermark restarts from the recent messages) and are dropped.
DO $guard$
BEGIN
  IF EXISTS (SELECT 1 FROM group_copilot_suggestions) THEN
    RAISE EXCEPTION '000256 down: group_copilot_suggestions holds rows; use a forward fix instead';
  END IF;
END $guard$;
SET LOCAL lock_timeout = '5s';
DROP TRIGGER IF EXISTS messages_group_copilot_enqueue ON messages;
DROP TABLE IF EXISTS group_copilot_suggestions;
DROP TABLE IF EXISTS group_copilot_watermarks;
DROP TABLE IF EXISTS group_copilot_jobs;
DROP FUNCTION IF EXISTS group_copilot_enqueue();
DROP FUNCTION IF EXISTS group_copilot_suggestions_realtime();
DROP FUNCTION IF EXISTS group_copilot_suggestions_guard();
CREATE OR REPLACE FUNCTION group_ops_flag(p_tenant UUID, p_key TEXT) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_key IN ('inbox_group_views', 'group_reply_obligations', 'group_lifecycle_policy', 'group_case_subjects', 'group_erp_central')
     AND COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = p_tenant AND e.capability = p_key), false)
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant))
$$;
