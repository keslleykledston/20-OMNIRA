-- Rollback of 000219: the old encoding with the SAME access. A contract with no queue list and no "all" (C, the new default) gets an explicit empty
-- list first, so it does not become "every queue" when the marker goes away; then every marker is removed and the interpreters are restored.
DROP TRIGGER hub_contract_scope_no_new_legacy_trg ON hub_tenant_service_contracts;
DROP FUNCTION hub_contract_scope_no_new_legacy();
ALTER TABLE hub_tenant_service_contracts DROP CONSTRAINT hub_contract_queue_scope_mode;
ALTER TABLE hub_tenant_service_contracts ALTER COLUMN service_scope SET DEFAULT '{}'::jsonb;

UPDATE hub_tenant_service_contracts SET service_scope = service_scope || '{"queue_ids":[]}'::jsonb
 WHERE jsonb_typeof(service_scope) = 'object' AND NOT hub_scope_all_queues(service_scope) AND NOT (service_scope ? 'queue_ids');
UPDATE hub_tenant_service_contracts SET service_scope = service_scope - 'queues' WHERE service_scope ? 'queues';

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
            WHEN c.service_scope -> 'queue_ids' IS NULL THEN true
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
         COALESCE(bool_or(sc -> 'queue_ids' IS NULL), false),
         COALESCE((SELECT array_agg(e) FROM pairs p2, LATERAL jsonb_array_elements_text(p2.sc -> 'queue_ids') e
                   WHERE jsonb_typeof(p2.sc -> 'queue_ids') = 'array'), '{}'::text[])
  FROM pairs;
$$ LANGUAGE SQL STABLE SECURITY DEFINER ROWS 1 SET search_path = pg_catalog, public, pg_temp;

CREATE OR REPLACE FUNCTION hub_reach() RETURNS TABLE (hub_id UUID, tenant_id UUID, unrestricted BOOLEAN, queue_texts TEXT[]) AS $$
  WITH me AS (SELECT public.current_user_id() AS uid)
  SELECT g.hub_id, g.tenant_id,
         COALESCE(bool_or(c.service_scope -> 'queue_ids' IS NULL), false),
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
            WHEN c.service_scope -> 'queue_ids' IS NULL THEN true
            WHEN jsonb_typeof(c.service_scope -> 'queue_ids') <> 'array' THEN false
            ELSE p_queue IS NOT NULL AND (c.service_scope -> 'queue_ids') @> to_jsonb(p_queue::text)
          END
  );
$$ LANGUAGE SQL STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;

DROP FUNCTION hub_scope_all_queues(JSONB);
