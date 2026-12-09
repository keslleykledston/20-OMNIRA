-- CP.03: the Copilot for a Hub agent acting BY DELEGATION (ADR-0040 chain: hub -> contract -> grant -> EffectiveTenantContext), with no second assistant and no
-- artificial membership. Three things, all additive:
--   1. copilot.use becomes a DELEGABLE key (data domain 'ai', need 'read'), exactly like ai.assist (000115): it is still optional per grant and still bounded by the
--      contract's ceiling; having it never opens a ticket or a conversation by itself (those keep their own keys and their own RLS).
--   2. a second, permissive policy on the three private tables for the acting context: the row is the author's own, the request acts for THIS tenant, the key is
--      held right now (grant AND ceiling, live), and the conversation is visible to the actor UNDER THE CALLER'S OWN RLS (queue scope of the contract, group.read for
--      groups, no internal contacts: the same predicates the Hub's own inbox uses). A foreign key alone is not enough: it is checked without RLS.
--   3. a restrictive pin: acting for a hub, only the tenant the request acts for.
-- The member policy of 000237 is untouched (has_active_membership is false while acting, so the two never mix). The assistant's history stays private to its author:
-- the same person who is both a member and a delegate of a tenant keeps ONE private chat per conversation, and a conversation they cannot see in the delegated
-- context hides its chat there.
INSERT INTO permission_domains (permission_key, domain, need) VALUES ('copilot.use', 'ai', 'read') ON CONFLICT (permission_key) DO NOTHING;

CREATE POLICY copilot_sessions_delegated ON copilot_sessions FOR ALL
  USING (acting_hub() IS NOT NULL AND tenant_id = acting_tenant() AND user_id = current_user_id()
         AND actor_has_permission(tenant_id, current_user_id(), 'copilot.use')
         AND EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = copilot_sessions.tenant_id AND c.id = copilot_sessions.conversation_id))
  WITH CHECK (acting_hub() IS NOT NULL AND tenant_id = acting_tenant() AND user_id = current_user_id()
         AND actor_has_permission(tenant_id, current_user_id(), 'copilot.use')
         AND EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = copilot_sessions.tenant_id AND c.id = copilot_sessions.conversation_id));

-- messages and proposals follow their session: the nested SELECT is subject to copilot_sessions' own RLS, so the key, the tenant and the conversation's visibility are
-- re-evaluated for every row, at read time and at write time (a confirmation after a revoked grant finds nothing to confirm).
CREATE POLICY copilot_messages_delegated ON copilot_messages FOR ALL
  USING (acting_hub() IS NOT NULL AND tenant_id = acting_tenant() AND user_id = current_user_id()
         AND EXISTS (SELECT 1 FROM copilot_sessions s WHERE s.tenant_id = copilot_messages.tenant_id AND s.id = copilot_messages.session_id AND s.user_id = copilot_messages.user_id))
  WITH CHECK (acting_hub() IS NOT NULL AND tenant_id = acting_tenant() AND user_id = current_user_id()
         AND EXISTS (SELECT 1 FROM copilot_sessions s WHERE s.tenant_id = copilot_messages.tenant_id AND s.id = copilot_messages.session_id AND s.user_id = copilot_messages.user_id));

CREATE POLICY copilot_proposals_delegated ON copilot_proposals FOR ALL
  USING (acting_hub() IS NOT NULL AND tenant_id = acting_tenant() AND user_id = current_user_id()
         AND EXISTS (SELECT 1 FROM copilot_sessions s WHERE s.tenant_id = copilot_proposals.tenant_id AND s.id = copilot_proposals.session_id AND s.user_id = copilot_proposals.user_id))
  WITH CHECK (acting_hub() IS NOT NULL AND tenant_id = acting_tenant() AND user_id = current_user_id()
         AND EXISTS (SELECT 1 FROM copilot_sessions s WHERE s.tenant_id = copilot_proposals.tenant_id AND s.id = copilot_proposals.session_id AND s.user_id = copilot_proposals.user_id));

DO $$
DECLARE t TEXT;
BEGIN
  FOREACH t IN ARRAY ARRAY['copilot_sessions','copilot_messages','copilot_proposals'] LOOP
    EXECUTE format('CREATE POLICY %I ON %I AS RESTRICTIVE FOR ALL USING (acting_hub() IS NULL OR tenant_id = acting_tenant()) WITH CHECK (acting_hub() IS NULL OR tenant_id = acting_tenant())', t || '_acting_pin', t);
  END LOOP;
END $$;
