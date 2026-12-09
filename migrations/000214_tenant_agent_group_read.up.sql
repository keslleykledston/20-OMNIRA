-- ADR-0062 "Agentes" (owner decision 2026-12-08): the plain agent attends WhatsApp groups as normal channels, so the SYSTEM role tenant_agent
-- receives group.read. Only group.read: enabling/excluding groups, ingestion, history deletion, the AI observer, the alert channel, company
-- links and grants stay with group.manage (admin and supervisor, migration 000058) and the group.ai.* keys.
--
-- group.read does not widen the scope: a group conversation passes the same tenant RLS, the same sector/queue scope (ADR-0043 S3,
-- conversation_in_sector_scope) and the same distribution rules as a private conversation, and the raw group archive (GET .../groups...) is
-- narrowed to the groups whose conversation the person can see when the sector scope restricts them and they lack group.manage
-- (internal/groups/adapters). A Hub delegation still never reaches a group (group_conversation_readable, 000212).
--
-- Tenant custom roles (roles.tenant_id IS NOT NULL) are never touched: their owners decide.
INSERT INTO role_permissions(role_id, permission_key)
SELECT r.id, p.key FROM roles r CROSS JOIN permissions p
WHERE r.tenant_id IS NULL AND r.key = 'tenant_agent'
  AND p.key = 'group.read'
ON CONFLICT DO NOTHING;
