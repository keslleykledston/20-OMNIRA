-- CP.02: ONE source of truth for how long media files are kept. The three file sweeps that already run (inbound message media, group capture media,
-- sent outbound media) used a fixed 60 days; the administrative retention policy (migration 239) says 180 by default and per tenant. These two read-only
-- helpers let the sweeps ask the policy instead, and honour a legal hold, WITHOUT adding any new automatic erasure:
--   * retention_media_cutoff: the cutoff a sweep applies to ONE tenant's files. With p_use_policy = false (the server's OMNIRA_RETENTION_MEDIA_FROM_POLICY off,
--     the default) it returns the legacy cutoff the caller computed, so behaviour is exactly what it was. With true it is now() minus the tenant's media_days
--     (the tenant's saved value, else the product default of 180 days).
--   * retention_media_held: is the file protected by an active legal hold (tenant-wide, or on the file's conversation)? A hold ALWAYS protects, in both modes.
-- Both are plain (SECURITY INVOKER) STABLE functions: they run in the sweeps' system sessions and, called by anyone else, RLS shows only that tenant's own rows.
CREATE FUNCTION retention_media_cutoff(p_tenant UUID, p_legacy TIMESTAMPTZ, p_use_policy BOOLEAN) RETURNS TIMESTAMPTZ
LANGUAGE sql STABLE
SET search_path = pg_catalog, public, pg_temp
AS $$
  SELECT CASE WHEN p_use_policy
              THEN now() - make_interval(days => COALESCE((SELECT media_days FROM tenant_retention_policies WHERE tenant_id = p_tenant), 180))
              ELSE p_legacy END
$$;

CREATE FUNCTION retention_media_held(p_tenant UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE
SET search_path = pg_catalog, public, pg_temp
AS $$
  SELECT EXISTS (SELECT 1 FROM retention_legal_holds h
                  WHERE h.tenant_id = p_tenant AND h.released_at IS NULL
                    AND (h.scope = 'tenant' OR (h.scope = 'conversation' AND h.conversation_id = p_conversation)))
$$;

-- A group's capture media belongs to the group, not to one conversation: it is protected when the tenant is held or when any attendance conversation of that group is.
CREATE FUNCTION retention_group_media_held(p_tenant UUID, p_group UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE
SET search_path = pg_catalog, public, pg_temp
AS $$
  SELECT retention_media_held(p_tenant, NULL)
      OR EXISTS (SELECT 1 FROM conversations c JOIN retention_legal_holds h ON h.tenant_id = c.tenant_id AND h.conversation_id = c.id
                  WHERE c.tenant_id = p_tenant AND c.wa_group_id = p_group AND h.released_at IS NULL AND h.scope = 'conversation')
$$;
GRANT EXECUTE ON FUNCTION retention_media_cutoff(UUID, TIMESTAMPTZ, BOOLEAN), retention_media_held(UUID, UUID), retention_group_media_held(UUID, UUID) TO omnira_app;
