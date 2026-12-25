-- 000253_group_read_cursors_and_reply_obligations.up.sql — group-operations F3 (ADR-0062, P04/P06): a read cursor PER AGENT per conversation, the answer obligation of a
-- WhatsApp group, and the company's switches readable by a Hub delegate. Additive: two tables, two flag functions; nothing existing changes.
--
-- 1. conversation_read_cursors: (tenant, conversation, user) -> the last message that person has seen. It only moves forward (trigger), belongs to the person
--    who wrote it (policy: user_id = current_user_id()) and is visible only while the CONVERSATION is visible to the caller (EXISTS under the caller's own RLS:
--    membership, the group guard conversations_group_guard with group.read and queue scope, the Hub's delegated/reach policies). A revoked membership or grant
--    therefore loses the cursor with the conversation. It carries no message text. last_read_at is a COPY of that message's created_at, set by the trigger from
--    the message itself (never trusted from the writer), so "unread" is a plain (created_at, id) comparison. No FK to messages: a retention job that deletes an
--    old message must not be blocked by, or erase, somebody's reading position.
-- 2. group_reply_obligations: "this group is waiting for an answer from the team" as a MANUAL fact tied to a message of origin (and optionally to an
--    occurrence service_case_id and to a topic topic_thread_id, a stable reference F5 adopts without a new migration). Distinct from a technical action (a task).
--    Nothing writes it automatically: not a reply in the group, not a greeting, not an AI. States open | resolved | dismissed; who closed it and when; optional
--    assignee; optimistic `version` (the UPDATE of the application says WHERE version = $expected). Only group conversations (trigger).
--    Visibility = visibility of the conversation (same EXISTS as the cursor); writing needs service.create asked of the database (member or Hub delegate).
-- 3. group_ops_flag(tenant, key): ONE boolean for the three group-operations switches, readable by a member, by a Hub delegate acting for the company and by a
--    Hub member whose grant reaches it (tenant_entitlements itself is not readable by a delegate beyond one key, so the plain read made the switch look OFF for
--    a delegate). group_reply_obligations_enabled() is the Hub list's per-row form.
SET LOCAL lock_timeout = '5s';

-- ------------------------------------------------------------------------------------------------------------------------ switches
CREATE FUNCTION group_ops_flag(p_tenant UUID, p_key TEXT) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_key IN ('inbox_group_views', 'group_reply_obligations', 'group_lifecycle_policy')
     AND COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = p_tenant AND e.capability = p_key), false)
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant))
$$;
REVOKE ALL ON FUNCTION group_ops_flag(UUID, TEXT) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION group_ops_flag(UUID, TEXT) TO omnira_app;

CREATE FUNCTION group_reply_obligations_enabled(p_tenant UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SET search_path = pg_catalog, public, pg_temp AS $$ SELECT public.group_ops_flag(p_tenant, 'group_reply_obligations') $$;
REVOKE ALL ON FUNCTION group_reply_obligations_enabled(UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION group_reply_obligations_enabled(UUID) TO omnira_app;

-- ------------------------------------------------------------------------------------------------------------------------ helper
-- Does this message belong to this conversation (a private note never counts)? SECURITY DEFINER: the answer must not depend on what the writer can read; only a
-- timestamp (the message's own created_at) or NULL leaves.
CREATE FUNCTION message_created_at_in_conversation(p_tenant UUID, p_conversation UUID, p_message UUID) RETURNS TIMESTAMPTZ
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT m.created_at FROM public.messages m WHERE m.tenant_id = p_tenant AND m.conversation_id = p_conversation AND m.id = p_message AND NOT m.private
$$;
REVOKE ALL ON FUNCTION message_created_at_in_conversation(UUID, UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION message_created_at_in_conversation(UUID, UUID, UUID) TO omnira_app;

-- ------------------------------------------------------------------------------------------------------------------------ 1. read cursors
CREATE TABLE conversation_read_cursors (
  tenant_id            UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  conversation_id      UUID NOT NULL,
  user_id              UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  last_read_message_id UUID NOT NULL,
  last_read_at         TIMESTAMPTZ NOT NULL,
  created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, conversation_id, user_id),
  FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX conversation_read_cursors_user_idx ON conversation_read_cursors (tenant_id, user_id);

CREATE FUNCTION conversation_read_cursors_guard() RETURNS TRIGGER
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
  v_at TIMESTAMPTZ;
BEGIN
  IF TG_OP = 'UPDATE' AND (NEW.tenant_id, NEW.conversation_id, NEW.user_id) IS DISTINCT FROM (OLD.tenant_id, OLD.conversation_id, OLD.user_id) THEN
    RAISE EXCEPTION 'a read cursor never changes its tenant, conversation or person' USING ERRCODE = '23514';
  END IF;
  v_at := public.message_created_at_in_conversation(NEW.tenant_id, NEW.conversation_id, NEW.last_read_message_id);
  IF v_at IS NULL THEN
    RAISE EXCEPTION 'the message read is not a message of this conversation' USING ERRCODE = '23514';
  END IF;
  NEW.last_read_at := v_at;
  IF TG_OP = 'UPDATE' THEN
    IF (NEW.last_read_at, NEW.last_read_message_id) < (OLD.last_read_at, OLD.last_read_message_id) THEN
      RAISE EXCEPTION 'a read cursor only moves forward' USING ERRCODE = '23514';
    END IF;
    NEW.updated_at := now();
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER conversation_read_cursors_guard_trg BEFORE INSERT OR UPDATE ON conversation_read_cursors
  FOR EACH ROW EXECUTE FUNCTION conversation_read_cursors_guard();

-- the list of the person's other screens refreshes: references only, never WHO read (the bridge marks a group's event itself, the SSE withholds it from anyone who may not read groups)
CREATE FUNCTION conversation_read_cursors_realtime() RETURNS TRIGGER
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  PERFORM public.realtime_emit(NEW.tenant_id, 'conversation_updated', NEW.conversation_id, jsonb_build_object('reason', 'read'));
  RETURN NEW;
END $$;
CREATE TRIGGER conversation_read_cursors_realtime_trg AFTER INSERT OR UPDATE ON conversation_read_cursors
  FOR EACH ROW EXECUTE FUNCTION conversation_read_cursors_realtime();

ALTER TABLE conversation_read_cursors ENABLE ROW LEVEL SECURITY;
ALTER TABLE conversation_read_cursors FORCE ROW LEVEL SECURITY;
CREATE POLICY conversation_read_cursors_own ON conversation_read_cursors FOR ALL
  USING ((SELECT is_system_admin())
         OR (user_id = (SELECT current_user_id())
             AND EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = conversation_read_cursors.tenant_id AND c.id = conversation_read_cursors.conversation_id)))
  WITH CHECK ((SELECT is_system_admin())
         OR (user_id = (SELECT current_user_id())
             AND EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = conversation_read_cursors.tenant_id AND c.id = conversation_read_cursors.conversation_id)));
-- a request acting for a Hub serves ONE company: nothing of another
CREATE POLICY conversation_read_cursors_acting_pin ON conversation_read_cursors AS RESTRICTIVE
  USING (acting_hub() IS NULL OR tenant_id = acting_tenant());
REVOKE ALL ON conversation_read_cursors FROM omnira_app;
GRANT SELECT, INSERT, UPDATE ON conversation_read_cursors TO omnira_app;

-- ------------------------------------------------------------------------------------------------------------------------ 2. reply obligations
CREATE TABLE group_reply_obligations (
  id                 UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id          UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  conversation_id    UUID NOT NULL,
  origin_message_id  UUID,
  service_case_id    UUID,
  topic_thread_id    UUID,
  status             TEXT NOT NULL DEFAULT 'open' CHECK (status IN ('open', 'resolved', 'dismissed')),
  note               TEXT CHECK (note IS NULL OR char_length(btrim(note)) BETWEEN 1 AND 500),
  assigned_user_id   UUID REFERENCES users(id),
  created_by_user_id UUID REFERENCES users(id),
  closed_by_user_id  UUID REFERENCES users(id),
  closed_at          TIMESTAMPTZ,
  reopen_count       INTEGER NOT NULL DEFAULT 0 CHECK (reopen_count >= 0),
  version            INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
  created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, id),
  CHECK ((status = 'open') = (closed_at IS NULL)),
  FOREIGN KEY (tenant_id, conversation_id)   REFERENCES conversations (tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, origin_message_id) REFERENCES messages (tenant_id, id) ON DELETE SET NULL (origin_message_id),
  FOREIGN KEY (tenant_id, service_case_id)   REFERENCES service_cases (tenant_id, id),
  FOREIGN KEY (tenant_id, topic_thread_id)   REFERENCES topic_threads (tenant_id, id) ON DELETE SET NULL (topic_thread_id)
);
-- one OPEN obligation per message of origin: the manual command is idempotent
CREATE UNIQUE INDEX group_reply_obligations_open_origin_uq ON group_reply_obligations (tenant_id, conversation_id, origin_message_id) WHERE status = 'open' AND origin_message_id IS NOT NULL;
CREATE INDEX group_reply_obligations_open_idx ON group_reply_obligations (tenant_id, conversation_id) WHERE status = 'open';
CREATE INDEX group_reply_obligations_conv_idx ON group_reply_obligations (tenant_id, conversation_id, created_at DESC, id DESC);
CREATE INDEX group_reply_obligations_assignee_idx ON group_reply_obligations (tenant_id, assigned_user_id) WHERE status = 'open' AND assigned_user_id IS NOT NULL;

CREATE FUNCTION group_reply_obligations_guard() RETURNS TRIGGER
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF TG_OP = 'INSERT' THEN
    IF NEW.status <> 'open' THEN
      RAISE EXCEPTION 'an obligation is born open' USING ERRCODE = '23514';
    END IF;
    IF NOT public.conversation_is_group(NEW.tenant_id, NEW.conversation_id) THEN
      RAISE EXCEPTION 'a reply obligation belongs to a group conversation' USING ERRCODE = '23514';
    END IF;
    IF NEW.origin_message_id IS NULL OR public.message_created_at_in_conversation(NEW.tenant_id, NEW.conversation_id, NEW.origin_message_id) IS NULL THEN
      RAISE EXCEPTION 'the message of origin is not a message of this conversation' USING ERRCODE = '23514';
    END IF;
    IF NOT public.is_system_admin() THEN
      NEW.created_by_user_id := public.current_user_id();
    END IF;
    NEW.closed_at := NULL; NEW.closed_by_user_id := NULL; NEW.reopen_count := 0; NEW.version := 1;
    NEW.created_at := now(); NEW.updated_at := now();
  ELSE
    IF (NEW.tenant_id, NEW.conversation_id, NEW.created_at) IS DISTINCT FROM (OLD.tenant_id, OLD.conversation_id, OLD.created_at)
       OR NEW.created_by_user_id IS DISTINCT FROM OLD.created_by_user_id
       OR (NEW.origin_message_id IS DISTINCT FROM OLD.origin_message_id AND NEW.origin_message_id IS NOT NULL) THEN
      RAISE EXCEPTION 'the identity of a reply obligation never changes' USING ERRCODE = '23514';
    END IF;
    IF NEW.status IS DISTINCT FROM OLD.status THEN
      IF OLD.status = 'open' THEN
        NEW.closed_at := now();
        IF NOT public.is_system_admin() THEN NEW.closed_by_user_id := public.current_user_id(); END IF;
      ELSIF NEW.status = 'open' THEN
        NEW.closed_at := NULL; NEW.closed_by_user_id := NULL; NEW.reopen_count := OLD.reopen_count + 1;
      ELSE
        RAISE EXCEPTION 'a closed obligation is reopened before it is closed another way' USING ERRCODE = '23514';
      END IF;
    ELSIF NEW.closed_at IS DISTINCT FROM OLD.closed_at OR NEW.closed_by_user_id IS DISTINCT FROM OLD.closed_by_user_id OR NEW.reopen_count IS DISTINCT FROM OLD.reopen_count THEN
      RAISE EXCEPTION 'closing facts only change with the status' USING ERRCODE = '23514';
    END IF;
    NEW.version := OLD.version + 1;
    NEW.updated_at := now();
  END IF;
  IF NEW.assigned_user_id IS NOT NULL AND (TG_OP = 'INSERT' OR NEW.assigned_user_id IS DISTINCT FROM OLD.assigned_user_id)
     AND NOT public.service_active_member(NEW.tenant_id, NEW.assigned_user_id) THEN
    RAISE EXCEPTION 'an obligation is assigned to an active member of the company' USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER group_reply_obligations_guard_trg BEFORE INSERT OR UPDATE ON group_reply_obligations
  FOR EACH ROW EXECUTE FUNCTION group_reply_obligations_guard();

CREATE FUNCTION group_reply_obligations_realtime() RETURNS TRIGGER
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  PERFORM public.realtime_emit(NEW.tenant_id, 'conversation_updated', NEW.conversation_id,
    jsonb_build_object('reason', 'reply_obligation', 'obligation_id', NEW.id, 'status', NEW.status));
  RETURN NEW;
END $$;
CREATE TRIGGER group_reply_obligations_realtime_trg AFTER INSERT OR UPDATE ON group_reply_obligations
  FOR EACH ROW EXECUTE FUNCTION group_reply_obligations_realtime();

ALTER TABLE group_reply_obligations ENABLE ROW LEVEL SECURITY;
ALTER TABLE group_reply_obligations FORCE ROW LEVEL SECURITY;
-- Visible exactly when the group conversation is (membership + group.read + queue scope, or the Hub's delegated/reach rules: the EXISTS runs under the caller's
-- own RLS, so conversations_group_guard is the group guard of this table too).
CREATE POLICY group_reply_obligations_read ON group_reply_obligations FOR SELECT
  USING ((SELECT is_system_admin())
         OR EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = group_reply_obligations.tenant_id AND c.id = group_reply_obligations.conversation_id));
CREATE POLICY group_reply_obligations_insert ON group_reply_obligations FOR INSERT
  WITH CHECK ((SELECT is_system_admin())
              OR (actor_has_permission(tenant_id, (SELECT current_user_id()), 'service.create')
                  AND EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = group_reply_obligations.tenant_id AND c.id = group_reply_obligations.conversation_id)));
CREATE POLICY group_reply_obligations_update ON group_reply_obligations FOR UPDATE
  USING ((SELECT is_system_admin())
         OR (actor_has_permission(tenant_id, (SELECT current_user_id()), 'service.create')
             AND EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = group_reply_obligations.tenant_id AND c.id = group_reply_obligations.conversation_id)))
  WITH CHECK ((SELECT is_system_admin())
         OR (actor_has_permission(tenant_id, (SELECT current_user_id()), 'service.create')
             AND EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = group_reply_obligations.tenant_id AND c.id = group_reply_obligations.conversation_id)));
CREATE POLICY group_reply_obligations_acting_pin ON group_reply_obligations AS RESTRICTIVE
  USING (acting_hub() IS NULL OR tenant_id = acting_tenant());
-- nothing is deleted: an obligation is history (dismissed / resolved)
REVOKE ALL ON group_reply_obligations FROM omnira_app;
GRANT SELECT, INSERT, UPDATE ON group_reply_obligations TO omnira_app;
