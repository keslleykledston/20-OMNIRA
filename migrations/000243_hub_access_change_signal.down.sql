DROP TRIGGER IF EXISTS service_hubs_signal ON service_hubs;
DROP TRIGGER IF EXISTS hub_memberships_signal ON hub_memberships;
DROP TRIGGER IF EXISTS hub_tenant_service_contracts_signal ON hub_tenant_service_contracts;
DROP TRIGGER IF EXISTS effective_access_grants_signal ON effective_access_grants;
DROP FUNCTION IF EXISTS hub_access_changed();
