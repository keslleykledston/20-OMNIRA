-- Rollback of 000255. An intent is a short-lived confirmation (minutes): it holds no content and no secret, and losing it only asks the person to preview again, so the
-- table is dropped. The switch's key leaves group_ops_flag's closed list (the previous version of the function is restored).
SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS erp_write_intents;
DROP FUNCTION IF EXISTS erp_write_intents_guard();
CREATE OR REPLACE FUNCTION group_ops_flag(p_tenant UUID, p_key TEXT) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_key IN ('inbox_group_views', 'group_reply_obligations', 'group_lifecycle_policy', 'group_case_subjects')
     AND COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = p_tenant AND e.capability = p_key), false)
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant))
$$;
