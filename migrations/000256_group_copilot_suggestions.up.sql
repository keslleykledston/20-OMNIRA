-- 000256_group_copilot_suggestions.up.sql — group-operations F7 (ADR-0062, ADR-0060, P08): the contextual, multi-subject copilot of a group. Additive, behind the company's
-- switch `group_copilot_subjects` (default OFF) AND the group's own AI consent (wa_groups.enabled + ai_enabled, ADR-0060 §1).
--
-- 1. group_ops_flag(): the closed list of keys gains group_copilot_subjects (CREATE OR REPLACE; same signature and grants).
-- 2. group_copilot_jobs: the durable queue, ONE PENDING JOB PER GROUP CONVERSATION (partial unique index; every new message of the group merges into it: the debounce window
--    and the maximum wait are computed from first_message_at / last_message_at by intelligence/contextwindow.Policy in the runner, so they are configurable and testable with an
--    injected clock). Written only by the trigger below (a new inbound message of a group) and by the system worker; nobody else.
-- 3. group_copilot_watermarks: where the incremental reading of a conversation stopped (only moves forward; system only).
-- 4. group_copilot_suggestions: what the model SUGGESTS. Never an action: proposed | accepted | rejected | superseded | expired. Every suggestion cites messages of THIS conversation
--    (and a subject / ticket of this conversation) — the database refuses an invented id. Created by the system worker only; a person changes only the STATUS of a suggestion
--    still `proposed` (accept / reject), through the application, which calls the existing commands with that person's own permissions. Idempotent per
--    (conversation, watermark message, fingerprint): a retried job never duplicates.
-- 5. Realtime: conversation_updated with data.reason = 'copilot_suggestion' (references only), only for companies with the switch ON.
SET LOCAL lock_timeout = '5s';

-- ------------------------------------------------------------------------------------------------------------------------ 1. switch
CREATE OR REPLACE FUNCTION group_ops_flag(p_tenant UUID, p_key TEXT) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_key IN ('inbox_group_views', 'group_reply_obligations', 'group_lifecycle_policy', 'group_case_subjects', 'group_erp_central', 'group_copilot_subjects')
     AND COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = p_tenant AND e.capability = p_key), false)
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant))
$$;

-- ------------------------------------------------------------------------------------------------------------------------ 2. the queue
CREATE TABLE group_copilot_jobs (
  id               UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id        UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  conversation_id  UUID NOT NULL,
  state            TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'running', 'completed', 'skipped', 'failed', 'requeued')),
  first_message_at TIMESTAMPTZ NOT NULL,
  last_message_at  TIMESTAMPTZ NOT NULL,
  last_message_id  UUID NOT NULL,
  message_count    INTEGER NOT NULL DEFAULT 1 CHECK (message_count >= 1),
  attempts         INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
  next_attempt_at  TIMESTAMPTZ,
  locked_until     TIMESTAMPTZ,
  last_error_class TEXT CHECK (last_error_class IS NULL OR char_length(last_error_class) <= 60),
  skip_reason      TEXT CHECK (skip_reason IS NULL OR char_length(skip_reason) <= 60),
  started_at       TIMESTAMPTZ,
  completed_at     TIMESTAMPTZ,
  created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK (last_message_at >= first_message_at),
  FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations (tenant_id, id) ON DELETE CASCADE
);
-- the dedupe: at most ONE pending job per group conversation; at most one running (a group is read by one worker at a time)
CREATE UNIQUE INDEX group_copilot_jobs_pending_uq ON group_copilot_jobs (tenant_id, conversation_id) WHERE state = 'pending';
CREATE UNIQUE INDEX group_copilot_jobs_running_uq ON group_copilot_jobs (tenant_id, conversation_id) WHERE state = 'running';
CREATE INDEX group_copilot_jobs_claim_idx ON group_copilot_jobs (last_message_at) WHERE state = 'pending';
CREATE INDEX group_copilot_jobs_lease_idx ON group_copilot_jobs (locked_until) WHERE state = 'running';

-- ------------------------------------------------------------------------------------------------------------------------ 3. the watermark
CREATE TABLE group_copilot_watermarks (
  tenant_id       UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  conversation_id UUID NOT NULL,
  last_message_id UUID NOT NULL,
  last_message_at TIMESTAMPTZ NOT NULL,
  updated_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, conversation_id),
  FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations (tenant_id, id) ON DELETE CASCADE
);

-- ------------------------------------------------------------------------------------------------------------------------ 4. the suggestions
CREATE TABLE group_copilot_suggestions (
  id                   UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id            UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  conversation_id      UUID NOT NULL,
  kind                 TEXT NOT NULL CHECK (kind IN ('assign_message', 'new_subject', 'reply_obligation', 'subject_summary', 'reply_draft', 'case_comment_draft')),
  status               TEXT NOT NULL DEFAULT 'proposed' CHECK (status IN ('proposed', 'accepted', 'rejected', 'superseded', 'expired')),
  service_case_id      UUID,
  external_ticket_id   TEXT CHECK (external_ticket_id IS NULL OR char_length(external_ticket_id) BETWEEN 1 AND 128),
  title                TEXT CHECK (title IS NULL OR char_length(btrim(title)) BETWEEN 3 AND 160),
  body                 TEXT CHECK (body IS NULL OR char_length(btrim(body)) BETWEEN 1 AND 2000),
  evidence_message_ids UUID[] NOT NULL CHECK (cardinality(evidence_message_ids) BETWEEN 1 AND 10),
  confidence           TEXT NOT NULL DEFAULT 'medium' CHECK (confidence IN ('high', 'medium', 'low')),
  based_on_state_hash  TEXT NOT NULL CHECK (based_on_state_hash ~ '^[0-9a-f]{64}$'),
  watermark_message_id UUID NOT NULL,
  fingerprint          TEXT NOT NULL CHECK (fingerprint ~ '^[0-9a-f]{64}$'),
  prompt_version       TEXT CHECK (prompt_version IS NULL OR char_length(prompt_version) <= 40),
  provider             TEXT CHECK (provider IS NULL OR char_length(provider) <= 60),
  model                TEXT CHECK (model IS NULL OR char_length(model) <= 120),
  superseded_reason    TEXT CHECK (superseded_reason IS NULL OR superseded_reason IN ('state_changed', 'stale_watermark')),
  decided_by           UUID REFERENCES users(id) ON DELETE SET NULL,
  decided_at           TIMESTAMPTZ,
  decision_reason      TEXT CHECK (decision_reason IS NULL OR char_length(btrim(decision_reason)) BETWEEN 1 AND 300),
  accepted_ref         JSONB,
  version              INTEGER NOT NULL DEFAULT 1 CHECK (version >= 1),
  created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, id),
  UNIQUE (tenant_id, conversation_id, watermark_message_id, fingerprint),
  CHECK ((kind = 'assign_message')     = false OR service_case_id IS NOT NULL),
  CHECK ((kind = 'new_subject')        = false OR title IS NOT NULL),
  CHECK ((kind = 'subject_summary')    = false OR (service_case_id IS NOT NULL AND body IS NOT NULL)),
  CHECK ((kind = 'reply_draft')        = false OR body IS NOT NULL),
  CHECK ((kind = 'case_comment_draft') = false OR (service_case_id IS NOT NULL AND external_ticket_id IS NOT NULL AND body IS NOT NULL)),
  CHECK ((status = 'superseded') = (superseded_reason IS NOT NULL)),
  FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations (tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, service_case_id) REFERENCES service_cases (tenant_id, id)
);
CREATE INDEX group_copilot_suggestions_conv_idx ON group_copilot_suggestions (tenant_id, conversation_id, created_at DESC, id DESC);
CREATE INDEX group_copilot_suggestions_proposed_idx ON group_copilot_suggestions (tenant_id, conversation_id) WHERE status = 'proposed';

CREATE FUNCTION group_copilot_suggestions_guard() RETURNS TRIGGER
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
  v_msg UUID;
BEGIN
  IF TG_OP = 'INSERT' THEN
    IF NEW.status NOT IN ('proposed', 'superseded') THEN
      RAISE EXCEPTION 'a suggestion is born proposed (or superseded, when it arrives late)' USING ERRCODE = '23514';
    END IF;
    IF NOT public.conversation_is_group(NEW.tenant_id, NEW.conversation_id) THEN
      RAISE EXCEPTION 'a copilot suggestion belongs to a group conversation' USING ERRCODE = '23514';
    END IF;
    -- the model never invents what the suggestion stands on: every cited message is a message of THIS conversation (never a private note), the subject is one of it
    FOREACH v_msg IN ARRAY NEW.evidence_message_ids LOOP
      IF public.message_created_at_in_conversation(NEW.tenant_id, NEW.conversation_id, v_msg) IS NULL THEN
        RAISE EXCEPTION 'the evidence is not a message of this conversation' USING ERRCODE = '23514';
      END IF;
    END LOOP;
    IF NEW.service_case_id IS NOT NULL AND NOT public.service_case_in_conversation(NEW.tenant_id, NEW.service_case_id, NEW.conversation_id) THEN
      RAISE EXCEPTION 'the occurrence does not belong to this conversation' USING ERRCODE = '23514';
    END IF;
    NEW.decided_by := NULL; NEW.decided_at := NULL; NEW.decision_reason := NULL; NEW.accepted_ref := NULL;
    NEW.version := 1; NEW.created_at := now(); NEW.updated_at := now();
  ELSE
    IF (NEW.tenant_id, NEW.conversation_id, NEW.kind, NEW.service_case_id, NEW.external_ticket_id, NEW.title, NEW.body, NEW.evidence_message_ids, NEW.confidence,
        NEW.based_on_state_hash, NEW.watermark_message_id, NEW.fingerprint, NEW.created_at)
       IS DISTINCT FROM
       (OLD.tenant_id, OLD.conversation_id, OLD.kind, OLD.service_case_id, OLD.external_ticket_id, OLD.title, OLD.body, OLD.evidence_message_ids, OLD.confidence,
        OLD.based_on_state_hash, OLD.watermark_message_id, OLD.fingerprint, OLD.created_at) THEN
      RAISE EXCEPTION 'what a suggestion says never changes' USING ERRCODE = '23514';
    END IF;
    IF OLD.status <> 'proposed' OR NEW.status = 'proposed' THEN
      RAISE EXCEPTION 'a decided suggestion is final' USING ERRCODE = '23514';
    END IF;
    IF NEW.status = 'superseded' AND NEW.superseded_reason IS NULL THEN
      NEW.superseded_reason := 'state_changed';
    END IF;
    NEW.decided_at := now();
    IF NEW.status IN ('accepted', 'rejected') AND NOT public.is_system_admin() THEN
      NEW.decided_by := public.current_user_id();
    END IF;
    NEW.version := OLD.version + 1;
    NEW.updated_at := now();
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER group_copilot_suggestions_guard_trg BEFORE INSERT OR UPDATE ON group_copilot_suggestions
  FOR EACH ROW EXECUTE FUNCTION group_copilot_suggestions_guard();

-- the list of the people looking at the group refreshes: references only (suggestion id, kind, status), never text. Only for a company with the switch ON.
CREATE FUNCTION group_copilot_suggestions_realtime() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF NOT COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = NEW.tenant_id AND e.capability = 'group_copilot_subjects'), false) THEN
    RETURN NULL;
  END IF;
  PERFORM public.realtime_emit(NEW.tenant_id, 'conversation_updated', NEW.conversation_id,
    jsonb_build_object('reason', 'copilot_suggestion', 'suggestion_id', NEW.id, 'kind', NEW.kind, 'status', NEW.status));
  RETURN NULL;
END $$;
CREATE TRIGGER group_copilot_suggestions_realtime_trg AFTER INSERT OR UPDATE ON group_copilot_suggestions
  FOR EACH ROW EXECUTE FUNCTION group_copilot_suggestions_realtime();

-- ------------------------------------------------------------------------------------------------------------------------ the queue's only producer
-- A new INBOUND message of a group conversation joins the group's pending job (creating it when there is none). Nothing is queued unless the company's switch is ON AND the group is
-- collected with its AI consent ON; a message older than two hours when it is stored is history (an import, a backfill), never live work. The message text is not read here.
CREATE FUNCTION group_copilot_enqueue() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF NEW.created_at < now() - interval '2 hours' THEN
    RETURN NULL;
  END IF;
  IF NOT COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = NEW.tenant_id AND e.capability = 'group_copilot_subjects'), false) THEN
    RETURN NULL;
  END IF;
  IF NOT EXISTS (SELECT 1 FROM public.conversations c JOIN public.wa_groups g ON g.tenant_id = c.tenant_id AND g.id = c.wa_group_id
                  WHERE c.tenant_id = NEW.tenant_id AND c.id = NEW.conversation_id AND g.enabled AND g.ai_enabled) THEN
    RETURN NULL;
  END IF;
  INSERT INTO public.group_copilot_jobs AS j (tenant_id, conversation_id, first_message_at, last_message_at, last_message_id)
  VALUES (NEW.tenant_id, NEW.conversation_id, NEW.created_at, NEW.created_at, NEW.id)
  ON CONFLICT (tenant_id, conversation_id) WHERE state = 'pending' DO UPDATE SET
    first_message_at = LEAST(j.first_message_at, EXCLUDED.first_message_at),
    last_message_id  = CASE WHEN EXCLUDED.last_message_at >= j.last_message_at THEN EXCLUDED.last_message_id ELSE j.last_message_id END,
    last_message_at  = GREATEST(j.last_message_at, EXCLUDED.last_message_at),
    message_count    = j.message_count + 1,
    updated_at       = now();
  RETURN NULL;
END $$;
CREATE TRIGGER messages_group_copilot_enqueue AFTER INSERT ON messages
  FOR EACH ROW WHEN (NEW.in_group_conversation AND NOT NEW.private AND NEW.direction = 'inbound')
  EXECUTE FUNCTION group_copilot_enqueue();

-- ------------------------------------------------------------------------------------------------------------------------ RLS
ALTER TABLE group_copilot_jobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE group_copilot_jobs FORCE ROW LEVEL SECURITY;
CREATE POLICY group_copilot_jobs_system ON group_copilot_jobs FOR ALL USING ((SELECT is_system_admin())) WITH CHECK ((SELECT is_system_admin()));
CREATE POLICY group_copilot_jobs_acting_pin ON group_copilot_jobs AS RESTRICTIVE USING (acting_hub() IS NULL OR tenant_id = acting_tenant());
REVOKE ALL ON group_copilot_jobs FROM omnira_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON group_copilot_jobs TO omnira_app;

ALTER TABLE group_copilot_watermarks ENABLE ROW LEVEL SECURITY;
ALTER TABLE group_copilot_watermarks FORCE ROW LEVEL SECURITY;
CREATE POLICY group_copilot_watermarks_system ON group_copilot_watermarks FOR ALL USING ((SELECT is_system_admin())) WITH CHECK ((SELECT is_system_admin()));
CREATE POLICY group_copilot_watermarks_acting_pin ON group_copilot_watermarks AS RESTRICTIVE USING (acting_hub() IS NULL OR tenant_id = acting_tenant());
REVOKE ALL ON group_copilot_watermarks FROM omnira_app;
GRANT SELECT, INSERT, UPDATE ON group_copilot_watermarks TO omnira_app;

ALTER TABLE group_copilot_suggestions ENABLE ROW LEVEL SECURITY;
ALTER TABLE group_copilot_suggestions FORCE ROW LEVEL SECURITY;
-- visible exactly when the group conversation is (membership + group.read + queue scope, or the Hub's delegated/reach rules: the EXISTS runs under the caller's own RLS)
CREATE POLICY group_copilot_suggestions_read ON group_copilot_suggestions FOR SELECT
  USING ((SELECT is_system_admin())
         OR EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = group_copilot_suggestions.tenant_id AND c.id = group_copilot_suggestions.conversation_id));
-- only the worker (a system session) creates a suggestion
CREATE POLICY group_copilot_suggestions_insert ON group_copilot_suggestions FOR INSERT WITH CHECK ((SELECT is_system_admin()));
-- a person decides one (accept / reject): the company's switch ON and the conversation visible to them; the permission of the ACTION is asked by the application
CREATE POLICY group_copilot_suggestions_update ON group_copilot_suggestions FOR UPDATE
  USING ((SELECT is_system_admin())
         OR (group_ops_flag(tenant_id, 'group_copilot_subjects')
             AND EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = group_copilot_suggestions.tenant_id AND c.id = group_copilot_suggestions.conversation_id)))
  WITH CHECK ((SELECT is_system_admin())
         OR (group_ops_flag(tenant_id, 'group_copilot_subjects')
             AND EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = group_copilot_suggestions.tenant_id AND c.id = group_copilot_suggestions.conversation_id)));
CREATE POLICY group_copilot_suggestions_acting_pin ON group_copilot_suggestions AS RESTRICTIVE USING (acting_hub() IS NULL OR tenant_id = acting_tenant());
-- nothing is deleted: a suggestion is history
REVOKE ALL ON group_copilot_suggestions FROM omnira_app;
GRANT SELECT, INSERT, UPDATE ON group_copilot_suggestions TO omnira_app;
