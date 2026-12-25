-- Rollback of 000257. A case tied directly to a conversation (conversation_id) is a record of the team's work: the down REFUSES while any exists (forward fix instead). The code
-- rollback alone is safe: the new column is ignored by the previous version.
DO $guard$
BEGIN
  IF EXISTS (SELECT 1 FROM service_cases WHERE conversation_id IS NOT NULL) THEN
    RAISE EXCEPTION '000257 down: service_cases tied directly to a conversation exist; use a forward fix instead';
  END IF;
END $guard$;
SET LOCAL lock_timeout = '5s';
DROP FUNCTION IF EXISTS group_calendar_spec(UUID, UUID, UUID);
DROP TRIGGER IF EXISTS service_cases_subject_created_realtime_trg ON service_cases;
DROP FUNCTION IF EXISTS service_cases_subject_created_realtime();
ALTER POLICY service_cases_acting_scope ON service_cases
  USING (acting_hub() IS NULL OR (tenant_id = acting_tenant() AND (
           service_session_visible(tenant_id, origin_session_id)
           OR EXISTS (SELECT 1 FROM service_case_sessions l WHERE l.tenant_id = service_cases.tenant_id AND l.case_id = service_cases.id AND service_session_visible(l.tenant_id, l.session_id)))));
ALTER POLICY service_cases_group_guard ON service_cases
  USING ((SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[]))
         OR NOT (service_session_is_group(tenant_id, origin_session_id) OR service_case_links_group(tenant_id, id)));
CREATE OR REPLACE FUNCTION service_case_is_group(p_tenant UUID, p_case UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_case IS NOT NULL AND (
       EXISTS (SELECT 1 FROM public.service_cases sc
               WHERE sc.tenant_id = p_tenant AND sc.id = p_case AND public.service_session_is_group(sc.tenant_id, sc.origin_session_id))
    OR public.service_case_links_group(p_tenant, p_case))
$$;
CREATE OR REPLACE FUNCTION case_in_conversation(p_tenant UUID, p_case UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE
SET search_path = pg_catalog, public, pg_temp
AS $$ SELECT EXISTS (SELECT 1 FROM service_case_sessions cs JOIN service_sessions s ON s.tenant_id = cs.tenant_id AND s.id = cs.session_id
                      WHERE cs.tenant_id = p_tenant AND cs.case_id = p_case AND s.conversation_id = p_conversation) $$;
CREATE OR REPLACE FUNCTION service_case_in_conversation(p_tenant UUID, p_case UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_case IS NOT NULL AND p_conversation IS NOT NULL AND (
    EXISTS (SELECT 1 FROM public.service_cases c JOIN public.service_sessions s ON s.tenant_id = c.tenant_id AND s.id = c.origin_session_id
            WHERE c.tenant_id = p_tenant AND c.id = p_case AND s.conversation_id = p_conversation)
    OR EXISTS (SELECT 1 FROM public.service_case_sessions l JOIN public.service_sessions s ON s.tenant_id = l.tenant_id AND s.id = l.session_id
               WHERE l.tenant_id = p_tenant AND l.case_id = p_case AND s.conversation_id = p_conversation))
$$;
DROP TRIGGER IF EXISTS service_cases_conversation_guard_trg ON service_cases;
DROP FUNCTION IF EXISTS service_cases_conversation_guard();
DROP INDEX IF EXISTS service_cases_conversation_idx;
ALTER TABLE service_cases DROP CONSTRAINT IF EXISTS service_cases_conversation_fk;
ALTER TABLE service_cases DROP COLUMN IF EXISTS conversation_id;
CREATE OR REPLACE FUNCTION message_created_at_in_conversation(p_tenant UUID, p_conversation UUID, p_message UUID) RETURNS TIMESTAMPTZ
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT m.created_at FROM public.messages m WHERE m.tenant_id = p_tenant AND m.conversation_id = p_conversation AND m.id = p_message AND NOT m.private
$$;
CREATE OR REPLACE FUNCTION group_ops_flag(p_tenant UUID, p_key TEXT) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_key IN ('inbox_group_views', 'group_reply_obligations', 'group_lifecycle_policy', 'group_case_subjects', 'group_erp_central', 'group_copilot_subjects')
     AND COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = p_tenant AND e.capability = p_key), false)
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant))
$$;
