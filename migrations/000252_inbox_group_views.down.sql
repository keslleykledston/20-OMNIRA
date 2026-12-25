SET LOCAL lock_timeout = '5s';
DROP FUNCTION IF EXISTS inbox_group_views_enabled(UUID);
-- The companies' decisions on the switch stay in tenant_entitlements: a version that does not know the key ignores it, and a re-apply finds them again.
