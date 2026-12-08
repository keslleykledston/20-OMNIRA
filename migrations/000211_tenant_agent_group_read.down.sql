-- Removes exactly the grant of 000211: group.read from the SYSTEM role tenant_agent. Tenant custom roles keep whatever their owners gave them.
DELETE FROM role_permissions rp
USING roles r
WHERE rp.role_id = r.id AND r.tenant_id IS NULL AND r.key = 'tenant_agent' AND rp.permission_key = 'group.read';
