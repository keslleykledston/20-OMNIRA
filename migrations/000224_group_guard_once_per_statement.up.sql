-- Group guards evaluated ONCE per statement (ADR-0062 G4, open MEDIUM "per-row cost in the delegated context"; docs/perf/RLS-BENCHMARK.md
-- "Hub delegado"). Same security meaning, the work moves.
--
-- Measured (TestHubDelegatedRLSCost, application role, enforce): in the delegated context group_conversation_readable() costs ~870 us per call
-- (actor_has_permission -> delegated_permissions: an SQL function calling an SQL function, set up again on every row), against ~24 us for a member.
-- The guards call it per ROW, so the Workspace list of a Hub agent with group.read took ~45 s per page (member supervisor ~3.6 s, same data):
-- the "waiting since" lateral of the list reads every inbound message of each open group conversation, and every one of those rows paid the guard
-- of messages AND, through the messages policy, the guard of conversations. The guards that test group_conversation_readable() first
-- (service_tasks, service_cases, context_events, ...) paid it on every private row too.
--
-- The fix: the SET of companies whose group conversations the current context may read is computed once per statement (an uncorrelated
-- sub-select, so PostgreSQL runs it as an InitPlan, exactly like acting_scope() since 000114), and each row only tests membership in that set.
--   group_readable_tenants(p_reach) = { t : group_conversation_access(t, NULL, false) holds for a person (p_reach: Hub-tab reach included) }
-- For a person the candidates are only the companies they have a membership or a Hub grant in (group_candidate_tenants): outside them the old
-- predicate was false (member branch needs an active membership, Hub-tab reach needs a grant, the delegated branch needs t = acting_tenant()).
-- A system session is the separate (SELECT is_system_admin()) term, as the old predicate answered true first. Each candidate is judged by the SAME
-- functions as before (actor_has_permission, group_conversation_hub_reach), so the meaning cannot drift.
-- Within a statement this is what STABLE already allowed; across statements nothing is cached (a revoked grant or a lost key is seen by the next
-- statement, and lock_served_tenant pins the delegated chain for the whole transaction anyway).
--
-- The conversations guard keeps its per-row queue test for the Hub-tab reach (that one depends on the row's queue): sys OR t in the set WITHOUT
-- reach OR group_conversation_hub_reach(t, queue, true) — exactly group_conversation_access(t, queue, true) split by its branches.
-- group_conversation_readable / group_conversation_access stay as they are (the SSE and the Go code still call them).
--
-- Rollback: the down migration restores every policy expression of 000212/000213/000216/000217/000218 exactly and drops the two functions.

-- The caller's own companies (membership in any status, or a Hub grant in any status): only ids, only the caller's. SECURITY DEFINER so RLS on
-- memberships / grants cannot hide a candidate (that would only narrow the answer, but must not make it differ from the per-row predicate).
CREATE FUNCTION group_candidate_tenants() RETURNS UUID[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT COALESCE(array_agg(DISTINCT t), '{}'::uuid[]) FROM (
    SELECT m.tenant_id AS t FROM public.memberships m WHERE m.user_id = public.current_user_id()
    UNION ALL
    SELECT g.tenant_id FROM public.effective_access_grants g WHERE g.user_id = public.current_user_id()) x
  WHERE t IS NOT NULL
$$;
REVOKE EXECUTE ON FUNCTION group_candidate_tenants() FROM PUBLIC;
GRANT EXECUTE ON FUNCTION group_candidate_tenants() TO omnira_app;

-- The companies whose group conversations the current (non-system) context may read; the branches of group_conversation_access, in its order.
CREATE FUNCTION group_readable_tenants(p_reach BOOLEAN) RETURNS UUID[]
LANGUAGE plpgsql STABLE SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
  uid UUID := public.current_user_id();
  t UUID;
  out UUID[];
BEGIN
  IF public.ctx_acting_present() OR public.acting_hub() IS NOT NULL THEN
    t := public.acting_tenant();
    IF public.acting_hub() IS NOT NULL AND t IS NOT NULL
       AND COALESCE(public.actor_has_permission(t, uid, 'group.read'), false) THEN
      RETURN ARRAY[t];
    END IF;
    RETURN '{}'::uuid[];
  END IF;
  SELECT COALESCE(array_agg(c), '{}'::uuid[]) INTO out
  FROM unnest(public.group_candidate_tenants()) c
  WHERE COALESCE(public.actor_has_permission(c, uid, 'group.read'), false)
     OR (p_reach AND public.group_conversation_hub_reach(c, NULL, false));
  RETURN out;
END $$;

-- ------------------------------------------------------------------------------------------------------------------------ the guards
ALTER POLICY conversations_group_guard ON conversations
  USING (wa_group_id IS NULL OR (SELECT public.is_system_admin())
         OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(false)), '{}'::uuid[]))
         OR group_conversation_hub_reach(tenant_id, queue_id, true));

ALTER POLICY messages_group_guard ON messages
  USING (NOT in_group_conversation OR (SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[])));
ALTER POLICY conversation_closures_group_guard ON conversation_closures
  USING (contact_id IS NOT NULL OR (SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[])));
ALTER POLICY service_sessions_group_guard ON service_sessions
  USING (NOT in_group_conversation OR (SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[])));
ALTER POLICY message_media_group_guard ON message_media
  USING ((SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[]))
         OR NOT message_is_group(tenant_id, message_id));
ALTER POLICY message_media_analysis_group_guard ON message_media_analysis
  USING ((SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[]))
         OR NOT message_is_group(tenant_id, message_id));
ALTER POLICY service_case_sessions_group_guard ON service_case_sessions
  USING ((SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[]))
         OR NOT service_session_is_group(tenant_id, session_id));
ALTER POLICY service_cases_group_guard ON service_cases
  USING ((SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[]))
         OR NOT (service_session_is_group(tenant_id, origin_session_id) OR service_case_links_group(tenant_id, id)));
ALTER POLICY service_tasks_group_guard ON service_tasks
  USING ((SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[]))
         OR NOT (service_session_is_group(tenant_id, session_id) OR service_case_is_group(tenant_id, case_id)));
ALTER POLICY context_events_group_guard ON context_events
  USING ((SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[]))
         OR NOT (conversation_is_group(tenant_id, conversation_id) OR service_session_is_group(tenant_id, session_id) OR service_case_is_group(tenant_id, case_id)));
ALTER POLICY external_record_requests_group_guard ON external_record_requests
  USING ((SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[]))
         OR NOT (service_session_is_group(tenant_id, session_id) OR service_case_is_group(tenant_id, case_id)));
ALTER POLICY service_external_links_group_guard ON service_external_links
  USING ((SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[]))
         OR NOT (service_session_is_group(tenant_id, session_id) OR service_case_is_group(tenant_id, case_id) OR service_task_is_group(tenant_id, task_id)));
ALTER POLICY service_command_receipts_group_guard ON service_command_receipts
  USING ((SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[]))
         OR NOT (service_session_is_group(tenant_id, session_id) OR service_case_is_group(tenant_id, case_id) OR service_task_is_group(tenant_id, task_id)));
ALTER POLICY service_session_episodes_group_guard ON service_session_episodes
  USING ((SELECT public.is_system_admin()) OR tenant_id = ANY (COALESCE((SELECT public.group_readable_tenants(true)), '{}'::uuid[]))
         OR NOT service_session_is_group(tenant_id, session_id));
