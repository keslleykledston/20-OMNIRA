-- 000254_group_case_subjects.up.sql — group-operations F5 (ADR-0062 "Demandas no grupo", P06). The "assunto" (subject) of a group IS the occurrence service_cases (decision D3):
-- no parallel entity. Only the real gaps are created here, additive and behind the company's switch `group_case_subjects` (default OFF):
--
-- 1. service_case_message_links: N:N evidence between occurrences and messages (relation origin | evidence | reply). A message can feed several subjects and a subject
--    many messages; the message must belong to a conversation the occurrence is tied to (its origin or linked session), never a private note, never another conversation
--    or company. Visible exactly when the occurrence is (RLS of service_cases, the group guard and the Hub's policies run in the EXISTS under the caller's own rules).
-- 2. service_cases.classification: informative | duplicate | no_action (information kept in the history, no ticket, no work). Informative only: it moves no state.
-- 3. sla_policies.demand_seconds: the target to treat a DEMAND (an occurrence), per queue / sector / tenant like the other metrics (most specific wins). No policy = no SLA.
--    group_case_sla_policy() hands the resolved row to a caller who may use the feature (a Hub delegate cannot read sla_policies directly).
-- 4. The reply obligations of F3 may link an occurrence / a topic only of THEIR OWN conversation (closes the F3 caveat): trigger, on insert and when the link changes.
-- 5. group_ops_flag(): the closed list of keys gains group_case_subjects (CREATE OR REPLACE; same signature and grants).
-- 6. Realtime: conversation_updated with data.reason = 'case_evidence' | 'case' (references only), only for companies with the switch ON.
SET LOCAL lock_timeout = '5s';

-- ------------------------------------------------------------------------------------------------------------------------ 5. switch
CREATE OR REPLACE FUNCTION group_ops_flag(p_tenant UUID, p_key TEXT) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_key IN ('inbox_group_views', 'group_reply_obligations', 'group_lifecycle_policy', 'group_case_subjects')
     AND COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = p_tenant AND e.capability = p_key), false)
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant))
$$;

-- ------------------------------------------------------------------------------------------------------------------------ boolean helpers
-- The conversations an occurrence is tied to: the one of its origin session and of every linked session. SECURITY DEFINER so the answer does not depend on what the caller
-- may read (a caller who cannot see the occurrence is exactly who must be refused); only a boolean leaves.
CREATE FUNCTION service_case_in_conversation(p_tenant UUID, p_case UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_case IS NOT NULL AND p_conversation IS NOT NULL AND (
    EXISTS (SELECT 1 FROM public.service_cases c JOIN public.service_sessions s ON s.tenant_id = c.tenant_id AND s.id = c.origin_session_id
            WHERE c.tenant_id = p_tenant AND c.id = p_case AND s.conversation_id = p_conversation)
    OR EXISTS (SELECT 1 FROM public.service_case_sessions l JOIN public.service_sessions s ON s.tenant_id = l.tenant_id AND s.id = l.session_id
               WHERE l.tenant_id = p_tenant AND l.case_id = p_case AND s.conversation_id = p_conversation))
$$;
REVOKE ALL ON FUNCTION service_case_in_conversation(UUID, UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION service_case_in_conversation(UUID, UUID, UUID) TO omnira_app;

-- A topic belongs to a conversation when it was born there or the conversation is linked to it.
CREATE FUNCTION topic_in_conversation(p_tenant UUID, p_topic UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_topic IS NOT NULL AND p_conversation IS NOT NULL AND (
    EXISTS (SELECT 1 FROM public.topic_threads t WHERE t.tenant_id = p_tenant AND t.id = p_topic AND t.origin_conversation_id = p_conversation)
    OR EXISTS (SELECT 1 FROM public.topic_conversation_links l WHERE l.tenant_id = p_tenant AND l.topic_thread_id = p_topic AND l.conversation_id = p_conversation))
$$;
REVOKE ALL ON FUNCTION topic_in_conversation(UUID, UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION topic_in_conversation(UUID, UUID, UUID) TO omnira_app;

-- ------------------------------------------------------------------------------------------------------------------------ 4. obligations link only their own conversation
CREATE FUNCTION group_reply_obligations_scope() RETURNS TRIGGER
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF NEW.service_case_id IS NOT NULL AND (TG_OP = 'INSERT' OR NEW.service_case_id IS DISTINCT FROM OLD.service_case_id)
     AND NOT public.service_case_in_conversation(NEW.tenant_id, NEW.service_case_id, NEW.conversation_id) THEN
    RAISE EXCEPTION 'the occurrence does not belong to this conversation' USING ERRCODE = '23514';
  END IF;
  IF NEW.topic_thread_id IS NOT NULL AND (TG_OP = 'INSERT' OR NEW.topic_thread_id IS DISTINCT FROM OLD.topic_thread_id)
     AND NOT public.topic_in_conversation(NEW.tenant_id, NEW.topic_thread_id, NEW.conversation_id) THEN
    RAISE EXCEPTION 'the topic does not belong to this conversation' USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER group_reply_obligations_scope_trg BEFORE INSERT OR UPDATE OF service_case_id, topic_thread_id ON group_reply_obligations
  FOR EACH ROW EXECUTE FUNCTION group_reply_obligations_scope();

-- ------------------------------------------------------------------------------------------------------------------------ 3. SLA target per demand
ALTER TABLE sla_policies ADD COLUMN demand_seconds INTEGER CHECK (demand_seconds BETWEEN 1 AND 7776000);
DO $$
DECLARE c TEXT;
BEGIN
  SELECT conname INTO c FROM pg_constraint
   WHERE conrelid = 'public.sla_policies'::regclass AND contype = 'c' AND pg_get_constraintdef(oid) LIKE '%first_response_seconds IS NOT NULL%assignment_seconds IS NOT NULL%';
  IF c IS NULL THEN RAISE EXCEPTION '000254: the "at least one metric" check of sla_policies was not found'; END IF;
  EXECUTE format('ALTER TABLE sla_policies DROP CONSTRAINT %I', c);
END $$;
ALTER TABLE sla_policies ADD CONSTRAINT sla_policies_one_metric_check
  CHECK (first_response_seconds IS NOT NULL OR queue_wait_seconds IS NOT NULL OR assignment_seconds IS NOT NULL OR resolution_seconds IS NOT NULL OR demand_seconds IS NOT NULL);

-- The policy that applies to a queue for a DEMAND: queue, else sector, else tenant (the first with a target wins). Only for who may use the switch (member, delegate, Hub reach);
-- the row is read as the owner because sla_policies itself is readable by members only. Nothing leaves but the three numbers.
CREATE FUNCTION group_case_sla_policy(p_tenant UUID, p_queue UUID) RETURNS TABLE (demand_seconds INTEGER, risk_percent INTEGER, counting TEXT)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p.demand_seconds, p.risk_percent, p.counting
    FROM public.sla_policies p
   WHERE public.group_ops_flag(p_tenant, 'group_case_subjects')
     AND p.tenant_id = p_tenant AND p.active AND p.demand_seconds IS NOT NULL
     AND ((p.scope_kind = 'queue' AND p.queue_id = p_queue)
       OR (p.scope_kind = 'sector' AND p.sector_id = (SELECT q.sector_id FROM public.queues q WHERE q.tenant_id = p_tenant AND q.id = p_queue))
       OR p.scope_kind = 'tenant')
   ORDER BY CASE p.scope_kind WHEN 'queue' THEN 0 WHEN 'sector' THEN 1 ELSE 2 END
   LIMIT 1
$$;
REVOKE ALL ON FUNCTION group_case_sla_policy(UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION group_case_sla_policy(UUID, UUID) TO omnira_app;

-- ------------------------------------------------------------------------------------------------------------------------ 2. classification
ALTER TABLE service_cases ADD COLUMN classification TEXT CHECK (classification IS NULL OR classification IN ('informative', 'duplicate', 'no_action'));

-- changing it is an edit of the occurrence: service.update asked of the database too (the row guard of 000152 does not know the column)
CREATE FUNCTION service_cases_classification_guard() RETURNS TRIGGER
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF NEW.classification IS DISTINCT FROM OLD.classification AND NOT public.is_system_admin()
     AND NOT public.actor_has_permission(NEW.tenant_id, public.current_user_id(), 'service.update') THEN
    RAISE EXCEPTION 'service case: service.update required' USING ERRCODE = '42501';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER service_cases_classification_guard_trg BEFORE UPDATE OF classification ON service_cases
  FOR EACH ROW EXECUTE FUNCTION service_cases_classification_guard();

-- ------------------------------------------------------------------------------------------------------------------------ 1. evidence
-- Is this a message of a conversation the occurrence is tied to, and not a private note? Boolean only, as the owner (the writer may not read every message).
CREATE FUNCTION service_case_message_in_scope(p_tenant UUID, p_case UUID, p_message UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM public.messages m
                  WHERE m.tenant_id = p_tenant AND m.id = p_message AND NOT m.private
                    AND public.service_case_in_conversation(p_tenant, p_case, m.conversation_id))
$$;
REVOKE ALL ON FUNCTION service_case_message_in_scope(UUID, UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION service_case_message_in_scope(UUID, UUID, UUID) TO omnira_app;

CREATE TABLE service_case_message_links (
  tenant_id       UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  service_case_id UUID NOT NULL,
  message_id      UUID NOT NULL,
  relation        TEXT NOT NULL DEFAULT 'evidence' CHECK (relation IN ('origin', 'evidence', 'reply')),
  created_by      UUID REFERENCES users(id),
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, service_case_id, message_id),
  FOREIGN KEY (tenant_id, service_case_id) REFERENCES service_cases (tenant_id, id),
  FOREIGN KEY (tenant_id, message_id)      REFERENCES messages (tenant_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX service_case_message_links_one_origin_uq ON service_case_message_links (tenant_id, service_case_id) WHERE relation = 'origin';
CREATE INDEX service_case_message_links_message_idx ON service_case_message_links (tenant_id, message_id);

CREATE FUNCTION service_case_message_links_guard() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
  v_status TEXT;
BEGIN
  IF NOT public.service_case_message_in_scope(NEW.tenant_id, NEW.service_case_id, NEW.message_id) THEN
    RAISE EXCEPTION 'the message is not a message of a conversation this occurrence belongs to' USING ERRCODE = '23514';
  END IF;
  SELECT c.status INTO v_status FROM public.service_cases c WHERE c.tenant_id = NEW.tenant_id AND c.id = NEW.service_case_id;
  IF v_status IN ('closed', 'cancelled') THEN
    RAISE EXCEPTION 'a closed or cancelled occurrence is final' USING ERRCODE = '23514';
  END IF;
  IF NOT public.is_system_admin() THEN
    NEW.created_by := public.current_user_id();
  END IF;
  NEW.created_at := now();
  RETURN NEW;
END $$;
CREATE TRIGGER service_case_message_links_guard_trg BEFORE INSERT ON service_case_message_links
  FOR EACH ROW EXECUTE FUNCTION service_case_message_links_guard();

-- the list of the people looking at the group refreshes: references only (case and message ids), never text. Emitted only for a company with the switch ON.
CREATE FUNCTION service_case_message_links_realtime() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
  r      public.service_case_message_links%ROWTYPE;
  v_conv UUID;
BEGIN
  r := CASE WHEN TG_OP = 'DELETE' THEN OLD ELSE NEW END;
  IF NOT COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = r.tenant_id AND e.capability = 'group_case_subjects'), false) THEN
    RETURN NULL;
  END IF;
  SELECT m.conversation_id INTO v_conv FROM public.messages m WHERE m.tenant_id = r.tenant_id AND m.id = r.message_id;
  IF v_conv IS NOT NULL THEN
    PERFORM public.realtime_emit(r.tenant_id, 'conversation_updated', v_conv,
      jsonb_build_object('reason', 'case_evidence', 'case_id', r.service_case_id, 'message_id', r.message_id, 'change', lower(TG_OP)));
  END IF;
  RETURN NULL;
END $$;
CREATE TRIGGER service_case_message_links_realtime_trg AFTER INSERT OR DELETE ON service_case_message_links
  FOR EACH ROW EXECUTE FUNCTION service_case_message_links_realtime();

-- a subject's state, responsible, classification or reopening changed: the group's list refreshes (one event per group conversation the occurrence is tied to)
CREATE FUNCTION service_cases_subject_realtime() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
  v_conv UUID;
BEGIN
  IF NOT COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = NEW.tenant_id AND e.capability = 'group_case_subjects'), false) THEN
    RETURN NULL;
  END IF;
  FOR v_conv IN
    SELECT DISTINCT s.conversation_id
      FROM public.service_sessions s
      JOIN public.conversations c ON c.tenant_id = s.tenant_id AND c.id = s.conversation_id AND c.wa_group_id IS NOT NULL
     WHERE s.tenant_id = NEW.tenant_id
       AND (s.id = NEW.origin_session_id
            OR s.id IN (SELECT l.session_id FROM public.service_case_sessions l WHERE l.tenant_id = NEW.tenant_id AND l.case_id = NEW.id))
  LOOP
    PERFORM public.realtime_emit(NEW.tenant_id, 'conversation_updated', v_conv,
      jsonb_build_object('reason', 'case', 'case_id', NEW.id, 'status', NEW.status));
  END LOOP;
  RETURN NULL;
END $$;
CREATE TRIGGER service_cases_subject_realtime_trg AFTER UPDATE OF status, assigned_agent_id, assigned_team_id, classification ON service_cases
  FOR EACH ROW EXECUTE FUNCTION service_cases_subject_realtime();

ALTER TABLE service_case_message_links ENABLE ROW LEVEL SECURITY;
ALTER TABLE service_case_message_links FORCE ROW LEVEL SECURITY;
CREATE POLICY service_case_message_links_read ON service_case_message_links FOR SELECT
  USING ((SELECT is_system_admin())
         OR EXISTS (SELECT 1 FROM service_cases c WHERE c.tenant_id = service_case_message_links.tenant_id AND c.id = service_case_message_links.service_case_id));
CREATE POLICY service_case_message_links_insert ON service_case_message_links FOR INSERT
  WITH CHECK ((SELECT is_system_admin())
              OR (group_ops_flag(tenant_id, 'group_case_subjects')
                  AND actor_has_permission(tenant_id, (SELECT current_user_id()), 'service.update')
                  AND EXISTS (SELECT 1 FROM service_cases c WHERE c.tenant_id = service_case_message_links.tenant_id AND c.id = service_case_message_links.service_case_id)));
CREATE POLICY service_case_message_links_delete ON service_case_message_links FOR DELETE
  USING ((SELECT is_system_admin())
         OR (group_ops_flag(tenant_id, 'group_case_subjects')
             AND actor_has_permission(tenant_id, (SELECT current_user_id()), 'service.update')
             AND EXISTS (SELECT 1 FROM service_cases c WHERE c.tenant_id = service_case_message_links.tenant_id AND c.id = service_case_message_links.service_case_id)));
-- a request acting for a Hub serves ONE company: nothing of another
CREATE POLICY service_case_message_links_acting_pin ON service_case_message_links AS RESTRICTIVE
  USING (acting_hub() IS NULL OR tenant_id = acting_tenant());
REVOKE ALL ON service_case_message_links FROM omnira_app;
GRANT SELECT, INSERT, DELETE ON service_case_message_links TO omnira_app;
