-- CP.02 (owner decision): the media window of an organization follows its policy ONLY when an administrator set it explicitly.
-- Migration 240 read COALESCE(media_days, 180) under OMNIRA_RETENTION_MEDIA_FROM_POLICY=true, and migration 239 stores the product default (180) on the first
-- PUT of ANY field, so an organization that never chose a media period would have gone from 60 to 180 days when the key was turned on. Now:
--   * media_days_explicit = true  <=> an administrator saved a media period on purpose (PUT media_days, or media_days_explicit=true);
--   * a row that exists only because something else was saved (enforcement switch, another period) stays explicit = false and is IGNORED by the sweeps;
--   * existing rows become explicit = false: installations keep the legacy 60 days until someone sets the period (K3G: 180 days is a reference, set explicitly).
-- retention_media_cutoff keeps its signature and grants; with the server key off (p_use_policy = false) it still returns the legacy cutoff, exactly as before.
ALTER TABLE tenant_retention_policies ADD COLUMN media_days_explicit BOOLEAN NOT NULL DEFAULT false;

CREATE OR REPLACE FUNCTION retention_media_cutoff(p_tenant UUID, p_legacy TIMESTAMPTZ, p_use_policy BOOLEAN) RETURNS TIMESTAMPTZ
LANGUAGE sql STABLE
SET search_path = pg_catalog, public, pg_temp
AS $$
  SELECT CASE WHEN p_use_policy
              THEN COALESCE((SELECT now() - make_interval(days => media_days) FROM tenant_retention_policies WHERE tenant_id = p_tenant AND media_days_explicit), p_legacy)
              ELSE p_legacy END
$$;
