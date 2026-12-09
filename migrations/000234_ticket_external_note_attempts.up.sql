-- K3G CRM: an agent adds a note (a follow-up on the ticket's timeline) to the CRM ticket of the conversation (docs/architecture/K3G-CRM-INTEGRATION.md).
--
-- The CRM documents NO idempotency for POST /api/support/tickets/{id}/timeline, so a note is treated as NOT idempotent: one row per attempt, written before the
-- request leaves, says who sent what (a hash and a length, never the text), to which CRM ticket, and how it ended. Same vocabulary as the other attempt tables
-- (000047/000050): in_flight (the request may have left), confirmed_success (the CRM answered with the follow-up id), confirmed_failure (the CRM refused it, nothing
-- was written), outcome_unknown (a timeout, a transport error after sending, a 5xx or an unreadable answer: the note may or may not exist; a person checks the
-- ticket in the CRM before sending again, OMNIRA never sends it by itself again).
--
--   * UNIQUE (tenant_id, idempotency_key): the same click (the screen's key) is the same attempt, never a second request.
--   * at most ONE in_flight attempt per (ticket, same content): two clicks, two tabs or two agents sending the same text at the same time cannot both reach the CRM.
--     A different text to the same ticket is a different note and does not wait. A confirmed or an uncertain attempt does not block: sending the same text again after
--     the person checked the ticket is a legitimate, explicit new attempt (new key).
--   * request_hash = sha256(tenant | local ticket | provider | external ticket | private | text): the text itself is NOT stored (it is customer-facing content that already
--     lives in the CRM; the audit and this table carry only its size). content_chars is that size.
--   * the append-only history: no delete for the application.
CREATE TABLE ticket_external_note_attempts (
  id UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  local_ticket_id UUID NOT NULL,
  conversation_id UUID NOT NULL,
  actor_user_id UUID NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  idempotency_key TEXT NOT NULL CHECK (idempotency_key ~ '^[A-Za-z0-9._:-]{8,128}$'),
  request_hash TEXT NOT NULL CHECK (request_hash ~ '^[0-9a-f]{64}$'),
  content_chars INTEGER NOT NULL CHECK (content_chars BETWEEN 1 AND 8000),
  is_private BOOLEAN NOT NULL,
  provider TEXT NOT NULL CHECK (char_length(provider) BETWEEN 1 AND 40),
  external_ticket_id TEXT NOT NULL CHECK (char_length(external_ticket_id) BETWEEN 1 AND 128),
  state TEXT NOT NULL DEFAULT 'in_flight'
    CHECK (state IN ('in_flight', 'confirmed_success', 'confirmed_failure', 'outcome_unknown')),
  failure_code TEXT CHECK (failure_code IS NULL OR char_length(failure_code) <= 40),
  external_followup_id TEXT CHECK (external_followup_id IS NULL OR char_length(external_followup_id) <= 128),
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  CHECK (state <> 'confirmed_success' OR external_followup_id IS NOT NULL),
  UNIQUE (tenant_id, id),
  UNIQUE (tenant_id, idempotency_key),
  FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations(tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, local_ticket_id) REFERENCES tickets(tenant_id, id) ON DELETE RESTRICT
);

CREATE UNIQUE INDEX ticket_external_note_attempts_in_flight_uq
  ON ticket_external_note_attempts (tenant_id, local_ticket_id, request_hash) WHERE state = 'in_flight';
CREATE INDEX ticket_external_note_attempts_conversation_idx
  ON ticket_external_note_attempts (tenant_id, conversation_id, created_at DESC);
CREATE INDEX ticket_external_note_attempts_unresolved_idx
  ON ticket_external_note_attempts (tenant_id, state, updated_at) WHERE state IN ('in_flight', 'outcome_unknown');

ALTER TABLE ticket_external_note_attempts ENABLE ROW LEVEL SECURITY;
ALTER TABLE ticket_external_note_attempts FORCE ROW LEVEL SECURITY;

-- member: reads like the conversation's other ticket rows; writes only with the key that changes the ticket (ticket.update), asked of the database too
CREATE POLICY ticket_external_note_attempts_read_tenant ON ticket_external_note_attempts FOR SELECT
  USING ((NOT (SELECT public.ctx_acting_present()) AND has_active_membership(tenant_id, (SELECT current_user_id()))) OR (SELECT is_system_admin()));
CREATE POLICY ticket_external_note_attempts_insert_tenant ON ticket_external_note_attempts FOR INSERT
  WITH CHECK ((SELECT is_system_admin())
              OR (NOT (SELECT public.ctx_acting_present()) AND actor_has_permission(tenant_id, (SELECT current_user_id()), 'ticket.update')));
CREATE POLICY ticket_external_note_attempts_update_tenant ON ticket_external_note_attempts FOR UPDATE
  USING ((SELECT is_system_admin())
         OR (NOT (SELECT public.ctx_acting_present()) AND actor_has_permission(tenant_id, (SELECT current_user_id()), 'ticket.update')))
  WITH CHECK ((SELECT is_system_admin())
              OR (NOT (SELECT public.ctx_acting_present()) AND actor_has_permission(tenant_id, (SELECT current_user_id()), 'ticket.update')));

-- Hub delegate (ADR-0040): read by the `ticket` read domain, insert/update by the `ticket` write domain, narrowed to a conversation the caller can see and pinned to
-- the ONE instance the request acts for. The route answers by KEY (ticket.update), the data layer by DOMAIN, as for the status attempts (000157).
CREATE POLICY ticket_external_note_attempts_read_delegated ON ticket_external_note_attempts FOR SELECT
  USING (tenant_id IN (SELECT delegated_tenants('ticket', 'read'))
         AND EXISTS (SELECT 1 FROM conversations c WHERE c.id = ticket_external_note_attempts.conversation_id AND c.tenant_id = ticket_external_note_attempts.tenant_id));
CREATE POLICY ticket_external_note_attempts_insert_delegated ON ticket_external_note_attempts FOR INSERT
  WITH CHECK (tenant_id IN (SELECT delegated_tenants('ticket', 'write'))
              AND EXISTS (SELECT 1 FROM conversations c WHERE c.id = ticket_external_note_attempts.conversation_id AND c.tenant_id = ticket_external_note_attempts.tenant_id));
CREATE POLICY ticket_external_note_attempts_update_delegated ON ticket_external_note_attempts FOR UPDATE
  USING (tenant_id IN (SELECT delegated_tenants('ticket', 'write'))
         AND EXISTS (SELECT 1 FROM conversations c WHERE c.id = ticket_external_note_attempts.conversation_id AND c.tenant_id = ticket_external_note_attempts.tenant_id))
  WITH CHECK (tenant_id IN (SELECT delegated_tenants('ticket', 'write'))
              AND EXISTS (SELECT 1 FROM conversations c WHERE c.id = ticket_external_note_attempts.conversation_id AND c.tenant_id = ticket_external_note_attempts.tenant_id));
CREATE POLICY ticket_external_note_attempts_acting_pin ON ticket_external_note_attempts AS RESTRICTIVE
  USING (acting_hub() IS NULL OR tenant_id = acting_tenant());

REVOKE ALL ON ticket_external_note_attempts FROM omnira_app;
GRANT SELECT, INSERT, UPDATE ON ticket_external_note_attempts TO omnira_app;
