-- 000255_group_erp_central.up.sql — group-operations F6 (ADR-0062, P07): the ERP/CRM central of a group. Additive, behind the company's switch `group_erp_central` (default OFF).
--
-- 1. group_ops_flag(): the closed list of keys gains group_erp_central (CREATE OR REPLACE; same signature and grants), readable by a member, a Hub delegate acting for the
--    company and a Hub member whose grant reaches it.
-- 2. erp_write_intents: the INTENT of one confirmed write to the ERP ("preview, then confirm"). The preview records what WILL be sent as a hash (never the text, never a
--    file) and answers a random token; only sha256(token) is stored, so a database reader cannot replay it. The write needs the token and an identical payload: the
--    intent belongs to the person who previewed, to ONE conversation, ticket, demand and payload, expires in minutes and is consumed by the first write (a replay of the
--    SAME idempotency key still reaches the idempotent follow-up flow, which answers what already happened; another key with the same token is refused). No secret and
--    no content is kept; nothing is queued. Visible only to its author, and only while the conversation is visible to them (their own RLS, the Hub's included).
SET LOCAL lock_timeout = '5s';

CREATE OR REPLACE FUNCTION group_ops_flag(p_tenant UUID, p_key TEXT) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_key IN ('inbox_group_views', 'group_reply_obligations', 'group_lifecycle_policy', 'group_case_subjects', 'group_erp_central')
     AND COALESCE((SELECT e.enabled FROM public.tenant_entitlements e WHERE e.tenant_id = p_tenant AND e.capability = p_key), false)
     AND (public.is_system_admin() OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant) OR public.has_active_membership(p_tenant, public.current_user_id())
          OR EXISTS (SELECT 1 FROM public.hub_reach() r WHERE r.tenant_id = p_tenant))
$$;

CREATE TABLE erp_write_intents (
  id                 UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id          UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  conversation_id    UUID NOT NULL,
  user_id            UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  action             TEXT NOT NULL CHECK (action IN ('followup')),
  service_case_id    UUID,
  external_ticket_id TEXT NOT NULL CHECK (char_length(external_ticket_id) BETWEEN 1 AND 128),
  payload_hash       TEXT NOT NULL CHECK (payload_hash ~ '^[0-9a-f]{64}$'),
  token_hash         TEXT NOT NULL CHECK (token_hash ~ '^[0-9a-f]{64}$'),
  expires_at         TIMESTAMPTZ NOT NULL,
  consumed_at        TIMESTAMPTZ,
  idempotency_key    TEXT CHECK (idempotency_key IS NULL OR char_length(idempotency_key) BETWEEN 1 AND 200),
  created_at         TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, token_hash),
  CHECK ((consumed_at IS NULL) = (idempotency_key IS NULL)),
  FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX erp_write_intents_expiry_idx ON erp_write_intents (expires_at);

-- an intent never changes what it authorizes: only its consumption (and the key that consumed it) moves, once
CREATE FUNCTION erp_write_intents_guard() RETURNS TRIGGER
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF (NEW.id, NEW.tenant_id, NEW.conversation_id, NEW.user_id, NEW.action, NEW.service_case_id, NEW.external_ticket_id, NEW.payload_hash, NEW.token_hash, NEW.expires_at)
     IS DISTINCT FROM (OLD.id, OLD.tenant_id, OLD.conversation_id, OLD.user_id, OLD.action, OLD.service_case_id, OLD.external_ticket_id, OLD.payload_hash, OLD.token_hash, OLD.expires_at) THEN
    RAISE EXCEPTION 'a write intent never changes what it authorizes' USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER erp_write_intents_guard_trg BEFORE UPDATE ON erp_write_intents FOR EACH ROW EXECUTE FUNCTION erp_write_intents_guard();

ALTER TABLE erp_write_intents ENABLE ROW LEVEL SECURITY;
ALTER TABLE erp_write_intents FORCE ROW LEVEL SECURITY;
CREATE POLICY erp_write_intents_own ON erp_write_intents FOR ALL
  USING ((SELECT is_system_admin())
         OR (user_id = (SELECT current_user_id())
             AND EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = erp_write_intents.tenant_id AND c.id = erp_write_intents.conversation_id)))
  WITH CHECK ((SELECT is_system_admin())
         OR (user_id = (SELECT current_user_id())
             AND EXISTS (SELECT 1 FROM conversations c WHERE c.tenant_id = erp_write_intents.tenant_id AND c.id = erp_write_intents.conversation_id)));
-- a request acting for a Hub serves ONE company: nothing of another
CREATE POLICY erp_write_intents_acting_pin ON erp_write_intents AS RESTRICTIVE
  USING (acting_hub() IS NULL OR tenant_id = acting_tenant());
REVOKE ALL ON erp_write_intents FROM omnira_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON erp_write_intents TO omnira_app;
