-- Retention policy per tenant (OMNIRA Copilot homologation, decision 3). It DESCRIBES how long each KIND of data is meant to be kept, REPORTS what is past that
-- (a simulation that deletes nothing), protects what is under a legal hold, and can ERASE only the assistant's own derived memory (copilot_*), and only when two
-- independent switches are on (the tenant's enforcement flag here and the server's OMNIRA_RETENTION_EXECUTE_ENABLED). It is NOT a second sweep: the media file
-- sweep, the group archive and the event journal trim keep running as they did; operational history, media, summaries and audit are report-only here.
-- Values are product defaults pending approval of the privacy policy and contracts; they are not a statement of LGPD compliance.
CREATE TABLE tenant_retention_policies (
  tenant_id            UUID PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
  messages_days        INTEGER NOT NULL DEFAULT 365 CHECK (messages_days BETWEEN 30 AND 3650),
  media_days           INTEGER NOT NULL DEFAULT 180 CHECK (media_days BETWEEN 7 AND 3650),
  copilot_private_days INTEGER NOT NULL DEFAULT 90  CHECK (copilot_private_days BETWEEN 7 AND 3650),
  summaries_days       INTEGER NOT NULL DEFAULT 365 CHECK (summaries_days BETWEEN 30 AND 3650),
  media_analysis_days  INTEGER NOT NULL DEFAULT 180 CHECK (media_analysis_days BETWEEN 7 AND 3650),
  ai_cache_hours       INTEGER NOT NULL DEFAULT 24  CHECK (ai_cache_hours BETWEEN 1 AND 720),
  audit_days           INTEGER NOT NULL DEFAULT 365 CHECK (audit_days BETWEEN 90 AND 3650),
  -- a tenant-level switch for ERASING derived data. Off unless an administrator turns it on; the server has its own switch too.
  enforcement_enabled  BOOLEAN NOT NULL DEFAULT false,
  updated_by           UUID REFERENCES users(id) ON DELETE SET NULL,
  created_at           TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at           TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Legal hold: while a hold is active nothing it covers is reported as eligible or erased. Holds are released, never deleted (the app role has no DELETE).
CREATE TABLE retention_legal_holds (
  id              UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id       UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  scope           TEXT NOT NULL CHECK (scope IN ('tenant','conversation')),
  conversation_id UUID,
  reason          TEXT NOT NULL CHECK (char_length(reason) BETWEEN 5 AND 500),
  created_by      UUID REFERENCES users(id) ON DELETE SET NULL,
  created_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  released_at     TIMESTAMPTZ,
  released_by     UUID REFERENCES users(id) ON DELETE SET NULL,
  CHECK ((scope = 'tenant' AND conversation_id IS NULL) OR (scope = 'conversation' AND conversation_id IS NOT NULL)),
  CHECK ((released_at IS NULL) = (released_by IS NULL) OR released_by IS NULL),
  FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations(tenant_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX retention_legal_holds_active_idx ON retention_legal_holds (tenant_id, scope, COALESCE(conversation_id, '00000000-0000-0000-0000-000000000000'::uuid)) WHERE released_at IS NULL;

-- Every simulation and every erasure leaves a row: the policy in force and COUNTS only (never content).
CREATE TABLE retention_runs (
  id           UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id    UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  kind         TEXT NOT NULL CHECK (kind IN ('simulation','execution')),
  status       TEXT NOT NULL CHECK (status IN ('completed','refused','failed')),
  requested_by UUID REFERENCES users(id) ON DELETE SET NULL,
  policy       JSONB NOT NULL,
  report       JSONB NOT NULL CHECK (pg_column_size(report) <= 32768),
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX retention_runs_tenant_idx ON retention_runs (tenant_id, created_at DESC);

DO $$
DECLARE t TEXT;
BEGIN
  FOREACH t IN ARRAY ARRAY['tenant_retention_policies','retention_legal_holds','retention_runs'] LOOP
    EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY', t);
    EXECUTE format('ALTER TABLE %I FORCE ROW LEVEL SECURITY', t);
    EXECUTE format('CREATE POLICY %I ON %I FOR SELECT USING (actor_has_permission(tenant_id, current_user_id(), ''tenant.manage'') OR is_system_admin())', t || '_select', t);
    EXECUTE format('CREATE POLICY %I ON %I FOR INSERT WITH CHECK (actor_has_permission(tenant_id, current_user_id(), ''tenant.manage'') OR is_system_admin())', t || '_insert', t);
  END LOOP;
END $$;
CREATE POLICY tenant_retention_policies_update ON tenant_retention_policies FOR UPDATE
  USING (actor_has_permission(tenant_id, current_user_id(), 'tenant.manage') OR is_system_admin())
  WITH CHECK (actor_has_permission(tenant_id, current_user_id(), 'tenant.manage') OR is_system_admin());
CREATE POLICY retention_legal_holds_update ON retention_legal_holds FOR UPDATE
  USING (actor_has_permission(tenant_id, current_user_id(), 'tenant.manage') OR is_system_admin())
  WITH CHECK (actor_has_permission(tenant_id, current_user_id(), 'tenant.manage') OR is_system_admin());
GRANT SELECT, INSERT, UPDATE ON tenant_retention_policies, retention_legal_holds TO omnira_app;
GRANT SELECT, INSERT ON retention_runs TO omnira_app;   -- append-only: no UPDATE, no DELETE

-- ------------------------------------------------------------------------------------------------------------------------------------------------
-- The report. SECURITY DEFINER because operational tables are scoped by queue/visibility (an administrator would see a part) and the assistant's tables are
-- private to their author; the function answers COUNTS ONLY, and only to an administrator of THAT tenant (checked here, not trusted from the caller).
-- Cutoffs come from the caller (policy days applied to now()). A tenant-wide hold makes every category "held".
CREATE FUNCTION retention_report(
  p_tenant UUID, c_messages TIMESTAMPTZ, c_media TIMESTAMPTZ, c_copilot TIMESTAMPTZ, c_summaries TIMESTAMPTZ, c_analysis TIMESTAMPTZ, c_audit TIMESTAMPTZ)
RETURNS JSONB
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
AS $$
DECLARE
  tenant_hold BOOLEAN;
  held UUID[];
  r JSONB := '{}'::jsonb;
  n_all BIGINT; n_held BIGINT;
  a BIGINT; rv BIGINT; prot BIGINT; hd BIGINT; msgs BIGINT; props BIGINT;
BEGIN
  IF NOT (actor_has_permission(p_tenant, current_user_id(), 'tenant.manage') OR is_system_admin()) THEN
    RAISE EXCEPTION 'not authorized' USING ERRCODE = '42501';
  END IF;
  PERFORM set_config('statement_timeout', '60000', true);
  SELECT EXISTS (SELECT 1 FROM retention_legal_holds WHERE tenant_id = p_tenant AND released_at IS NULL AND scope = 'tenant') INTO tenant_hold;
  SELECT COALESCE(array_agg(conversation_id), '{}') INTO held FROM retention_legal_holds WHERE tenant_id = p_tenant AND released_at IS NULL AND scope = 'conversation';
  r := jsonb_build_object('tenant_hold', tenant_hold, 'held_conversations', cardinality(held));

  -- operational history (REPORT ONLY)
  SELECT count(*), count(*) FILTER (WHERE tenant_hold OR conversation_id = ANY(held)) INTO n_all, n_held FROM messages WHERE tenant_id = p_tenant AND created_at < c_messages;
  r := r || jsonb_build_object('messages', jsonb_build_object('past_retention', n_all, 'eligible', n_all - n_held, 'held', n_held));

  -- original media files (REPORT ONLY: the existing media sweep keeps its own window)
  SELECT count(*), count(*) FILTER (WHERE tenant_hold OR m.conversation_id = ANY(held)) INTO n_all, n_held
    FROM message_media mm JOIN messages m ON m.tenant_id = mm.tenant_id AND m.id = mm.message_id
   WHERE mm.tenant_id = p_tenant AND mm.file_purged_at IS NULL AND mm.created_at < c_media;
  r := r || jsonb_build_object('media_files', jsonb_build_object('past_retention', n_all, 'eligible', n_all - n_held, 'held', n_held));

  -- transcripts and media analyses (derived by AI; REPORT ONLY)
  SELECT count(*), count(*) FILTER (WHERE tenant_hold OR m.conversation_id = ANY(held)) INTO n_all, n_held
    FROM message_media_analysis ma JOIN messages m ON m.tenant_id = ma.tenant_id AND m.id = ma.message_id
   WHERE ma.tenant_id = p_tenant AND ma.created_at < c_analysis;
  r := r || jsonb_build_object('media_analysis', jsonb_build_object('past_retention', n_all, 'eligible', n_all - n_held, 'held', n_held));

  -- operational summaries (REPORT ONLY). A summary belongs to a topic thread; a conversation hold covers the thread's origin conversation.
  SELECT count(*), count(*) FILTER (WHERE tenant_hold OR tt.origin_conversation_id = ANY(held)) INTO n_all, n_held
    FROM topic_summaries ts JOIN topic_threads tt ON tt.tenant_id = ts.tenant_id AND tt.id = ts.topic_thread_id
   WHERE ts.tenant_id = p_tenant AND ts.created_at < c_summaries;
  r := r || jsonb_build_object('summaries', jsonb_build_object('past_retention', n_all, 'eligible', n_all - n_held, 'held', n_held));

  -- audit trail (REPORT ONLY, never erased by this feature: it is the evidence of what the others did)
  SELECT count(*) INTO n_all FROM audit_events WHERE tenant_id = p_tenant AND created_at < c_audit;
  r := r || jsonb_build_object('audit', jsonb_build_object('past_retention', n_all, 'eligible', CASE WHEN tenant_hold THEN 0 ELSE n_all END, 'held', CASE WHEN tenant_hold THEN n_all ELSE 0 END, 'erasable', false));

  -- the assistant's private memory (ERASABLE): sessions idle past the window, or whose author no longer has an active membership (access revoked).
  -- A session with a proposal still being decided/executed/reconciled is protected: its record is needed to settle it.
  WITH s AS (
    SELECT cs.id, cs.conversation_id,
           (cs.updated_at < c_copilot) AS aged,
           NOT EXISTS (SELECT 1 FROM memberships mb WHERE mb.tenant_id = cs.tenant_id AND mb.user_id = cs.user_id AND mb.status = 'active') AS revoked,
           (tenant_hold OR cs.conversation_id = ANY(held)) AS is_held,
           EXISTS (SELECT 1 FROM copilot_proposals p WHERE p.tenant_id = cs.tenant_id AND p.session_id = cs.id AND p.state IN ('confirmed','executing','uncertain')) AS pending
      FROM copilot_sessions cs WHERE cs.tenant_id = p_tenant
  )
  SELECT count(*) FILTER (WHERE aged AND NOT revoked AND NOT is_held AND NOT pending),
         count(*) FILTER (WHERE revoked AND NOT is_held AND NOT pending),
         count(*) FILTER (WHERE (aged OR revoked) AND pending AND NOT is_held),
         count(*) FILTER (WHERE (aged OR revoked) AND is_held)
    INTO a, rv, prot, hd FROM s;
  SELECT count(*) INTO msgs FROM copilot_messages cm JOIN copilot_sessions cs ON cs.tenant_id = cm.tenant_id AND cs.id = cm.session_id
   WHERE cm.tenant_id = p_tenant AND NOT (tenant_hold OR cs.conversation_id = ANY(held))
     AND (cs.updated_at < c_copilot OR NOT EXISTS (SELECT 1 FROM memberships mb WHERE mb.tenant_id = cs.tenant_id AND mb.user_id = cs.user_id AND mb.status = 'active'))
     AND NOT EXISTS (SELECT 1 FROM copilot_proposals p WHERE p.tenant_id = cs.tenant_id AND p.session_id = cs.id AND p.state IN ('confirmed','executing','uncertain'));
  SELECT count(*) INTO props FROM copilot_proposals cp JOIN copilot_sessions cs ON cs.tenant_id = cp.tenant_id AND cs.id = cp.session_id
   WHERE cp.tenant_id = p_tenant AND NOT (tenant_hold OR cs.conversation_id = ANY(held))
     AND (cs.updated_at < c_copilot OR NOT EXISTS (SELECT 1 FROM memberships mb WHERE mb.tenant_id = cs.tenant_id AND mb.user_id = cs.user_id AND mb.status = 'active'))
     AND NOT EXISTS (SELECT 1 FROM copilot_proposals p WHERE p.tenant_id = cs.tenant_id AND p.session_id = cs.id AND p.state IN ('confirmed','executing','uncertain'));
  r := r || jsonb_build_object('copilot_private', jsonb_build_object(
    'eligible_sessions_aged', a, 'eligible_sessions_access_revoked', rv, 'protected_by_pending_proposal', prot, 'held', hd,
    'eligible_messages', msgs, 'eligible_proposals', props, 'erasable', true));
  RETURN r;
END $$;

-- The erasure of the assistant's derived memory. Same eligibility as the report; refuses unless THIS tenant's policy row says enforcement is on. The CASCADE of
-- the session removes its messages and proposals. A bounded batch per call.
CREATE FUNCTION retention_copilot_purge(p_tenant UUID, c_copilot TIMESTAMPTZ, p_batch INTEGER DEFAULT 200)
RETURNS JSONB
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
AS $$
DECLARE
  ids UUID[];
  busy UUID[];
  days INTEGER;
  tenant_hold BOOLEAN;
  held UUID[];
  ns BIGINT; nm BIGINT; np BIGINT;
BEGIN
  IF NOT (actor_has_permission(p_tenant, current_user_id(), 'tenant.manage') OR is_system_admin()) THEN
    RAISE EXCEPTION 'not authorized' USING ERRCODE = '42501';
  END IF;
  IF p_batch < 1 OR p_batch > 1000 THEN RAISE EXCEPTION 'batch size out of range'; END IF;
  -- Serialize with the creation of a legal hold and with a change of the policy (triggers below): either waits for this batch, and a batch that starts
  -- after such a transaction began waits for it to finish, so the switch and the holds read next are never stale.
  PERFORM pg_advisory_xact_lock(hashtextextended('omnira.retention.' || p_tenant::text, 0));
  SELECT copilot_private_days INTO days FROM tenant_retention_policies WHERE tenant_id = p_tenant AND enforcement_enabled;
  IF NOT FOUND THEN
    RAISE EXCEPTION 'enforcement is not enabled for this tenant' USING ERRCODE = '55000';
  END IF;
  -- The caller computed c_copilot from the policy it read BEFORE the lock. Under the lock the policy is current: never erase anything that is not past the
  -- older of the two cutoffs (a longer retention set meanwhile wins; a shorter one never erases more than the caller asked).
  c_copilot := LEAST(c_copilot, now() - make_interval(days => days));
  SELECT EXISTS (SELECT 1 FROM retention_legal_holds WHERE tenant_id = p_tenant AND released_at IS NULL AND scope = 'tenant') INTO tenant_hold;
  IF tenant_hold THEN RETURN jsonb_build_object('sessions', 0, 'messages', 0, 'proposals', 0, 'blocked_by', 'tenant_hold'); END IF;
  SELECT COALESCE(array_agg(conversation_id), '{}') INTO held FROM retention_legal_holds WHERE tenant_id = p_tenant AND released_at IS NULL AND scope = 'conversation';
  -- Step 1: lock the candidate sessions (rows another transaction holds are skipped, never waited for). Step 2, a NEW statement with a fresh snapshot taken
  -- AFTER the locks: drop those with a proposal being decided/executed/reconciled. A proposal moving into such a state needs a share lock on its session
  -- (trigger copilot_proposals_guard_session), so it either committed before step 2 (and is seen) or waits for this transaction (and finds the session gone).
  SELECT COALESCE(array_agg(id), '{}') INTO ids FROM (
    SELECT cs.id FROM copilot_sessions cs
     WHERE cs.tenant_id = p_tenant AND NOT (cs.conversation_id = ANY(held))
       AND (cs.updated_at < c_copilot OR NOT EXISTS (SELECT 1 FROM memberships mb WHERE mb.tenant_id = cs.tenant_id AND mb.user_id = cs.user_id AND mb.status = 'active'))
       AND NOT EXISTS (SELECT 1 FROM copilot_proposals p WHERE p.tenant_id = cs.tenant_id AND p.session_id = cs.id AND p.state IN ('confirmed','executing','uncertain'))
     ORDER BY cs.updated_at LIMIT p_batch FOR UPDATE SKIP LOCKED) x;
  -- Lock the proposals of those sessions too, again without waiting: a session with a proposal row another transaction holds (a confirmation about to take its
  -- share lock on the session) is left alone, so the erasure never waits on a proposal while holding its session (no lock-order cycle with that transition).
  SELECT COALESCE(array_agg(session_id), '{}') INTO busy FROM (
    SELECT sid.session_id FROM (SELECT DISTINCT session_id FROM copilot_proposals WHERE tenant_id = p_tenant AND session_id = ANY(ids)) sid
     WHERE (SELECT count(*) FROM copilot_proposals q WHERE q.tenant_id = p_tenant AND q.session_id = sid.session_id)
        <> (SELECT count(*) FROM (SELECT 1 FROM copilot_proposals q2 WHERE q2.tenant_id = p_tenant AND q2.session_id = sid.session_id FOR UPDATE SKIP LOCKED) z)) b;
  SELECT COALESCE(array_agg(i), '{}') INTO ids FROM unnest(ids) AS i
   WHERE NOT (i = ANY(busy))
     AND NOT EXISTS (SELECT 1 FROM copilot_proposals p WHERE p.tenant_id = p_tenant AND p.session_id = i AND p.state IN ('confirmed','executing','uncertain'));
  SELECT count(*) INTO nm FROM copilot_messages WHERE tenant_id = p_tenant AND session_id = ANY(ids);
  SELECT count(*) INTO np FROM copilot_proposals WHERE tenant_id = p_tenant AND session_id = ANY(ids);
  DELETE FROM copilot_sessions WHERE tenant_id = p_tenant AND id = ANY(ids);
  GET DIAGNOSTICS ns = ROW_COUNT;
  RETURN jsonb_build_object('sessions', ns, 'messages', nm, 'proposals', np, 'blocked_by', NULL);
END $$;

-- Creating a legal hold, and changing the policy (the enforcement switch), take the same per-tenant lock as the erasure (held until the end of that transaction).
CREATE FUNCTION retention_hold_serialize() RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public, pg_temp
AS $$
BEGIN
  PERFORM pg_advisory_xact_lock(hashtextextended('omnira.retention.' || NEW.tenant_id::text, 0));
  RETURN NEW;
END $$;
CREATE TRIGGER retention_legal_holds_serialize BEFORE INSERT ON retention_legal_holds
  FOR EACH ROW EXECUTE FUNCTION retention_hold_serialize();
CREATE TRIGGER tenant_retention_policies_serialize BEFORE INSERT OR UPDATE ON tenant_retention_policies
  FOR EACH ROW EXECUTE FUNCTION retention_hold_serialize();

-- A proposal entering a state that needs its record (confirmed/executing/uncertain) takes a share lock on its session, which the erasure's row lock
-- conflicts with: the two cannot interleave in a way that erases a session whose proposal just started to execute. SECURITY DEFINER only so that the
-- lock is not subject to the row policies (the caller already owns the row; nothing is read or returned).
CREATE FUNCTION copilot_proposals_guard_session() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
AS $$
BEGIN
  PERFORM 1 FROM copilot_sessions WHERE tenant_id = NEW.tenant_id AND id = NEW.session_id FOR SHARE;
  RETURN NEW;
END $$;
CREATE TRIGGER copilot_proposals_guard_session BEFORE UPDATE OF state ON copilot_proposals
  FOR EACH ROW WHEN (NEW.state IN ('confirmed','executing','uncertain') AND OLD.state IS DISTINCT FROM NEW.state)
  EXECUTE FUNCTION copilot_proposals_guard_session();
REVOKE ALL ON FUNCTION copilot_proposals_guard_session() FROM PUBLIC;

REVOKE ALL ON FUNCTION retention_report(UUID, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ), retention_copilot_purge(UUID, TIMESTAMPTZ, INTEGER) FROM PUBLIC, omnira_app;
GRANT EXECUTE ON FUNCTION retention_report(UUID, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ), retention_copilot_purge(UUID, TIMESTAMPTZ, INTEGER) TO omnira_app;
