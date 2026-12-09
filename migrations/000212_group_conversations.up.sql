-- GROUPCONV.1: a WhatsApp group becomes a CONVERSATION (conversation_kind = 'group', wa_group_id -> wa_groups) so that it can live in the
-- business channel machinery (queue, assignment, attendance, demands) instead of a parallel stack on wa_groups. wa_group_messages stays the
-- message store for now: nothing here writes messages, and no outbound path accepts a group conversation (fail-safe, later slices).
--
-- Authorization: a group conversation is readable/writable ONLY by who may read groups in the tenant (group.read through an active
-- membership, never a Hub delegation) or by a system session. The same rule is enforced on every service record (session, case, task,
-- context event, external request, external link, command receipt, session episode) that hangs off a group conversation, so a Hub
-- delegate whose contract covers the group's queue never reaches it through any of them. A case never mixes a group session with a
-- non-group one (trigger), so a case/task/request cannot become a bridge between the two worlds.
--
-- Rollback: the down migration refuses while any ticket or service session references a group conversation; otherwise it deletes the
-- group conversations and restores the previous constraints, policies and functions exactly.

-- ------------------------------------------------------------------------------------------------------------------------ the column
ALTER TABLE conversations ADD COLUMN wa_group_id UUID;

-- the composite FK needs a unique on wa_groups(tenant_id, id): it exists since 000057 (wa_groups_tenant_id_uq); assert it instead of
-- creating a duplicate index.
DO $chk$
BEGIN
  IF NOT EXISTS (
    SELECT 1 FROM pg_constraint c
    WHERE c.conrelid = 'public.wa_groups'::regclass AND c.contype IN ('u', 'p')
      AND (SELECT array_agg(a.attname::text ORDER BY a.attname) FROM unnest(c.conkey) k JOIN pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k)
          = ARRAY['id', 'tenant_id']) THEN
    RAISE EXCEPTION '000212: wa_groups has no unique (tenant_id, id)';
  END IF;
END $chk$;

ALTER TABLE conversations ADD CONSTRAINT conversations_wa_group_fk
  FOREIGN KEY (tenant_id, wa_group_id) REFERENCES wa_groups(tenant_id, id) ON DELETE RESTRICT;

ALTER TABLE conversations DROP CONSTRAINT conversations_conversation_kind_check;
ALTER TABLE conversations ADD CONSTRAINT conversations_conversation_kind_check
  CHECK (conversation_kind IN ('internal', 'customer_service', 'external_other', 'unclassified', 'group'));
ALTER TABLE conversations ADD CONSTRAINT conversations_group_kind_chk CHECK ((conversation_kind = 'group') = (wa_group_id IS NOT NULL));
-- exactly one party: a contact, a staff member or a group. For a non-group row this is the same rule as before ((contact) XOR (staff)).
ALTER TABLE conversations DROP CONSTRAINT conversations_party_chk;
ALTER TABLE conversations ADD CONSTRAINT conversations_party_chk CHECK (num_nonnulls(contact_id, internal_user_id, wa_group_id) = 1);
-- the flow runtime is the only writer of automation_mode <> 'none': a group conversation never runs a flow, a menu or a bot notice.
ALTER TABLE conversations ADD CONSTRAINT conversations_group_no_automation_chk CHECK (wa_group_id IS NULL OR automation_mode = 'none');

-- "open" is status = 'open' (the only non-final value of conversations.status), same as conversations_open_contact_channel_uq.
CREATE UNIQUE INDEX conversations_open_group_uq ON conversations (tenant_id, wa_group_id) WHERE status = 'open' AND wa_group_id IS NOT NULL;
CREATE INDEX conversations_group_idx ON conversations (tenant_id, wa_group_id, created_at DESC) WHERE wa_group_id IS NOT NULL;

-- a conversation never changes party: it cannot become (or stop being) a group conversation after it was created.
CREATE FUNCTION conversations_wa_group_immutable() RETURNS TRIGGER LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  RAISE EXCEPTION 'the group of a conversation never changes' USING ERRCODE = '23514';
END $$;
CREATE TRIGGER conversations_wa_group_immutable_trg BEFORE UPDATE ON conversations
  FOR EACH ROW WHEN (NEW.wa_group_id IS DISTINCT FROM OLD.wa_group_id) EXECUTE FUNCTION conversations_wa_group_immutable();

-- ------------------------------------------------------------------------------------------------------------------------ helpers
-- Who may see a group conversation (and what hangs off it) in p_tenant: a system session (workers run with is_system_admin), or a person
-- acting as themself (no Hub acting context at all) whose ACTIVE membership role holds group.read. actor_has_permission alone would also
-- accept a Hub delegation that carries group.read; the explicit "no acting context" closes that door on purpose: a group is never served
-- to a Hub in this slice.
CREATE FUNCTION group_conversation_readable(p_tenant UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT public.is_system_admin()
      OR (NOT public.ctx_acting_present() AND public.acting_hub() IS NULL
          AND COALESCE(public.actor_has_permission(p_tenant, public.current_user_id(), 'group.read'), false))
$$;

-- Is this conversation / session / case / task tied to a group conversation? SECURITY DEFINER on purpose: the answer must not depend on
-- what the caller can see (a caller who cannot see the conversation is exactly who must be refused). Only a boolean leaves.
CREATE FUNCTION conversation_is_group(p_tenant UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_conversation IS NOT NULL AND EXISTS (
    SELECT 1 FROM public.conversations c WHERE c.tenant_id = p_tenant AND c.id = p_conversation AND c.wa_group_id IS NOT NULL)
$$;

CREATE FUNCTION service_session_is_group(p_tenant UUID, p_session UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_session IS NOT NULL AND EXISTS (
    SELECT 1 FROM public.service_sessions s
    JOIN public.conversations c ON c.tenant_id = s.tenant_id AND c.id = s.conversation_id
    WHERE s.tenant_id = p_tenant AND s.id = p_session AND c.wa_group_id IS NOT NULL)
$$;

-- a case is a group case when its origin session or any linked session is a group session
CREATE FUNCTION service_case_links_group(p_tenant UUID, p_case UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_case IS NOT NULL AND EXISTS (
    SELECT 1 FROM public.service_case_sessions l
    WHERE l.tenant_id = p_tenant AND l.case_id = p_case AND public.service_session_is_group(l.tenant_id, l.session_id))
$$;

CREATE FUNCTION service_case_is_group(p_tenant UUID, p_case UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_case IS NOT NULL AND (
       EXISTS (SELECT 1 FROM public.service_cases sc
               WHERE sc.tenant_id = p_tenant AND sc.id = p_case AND public.service_session_is_group(sc.tenant_id, sc.origin_session_id))
    OR public.service_case_links_group(p_tenant, p_case))
$$;

CREATE FUNCTION service_task_is_group(p_tenant UUID, p_task UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_task IS NOT NULL AND EXISTS (
    SELECT 1 FROM public.service_tasks t
    WHERE t.tenant_id = p_tenant AND t.id = p_task
      AND (public.service_session_is_group(t.tenant_id, t.session_id) OR public.service_case_is_group(t.tenant_id, t.case_id)))
$$;

-- ------------------------------------------------------------------------------------------------------------------------ RLS
-- RESTRICTIVE, FOR ALL: ANDed with every permissive policy (tenant membership, Hub reach, Hub acting) for SELECT, INSERT, UPDATE and DELETE.
-- USING doubles as WITH CHECK, so nobody without the right can create or move a row into the group world either.
CREATE POLICY conversations_group_guard ON conversations AS RESTRICTIVE FOR ALL
  USING (wa_group_id IS NULL OR group_conversation_readable(tenant_id));

CREATE POLICY service_sessions_group_guard ON service_sessions AS RESTRICTIVE FOR ALL
  USING (conversation_id IS NULL OR group_conversation_readable(tenant_id) OR NOT conversation_is_group(tenant_id, conversation_id));

CREATE POLICY service_case_sessions_group_guard ON service_case_sessions AS RESTRICTIVE FOR ALL
  USING (group_conversation_readable(tenant_id) OR NOT service_session_is_group(tenant_id, session_id));

-- origin_session_id is read from the row itself (on INSERT the case is not visible to a function yet), the links from the link table
CREATE POLICY service_cases_group_guard ON service_cases AS RESTRICTIVE FOR ALL
  USING (group_conversation_readable(tenant_id)
         OR NOT (service_session_is_group(tenant_id, origin_session_id) OR service_case_links_group(tenant_id, id)));

CREATE POLICY service_tasks_group_guard ON service_tasks AS RESTRICTIVE FOR ALL
  USING (group_conversation_readable(tenant_id)
         OR NOT (service_session_is_group(tenant_id, session_id) OR service_case_is_group(tenant_id, case_id)));

CREATE POLICY context_events_group_guard ON context_events AS RESTRICTIVE FOR ALL
  USING (group_conversation_readable(tenant_id)
         OR NOT (conversation_is_group(tenant_id, conversation_id) OR service_session_is_group(tenant_id, session_id)
                 OR service_case_is_group(tenant_id, case_id)));

CREATE POLICY external_record_requests_group_guard ON external_record_requests AS RESTRICTIVE FOR ALL
  USING (group_conversation_readable(tenant_id)
         OR NOT (service_session_is_group(tenant_id, session_id) OR service_case_is_group(tenant_id, case_id)));

CREATE POLICY service_external_links_group_guard ON service_external_links AS RESTRICTIVE FOR ALL
  USING (group_conversation_readable(tenant_id)
         OR NOT (service_session_is_group(tenant_id, session_id) OR service_case_is_group(tenant_id, case_id)
                 OR service_task_is_group(tenant_id, task_id)));

CREATE POLICY service_command_receipts_group_guard ON service_command_receipts AS RESTRICTIVE FOR ALL
  USING (group_conversation_readable(tenant_id)
         OR NOT (service_session_is_group(tenant_id, session_id) OR service_case_is_group(tenant_id, case_id)
                 OR service_task_is_group(tenant_id, task_id)));

CREATE POLICY service_session_episodes_group_guard ON service_session_episodes AS RESTRICTIVE FOR ALL
  USING (group_conversation_readable(tenant_id) OR NOT service_session_is_group(tenant_id, session_id));

-- ------------------------------------------------------------------------------------------------------------------------ no bridges
-- A case is either a group case or not: its origin session and every linked session are all group sessions or all non-group sessions.
-- Without this a group case linked to a delegated session would be readable through the Hub's "any linked session is visible" rule.
CREATE FUNCTION service_case_kind_guard() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
  v_case UUID;
  v_session UUID;
  v_group BOOLEAN;
BEGIN
  IF TG_TABLE_NAME = 'service_case_sessions' THEN
    v_case := NEW.case_id; v_session := NEW.session_id;
  ELSE
    v_case := NEW.id; v_session := NEW.origin_session_id;
    IF v_session IS NULL THEN
      RETURN NEW;
    END IF;
  END IF;
  v_group := public.service_session_is_group(NEW.tenant_id, v_session);
  IF EXISTS (SELECT 1 FROM public.service_cases sc
             WHERE sc.tenant_id = NEW.tenant_id AND sc.id = v_case AND sc.origin_session_id IS NOT NULL AND sc.origin_session_id <> v_session
               AND public.service_session_is_group(sc.tenant_id, sc.origin_session_id) <> v_group)
     OR EXISTS (SELECT 1 FROM public.service_case_sessions l
                WHERE l.tenant_id = NEW.tenant_id AND l.case_id = v_case AND l.session_id <> v_session
                  AND public.service_session_is_group(l.tenant_id, l.session_id) <> v_group) THEN
    RAISE EXCEPTION 'a case never mixes a group conversation with another kind of conversation' USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER service_case_sessions_kind_guard_trg BEFORE INSERT OR UPDATE ON service_case_sessions
  FOR EACH ROW EXECUTE FUNCTION service_case_kind_guard();
CREATE TRIGGER service_cases_kind_guard_trg BEFORE INSERT OR UPDATE OF origin_session_id ON service_cases
  FOR EACH ROW EXECUTE FUNCTION service_case_kind_guard();

-- A record that names both a session and a case names two of the same kind.
CREATE FUNCTION service_session_case_kind_guard() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF NEW.session_id IS NOT NULL AND NEW.case_id IS NOT NULL
     AND public.service_session_is_group(NEW.tenant_id, NEW.session_id) <> public.service_case_is_group(NEW.tenant_id, NEW.case_id) THEN
    RAISE EXCEPTION 'a record never links a group conversation with another kind of conversation' USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER service_tasks_kind_guard_trg BEFORE INSERT OR UPDATE OF session_id, case_id ON service_tasks
  FOR EACH ROW EXECUTE FUNCTION service_session_case_kind_guard();
CREATE TRIGGER external_record_requests_kind_guard_trg BEFORE INSERT OR UPDATE OF session_id, case_id ON external_record_requests
  FOR EACH ROW EXECUTE FUNCTION service_session_case_kind_guard();
CREATE TRIGGER context_events_kind_guard_trg BEFORE INSERT ON context_events
  FOR EACH ROW EXECUTE FUNCTION service_session_case_kind_guard();

-- The Hub inbox projection is written by a system session (it sees everything): a group conversation is never projected into it.
CREATE FUNCTION hub_inbox_items_no_group() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF public.conversation_is_group(NEW.tenant_id, NEW.conversation_id) THEN
    RAISE EXCEPTION 'a group conversation is never projected to a Hub' USING ERRCODE = '42501';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER hub_inbox_items_no_group_trg BEFORE INSERT OR UPDATE OF conversation_id, tenant_id ON hub_inbox_items
  FOR EACH ROW EXECUTE FUNCTION hub_inbox_items_no_group();

-- Nothing is ever sent to a group conversation in this slice: whatever path an outbound message takes (person, bot, notice, farewell, external
-- application), the row is refused here. The delivery worker would not deliver it either (it needs a contact); this keeps it from ever queueing.
CREATE FUNCTION messages_no_group_outbound() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF public.conversation_is_group(NEW.tenant_id, NEW.conversation_id) THEN
    RAISE EXCEPTION 'nothing is sent to a group conversation' USING ERRCODE = '42501';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER messages_no_group_outbound_trg BEFORE INSERT ON messages
  FOR EACH ROW WHEN (NEW.direction = 'outbound') EXECUTE FUNCTION messages_no_group_outbound();

-- ------------------------------------------------------------------------------------------------------------------------ external API
-- ADR-0051: external applications never see a group conversation (it already needed a contact; now it is said explicitly).
CREATE OR REPLACE FUNCTION external_conversation_visible(p_tenant UUID, p_conversation UUID)
RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
AS $$
  SELECT EXISTS (
    SELECT 1 FROM conversations c
     WHERE c.tenant_id = p_tenant AND c.id = p_conversation
       AND c.internal_user_id IS NULL AND c.conversation_kind <> 'internal'
       AND c.wa_group_id IS NULL AND c.conversation_kind <> 'group'
       AND EXISTS (SELECT 1 FROM contacts vc WHERE vc.tenant_id = c.tenant_id AND vc.id = c.contact_id AND vc.kind NOT IN ('internal', 'spam')))
$$;

-- ADR-0049 gate 4 journal: the same function as 000164, plus the group guard above its first read.
CREATE OR REPLACE FUNCTION public.domain_events_service_context()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
DECLARE
  to_state TEXT := NEW.payload->>'to';
  public_type TEXT;
  origin TEXT;
  links JSONB;
  body JSONB;
  safe JSONB;
BEGIN
  public_type := CASE NEW.event_type
    WHEN 'service_case.opened' THEN 'service_case.created.v1'
    WHEN 'service_case.status_changed' THEN CASE WHEN to_state = 'resolved' THEN 'service_case.resolved.v1' ELSE 'service_case.updated.v1' END
    WHEN 'service_task.status_changed' THEN CASE WHEN to_state = 'done' THEN 'service_task.completed.v1' ELSE 'service_task.status_changed.v1' END
    ELSE NEW.event_type || '.v1' END;
  IF public_type NOT IN ('service_session.opened.v1', 'service_session.classified.v1', 'service_session.status_changed.v1', 'service_session.closed.v1', 'service_session.reopened.v1', 'service_case.created.v1', 'service_case.updated.v1', 'service_case.resolved.v1', 'service_case.assigned.v1', 'service_case.session_linked.v1', 'service_task.created.v1', 'service_task.updated.v1', 'service_task.status_changed.v1', 'service_task.completed.v1', 'service_task.assigned.v1', 'external_record.linked.v1', 'external_record.unlinked.v1', 'external_record.status_changed.v1', 'external_request.created.v1', 'external_request.state_changed.v1') THEN
    RETURN NULL;
  END IF;
  -- GROUPCONV.1: a fact of a WhatsApp group's conversation (its session, a case or task tied to it) is never journaled for external applications
  IF public.conversation_is_group(NEW.tenant_id, NEW.conversation_id) OR public.service_session_is_group(NEW.tenant_id, NEW.session_id)
     OR public.service_case_is_group(NEW.tenant_id, NEW.case_id)
     OR (NEW.entity_type = 'service_task' AND public.service_task_is_group(NEW.tenant_id, NEW.entity_id)) THEN
    RETURN NULL;
  END IF;
  -- nobody who may read it, nothing journaled (emit_domain_event also requires a live installation and a visible conversation)
  IF NOT EXISTS (SELECT 1 FROM external_app_installations i WHERE i.tenant_id = NEW.tenant_id AND i.status <> 'revoked' AND 'service.read' = ANY (i.scopes)) THEN
    RETURN NULL;
  END IF;
  origin := CASE NEW.actor_type
    WHEN 'user' THEN CASE WHEN NEW.source_system = 'hub' THEN 'hub' ELSE 'workspace' END
    WHEN 'flow' THEN 'automation'
    WHEN 'ai' THEN 'automation'
    WHEN 'integration' THEN 'crm'
    ELSE 'system' END;
  links := jsonb_strip_nulls(jsonb_build_object('session_id', NEW.session_id, 'case_id', NEW.case_id, 'contact_id', NEW.contact_id, 'customer_id', NEW.customer_id));
  -- the module's payload is ids, enums and counts, but the database does not take that on trust (Codex 2026-10-17, HIGH): only booleans, numbers, uuids and short
  -- lower-case tokens survive; any other string (a sentence, a name, a number with spaces), an object or an array is dropped
  safe := COALESCE((SELECT jsonb_object_agg(k, v) FROM jsonb_each(NEW.payload) AS e(k, v)
                     WHERE k ~ '^[a-z][a-z0-9_]{0,39}$'
                       AND (jsonb_typeof(v) IN ('boolean', 'number')
                            OR (jsonb_typeof(v) = 'string' AND (v #>> '{}') ~ '^([a-z0-9][a-z0-9_.:-]{0,63}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$'))), '{}'::jsonb);
  body := jsonb_build_object('links', links, 'actor_type', NEW.actor_type, 'data', safe);
  IF octet_length(body::text) > 2000 THEN   -- the column caps the payload at 2048 bytes: the links and the actor always fit, the module's own payload goes when it does not
    body := jsonb_build_object('links', links, 'actor_type', NEW.actor_type);
  END IF;
  -- the aggregate is what the public name says it is (never a free column of the source row); and a courtesy to external applications never breaks the write of
  -- the module's own journal: a failure here is a warning, not an aborted attendance
  BEGIN
    PERFORM emit_domain_event(NEW.tenant_id, public_type, split_part(public_type, '.', 1), NEW.entity_id, NEW.conversation_id, NULL, origin, NULL, body);
  EXCEPTION WHEN OTHERS THEN
    RAISE WARNING 'service fact % not journaled for external applications (sqlstate %)', public_type, SQLSTATE;
  END;
  RETURN NULL;
END $function$;
