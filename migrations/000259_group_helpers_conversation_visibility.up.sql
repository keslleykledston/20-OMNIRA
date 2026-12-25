-- 000259_group_helpers_conversation_visibility.up.sql — group-operations. The SECURITY DEFINER helpers of 000253-000258 checked that the caller belongs to the company, not that
-- they see the CONVERSATION asked about: a queue-restricted Hub delegate, or a member without group.read, who knew the ids got a boolean, a timestamp or a queue's calendar.
-- conversation_visible_to_caller() asks the question to the RLS of `conversations` itself instead of copying its policies: it is owned by omnira_app (no superuser, no BYPASSRLS),
-- so even when a helper owned by the migration role calls it, the SELECT runs under the policies of the caller's session. A superuser maintenance session is not a caller to protect against.
SET LOCAL lock_timeout = '5s';

CREATE FUNCTION conversation_visible_to_caller(p_tenant UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM public.conversations c WHERE c.tenant_id = p_tenant AND c.id = p_conversation)
      OR EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolname = session_user AND r.rolsuper)
$$;
ALTER FUNCTION conversation_visible_to_caller(UUID, UUID) OWNER TO omnira_app;
REVOKE ALL ON FUNCTION conversation_visible_to_caller(UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION conversation_visible_to_caller(UUID, UUID) TO omnira_app;

CREATE OR REPLACE FUNCTION service_case_in_conversation(p_tenant UUID, p_case UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT CASE WHEN (p_case IS NOT NULL AND p_conversation IS NOT NULL AND (
    EXISTS (SELECT 1 FROM public.service_cases c WHERE c.tenant_id = p_tenant AND c.id = p_case AND c.conversation_id = p_conversation)
    OR EXISTS (SELECT 1 FROM public.service_cases c JOIN public.service_sessions s ON s.tenant_id = c.tenant_id AND s.id = c.origin_session_id
            WHERE c.tenant_id = p_tenant AND c.id = p_case AND s.conversation_id = p_conversation)
    OR EXISTS (SELECT 1 FROM public.service_case_sessions l JOIN public.service_sessions s ON s.tenant_id = l.tenant_id AND s.id = l.session_id
               WHERE l.tenant_id = p_tenant AND l.case_id = p_case AND s.conversation_id = p_conversation))) THEN public.conversation_visible_to_caller(p_tenant, p_conversation) ELSE false END
$$;

CREATE OR REPLACE FUNCTION topic_in_conversation(p_tenant UUID, p_topic UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT CASE WHEN (p_topic IS NOT NULL AND p_conversation IS NOT NULL
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant)
          OR EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolname = session_user AND r.rolsuper))
     AND (EXISTS (SELECT 1 FROM public.topic_threads t WHERE t.tenant_id = p_tenant AND t.id = p_topic AND t.origin_conversation_id = p_conversation)
          OR EXISTS (SELECT 1 FROM public.topic_conversation_links l WHERE l.tenant_id = p_tenant AND l.topic_thread_id = p_topic AND l.conversation_id = p_conversation))) THEN public.conversation_visible_to_caller(p_tenant, p_conversation) ELSE false END
$$;

CREATE OR REPLACE FUNCTION message_created_at_in_conversation(p_tenant UUID, p_conversation UUID, p_message UUID) RETURNS TIMESTAMPTZ
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT m.created_at FROM public.messages m
   WHERE m.tenant_id = p_tenant AND m.conversation_id = p_conversation AND m.id = p_message AND NOT m.private
     AND public.conversation_visible_to_caller(p_tenant, p_conversation)
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant)
          -- a SUPERUSER connection (migrations, maintenance) is no caller to protect against: the application role omnira_app is not a superuser and never reaches this branch
          OR EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolname = session_user AND r.rolsuper))
$$;

CREATE OR REPLACE FUNCTION group_open_subject_pending(p_tenant UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_conversation IS NOT NULL AND public.group_ops_flag(p_tenant, 'group_case_subjects') AND public.conversation_visible_to_caller(p_tenant, p_conversation) AND (
    EXISTS (SELECT 1 FROM public.service_cases sc WHERE sc.tenant_id = p_tenant AND sc.conversation_id = p_conversation
             AND sc.status IN ('open', 'investigating') AND sc.classification IS NULL)
    OR EXISTS (SELECT 1 FROM public.service_sessions ss JOIN public.service_cases sc ON sc.tenant_id = ss.tenant_id AND sc.origin_session_id = ss.id
                WHERE ss.tenant_id = p_tenant AND ss.conversation_id = p_conversation AND sc.status IN ('open', 'investigating') AND sc.classification IS NULL)
    OR EXISTS (SELECT 1 FROM public.service_sessions ss JOIN public.service_case_sessions sl ON sl.tenant_id = ss.tenant_id AND sl.session_id = ss.id
                JOIN public.service_cases sc ON sc.tenant_id = sl.tenant_id AND sc.id = sl.case_id
                WHERE ss.tenant_id = p_tenant AND ss.conversation_id = p_conversation AND sc.status IN ('open', 'investigating') AND sc.classification IS NULL))
$$;

CREATE OR REPLACE FUNCTION group_calendar_spec(p_tenant UUID, p_conversation UUID, p_queue UUID) RETURNS JSONB
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  WITH allowed AS (
    SELECT COALESCE(q.calendar_id, s.calendar_id, t.default_calendar_id) AS cal
      FROM public.queues q
      LEFT JOIN public.sectors s ON s.tenant_id = q.tenant_id AND s.id = q.sector_id
      JOIN public.tenants t ON t.id = q.tenant_id
     WHERE q.tenant_id = p_tenant AND q.id = p_queue
       AND public.group_ops_flag(p_tenant, 'group_case_subjects')
       AND public.conversation_is_group(p_tenant, p_conversation)
       AND public.conversation_visible_to_caller(p_tenant, p_conversation)
       AND (EXISTS (SELECT 1 FROM public.conversations c WHERE c.tenant_id = p_tenant AND c.id = p_conversation AND c.queue_id = p_queue)
            OR EXISTS (SELECT 1 FROM public.service_cases sc WHERE sc.tenant_id = p_tenant AND sc.assigned_team_id = p_queue AND public.service_case_in_conversation(p_tenant, sc.id, p_conversation)))
  )
  SELECT CASE WHEN a.cal IS NULL THEN jsonb_build_object('none', true)
         ELSE (SELECT jsonb_build_object('timezone', c.timezone, 'kind', c.kind, 'weekly', c.weekly,
                  'exceptions', COALESCE((SELECT jsonb_agg(jsonb_build_object('name', e.name, 'from', e.from_date::text, 'to', e.to_date::text, 'closed', e.closed, 'intervals', e.intervals) ORDER BY e.from_date, e.id)
                                            FROM public.calendar_exceptions e WHERE e.tenant_id = p_tenant AND e.calendar_id = c.id), '[]'::jsonb),
                  'holidays', COALESCE((SELECT jsonb_agg(jsonb_build_object('name', h.name, 'date', h.on_date::text, 'intervals', h.intervals) ORDER BY h.on_date)
                                          FROM public.calendar_holidays h WHERE h.tenant_id = p_tenant AND h.calendar_id = c.id), '[]'::jsonb),
                  'suspensions', COALESCE((SELECT jsonb_agg(jsonb_build_object('from', x.starts_at, 'to', x.ends_at) ORDER BY x.starts_at, x.id)
                                             FROM public.calendar_suspensions x WHERE x.tenant_id = p_tenant AND x.calendar_id = c.id AND x.ends_at > now() - interval '30 days'), '[]'::jsonb))
                 FROM public.calendars c WHERE c.tenant_id = p_tenant AND c.id = a.cal) END
    FROM allowed a
$$;
