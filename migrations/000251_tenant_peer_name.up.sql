-- 000251_tenant_peer_name.up.sql — a member reads the NAME of a colleague of the same company, and nothing else.
--
-- users_read_tenant_peers (000034) opens the whole users row (e-mail included) only to who holds membership.read. An agent does not, so who opened a
-- ticket, holds a conversation or appears in the timeline reached them without a name. The policy stays as it is: this function answers the display
-- name alone, one person at a time, to an active member of the named company, about somebody who belongs or belonged to it (a revoked membership still
-- names what the person did). A display name that is an e-mail address (the identity provider lets it be one) is not answered. A delegated Hub agent is not a member and gets NULL; so does whoever is acting for another company.
CREATE FUNCTION tenant_peer_name(p_tenant UUID, p_user UUID) RETURNS TEXT
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT NULLIF(btrim(u.display_name), '') FROM public.users u
  WHERE u.id = p_user
    AND strpos(u.display_name, '@') = 0
    AND public.acting_hub() IS NULL
    AND public.has_active_membership(p_tenant, public.current_user_id())
    AND EXISTS (SELECT 1 FROM public.memberships m WHERE m.tenant_id = p_tenant AND m.user_id = p_user)
$$;
REVOKE ALL ON FUNCTION tenant_peer_name(UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION tenant_peer_name(UUID, UUID) TO omnira_app;
