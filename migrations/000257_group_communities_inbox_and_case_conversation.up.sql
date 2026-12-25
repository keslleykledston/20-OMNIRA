-- 000257_group_communities_inbox_and_case_conversation.up.sql — group-operations F8 (ADR-0061 / ADR-0062) + gaps of F1-F7. Additive; every behaviour change is behind a company switch.
--
-- 1. group_ops_flag(): the closed list of keys gains group_communities_inbox (CREATE OR REPLACE; same signature and grants).
-- 2. message_created_at_in_conversation() (000253, B5): it was SECURITY DEFINER with no check of the CALLER, so anybody who knew three UUIDs could ask "does this message exist in that
--    company's conversation?" and get its timestamp. It now answers only to the same callers group_ops_flag answers to (system, a Hub delegate acting for THAT company, an active
--    member of it, a Hub reach, or a superuser maintenance connection); everybody else gets NULL. The triggers that use it run in the caller's own session, so they are unaffected.
-- 3. service_cases.conversation_id (B1): a SUBJECT of a group may be born without a service session (the lifecycle policy of F1 refuses sessions in a group). The occurrence is then tied
--    directly to the group conversation. Set once at insert, only for a GROUP conversation, never changed. Every place that recognises "this case belongs to this conversation" learns it:
--    service_case_in_conversation (000254), case_in_conversation (000233), service_case_is_group (000212), the group guard and the Hub's acting scope of service_cases.
-- 4. Realtime: a new occurrence tied directly to a group conversation emits conversation_updated (reason 'case'), only for companies with group_case_subjects ON.
SET LOCAL lock_timeout = '5s';

-- ------------------------------------------------------------------------------------------------------------------------ 1. switch
CREATE OR REPLACE FUNCTION group_ops_flag(p_tenant UUID, p_key TEXT) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_key IN ('inbox_group_views', 'group_reply_obligations', 'group_lifecycle_policy', 'group_case_subjects', 'group_erp_central', 'group_copilot_subjects', 'group_communities_inbox')
     AND COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = p_tenant AND e.capability = p_key), false)
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant))
$$;

-- ------------------------------------------------------------------------------------------------------------------------ 2. B5
CREATE OR REPLACE FUNCTION message_created_at_in_conversation(p_tenant UUID, p_conversation UUID, p_message UUID) RETURNS TIMESTAMPTZ
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT m.created_at FROM public.messages m
   WHERE m.tenant_id = p_tenant AND m.conversation_id = p_conversation AND m.id = p_message AND NOT m.private
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant)
          -- a SUPERUSER connection (migrations, maintenance) is no caller to protect against: the application role omnira_app is not a superuser and never reaches this branch
          OR EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolname = session_user AND r.rolsuper))
$$;

-- ------------------------------------------------------------------------------------------------------------------------ 3. B1
ALTER TABLE service_cases ADD COLUMN conversation_id UUID;
ALTER TABLE service_cases ADD CONSTRAINT service_cases_conversation_fk FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations (tenant_id, id);
CREATE INDEX service_cases_conversation_idx ON service_cases (tenant_id, conversation_id, opened_at DESC, id DESC) WHERE conversation_id IS NOT NULL;

-- only a GROUP conversation, and never changed (the identity of a case does not move)
CREATE FUNCTION service_cases_conversation_guard() RETURNS TRIGGER
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF TG_OP = 'UPDATE' THEN
    IF NEW.conversation_id IS DISTINCT FROM OLD.conversation_id THEN
      RAISE EXCEPTION 'the conversation of a case never changes' USING ERRCODE = '23514';
    END IF;
    RETURN NEW;
  END IF;
  IF NEW.conversation_id IS NOT NULL AND NOT public.conversation_is_group(NEW.tenant_id, NEW.conversation_id) THEN
    RAISE EXCEPTION 'a case is tied directly only to a group conversation' USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER service_cases_conversation_guard_trg BEFORE INSERT OR UPDATE OF conversation_id ON service_cases
  FOR EACH ROW EXECUTE FUNCTION service_cases_conversation_guard();

CREATE OR REPLACE FUNCTION service_case_in_conversation(p_tenant UUID, p_case UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_case IS NOT NULL AND p_conversation IS NOT NULL AND (
    EXISTS (SELECT 1 FROM public.service_cases c WHERE c.tenant_id = p_tenant AND c.id = p_case AND c.conversation_id = p_conversation)
    OR EXISTS (SELECT 1 FROM public.service_cases c JOIN public.service_sessions s ON s.tenant_id = c.tenant_id AND s.id = c.origin_session_id
            WHERE c.tenant_id = p_tenant AND c.id = p_case AND s.conversation_id = p_conversation)
    OR EXISTS (SELECT 1 FROM public.service_case_sessions l JOIN public.service_sessions s ON s.tenant_id = l.tenant_id AND s.id = l.session_id
               WHERE l.tenant_id = p_tenant AND l.case_id = p_case AND s.conversation_id = p_conversation))
$$;

CREATE OR REPLACE FUNCTION case_in_conversation(p_tenant UUID, p_case UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE
SET search_path = pg_catalog, public, pg_temp
AS $$ SELECT EXISTS (SELECT 1 FROM service_case_sessions cs JOIN service_sessions s ON s.tenant_id = cs.tenant_id AND s.id = cs.session_id
                      WHERE cs.tenant_id = p_tenant AND cs.case_id = p_case AND s.conversation_id = p_conversation)
           OR EXISTS (SELECT 1 FROM service_cases c WHERE c.tenant_id = p_tenant AND c.id = p_case AND c.conversation_id = p_conversation) $$;

CREATE OR REPLACE FUNCTION service_case_is_group(p_tenant UUID, p_case UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_case IS NOT NULL AND (
       EXISTS (SELECT 1 FROM public.service_cases sc
               WHERE sc.tenant_id = p_tenant AND sc.id = p_case
                 AND (public.service_session_is_group(sc.tenant_id, sc.origin_session_id) OR public.conversation_is_group(sc.tenant_id, sc.conversation_id)))
    OR public.service_case_links_group(p_tenant, p_case))
$$;

ALTER POLICY service_cases_group_guard ON service_cases
  USING ((SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[]))
         OR NOT (service_session_is_group(tenant_id, origin_session_id) OR conversation_is_group(tenant_id, conversation_id) OR service_case_links_group(tenant_id, id)));

ALTER POLICY service_cases_acting_scope ON service_cases
  USING (acting_hub() IS NULL OR (tenant_id = acting_tenant() AND (
           service_session_visible(tenant_id, origin_session_id)
           OR service_conversation_visible(tenant_id, conversation_id)
           OR EXISTS (SELECT 1 FROM service_case_sessions l WHERE l.tenant_id = service_cases.tenant_id AND l.case_id = service_cases.id AND service_session_visible(l.tenant_id, l.session_id)))));

-- ------------------------------------------------------------------------------------------------------------------------ 4. realtime
CREATE FUNCTION service_cases_subject_created_realtime() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF NEW.conversation_id IS NOT NULL AND COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = NEW.tenant_id AND e.capability = 'group_case_subjects'), false) THEN
    PERFORM public.realtime_emit(NEW.tenant_id, 'conversation_updated', NEW.conversation_id,
      jsonb_build_object('reason', 'case', 'case_id', NEW.id, 'status', NEW.status));
  END IF;
  RETURN NULL;
END $$;
CREATE TRIGGER service_cases_subject_created_realtime_trg AFTER INSERT ON service_cases
  FOR EACH ROW WHEN (NEW.conversation_id IS NOT NULL) EXECUTE FUNCTION service_cases_subject_created_realtime();

-- ------------------------------------------------------------------------------------------------------------------------ 5. B4: the calendar a demand's SLA is counted on
-- A Hub delegate cannot read calendars (members only), so the SLA of a demand with a BUSINESS policy showed "none / calendar_unavailable" for them. This hands the caller ONLY the
-- effective calendar (queue, else sector, else company default) of the queue of THIS group conversation (or of the team a demand of this conversation is assigned to): the weekly
-- rules, the exceptions, the holidays and the recent suspensions, as one document. It answers nothing outside a company where the caller is a member, a delegate acting for it or a
-- Hub with reach, and only while group_case_subjects is ON; for any other queue, NULL. Used only to compute a due instant.
CREATE FUNCTION group_calendar_spec(p_tenant UUID, p_conversation UUID, p_queue UUID) RETURNS JSONB
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  WITH allowed AS (
    SELECT COALESCE(q.calendar_id, s.calendar_id, t.default_calendar_id) AS cal
      FROM public.queues q
      LEFT JOIN public.sectors s ON s.tenant_id = q.tenant_id AND s.id = q.sector_id
      JOIN public.tenants t ON t.id = q.tenant_id
     WHERE q.tenant_id = p_tenant AND q.id = p_queue
       AND public.group_ops_flag(p_tenant, 'group_case_subjects')
       AND public.conversation_is_group(p_tenant, p_conversation)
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
REVOKE ALL ON FUNCTION group_calendar_spec(UUID, UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION group_calendar_spec(UUID, UUID, UUID) TO omnira_app;
