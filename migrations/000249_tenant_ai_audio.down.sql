DROP FUNCTION IF EXISTS external_transcription_applies(UUID, UUID);
ALTER TABLE tenant_ai_integrations DROP CONSTRAINT IF EXISTS tenant_ai_audio_requires_enabled_and_consent;
ALTER TABLE tenant_ai_integrations
  DROP COLUMN IF EXISTS audio_consent_by,
  DROP COLUMN IF EXISTS audio_consent_at,
  DROP COLUMN IF EXISTS audio_consent_version,
  DROP COLUMN IF EXISTS audio_enabled;
