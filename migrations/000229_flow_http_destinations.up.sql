-- ADR-0019 addendum (2026-12): the HTTP node of the Flow Builder. Additive.
--
-- flow_http_destinations: the company's allowlist. Each row is one base URL the company's ADMINISTRATOR (integration.manage) allowed flows to
--   call, with its optional credential kept encrypted with the platform key (ADR-0009). A flow names a destination by id and adds a relative
--   path: it never holds a URL, a host or a secret, and a credential is only ever sent to the destination it belongs to.
--   * read (no secret): whoever may see flows (flow.view) or integrations (integration.read) of the company; the worker's system session.
--   * write: integration.manage (not delegable to the Hub). Nothing is deleted: deactivate.
--   * the ciphertext is NOT selectable by omnira_app (column grants); the worker reads it through flow_http_destination_for_call, which
--     answers only to a system session.
--   * private addresses: saving a private literal is allowed, calling it is not, unless the PLATFORM OPERATOR opened that range for that
--     company (worker env OMNIRA_FLOWS_HTTP_PRIVATE_ALLOW). Never a tenant user.
-- flow_http_calls: one row per call (host, method, status, outcome, duration). No body, no header, no secret. Also the per-minute counter:
--   the worker RESERVES a row ('pending') in its own short transaction under a per-company advisory lock before the request leaves, and
--   finishes it after; so concurrent steps never exceed the ceiling, and the record survives a rollback of the step.
SET LOCAL lock_timeout = '5s';

CREATE TABLE flow_http_destinations (
  id                UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id         UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  name              TEXT NOT NULL CHECK (char_length(btrim(name)) BETWEEN 1 AND 80),
  base_url          TEXT NOT NULL CHECK (char_length(base_url) BETWEEN 10 AND 500 AND base_url ~ '^https?://[^/?#@[:space:]]+(/[^?#[:space:]]*)?$'),
  auth_kind         TEXT NOT NULL DEFAULT 'none' CHECK (auth_kind IN ('none', 'bearer', 'basic', 'header')),
  auth_header       TEXT CHECK (auth_header IS NULL OR auth_header ~ '^[A-Za-z0-9][A-Za-z0-9-]{0,63}$'),
  secret_ciphertext BYTEA,
  active            BOOLEAN NOT NULL DEFAULT true,
  created_by        UUID REFERENCES users(id) ON DELETE SET NULL,
  updated_by        UUID REFERENCES users(id) ON DELETE SET NULL,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, id),
  CONSTRAINT flow_http_destinations_name_uq UNIQUE (tenant_id, name),
  CONSTRAINT flow_http_destinations_header_kind CHECK ((auth_kind = 'header') = (auth_header IS NOT NULL)),
  CONSTRAINT flow_http_destinations_secret_kind CHECK ((auth_kind = 'none') = (secret_ciphertext IS NULL))
);
CREATE TRIGGER flow_http_destinations_tenant_immutable BEFORE UPDATE OF tenant_id ON flow_http_destinations FOR EACH ROW EXECUTE FUNCTION forbid_tenant_change();

ALTER TABLE flow_http_destinations ENABLE ROW LEVEL SECURITY;
ALTER TABLE flow_http_destinations FORCE ROW LEVEL SECURITY;
CREATE POLICY flow_http_destinations_read ON flow_http_destinations FOR SELECT
  USING (is_system_admin()
         OR actor_has_permission(tenant_id, current_user_id(), 'flow.view')
         OR actor_has_permission(tenant_id, current_user_id(), 'integration.read'));
CREATE POLICY flow_http_destinations_insert ON flow_http_destinations FOR INSERT
  WITH CHECK (actor_has_permission(tenant_id, current_user_id(), 'integration.manage'));
CREATE POLICY flow_http_destinations_update ON flow_http_destinations FOR UPDATE
  USING (actor_has_permission(tenant_id, current_user_id(), 'integration.manage'))
  WITH CHECK (actor_has_permission(tenant_id, current_user_id(), 'integration.manage'));
CREATE POLICY flow_http_destinations_acting_pin ON flow_http_destinations AS RESTRICTIVE
  USING (acting_hub() IS NULL OR tenant_id = acting_tenant());

-- default privileges hand omnira_app everything on a new table: take it away, then give back everything but reading the ciphertext
REVOKE ALL ON flow_http_destinations FROM PUBLIC, omnira_app;
GRANT SELECT (id, tenant_id, name, base_url, auth_kind, auth_header, active, created_by, updated_by, created_at, updated_at) ON flow_http_destinations TO omnira_app;
GRANT INSERT, UPDATE ON flow_http_destinations TO omnira_app;

-- has a secret? (for the listing) without exposing it
CREATE FUNCTION flow_http_destination_has_secret(p_tenant UUID, p_id UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM public.flow_http_destinations d
                 WHERE d.tenant_id = p_tenant AND d.id = p_id AND d.secret_ciphertext IS NOT NULL
                   AND (public.is_system_admin()
                        OR public.actor_has_permission(p_tenant, public.current_user_id(), 'flow.view')
                        OR public.actor_has_permission(p_tenant, public.current_user_id(), 'integration.read')))
$$;
REVOKE ALL ON FUNCTION flow_http_destination_has_secret(UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION flow_http_destination_has_secret(UUID, UUID) TO omnira_app;

-- what the worker needs to make the call: only a SYSTEM session (the flow runtime) gets an answer, and only for the named company's own row
CREATE FUNCTION flow_http_destination_for_call(p_tenant UUID, p_id UUID)
RETURNS TABLE (base_url TEXT, auth_kind TEXT, auth_header TEXT, secret_ciphertext BYTEA, active BOOLEAN)
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT d.base_url, d.auth_kind, d.auth_header, d.secret_ciphertext, d.active
  FROM public.flow_http_destinations d
  WHERE public.is_system_admin() AND d.tenant_id = p_tenant AND d.id = p_id
$$;
REVOKE ALL ON FUNCTION flow_http_destination_for_call(UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION flow_http_destination_for_call(UUID, UUID) TO omnira_app;

CREATE TABLE flow_http_calls (
  id             UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id      UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  destination_id UUID,              -- no FK: a refused call may name an id that is not the company's
  flow_run_id    UUID,
  node_id        TEXT CHECK (node_id IS NULL OR char_length(node_id) <= 64),
  method         TEXT NOT NULL CHECK (method IN ('GET', 'POST', 'PUT', 'PATCH', 'DELETE')),
  host           TEXT CHECK (host IS NULL OR char_length(host) <= 255),
  status_code    INTEGER CHECK (status_code IS NULL OR status_code BETWEEN 100 AND 599),
  outcome        TEXT NOT NULL CHECK (outcome IN ('pending', 'success', 'http_error', 'timeout', 'blocked', 'rate_limited', 'too_large', 'unavailable', 'error')),
  duration_ms    INTEGER NOT NULL DEFAULT 0 CHECK (duration_ms >= 0),
  created_at     TIMESTAMPTZ NOT NULL DEFAULT now()
);
CREATE INDEX flow_http_calls_tenant_time_idx ON flow_http_calls (tenant_id, created_at DESC);
CREATE TRIGGER flow_http_calls_tenant_immutable BEFORE UPDATE OF tenant_id ON flow_http_calls FOR EACH ROW EXECUTE FUNCTION forbid_tenant_change();

ALTER TABLE flow_http_calls ENABLE ROW LEVEL SECURITY;
ALTER TABLE flow_http_calls FORCE ROW LEVEL SECURITY;
CREATE POLICY flow_http_calls_read ON flow_http_calls FOR SELECT
  USING (is_system_admin()
         OR actor_has_permission(tenant_id, current_user_id(), 'flow_run.view')
         OR actor_has_permission(tenant_id, current_user_id(), 'integration.read'));
CREATE POLICY flow_http_calls_insert ON flow_http_calls FOR INSERT WITH CHECK (is_system_admin());
-- only a reservation is finished, once; a finished record never changes
CREATE POLICY flow_http_calls_finish ON flow_http_calls FOR UPDATE USING (is_system_admin() AND outcome = 'pending') WITH CHECK (is_system_admin());
CREATE POLICY flow_http_calls_acting_pin ON flow_http_calls AS RESTRICTIVE
  USING (acting_hub() IS NULL OR tenant_id = acting_tenant());
-- an audit row is never removed by the application; only the result columns of a reservation are written once
REVOKE ALL ON flow_http_calls FROM PUBLIC, omnira_app;
GRANT SELECT, INSERT ON flow_http_calls TO omnira_app;
GRANT UPDATE (host, status_code, outcome, duration_ms) ON flow_http_calls TO omnira_app;
