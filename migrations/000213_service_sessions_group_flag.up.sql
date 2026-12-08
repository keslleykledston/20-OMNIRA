-- RLS cost (owner item 7, docs/perf/RLS-BENCHMARK.md). Two measured causes, two fixes, no change of meaning:
--
-- 1. group_conversation_readable() cost ~295 us per call as the application role (its parts: ~3 us each for the four session readers, ~11 us for
--    actor_has_permission). It is a non-inlinable SQL function (SET search_path) whose body calls another SQL function that runs a query
--    (actor_has_permission). Likely cause (not proven from the source): a SQL function body gets a fresh execution state per call in
--    PostgreSQL 16, so the inner function is set up again on every row. Measured: the same body as PL/pgSQL (plans cached for the session)
--    ~16 us vs ~165 us as SQL, same throwaway database (mode off). Every group guard calls it (000209, 000210), so every guard gets cheaper, group rows included.
--    The body below is the 000209 expression, character for character; volatility, search_path and (non-)SECURITY DEFINER are unchanged.
--
-- 2. The group guard of service_sessions (000209) called group_conversation_readable() and/or conversation_is_group() for EVERY row, private
--    rows included: "count open service sessions" measured 3.4 s as the application role vs 1 ms as the owner on 10 000 sessions (48 ms on
--    origin/main, which has no group guard). service_sessions gets the same cheap shape migration 000210 gave messages: a column that says
--    whether the session belongs to a group conversation, kept by a BEFORE trigger from the conversation itself, never by the writer.
--
-- Same security meaning, exactly. The old guard was
--     conversation_id IS NULL OR group_conversation_readable(tenant_id) OR NOT conversation_is_group(tenant_id, conversation_id)
-- and the new one is
--     NOT in_group_conversation OR group_conversation_readable(tenant_id)
-- with in_group_conversation = conversation_is_group(tenant_id, conversation_id) (false when conversation_id IS NULL, the function's own
-- first test). The two are the same predicate as long as conversation_is_group(tenant_id, conversation_id) of a stored session never
-- changes, which the schema already guarantees:
--   * a session's tenant_id and conversation_id never change (service_sessions_before_update, 000150);
--   * the conversation exists while the session does (FK (tenant_id, conversation_id) -> conversations, no cascade);
--   * a conversation never becomes or stops being a group conversation (conversations_wa_group_immutable_trg, 000209).
-- The trigger still recomputes on any UPDATE that names the column (or the identity columns), so a writer can never forge the flag; it is a
-- BEFORE trigger, so the RESTRICTIVE policy's WITH CHECK sees the recomputed value.
--
-- service_session_is_group() (used by the guards of cases, tasks, links, events, requests, receipts, episodes and by the "no bridges"
-- triggers) reads the same column instead of joining conversations: same answer by the invariant above, one lookup instead of two.
--
-- Rollback: the down migration restores the 000209 policy and function bodies exactly and drops the column and its trigger.

-- ------------------------------------------------------------------------------------------------------------------------ 1. the predicate
CREATE OR REPLACE FUNCTION group_conversation_readable(p_tenant UUID) RETURNS BOOLEAN
LANGUAGE plpgsql STABLE SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  RETURN public.is_system_admin()
      OR (NOT public.ctx_acting_present() AND public.acting_hub() IS NULL
          AND COALESCE(public.actor_has_permission(p_tenant, public.current_user_id(), 'group.read'), false));
END $$;

-- ------------------------------------------------------------------------------------------------------------------------ 2. the column
ALTER TABLE service_sessions ADD COLUMN in_group_conversation BOOLEAN NOT NULL DEFAULT false;

-- backfill: only sessions of group conversations change. service_sessions_before_update (000150) asks the writer for service.update and
-- advances version/updated_at; this is a schema backfill by the owner, not a change of the session, so it is skipped for this statement only
-- (the migration runs in one transaction).
ALTER TABLE service_sessions DISABLE TRIGGER service_sessions_before_update_trg;
UPDATE service_sessions s SET in_group_conversation = true
  FROM conversations c
 WHERE c.tenant_id = s.tenant_id AND c.id = s.conversation_id AND c.wa_group_id IS NOT NULL;
ALTER TABLE service_sessions ENABLE TRIGGER service_sessions_before_update_trg;

-- SECURITY DEFINER through conversation_is_group (000209): the answer must not depend on what the writer can see.
CREATE FUNCTION service_sessions_set_in_group_conversation() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  NEW.in_group_conversation := public.conversation_is_group(NEW.tenant_id, NEW.conversation_id);
  RETURN NEW;
END $$;
-- named so it fires after service_sessions_before_insert_trg / _before_update_trg (BEFORE triggers fire in name order); neither changes
-- conversation_id or tenant_id, the update one refuses any change to them.
CREATE TRIGGER service_sessions_set_in_group_conversation_trg BEFORE INSERT OR UPDATE OF conversation_id, tenant_id, in_group_conversation
  ON service_sessions FOR EACH ROW EXECUTE FUNCTION service_sessions_set_in_group_conversation();

-- ------------------------------------------------------------------------------------------------------------------------ the guard
-- the cheap row test first: a private session never calls group_conversation_readable()
ALTER POLICY service_sessions_group_guard ON service_sessions
  USING (NOT in_group_conversation OR group_conversation_readable(tenant_id));

-- ------------------------------------------------------------------------------------------------------------------------ the helper
CREATE OR REPLACE FUNCTION service_session_is_group(p_tenant UUID, p_session UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_session IS NOT NULL AND EXISTS (
    SELECT 1 FROM public.service_sessions s WHERE s.tenant_id = p_tenant AND s.id = p_session AND s.in_group_conversation)
$$;
