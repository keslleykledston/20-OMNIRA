-- ADR-0016 (emenda de 2026-12-22): transcribing audio with the tenant's own Gemini key. Until now audio never left the server, and the
-- consent recorded so far says exactly that, so this is its OWN decision with its OWN recorded consent: off for everybody, never implied by
-- `enabled`. It shares the key and the monthly budget, so it can only be on while the base integration is on.
ALTER TABLE tenant_ai_integrations
  ADD COLUMN audio_enabled         BOOLEAN NOT NULL DEFAULT FALSE,
  ADD COLUMN audio_consent_version TEXT,
  ADD COLUMN audio_consent_at      TIMESTAMPTZ,
  ADD COLUMN audio_consent_by      UUID REFERENCES users(id) ON DELETE SET NULL;

ALTER TABLE tenant_ai_integrations ADD CONSTRAINT tenant_ai_audio_requires_enabled_and_consent
  CHECK (NOT audio_enabled OR (enabled AND audio_consent_version IS NOT NULL AND audio_consent_at IS NOT NULL));

-- The one definition of "this audio goes to the external engine", read by both transcription workers (each audio has exactly one engine) and by
-- the context window (which only waits for a transcript somebody will produce). SECURITY INVOKER: it sees what the caller's session may see.
--   * recent audio only (7 days, as for images): switching it on does not send the backlog;
--   * audio of a group conversation also needs the group consent, and the group to be enabled (ADR-0062 G3, as for images).
CREATE FUNCTION external_transcription_applies(p_tenant UUID, p_message UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SET search_path = public AS $$
  SELECT EXISTS (
    SELECT 1
    FROM tenant_ai_integrations ti
    JOIN message_media mm ON mm.tenant_id = ti.tenant_id AND mm.message_id = p_message
    JOIN messages m ON m.tenant_id = mm.tenant_id AND m.id = mm.message_id
    WHERE ti.tenant_id = p_tenant AND ti.provider = 'gemini' AND ti.enabled AND ti.audio_enabled
      AND mm.kind = 'audio' AND mm.file_purged_at IS NULL AND mm.created_at >= now() - interval '7 days'
      AND (NOT m.in_group_conversation OR (ti.group_media_enabled AND EXISTS (
            SELECT 1 FROM conversations c JOIN wa_groups wg ON wg.tenant_id = c.tenant_id AND wg.id = c.wa_group_id
            WHERE c.tenant_id = m.tenant_id AND c.id = m.conversation_id AND wg.reading_state = 'enabled'))))
$$;
REVOKE EXECUTE ON FUNCTION external_transcription_applies(UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION external_transcription_applies(UUID, UUID) TO omnira_app;
