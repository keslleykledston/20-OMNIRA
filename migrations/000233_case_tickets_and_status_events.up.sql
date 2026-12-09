-- K3G CRM (P0, docs/architecture/K3G-CRM-INTEGRATION.md): one mechanism for "register in the ERP/CRM", and the CRM's status changes seen by the agent.
--
-- 1. A demand (service_cases) may get ITS OWN external ticket. The ticket stays a row of `tickets` (the projection of ADR-0013, with the same
--    idempotent create attempts, outcome_unknown and reconciliation); it is a topic-scoped ticket of the conversation (000071), so a group with three
--    demands can carry three CRM tickets next to its conversation ticket. One ticket per demand (unique), never re-pointed (no delegated update of the
--    column: the delegated UPDATE policy of 000112 re-checks only the conversation, so the column is also frozen by a trigger).
--    A Hub delegate may insert ONLY such a case ticket, and only for a case that is linked to a session of that very conversation (the member path checks
--    the same in the application). The general "a delegate never inserts tickets" rule of 000112 holds for every other ticket.
-- 2. ticket_external_status_events: the provider status a ticket was seen moving to (by the status poller or an explicit refresh). It is what the
--    conversation timeline shows the agent ("the CRM moved ticket 28180 to Resolvido"). Written by the platform (system session) or by a person who may
--    refresh; read like the ticket itself.
-- 3. The poller's backoff (Codex review MEDIUM): a ticket whose read fails gets its next attempt pushed back (5 min x 2^failures, at most 6 h), and the
--    poller takes due tickets by next attempt, so tickets that always fail never take every batch. A successful read clears it.

ALTER TABLE tickets ADD COLUMN service_case_id UUID;
ALTER TABLE tickets ADD CONSTRAINT tickets_service_case_fk
  FOREIGN KEY (tenant_id, service_case_id) REFERENCES service_cases (tenant_id, id) ON DELETE RESTRICT;
ALTER TABLE tickets ADD CONSTRAINT tickets_service_case_topic_scoped CHECK (service_case_id IS NULL OR topic_scoped);
CREATE UNIQUE INDEX tickets_service_case_uq ON tickets (tenant_id, service_case_id) WHERE service_case_id IS NOT NULL;

CREATE FUNCTION tickets_service_case_frozen() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
  IF NEW.service_case_id IS DISTINCT FROM OLD.service_case_id THEN
    RAISE EXCEPTION 'tickets.service_case_id is set once at insert' USING ERRCODE = 'check_violation';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER tickets_service_case_frozen BEFORE UPDATE OF service_case_id ON tickets
  FOR EACH ROW EXECUTE FUNCTION tickets_service_case_frozen();

-- case_in_conversation: the case is linked (origin or reference) to a service session of the conversation. STABLE, invoker's rights: it sees only what
-- the caller's RLS lets it see, so a delegate cannot prove a link to a case it cannot read.
CREATE FUNCTION case_in_conversation(p_tenant UUID, p_case UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE
SET search_path = pg_catalog, public, pg_temp
AS $$ SELECT EXISTS (SELECT 1 FROM service_case_sessions cs JOIN service_sessions s ON s.tenant_id = cs.tenant_id AND s.id = cs.session_id
                      WHERE cs.tenant_id = p_tenant AND cs.case_id = p_case AND s.conversation_id = p_conversation) $$;
GRANT EXECUTE ON FUNCTION case_in_conversation(UUID, UUID, UUID) TO omnira_app;

CREATE POLICY tickets_insert_case_delegated ON tickets FOR INSERT
  WITH CHECK (service_case_id IS NOT NULL AND topic_scoped AND external_ticket_id IS NULL AND provider IS NULL
              AND tenant_id IN (SELECT delegated_tenants('ticket', 'write'))
              AND EXISTS (SELECT 1 FROM conversations c WHERE c.id = tickets.conversation_id AND c.tenant_id = tickets.tenant_id)
              AND case_in_conversation(tenant_id, service_case_id, conversation_id));

CREATE TABLE ticket_external_status_events (
  id               UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id        UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  ticket_id        UUID NOT NULL,
  conversation_id  UUID NOT NULL,
  provider         TEXT NOT NULL CHECK (char_length(provider) BETWEEN 1 AND 40),
  external_ticket_id TEXT NOT NULL CHECK (char_length(external_ticket_id) BETWEEN 1 AND 128),
  from_status      TEXT CHECK (from_status IS NULL OR char_length(from_status) <= 64),
  to_status        TEXT NOT NULL CHECK (char_length(to_status) BETWEEN 1 AND 64),
  to_status_label  TEXT CHECK (to_status_label IS NULL OR char_length(to_status_label) <= 120),
  source           TEXT NOT NULL CHECK (source IN ('poll', 'refresh')),
  observed_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, id),
  FOREIGN KEY (tenant_id, ticket_id) REFERENCES tickets (tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX ticket_external_status_events_conversation_idx ON ticket_external_status_events (tenant_id, conversation_id, observed_at DESC);

ALTER TABLE ticket_external_status_events ENABLE ROW LEVEL SECURITY;
ALTER TABLE ticket_external_status_events FORCE ROW LEVEL SECURITY;
CREATE POLICY ticket_external_status_events_read_tenant ON ticket_external_status_events FOR SELECT
  USING ((NOT (SELECT public.ctx_acting_present()) AND has_active_membership(tenant_id, (SELECT current_user_id()))) OR (SELECT is_system_admin()));
CREATE POLICY ticket_external_status_events_read_delegated ON ticket_external_status_events FOR SELECT
  USING (tenant_id IN (SELECT delegated_tenants('ticket', 'read'))
         AND EXISTS (SELECT 1 FROM conversations c WHERE c.id = ticket_external_status_events.conversation_id AND c.tenant_id = ticket_external_status_events.tenant_id));
CREATE POLICY ticket_external_status_events_insert_tenant ON ticket_external_status_events FOR INSERT
  WITH CHECK ((SELECT is_system_admin())
              OR (NOT (SELECT public.ctx_acting_present()) AND actor_has_permission(tenant_id, (SELECT current_user_id()), 'ticket.create'))
              OR (tenant_id IN (SELECT delegated_tenants('ticket', 'write'))
                  AND EXISTS (SELECT 1 FROM conversations c WHERE c.id = ticket_external_status_events.conversation_id AND c.tenant_id = ticket_external_status_events.tenant_id)));
CREATE POLICY ticket_external_status_events_acting_pin ON ticket_external_status_events AS RESTRICTIVE
  USING (acting_hub() IS NULL OR tenant_id = acting_tenant());

-- append-only history: no update, no delete by the application
REVOKE UPDATE, DELETE ON ticket_external_status_events FROM omnira_app;
GRANT SELECT, INSERT ON ticket_external_status_events TO omnira_app;

ALTER TABLE tickets ADD COLUMN external_poll_failures INTEGER NOT NULL DEFAULT 0 CHECK (external_poll_failures >= 0);
ALTER TABLE tickets ADD COLUMN external_poll_next_at TIMESTAMPTZ;
CREATE INDEX tickets_external_poll_due_idx ON tickets (external_poll_next_at NULLS FIRST, last_synced_at NULLS FIRST)
  WHERE external_ticket_id IS NOT NULL AND status IN ('open', 'in_progress', 'waiting');
