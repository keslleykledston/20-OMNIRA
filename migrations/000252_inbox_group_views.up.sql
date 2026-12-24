-- 000252_inbox_group_views.up.sql — group-operations F2 (ADR-0062): the Hub list needs the company's decision on the inbox_group_views switch FOR EACH ROW.
--
-- tenant_entitlements is readable by a member of the company (and by a Hub delegate only for the one key of 000158), but the Hub list spans several companies in
-- one statement. This function answers ONE boolean (the company's decision on inbox_group_views, or its default: OFF) to an active member of the company, to a
-- Hub delegate (acting) or a Hub member whose grant reaches the company (hub_reach(), what hub_inbox_read uses), or to a system session. It never returns any other switch, and the table's policies stay as they are.
-- Additive: no table, column or policy changes; down drops the function.
CREATE FUNCTION inbox_group_views_enabled(p_tenant UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = p_tenant AND e.capability = 'inbox_group_views'), false)
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant))
$$;
REVOKE ALL ON FUNCTION inbox_group_views_enabled(UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION inbox_group_views_enabled(UUID) TO omnira_app;
