-- Restore migration 240's rule first (it does not touch the column), then drop the column.
CREATE OR REPLACE FUNCTION retention_media_cutoff(p_tenant UUID, p_legacy TIMESTAMPTZ, p_use_policy BOOLEAN) RETURNS TIMESTAMPTZ
LANGUAGE sql STABLE
SET search_path = pg_catalog, public, pg_temp
AS $$
  SELECT CASE WHEN p_use_policy
              THEN now() - make_interval(days => COALESCE((SELECT media_days FROM tenant_retention_policies WHERE tenant_id = p_tenant), 180))
              ELSE p_legacy END
$$;
ALTER TABLE tenant_retention_policies DROP COLUMN media_days_explicit;
