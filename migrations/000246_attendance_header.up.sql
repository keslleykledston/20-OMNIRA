-- E1.3 (docs/product/PILOT-K3G-E1-CABECALHO-DE-ATENDIMENTO.md): the attendance header a person's WhatsApp message leaves with.
--
-- attendance_header_settings: one row per company. `enabled` is the company's own switch (off by default; no row = off) and `header` is
-- the optional first line ("NOC K3G Solutions"). attendance_names: the name a person attends under IN THAT COMPANY (a user is global and
-- may belong to several companies, so the name lives beside the membership, not on users). messages keeps a COPY of both as they were at
-- the send: the body stays the text the person typed and the delivery worker assembles the header from the copy.
--
-- The CHECKs repeat the application's cleaning (no line break, no WhatsApp formatting character) so a value written any other way cannot
-- break the italics of the delivered line.
CREATE TABLE attendance_header_settings (
  tenant_id  UUID PRIMARY KEY REFERENCES tenants(id) ON DELETE CASCADE,
  enabled    BOOLEAN NOT NULL DEFAULT false,
  header     TEXT NOT NULL DEFAULT '' CHECK (char_length(header) <= 60 AND header !~ '[\n\r*_~`]'),
  updated_by UUID REFERENCES users(id) ON DELETE SET NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE attendance_names (
  tenant_id  UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  user_id    UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  name       TEXT NOT NULL CHECK (char_length(name) BETWEEN 1 AND 40 AND name !~ '[\n\r*_~`]'),
  updated_by UUID REFERENCES users(id) ON DELETE SET NULL,
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (tenant_id, user_id)
);

ALTER TABLE attendance_header_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE attendance_header_settings FORCE ROW LEVEL SECURITY;
ALTER TABLE attendance_names ENABLE ROW LEVEL SECURITY;
ALTER TABLE attendance_names FORCE ROW LEVEL SECURITY;

-- The company's members read its header (the composer shows what will be sent); who holds tenant.manage changes it, the same key the API
-- asks for (as quick_replies, migration 000228).
CREATE POLICY attendance_header_settings_read ON attendance_header_settings FOR SELECT
  USING (has_active_membership(tenant_id, current_user_id()) OR is_system_admin());
CREATE POLICY attendance_header_settings_insert ON attendance_header_settings FOR INSERT
  WITH CHECK (is_system_admin() OR actor_has_permission(tenant_id, current_user_id(), 'tenant.manage'));
CREATE POLICY attendance_header_settings_update ON attendance_header_settings FOR UPDATE
  USING (is_system_admin() OR actor_has_permission(tenant_id, current_user_id(), 'tenant.manage'))
  WITH CHECK (is_system_admin() OR actor_has_permission(tenant_id, current_user_id(), 'tenant.manage'));

-- A member reads the names of the company; each person writes their own, and who holds tenant.manage any of its members'.
CREATE POLICY attendance_names_read ON attendance_names FOR SELECT
  USING (has_active_membership(tenant_id, current_user_id()) OR is_system_admin());
CREATE POLICY attendance_names_insert ON attendance_names FOR INSERT
  WITH CHECK ((user_id = current_user_id() AND has_active_membership(tenant_id, current_user_id()))
              OR is_system_admin() OR actor_has_permission(tenant_id, current_user_id(), 'tenant.manage'));
CREATE POLICY attendance_names_update ON attendance_names FOR UPDATE
  USING ((user_id = current_user_id() AND has_active_membership(tenant_id, current_user_id()))
         OR is_system_admin() OR actor_has_permission(tenant_id, current_user_id(), 'tenant.manage'))
  WITH CHECK ((user_id = current_user_id() AND has_active_membership(tenant_id, current_user_id()))
              OR is_system_admin() OR actor_has_permission(tenant_id, current_user_id(), 'tenant.manage'));
CREATE POLICY attendance_names_delete ON attendance_names FOR DELETE
  USING ((user_id = current_user_id() AND has_active_membership(tenant_id, current_user_id()))
         OR is_system_admin() OR actor_has_permission(tenant_id, current_user_id(), 'tenant.manage'));

-- One company at a time: acting for a company through a Hub, only that company's rows (FOR ALL, so it holds for writes too). The header
-- is not a Hub feature in this stage; this only keeps a session that acts for company X from touching company Y's rows.
CREATE POLICY attendance_header_settings_acting_pin ON attendance_header_settings AS RESTRICTIVE
  USING (acting_hub() IS NULL OR tenant_id = acting_tenant());
CREATE POLICY attendance_names_acting_pin ON attendance_names AS RESTRICTIVE
  USING (acting_hub() IS NULL OR tenant_id = acting_tenant());

-- The default privileges of migration 000006 give every new table full DML; the company's row is switched off, never deleted.
REVOKE DELETE ON attendance_header_settings FROM omnira_app;
GRANT SELECT, INSERT, UPDATE ON attendance_header_settings TO omnira_app;
GRANT SELECT, INSERT, UPDATE, DELETE ON attendance_names TO omnira_app;

-- The copy on the message: NULL attendance_name = the message left (or leaves) without a header.
ALTER TABLE messages
  ADD COLUMN attendance_name   TEXT CHECK (attendance_name IS NULL OR (char_length(attendance_name) BETWEEN 1 AND 40 AND attendance_name !~ '[\n\r*_~`]')),
  ADD COLUMN attendance_header TEXT CHECK (attendance_header IS NULL OR (char_length(attendance_header) <= 60 AND attendance_header !~ '[\n\r*_~`]'));
