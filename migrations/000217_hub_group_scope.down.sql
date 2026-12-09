-- Rollback of 000217 (G4): groups are closed to the Hub again, exactly as 000212/000216 left them.
-- Refuses while an ACTIVE contract's ceiling or an ACTIVE grant still holds group.read: revoke it first (hubctl), so nobody loses access silently in a rollback.
-- The Hub projection is a cache: its group items are removed (the projector never writes them again once the trigger below is back).
DO $chk$
BEGIN
  IF EXISTS (SELECT 1 FROM hub_tenant_service_contracts WHERE status = 'active' AND 'group.read' = ANY (delegable_permissions))
     OR EXISTS (SELECT 1 FROM effective_access_grants WHERE status = 'active' AND 'group.read' = ANY (permissions)) THEN
    RAISE EXCEPTION '000217 down: a contract or a grant still delegates group.read; remove it first (hubctl ceiling / serving)';
  END IF;
END $chk$;

DROP POLICY wa_groups_read_delegated ON wa_groups;

ALTER POLICY hub_inbox_read ON hub_inbox_items
  USING (is_system_admin()
         OR ((hub_id, tenant_id) IN (SELECT r.hub_id, r.tenant_id FROM hub_reach() r)
             AND EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = hub_inbox_items.tenant_id AND c.id = hub_inbox_items.conversation_id)));
DROP FUNCTION hub_group_item_visible(UUID, UUID, UUID);

DELETE FROM hub_inbox_items WHERE in_group_conversation;
DROP TRIGGER hub_inbox_items_group_guard_trg ON hub_inbox_items;
DROP FUNCTION hub_inbox_items_group_guard();
ALTER TABLE hub_inbox_items DROP COLUMN in_group_conversation;

CREATE FUNCTION hub_inbox_items_no_group() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF public.conversation_is_group(NEW.tenant_id, NEW.conversation_id) THEN
    RAISE EXCEPTION 'a group conversation is never projected to a Hub' USING ERRCODE = '42501';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER hub_inbox_items_no_group_trg BEFORE INSERT OR UPDATE OF conversation_id, tenant_id ON hub_inbox_items
  FOR EACH ROW EXECUTE FUNCTION hub_inbox_items_no_group();

ALTER POLICY conversations_group_guard ON conversations
  USING (wa_group_id IS NULL OR group_conversation_readable(tenant_id));

CREATE OR REPLACE FUNCTION group_conversation_readable(p_tenant UUID) RETURNS BOOLEAN
LANGUAGE plpgsql STABLE SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  RETURN public.is_system_admin()
      OR (NOT public.ctx_acting_present() AND public.acting_hub() IS NULL
          AND COALESCE(public.actor_has_permission(p_tenant, public.current_user_id(), 'group.read'), false));
END $$;

DROP FUNCTION group_conversation_access(UUID, UUID, BOOLEAN);
DROP FUNCTION group_conversation_hub_reach(UUID, UUID, BOOLEAN);

DELETE FROM permission_domains WHERE permission_key = 'group.read';
ALTER TABLE permission_domains DROP CONSTRAINT permission_domains_domain_check;
ALTER TABLE permission_domains ADD CONSTRAINT permission_domains_domain_check
  CHECK (domain IN ('conversation', 'media', 'contact', 'ticket', 'flow', 'ai', 'service'));
