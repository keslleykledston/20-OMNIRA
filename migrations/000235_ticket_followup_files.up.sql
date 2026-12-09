-- K3G CRM: a follow-up on the CRM ticket WITH FILES (docs/ops/K3G-CRM-HOMOLOGATION.md, "Follow-up com anexos"). Builds on 000234.
--
-- The follow-up itself is the 000234 attempt row (one per click: the text is the "note", external_followup_id is the id the CRM gave). What 000235 adds:
--   * ticket_external_followup_files: ONE row per file of an attempt. The file is a REFERENCE to the message that carries it (source_message_id /
--     source_media_id); OMNIRA never copies the bytes, the file is read from the media store at send time. The row says what the CRM did with the file:
--     pending (recorded, request not answered yet), confirmed (the CRM listed it with eventId = the follow-up), rejected (the CRM refused it or it was never sent:
--     sending it again is safe), not_associated (stored by the CRM but not tied to the follow-up: not on the timeline), uncertain (may or may not be in the
--     CRM: a person checks, OMNIRA never sends it again by itself).
--   * the person's decision after checking the CRM (manual_resolution 'exists' | 'missing', who, when): the CRM has no documented way to read the timeline
--     back, so this is the only way out of an uncertain result. It is a record, never a send.
--   * message_count / attachment_count on the attempt: sizes for the audit and the screen, never the content.
--
-- A confirmed file is never sent again; a file is sent again only by an explicit request (rejected / not_associated), always to the SAME follow-up id.
-- A follow-up id belongs to one attempt, and an attempt to one local ticket / one external ticket: the key is (tenant, conversation, ticket).
ALTER TABLE ticket_external_note_attempts
  ADD COLUMN message_count INTEGER NOT NULL DEFAULT 0 CHECK (message_count BETWEEN 0 AND 100),
  ADD COLUMN attachment_count INTEGER NOT NULL DEFAULT 0 CHECK (attachment_count BETWEEN 0 AND 10),
  ADD COLUMN manual_resolution TEXT CHECK (manual_resolution IS NULL OR manual_resolution IN ('exists', 'missing')),
  ADD COLUMN resolved_by_user_id UUID REFERENCES users(id) ON DELETE RESTRICT,
  ADD COLUMN resolved_at TIMESTAMPTZ,
  ADD CONSTRAINT ticket_external_note_attempts_resolution_chk CHECK ((manual_resolution IS NULL) = (resolved_at IS NULL));

CREATE TABLE ticket_external_followup_files (
  id UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  attempt_id UUID NOT NULL,
  conversation_id UUID NOT NULL,
  position SMALLINT NOT NULL CHECK (position BETWEEN 1 AND 10),
  source_message_id UUID NOT NULL,
  source_media_id UUID NOT NULL,
  file_name TEXT NOT NULL CHECK (file_name ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,98}[A-Za-z0-9]$'),
  mime TEXT NOT NULL CHECK (char_length(mime) BETWEEN 3 AND 100),
  size_bytes BIGINT NOT NULL CHECK (size_bytes BETWEEN 1 AND 26214400),
  sha256 TEXT NOT NULL CHECK (sha256 ~ '^[0-9a-f]{64}$'),
  state TEXT NOT NULL DEFAULT 'pending' CHECK (state IN ('pending', 'confirmed', 'rejected', 'not_associated', 'uncertain')),
  failure_code TEXT CHECK (failure_code IS NULL OR char_length(failure_code) <= 40),
  external_attachment_id TEXT CHECK (external_attachment_id IS NULL OR char_length(external_attachment_id) <= 128),
  send_count INTEGER NOT NULL DEFAULT 0 CHECK (send_count >= 0),
  manual_resolution TEXT CHECK (manual_resolution IS NULL OR manual_resolution IN ('exists', 'missing')),
  resolved_by_user_id UUID REFERENCES users(id) ON DELETE RESTRICT,
  resolved_at TIMESTAMPTZ,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  -- confirmed means the CRM named the file (its id) or a person checked and found it
  CHECK (state <> 'confirmed' OR external_attachment_id IS NOT NULL OR (manual_resolution = 'exists') IS TRUE),
  CHECK ((manual_resolution IS NULL) = (resolved_at IS NULL)),
  UNIQUE (tenant_id, id),
  UNIQUE (tenant_id, attempt_id, source_message_id),
  UNIQUE (tenant_id, attempt_id, file_name),
  UNIQUE (tenant_id, attempt_id, position),
  FOREIGN KEY (tenant_id, attempt_id) REFERENCES ticket_external_note_attempts(tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, conversation_id) REFERENCES conversations(tenant_id, id) ON DELETE CASCADE,
  FOREIGN KEY (tenant_id, source_message_id) REFERENCES messages(tenant_id, id) ON DELETE CASCADE
);

CREATE INDEX ticket_external_followup_files_attempt_idx ON ticket_external_followup_files (tenant_id, attempt_id, position);
CREATE INDEX ticket_external_followup_files_unresolved_idx
  ON ticket_external_followup_files (tenant_id, state, updated_at) WHERE state IN ('pending', 'uncertain');

ALTER TABLE ticket_external_followup_files ENABLE ROW LEVEL SECURITY;
ALTER TABLE ticket_external_followup_files FORCE ROW LEVEL SECURITY;

-- same doors as the attempt rows (000234): members read; writes only with the key that changes the ticket (ticket.update), asked of the database too
CREATE POLICY ticket_external_followup_files_read_tenant ON ticket_external_followup_files FOR SELECT
  USING ((NOT (SELECT public.ctx_acting_present()) AND has_active_membership(tenant_id, (SELECT current_user_id()))) OR (SELECT is_system_admin()));
CREATE POLICY ticket_external_followup_files_insert_tenant ON ticket_external_followup_files FOR INSERT
  WITH CHECK ((SELECT is_system_admin())
              OR (NOT (SELECT public.ctx_acting_present()) AND actor_has_permission(tenant_id, (SELECT current_user_id()), 'ticket.update')));
CREATE POLICY ticket_external_followup_files_update_tenant ON ticket_external_followup_files FOR UPDATE
  USING ((SELECT is_system_admin())
         OR (NOT (SELECT public.ctx_acting_present()) AND actor_has_permission(tenant_id, (SELECT current_user_id()), 'ticket.update')))
  WITH CHECK ((SELECT is_system_admin())
              OR (NOT (SELECT public.ctx_acting_present()) AND actor_has_permission(tenant_id, (SELECT current_user_id()), 'ticket.update')));

CREATE POLICY ticket_external_followup_files_read_delegated ON ticket_external_followup_files FOR SELECT
  USING (tenant_id IN (SELECT delegated_tenants('ticket', 'read'))
         AND EXISTS (SELECT 1 FROM conversations c WHERE c.id = ticket_external_followup_files.conversation_id AND c.tenant_id = ticket_external_followup_files.tenant_id));
CREATE POLICY ticket_external_followup_files_insert_delegated ON ticket_external_followup_files FOR INSERT
  WITH CHECK (tenant_id IN (SELECT delegated_tenants('ticket', 'write'))
              AND EXISTS (SELECT 1 FROM conversations c WHERE c.id = ticket_external_followup_files.conversation_id AND c.tenant_id = ticket_external_followup_files.tenant_id));
CREATE POLICY ticket_external_followup_files_update_delegated ON ticket_external_followup_files FOR UPDATE
  USING (tenant_id IN (SELECT delegated_tenants('ticket', 'write'))
         AND EXISTS (SELECT 1 FROM conversations c WHERE c.id = ticket_external_followup_files.conversation_id AND c.tenant_id = ticket_external_followup_files.tenant_id))
  WITH CHECK (tenant_id IN (SELECT delegated_tenants('ticket', 'write'))
              AND EXISTS (SELECT 1 FROM conversations c WHERE c.id = ticket_external_followup_files.conversation_id AND c.tenant_id = ticket_external_followup_files.tenant_id));
CREATE POLICY ticket_external_followup_files_acting_pin ON ticket_external_followup_files AS RESTRICTIVE
  USING (acting_hub() IS NULL OR tenant_id = acting_tenant());

REVOKE ALL ON ticket_external_followup_files FROM omnira_app;
GRANT SELECT, INSERT, UPDATE ON ticket_external_followup_files TO omnira_app;
