-- GROUPCONV G4 (ADR-0061 "G4 — grupos pelo Hub"): a Hub agent serving a company through a live delegated grant may attend the company's WhatsApp
-- GROUP conversations, only inside an explicit group scope. Default CLOSED: no existing contract or grant gains anything.
--
-- The scope is two things the platform already has, nothing new:
--   1. the KEY group.read, in BOTH the contract's ceiling (hub_tenant_service_contracts.delegable_permissions, set by the platform through hubctl)
--      AND the person's grant (effective_access_grants.permissions). delegated_permissions() is already "grant AND ceiling AND delegable", so a grant
--      that claims group.read under a contract that does not delegate it gets nothing. group.read becomes delegable here (a permission_domains row
--      in a domain of its own, 'group', so it never opens another domain); group.manage and every group.ai.* key stay without a row: never
--      delegable, whatever a contract or a grant says (administration of groups stays the company's own).
--   2. the QUEUE scope of the contract (service_scope.queue_ids), the same one that already decides which private conversations the Hub sees. A
--      group conversation lives in a queue like any other (ADR-0061 G2), so "which groups" = "the groups whose conversation is in a queue the
--      contract covers". No per-group list: one rule per capability.
--
-- Where it is enforced (the database is the authority, the routes only mirror it):
--   * delegated context (X-Omnira-Acting-As, lock_served_tenant): group_conversation_readable() now accepts the context for the ONE instance it acts
--     for when the live grant AND ceiling carry group.read. The queue scope is the existing conversations_acting_hub_only policy (ANDed); messages,
--     media, service records, closures hang from a visible conversation through their existing delegated policies.
--   * the Hub's own tab (not acting, cross-instance): group_conversation_visible(tenant, queue) also accepts a person who is NOT a member of the
--     company and holds, in some hub, a live grant whose keys AND ceiling carry group.read and whose contract covers that queue. A member of the
--     company is judged ONLY by their membership (one context at a time): a hub grant never adds groups to a member's own inbox.
--   * hub_inbox_items: a group conversation may be projected only to a hub whose contract delegates group.read; an item of a group conversation is
--     readable only by who holds group.read through THAT hub, for the conversation's real queue (hub_inbox_items.in_group_conversation, kept by
--     trigger, keeps the per-row test cheap for private items).
--   * wa_groups: a delegate reads the row of a group whose conversation is visible to them (name and company link shown on the conversation).
--
-- Rollback: the down migration refuses while a grant or a ceiling holds group.read (revoke first), then restores 000209/000213 exactly.

-- ------------------------------------------------------------------------------------------------------------------------ 1. the key
ALTER TABLE permission_domains DROP CONSTRAINT permission_domains_domain_check;
ALTER TABLE permission_domains ADD CONSTRAINT permission_domains_domain_check
  CHECK (domain IN ('conversation', 'media', 'contact', 'ticket', 'flow', 'ai', 'service', 'group'));
INSERT INTO permission_domains (permission_key, domain, need) VALUES ('group.read', 'group', 'read');

-- ------------------------------------------------------------------------------------------------------------------------ 2. the Hub's own tab
-- May the current person, NOT acting for a hub and NOT a member of p_tenant, read group conversations of p_tenant through a hub grant? Some hub
-- where the grant's keys AND the contract's ceiling carry group.read (delegated_permissions) and the relationship is live (has_active_hub_access);
-- with p_check_scope the contract must also cover p_queue. SECURITY DEFINER: it reads grants and memberships the caller cannot. Only a boolean leaves.
CREATE FUNCTION group_conversation_hub_reach(p_tenant UUID, p_queue UUID, p_check_scope BOOLEAN) RETURNS BOOLEAN
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
  uid UUID := public.current_user_id();
BEGIN
  IF uid IS NULL OR p_tenant IS NULL OR public.ctx_acting_present() OR public.acting_hub() IS NOT NULL THEN
    RETURN false;
  END IF;
  -- cheap first: no grant of this person on this company names the key at all (the common case for a member)
  IF NOT EXISTS (SELECT 1 FROM public.effective_access_grants g
                 WHERE g.user_id = uid AND g.tenant_id = p_tenant AND 'group.read' = ANY (g.permissions)) THEN
    RETURN false;
  END IF;
  -- one context at a time: a member of the company is judged by their membership only
  IF EXISTS (SELECT 1 FROM public.memberships m WHERE m.tenant_id = p_tenant AND m.user_id = uid AND m.status = 'active') THEN
    RETURN false;
  END IF;
  RETURN EXISTS (
    SELECT 1 FROM public.effective_access_grants g
    WHERE g.user_id = uid AND g.tenant_id = p_tenant AND 'group.read' = ANY (g.permissions)
      AND public.has_active_hub_access(uid, p_tenant, p_queue, g.hub_id, p_check_scope)
      AND 'group.read' = ANY (public.delegated_permissions(p_tenant, uid, g.hub_id)));
END $$;
REVOKE EXECUTE ON FUNCTION group_conversation_hub_reach(UUID, UUID, BOOLEAN) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION group_conversation_hub_reach(UUID, UUID, BOOLEAN) TO omnira_app;

-- ------------------------------------------------------------------------------------------------------------------------ 3. the predicate
-- group_conversation_access: who may read a group conversation (p_queue: its queue; p_check_scope: apply the Hub tab's queue scope).
--   * a system session;
--   * the delegated context: only for the instance it acts for, and only when actor_has_permission() (which in that context answers from the live
--     grant AND the contract's ceiling, never from a membership) holds group.read. The contract's queue scope is applied by conversations_acting_hub_only;
--   * a person acting as themself: their membership's group.read (unchanged since 000209), or, when not a member, the Hub tab's reach above.
-- PL/pgSQL for the same reason as 000213 (the plans are cached per session; a SQL body is set up again per row).
CREATE FUNCTION group_conversation_access(p_tenant UUID, p_queue UUID, p_check_scope BOOLEAN) RETURNS BOOLEAN
LANGUAGE plpgsql STABLE SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF public.is_system_admin() THEN
    RETURN true;
  END IF;
  IF public.ctx_acting_present() OR public.acting_hub() IS NOT NULL THEN
    RETURN public.acting_hub() IS NOT NULL AND p_tenant = public.acting_tenant()
       AND COALESCE(public.actor_has_permission(p_tenant, public.current_user_id(), 'group.read'), false);
  END IF;
  RETURN COALESCE(public.actor_has_permission(p_tenant, public.current_user_id(), 'group.read'), false)
      OR public.group_conversation_hub_reach(p_tenant, p_queue, p_check_scope);
END $$;

-- The tenant-level form every other guard calls (messages, media, service records, closures): those rows are reached only through a visible
-- conversation (their delegated and Hub-tab read policies require it), which carries the queue test.
CREATE OR REPLACE FUNCTION group_conversation_readable(p_tenant UUID) RETURNS BOOLEAN
LANGUAGE plpgsql STABLE SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  RETURN public.group_conversation_access(p_tenant, NULL, false);
END $$;

-- the conversation itself: with its queue
ALTER POLICY conversations_group_guard ON conversations
  USING (wa_group_id IS NULL OR group_conversation_access(tenant_id, queue_id, true));

-- ------------------------------------------------------------------------------------------------------------------------ 4. hub_inbox_items
ALTER TABLE hub_inbox_items ADD COLUMN in_group_conversation BOOLEAN NOT NULL DEFAULT false;
-- (no existing row is a group's: hub_inbox_items_no_group_trg refused them since 000209)

DROP TRIGGER hub_inbox_items_no_group_trg ON hub_inbox_items;
DROP FUNCTION hub_inbox_items_no_group();

-- The flag is derived from the conversation (never the writer); a group conversation is projected only to a hub whose contract delegates group.read.
CREATE FUNCTION hub_inbox_items_group_guard() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  NEW.in_group_conversation := public.conversation_is_group(NEW.tenant_id, NEW.conversation_id);
  IF NEW.in_group_conversation AND NOT EXISTS (
       SELECT 1 FROM public.hub_tenant_service_contracts c
       WHERE c.hub_id = NEW.hub_id AND c.tenant_id = NEW.tenant_id AND 'group.read' = ANY (c.delegable_permissions)) THEN
    RAISE EXCEPTION 'a group conversation is projected only to a hub whose contract delegates group.read' USING ERRCODE = '42501';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER hub_inbox_items_group_guard_trg BEFORE INSERT OR UPDATE OF conversation_id, tenant_id, hub_id, in_group_conversation ON hub_inbox_items
  FOR EACH ROW EXECUTE FUNCTION hub_inbox_items_group_guard();

-- May the current person read the item of a group conversation projected to p_hub? group.read through THAT hub (grant AND ceiling) and that hub's
-- contract covering the conversation's real queue. A membership or another hub never stands in for it.
CREATE FUNCTION hub_group_item_visible(p_hub UUID, p_tenant UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
  uid UUID := public.current_user_id();
  q UUID;
BEGIN
  IF uid IS NULL THEN
    RETURN false;
  END IF;
  SELECT c.queue_id INTO q FROM public.conversations c WHERE c.tenant_id = p_tenant AND c.id = p_conversation;
  IF NOT FOUND THEN
    RETURN false;
  END IF;
  RETURN 'group.read' = ANY (public.delegated_permissions(p_tenant, uid, p_hub))
     AND public.has_active_hub_access(uid, p_tenant, q, p_hub, true);
END $$;
REVOKE EXECUTE ON FUNCTION hub_group_item_visible(UUID, UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hub_group_item_visible(UUID, UUID, UUID) TO omnira_app;

ALTER POLICY hub_inbox_read ON hub_inbox_items
  USING (is_system_admin()
         OR ((hub_id, tenant_id) IN (SELECT r.hub_id, r.tenant_id FROM hub_reach() r)
             AND EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = hub_inbox_items.tenant_id AND c.id = hub_inbox_items.conversation_id)
             AND (NOT in_group_conversation OR hub_group_item_visible(hub_id, tenant_id, conversation_id))));

-- ------------------------------------------------------------------------------------------------------------------------ 5. wa_groups
-- The delegate sees the group's row (name, company link) only for a group whose conversation it can see right now (the EXISTS runs under its RLS:
-- group.read and queue scope). Read only; every write stays the company's own (group.manage).
CREATE POLICY wa_groups_read_delegated ON wa_groups FOR SELECT
  USING ((SELECT acting_hub()) IS NOT NULL AND tenant_id = (SELECT acting_tenant())
         AND EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = wa_groups.tenant_id AND c.wa_group_id = wa_groups.id));
