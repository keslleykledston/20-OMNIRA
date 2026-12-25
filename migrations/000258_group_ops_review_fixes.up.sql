-- 000258_group_ops_review_fixes.up.sql — group-operations, review cycle 1. Additive; every behaviour change stays behind the company switches that already exist.
--
-- 1. group_ops_flag_since() (C1): the instant the company turned a group-operations switch ON (tenant_entitlements.updated_at of the capability). The unread counter of a person
--    who NEVER read a conversation counts from THAT fixed instant, not from "now - window" (which walks with the clock and made a never-read message vanish after the window).
--    Same caller check as group_ops_flag (a Hub delegate cannot read tenant_entitlements).
-- 2. erp_write_equivalent_guard() (C4): two previews of the SAME comment (same company, conversation, ERP ticket and payload hash) have two tokens, and the token is the only thing the
--    consumption serialized on. This serializes the EQUIVALENT operation (transaction-scoped advisory lock on that key) and says whether another confirmation of it is in
--    progress, has an unknown outcome, or succeeded in the last 10 minutes. A definitive failure never blocks. SECURITY DEFINER because the intents of another person are
--    invisible to the caller (RLS) and are exactly what has to be looked at.
-- 3. group_copilot_watermarks.analyzed_ids / analyzed_floor (C5): the bounded set of the ids of the messages already analyzed inside the overlap window behind the watermark (a message committed
--    late carries a created_at older than the watermark and was skipped for good). The next reading takes the messages inside the window that are NOT in the set.
-- 4. topic_in_conversation() and service_case_message_in_scope() (C7): SECURITY DEFINER helpers of 000254 that answered anybody. They now answer only to the callers
--    group_ops_flag answers to (system, a Hub delegate acting for THAT company, an active member, a Hub with reach, a superuser maintenance connection); everybody else gets false.
-- 5. group_open_subject_pending() (C3): the Hub's list asks, for each group of a page, whether a SUBJECT of it waits for the team's action (open or investigating, not classified). A Hub
--    member reads service_cases only while acting for one company, so the list (one statement over several companies) cannot ask the table directly: this answers ONE boolean, only
--    for a company whose group_case_subjects switch is ON and to the callers group_ops_flag answers to, and only about subjects tied to THAT conversation.
SET LOCAL lock_timeout = '5s';

-- ------------------------------------------------------------------------------------------------------------------------ 1. C1
CREATE FUNCTION group_ops_flag_since(p_tenant UUID, p_key TEXT) RETURNS TIMESTAMPTZ
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT e.updated_at FROM public.tenant_entitlements e
   WHERE p_key IN ('inbox_group_views', 'group_reply_obligations', 'group_lifecycle_policy', 'group_case_subjects', 'group_erp_central', 'group_copilot_subjects', 'group_communities_inbox')
     AND e.tenant_id = p_tenant AND e.capability = p_key AND e.enabled
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant))
$$;
REVOKE ALL ON FUNCTION group_ops_flag_since(UUID, TEXT) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION group_ops_flag_since(UUID, TEXT) TO omnira_app;

-- ------------------------------------------------------------------------------------------------------------------------ 2. C4
CREATE INDEX erp_write_intents_equivalent_idx ON erp_write_intents (tenant_id, conversation_id, external_ticket_id, payload_hash) WHERE consumed_at IS NOT NULL;

-- state: 'uncertain' (an equivalent send with unknown outcome, attempt_id says which) | 'in_progress' (consumed and not settled yet) | 'recent_success' (confirmed in the window).
-- No row = nothing blocks. The lock lives until the caller's transaction ends (the confirmation commits BEFORE the send starts), so the second confirmation waits for the first one's
-- consumption to be visible and then sees it.
CREATE FUNCTION erp_write_equivalent_guard(p_tenant UUID, p_conversation UUID, p_external TEXT, p_payload_hash TEXT, p_token_hash TEXT, p_key TEXT, p_now TIMESTAMPTZ)
RETURNS TABLE (state TEXT, attempt_id UUID)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF NOT (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant)) THEN
    RETURN;
  END IF;
  -- the caller proves the question is theirs to ask: they hold the intent of THIS token for exactly this operation (an intent is only created by a preview, which runs under the
  -- caller's own view of the conversation). Without it nothing is answered: knowing the ids of a conversation one cannot see reveals no state and no attempt id.
  IF NOT public.is_system_admin() AND NOT EXISTS (
       SELECT 1 FROM public.erp_write_intents o
        WHERE o.tenant_id = p_tenant AND o.conversation_id = p_conversation AND o.external_ticket_id = p_external AND o.payload_hash = p_payload_hash
          AND o.token_hash = p_token_hash AND o.user_id = public.current_user_id()) THEN
    RETURN;
  END IF;
  PERFORM pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtextextended('erp-equivalent-write|' || p_tenant::text || '|' || p_conversation::text || '|' || p_external || '|' || p_payload_hash, 0));
  RETURN QUERY
  SELECT x.st, x.aid FROM (
    SELECT CASE
             WHEN a.id IS NULL AND i.consumed_at > p_now - interval '10 minutes' THEN 'in_progress'
             WHEN a.state = 'in_flight' THEN 'in_progress'
             WHEN a.state = 'outcome_unknown' AND a.external_followup_id IS NULL AND a.manual_resolution IS NULL THEN 'uncertain'
             WHEN a.state = 'confirmed_success' AND a.updated_at > p_now - interval '10 minutes' THEN 'recent_success'
           END AS st,
           a.id AS aid
      FROM public.erp_write_intents i
      LEFT JOIN public.ticket_external_note_attempts a ON a.tenant_id = i.tenant_id AND a.idempotency_key = i.idempotency_key
     WHERE i.tenant_id = p_tenant AND i.conversation_id = p_conversation AND i.external_ticket_id = p_external AND i.payload_hash = p_payload_hash
       AND i.consumed_at IS NOT NULL AND i.token_hash <> p_token_hash AND i.idempotency_key IS DISTINCT FROM p_key) x
  WHERE x.st IS NOT NULL
  ORDER BY CASE x.st WHEN 'uncertain' THEN 1 WHEN 'in_progress' THEN 2 ELSE 3 END
  LIMIT 1;
END $$;
REVOKE ALL ON FUNCTION erp_write_equivalent_guard(UUID, UUID, TEXT, TEXT, TEXT, TEXT, TIMESTAMPTZ) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION erp_write_equivalent_guard(UUID, UUID, TEXT, TEXT, TEXT, TEXT, TIMESTAMPTZ) TO omnira_app;

-- ------------------------------------------------------------------------------------------------------------------------ 3. C5
-- analyzed_floor: when more than 500 messages were analyzed inside the window, the set keeps the newest 500 and the window starts AFTER the oldest of them (NULL = the whole window).
ALTER TABLE group_copilot_watermarks ADD COLUMN analyzed_ids JSONB NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(analyzed_ids) = 'array');
ALTER TABLE group_copilot_watermarks ADD COLUMN analyzed_floor TIMESTAMPTZ;
-- watermarks that already exist: what was analyzed up to them inside the overlap window (10 minutes, at most 500 ids) is already analyzed
UPDATE group_copilot_watermarks w SET analyzed_ids = COALESCE((
  SELECT jsonb_agg(x.id::text) FROM (
    SELECT m.id FROM messages m
     WHERE m.tenant_id = w.tenant_id AND m.conversation_id = w.conversation_id AND m.in_group_conversation AND NOT m.private
       AND (m.direction = 'inbound' OR m.status IN ('sent', 'delivered', 'read'))
       AND m.created_at > w.last_message_at - interval '10 minutes' AND (m.created_at, m.id) <= (w.last_message_at, w.last_message_id)
     ORDER BY m.created_at DESC, m.id DESC LIMIT 500) x), '[]'::jsonb);

-- ------------------------------------------------------------------------------------------------------------------------ 4. C7
CREATE OR REPLACE FUNCTION topic_in_conversation(p_tenant UUID, p_topic UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_topic IS NOT NULL AND p_conversation IS NOT NULL
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant)
          -- a SUPERUSER connection (migrations, maintenance) is no caller to protect against: the application role omnira_app is not a superuser and never reaches this branch
          OR EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolname = session_user AND r.rolsuper))
     AND (EXISTS (SELECT 1 FROM public.topic_threads t WHERE t.tenant_id = p_tenant AND t.id = p_topic AND t.origin_conversation_id = p_conversation)
          OR EXISTS (SELECT 1 FROM public.topic_conversation_links l WHERE l.tenant_id = p_tenant AND l.topic_thread_id = p_topic AND l.conversation_id = p_conversation))
$$;

CREATE OR REPLACE FUNCTION service_case_message_in_scope(p_tenant UUID, p_case UUID, p_message UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant)
          OR EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolname = session_user AND r.rolsuper))
     AND EXISTS (SELECT 1 FROM public.messages m
                  WHERE m.tenant_id = p_tenant AND m.id = p_message AND NOT m.private
                    AND public.service_case_in_conversation(p_tenant, p_case, m.conversation_id))
$$;

-- ------------------------------------------------------------------------------------------------------------------------ 5. C3
CREATE FUNCTION group_open_subject_pending(p_tenant UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_conversation IS NOT NULL AND public.group_ops_flag(p_tenant, 'group_case_subjects') AND (
    EXISTS (SELECT 1 FROM public.service_cases sc WHERE sc.tenant_id = p_tenant AND sc.conversation_id = p_conversation
             AND sc.status IN ('open', 'investigating') AND sc.classification IS NULL)
    OR EXISTS (SELECT 1 FROM public.service_sessions ss JOIN public.service_cases sc ON sc.tenant_id = ss.tenant_id AND sc.origin_session_id = ss.id
                WHERE ss.tenant_id = p_tenant AND ss.conversation_id = p_conversation AND sc.status IN ('open', 'investigating') AND sc.classification IS NULL)
    OR EXISTS (SELECT 1 FROM public.service_sessions ss JOIN public.service_case_sessions sl ON sl.tenant_id = ss.tenant_id AND sl.session_id = ss.id
                JOIN public.service_cases sc ON sc.tenant_id = sl.tenant_id AND sc.id = sl.case_id
                WHERE ss.tenant_id = p_tenant AND ss.conversation_id = p_conversation AND sc.status IN ('open', 'investigating') AND sc.classification IS NULL))
$$;
REVOKE ALL ON FUNCTION group_open_subject_pending(UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION group_open_subject_pending(UUID, UUID) TO omnira_app;
