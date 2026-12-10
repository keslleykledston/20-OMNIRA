-- CP.09 item 9: tell the running api processes, at once, that the rows which decide a Hub agent's access changed (a grant revoked or re-keyed, a contract ended or narrowed, a
-- membership removed, a Hub paused). The signal carries ONLY the Hub's id (no person, company, conversation or content): a connected screen answers it by asking the server
-- again, and the server is still the one authority (RLS and the Hub authorization service decide every request; this signal only shortens the time until the screen asks).
-- It is a notification, not a policy: nothing reads it to authorize anything, and the existing periodic re-checks stay as the safety net when it is lost (pg_notify is
-- delivered only to sessions listening at commit time).
CREATE FUNCTION hub_access_changed() RETURNS trigger
LANGUAGE plpgsql
SET search_path = pg_catalog, public, pg_temp
AS $$
DECLARE
  v_hub uuid;
BEGIN
  IF TG_TABLE_NAME = 'service_hubs' THEN
    v_hub := CASE WHEN TG_OP = 'DELETE' THEN OLD.id ELSE NEW.id END;
  ELSE
    v_hub := CASE WHEN TG_OP = 'DELETE' THEN OLD.hub_id ELSE NEW.hub_id END;
  END IF;
  PERFORM pg_notify('omnira_hub_access', v_hub::text);
  RETURN NULL;
END
$$;

CREATE TRIGGER effective_access_grants_signal AFTER UPDATE OR DELETE ON effective_access_grants FOR EACH ROW EXECUTE FUNCTION hub_access_changed();
CREATE TRIGGER hub_tenant_service_contracts_signal AFTER UPDATE OR DELETE ON hub_tenant_service_contracts FOR EACH ROW EXECUTE FUNCTION hub_access_changed();
CREATE TRIGGER hub_memberships_signal AFTER UPDATE OR DELETE ON hub_memberships FOR EACH ROW EXECUTE FUNCTION hub_access_changed();
CREATE TRIGGER service_hubs_signal AFTER UPDATE OR DELETE ON service_hubs FOR EACH ROW EXECUTE FUNCTION hub_access_changed();
