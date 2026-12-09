-- Queue scope of a Hub contract made explicit (review finding L3). Until now (000093) the ABSENCE of service_scope.queue_ids meant EVERY queue,
-- so a contract created without thinking about queues (hubctl without --queues, the Hub admin's "create company") silently covered the whole
-- company. Three explicit modes, in the same JSON object, no new table:
--   A  {"queues":"all"}                          every queue of the company, an administrator's explicit choice
--   B  {"queues":"listed","queue_ids":[...]}     only the listed queues (the allowlist of 000093, unchanged)
--   C  {"queues":"none"} / {} / {"queue_ids":[]} no queue at all: the DEFAULT of a new contract
-- plus one transitional value, {"queues":"legacy_all"}: a contract that existed before this migration WITHOUT queue_ids. It keeps exactly the
-- access it had (every queue) and is identifiable for an administrative review (hubctl show, the Hub admin's company list: needs_review). Nobody
-- can set legacy_all afterwards (trigger); choosing A, B or C replaces it.
--
-- Conversation WITHOUT a queue: seen only under A (and legacy_all, which is today's behavior). A contract limited to queues (B) or to none (C) never
-- sees it. Rationale: "all" is the administrator's explicit "the whole company", which includes what is not routed yet; B/C are allowlists.
--
-- ONE definition: hub_scope_all_queues(scope) answers "unrestricted?" for every interpreter of the scope (has_active_hub_access, acting_scope,
-- hub_reach, hub_destination_ready); the allowlist half is unchanged. Inlinable SQL (IMMUTABLE, no SET, no SECURITY DEFINER): no per-row call cost.
-- The Go mirror is hub/domain.ParseQueueScope (used by ResolveHubAccess). Grants never widen a contract: every interpreter still joins the grant
-- to ITS contract and applies the contract's scope (contract ∩ grant).
--
-- The function bodies below are the latest ones (000105, 000114, 000119, 000129) with ONLY the "no queue_ids key" test replaced.
-- Rollback: the down migration restores those bodies and rewrites every scope to the old encoding with the SAME access (C keeps an empty list).

-- ------------------------------------------------------------------------------------------------------------------------ 1. the definition
CREATE FUNCTION hub_scope_all_queues(p_scope JSONB) RETURNS BOOLEAN
LANGUAGE sql IMMUTABLE AS $$ SELECT COALESCE(p_scope ->> 'queues' IN ('all', 'legacy_all'), false) $$;

-- ------------------------------------------------------------------------------------------------------------------------ 2. existing data
-- Before the meaning changes: every contract keeps the access it has, marked.
UPDATE hub_tenant_service_contracts SET service_scope = service_scope || '{"queues":"legacy_all"}'::jsonb
 WHERE jsonb_typeof(service_scope) = 'object' AND NOT (service_scope ? 'queues') AND NOT (service_scope ? 'queue_ids');
UPDATE hub_tenant_service_contracts SET service_scope = service_scope || '{"queues":"listed"}'::jsonb
 WHERE NOT (service_scope ? 'queues') AND jsonb_typeof(service_scope -> 'queue_ids') = 'array' AND service_scope -> 'queue_ids' <> '[]'::jsonb;
UPDATE hub_tenant_service_contracts SET service_scope = service_scope || '{"queues":"none"}'::jsonb
 WHERE NOT (service_scope ? 'queues') AND service_scope -> 'queue_ids' = '[]'::jsonb;
-- (a queue_ids that is not an array denied everything before and still does; it is left as it is)

ALTER TABLE hub_tenant_service_contracts ALTER COLUMN service_scope SET DEFAULT '{"queues":"none"}'::jsonb;
ALTER TABLE hub_tenant_service_contracts ADD CONSTRAINT hub_contract_queue_scope_mode CHECK (
  NOT (service_scope ? 'queues')
  OR (service_scope ->> 'queues' IN ('all', 'legacy_all') AND NOT (service_scope ? 'queue_ids'))
  OR (service_scope ->> 'queues' = 'none' AND (NOT (service_scope ? 'queue_ids') OR service_scope -> 'queue_ids' = '[]'::jsonb))
  OR (service_scope ->> 'queues' = 'listed' AND jsonb_typeof(service_scope -> 'queue_ids') = 'array' AND service_scope -> 'queue_ids' <> '[]'::jsonb));

-- legacy_all is only what this migration found
CREATE FUNCTION hub_contract_scope_no_new_legacy() RETURNS TRIGGER
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF NEW.service_scope ->> 'queues' = 'legacy_all' AND (TG_OP = 'INSERT' OR OLD.service_scope ->> 'queues' IS DISTINCT FROM 'legacy_all') THEN
    RAISE EXCEPTION 'legacy_all marks the contracts that existed before migration 000219; choose all, listed or none' USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER hub_contract_scope_no_new_legacy_trg BEFORE INSERT OR UPDATE OF service_scope ON hub_tenant_service_contracts
  FOR EACH ROW EXECUTE FUNCTION hub_contract_scope_no_new_legacy();

-- ------------------------------------------------------------------------------------------------------------------------ 3. the interpreters
CREATE OR REPLACE FUNCTION has_active_hub_access(
  p_user_id UUID, p_tenant_id UUID, p_queue_id UUID DEFAULT NULL, p_hub_id UUID DEFAULT NULL, p_check_scope BOOLEAN DEFAULT true,
  p_require_reply BOOLEAN DEFAULT false
) RETURNS BOOLEAN AS $$
  SELECT (p_user_id = public.current_user_id() OR public.is_system_admin())
     AND public.user_is_active(p_user_id)
     AND EXISTS (
    SELECT 1
    FROM public.effective_access_grants g
    JOIN public.hub_tenant_service_contracts c ON c.id = g.service_contract_id
    JOIN public.service_hubs h ON h.id = g.hub_id
    JOIN public.hub_memberships hm ON hm.hub_id = g.hub_id AND hm.user_id = g.user_id
    JOIN public.tenants t ON t.id = g.tenant_id
    WHERE g.user_id = p_user_id
      AND g.tenant_id = p_tenant_id
      AND (p_hub_id IS NULL OR g.hub_id = p_hub_id)
      AND t.status = 'active'
      AND h.status = 'active'
      AND g.status = 'active' AND g.valid_from <= now() AND (g.valid_until IS NULL OR g.valid_until > now())
      AND (NOT p_require_reply OR g.can_reply)
      AND c.status = 'active' AND c.valid_from <= now() AND (c.valid_until IS NULL OR c.valid_until > now())
      AND CASE
            WHEN jsonb_typeof(c.service_scope) IS DISTINCT FROM 'object' THEN false
            WHEN NOT p_check_scope THEN true
            WHEN public.hub_scope_all_queues(c.service_scope) THEN true
            WHEN jsonb_typeof(c.service_scope -> 'queue_ids') <> 'array' THEN false
            ELSE p_queue_id IS NOT NULL AND (c.service_scope -> 'queue_ids') @> to_jsonb(p_queue_id::text)
          END
  );
$$ LANGUAGE SQL STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;

CREATE OR REPLACE FUNCTION acting_scope() RETURNS TABLE (live_any BOOLEAN, unrestricted BOOLEAN, queue_texts TEXT[]) AS $$
  WITH me AS (SELECT public.current_user_id() AS uid, public.acting_tenant() AS tenant, public.acting_hub() AS hub),
  pairs AS (
    SELECT c.service_scope AS sc
    FROM me
    JOIN public.effective_access_grants g ON g.user_id = me.uid AND g.tenant_id = me.tenant AND g.hub_id = me.hub
    JOIN public.hub_tenant_service_contracts c ON c.id = g.service_contract_id
    JOIN public.service_hubs h ON h.id = g.hub_id
    JOIN public.hub_memberships hm ON hm.hub_id = g.hub_id AND hm.user_id = g.user_id
    JOIN public.tenants t ON t.id = g.tenant_id
    WHERE me.uid IS NOT NULL AND public.user_is_active(me.uid)
      AND t.status = 'active' AND h.status = 'active'
      AND g.status = 'active' AND g.valid_from <= now() AND (g.valid_until IS NULL OR g.valid_until > now())
      AND c.status = 'active' AND c.valid_from <= now() AND (c.valid_until IS NULL OR c.valid_until > now())
      AND jsonb_typeof(c.service_scope) = 'object'
  )
  SELECT COALESCE(count(*) > 0, false),
         COALESCE(bool_or(public.hub_scope_all_queues(sc)), false),
         COALESCE((SELECT array_agg(e) FROM pairs p2, LATERAL jsonb_array_elements_text(p2.sc -> 'queue_ids') e
                   WHERE jsonb_typeof(p2.sc -> 'queue_ids') = 'array'), '{}'::text[])
  FROM pairs;
$$ LANGUAGE SQL STABLE SECURITY DEFINER ROWS 1 SET search_path = pg_catalog, public, pg_temp;

CREATE OR REPLACE FUNCTION hub_reach() RETURNS TABLE (hub_id UUID, tenant_id UUID, unrestricted BOOLEAN, queue_texts TEXT[]) AS $$
  WITH me AS (SELECT public.current_user_id() AS uid)
  SELECT g.hub_id, g.tenant_id,
         COALESCE(bool_or(public.hub_scope_all_queues(c.service_scope)), false),
         COALESCE(array_agg(e.q) FILTER (WHERE e.q IS NOT NULL), '{}'::text[])
  FROM me
  JOIN public.effective_access_grants g ON g.user_id = me.uid
  JOIN public.hub_tenant_service_contracts c ON c.id = g.service_contract_id
  JOIN public.service_hubs h ON h.id = g.hub_id
  JOIN public.hub_memberships hm ON hm.hub_id = g.hub_id AND hm.user_id = g.user_id
  JOIN public.tenants t ON t.id = g.tenant_id
  LEFT JOIN LATERAL (
    SELECT x AS q FROM jsonb_array_elements_text(
      CASE WHEN jsonb_typeof(c.service_scope -> 'queue_ids') = 'array' THEN c.service_scope -> 'queue_ids' ELSE '[]'::jsonb END) x
  ) e ON true
  WHERE me.uid IS NOT NULL AND public.user_is_active(me.uid)
    AND t.status = 'active' AND h.status = 'active'
    AND g.status = 'active' AND g.valid_from <= now() AND (g.valid_until IS NULL OR g.valid_until > now())
    AND c.status = 'active' AND c.valid_from <= now() AND (c.valid_until IS NULL OR c.valid_until > now())
    AND jsonb_typeof(c.service_scope) = 'object'
  GROUP BY g.hub_id, g.tenant_id;
$$ LANGUAGE SQL STABLE SECURITY DEFINER ROWS 20 SET search_path = pg_catalog, public, pg_temp;

CREATE OR REPLACE FUNCTION hub_destination_ready(p_tenant UUID, p_contract UUID, p_queue UUID) RETURNS BOOLEAN AS $$
  SELECT (public.is_system_admin() OR public.actor_has_permission(p_tenant, public.current_user_id(), 'agent.manage'))
     AND EXISTS (
    SELECT 1
    FROM public.effective_access_grants g
    JOIN public.hub_tenant_service_contracts c ON c.id = g.service_contract_id
    JOIN public.service_hubs h ON h.id = g.hub_id
    JOIN public.hub_memberships hm ON hm.hub_id = g.hub_id AND hm.user_id = g.user_id
    JOIN public.tenants t ON t.id = g.tenant_id
    WHERE c.id = p_contract AND g.tenant_id = p_tenant AND c.tenant_id = p_tenant
      AND EXISTS (SELECT 1 FROM public.queues qq WHERE qq.tenant_id = p_tenant AND qq.id = p_queue)
      AND public.user_is_active(g.user_id)
      AND t.status = 'active' AND h.status = 'active'
      AND g.status = 'active' AND g.valid_from <= now() AND (g.valid_until IS NULL OR g.valid_until > now())
      AND g.can_reply
      AND c.status = 'active' AND c.valid_from <= now() AND (c.valid_until IS NULL OR c.valid_until > now())
      AND CASE
            WHEN jsonb_typeof(c.service_scope) IS DISTINCT FROM 'object' THEN false
            WHEN public.hub_scope_all_queues(c.service_scope) THEN true
            WHEN jsonb_typeof(c.service_scope -> 'queue_ids') <> 'array' THEN false
            ELSE p_queue IS NOT NULL AND (c.service_scope -> 'queue_ids') @> to_jsonb(p_queue::text)
          END
  );
$$ LANGUAGE SQL STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;
