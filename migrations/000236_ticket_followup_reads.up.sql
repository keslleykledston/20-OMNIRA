-- K3G CRM: what READING the CRM timeline concluded about an uncertain follow-up / file, and a person's explicit confirmation of a PROBABLE match
-- (docs/ops/K3G-CRM-HOMOLOGATION.md §6.1). Builds on 000234/000235.
--
-- Rule (owner decision): a match by name, or by content hash + visibility + time window, is only PROBABLE. It is never confirmed by the system. Only an external
-- identifier OMNIRA already holds (the follow-up id the CRM returned, the attachment id the upload answer returned) reappearing in the timeline PROVES it.
-- What the read leaves unproven stays "pending reconciliation" (uncertain / outcome_unknown) until a person confirms the candidate or says it is not there;
-- OMNIRA never sends again by itself.
--
-- ONE row per (attempt) for the follow-up (file_id NULL) and one per uncertain file: the LAST verdict of a read, the candidate the CRM listed (ids, a date and a size,
-- never the text or a name) and, when a person confirmed that candidate, who and when. No content is stored.
CREATE TABLE ticket_external_followup_reads (
  id UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  attempt_id UUID NOT NULL,
  file_id UUID,
  verdict TEXT NOT NULL CHECK (verdict IN ('proven', 'probable_match', 'not_found', 'ambiguous', 'unreadable')),
  reason TEXT CHECK (reason IS NULL OR char_length(reason) <= 40),
  candidate_id TEXT CHECK (candidate_id IS NULL OR char_length(candidate_id) BETWEEN 1 AND 128),
  candidate_at TIMESTAMPTZ,
  candidate_chars INTEGER CHECK (candidate_chars IS NULL OR candidate_chars >= 0),
  checked_by_user_id UUID NOT NULL REFERENCES users(id) ON DELETE RESTRICT,
  checked_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  confirmed_by_user_id UUID REFERENCES users(id) ON DELETE RESTRICT,
  confirmed_at TIMESTAMPTZ,
  CHECK ((confirmed_by_user_id IS NULL) = (confirmed_at IS NULL)),
  CHECK (confirmed_at IS NULL OR candidate_id IS NOT NULL),
  CHECK (candidate_id IS NULL OR verdict IN ('probable_match', 'proven')),
  UNIQUE (tenant_id, id),
  FOREIGN KEY (tenant_id, attempt_id) REFERENCES ticket_external_note_attempts(tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, file_id) REFERENCES ticket_external_followup_files(tenant_id, id) ON DELETE CASCADE
);

CREATE UNIQUE INDEX ticket_external_followup_reads_followup_uq ON ticket_external_followup_reads (tenant_id, attempt_id) WHERE file_id IS NULL;
CREATE UNIQUE INDEX ticket_external_followup_reads_file_uq ON ticket_external_followup_reads (tenant_id, attempt_id, file_id) WHERE file_id IS NOT NULL;

ALTER TABLE ticket_external_followup_reads ENABLE ROW LEVEL SECURITY;
ALTER TABLE ticket_external_followup_reads FORCE ROW LEVEL SECURITY;

-- same doors as the file rows (000235): members read; writes only with the key that changes the ticket (ticket.update), asked of the database too
CREATE POLICY ticket_external_followup_reads_read_tenant ON ticket_external_followup_reads FOR SELECT
  USING ((NOT (SELECT public.ctx_acting_present()) AND has_active_membership(tenant_id, (SELECT current_user_id()))) OR (SELECT is_system_admin()));
CREATE POLICY ticket_external_followup_reads_insert_tenant ON ticket_external_followup_reads FOR INSERT
  WITH CHECK ((SELECT is_system_admin())
              OR (NOT (SELECT public.ctx_acting_present()) AND actor_has_permission(tenant_id, (SELECT current_user_id()), 'ticket.update')));
CREATE POLICY ticket_external_followup_reads_update_tenant ON ticket_external_followup_reads FOR UPDATE
  USING ((SELECT is_system_admin())
         OR (NOT (SELECT public.ctx_acting_present()) AND actor_has_permission(tenant_id, (SELECT current_user_id()), 'ticket.update')))
  WITH CHECK ((SELECT is_system_admin())
              OR (NOT (SELECT public.ctx_acting_present()) AND actor_has_permission(tenant_id, (SELECT current_user_id()), 'ticket.update')));

CREATE POLICY ticket_external_followup_reads_read_delegated ON ticket_external_followup_reads FOR SELECT
  USING (tenant_id IN (SELECT delegated_tenants('ticket', 'read'))
         AND EXISTS (SELECT 1 FROM ticket_external_note_attempts a WHERE a.id = ticket_external_followup_reads.attempt_id AND a.tenant_id = ticket_external_followup_reads.tenant_id));
CREATE POLICY ticket_external_followup_reads_insert_delegated ON ticket_external_followup_reads FOR INSERT
  WITH CHECK (tenant_id IN (SELECT delegated_tenants('ticket', 'write'))
              AND EXISTS (SELECT 1 FROM ticket_external_note_attempts a WHERE a.id = ticket_external_followup_reads.attempt_id AND a.tenant_id = ticket_external_followup_reads.tenant_id));
CREATE POLICY ticket_external_followup_reads_update_delegated ON ticket_external_followup_reads FOR UPDATE
  USING (tenant_id IN (SELECT delegated_tenants('ticket', 'write'))
         AND EXISTS (SELECT 1 FROM ticket_external_note_attempts a WHERE a.id = ticket_external_followup_reads.attempt_id AND a.tenant_id = ticket_external_followup_reads.tenant_id))
  WITH CHECK (tenant_id IN (SELECT delegated_tenants('ticket', 'write'))
              AND EXISTS (SELECT 1 FROM ticket_external_note_attempts a WHERE a.id = ticket_external_followup_reads.attempt_id AND a.tenant_id = ticket_external_followup_reads.tenant_id));
CREATE POLICY ticket_external_followup_reads_acting_pin ON ticket_external_followup_reads AS RESTRICTIVE
  USING (acting_hub() IS NULL OR tenant_id = acting_tenant());

REVOKE ALL ON ticket_external_followup_reads FROM omnira_app;
GRANT SELECT, INSERT, UPDATE ON ticket_external_followup_reads TO omnira_app;
