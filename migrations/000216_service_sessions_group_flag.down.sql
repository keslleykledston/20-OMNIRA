-- Rollback of 000216: the 000212 guard and helpers exactly, then the column and its trigger go. Nothing is lost (the column is derived).
CREATE OR REPLACE FUNCTION service_session_is_group(p_tenant UUID, p_session UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_session IS NOT NULL AND EXISTS (
    SELECT 1 FROM public.service_sessions s
    JOIN public.conversations c ON c.tenant_id = s.tenant_id AND c.id = s.conversation_id
    WHERE s.tenant_id = p_tenant AND s.id = p_session AND c.wa_group_id IS NOT NULL)
$$;

ALTER POLICY service_sessions_group_guard ON service_sessions
  USING (conversation_id IS NULL OR group_conversation_readable(tenant_id) OR NOT conversation_is_group(tenant_id, conversation_id));

DROP TRIGGER service_sessions_set_in_group_conversation_trg ON service_sessions;
DROP FUNCTION service_sessions_set_in_group_conversation();
ALTER TABLE service_sessions DROP COLUMN in_group_conversation;

CREATE OR REPLACE FUNCTION group_conversation_readable(p_tenant UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT public.is_system_admin()
      OR (NOT public.ctx_acting_present() AND public.acting_hub() IS NULL
          AND COALESCE(public.actor_has_permission(p_tenant, public.current_user_id(), 'group.read'), false))
$$;
