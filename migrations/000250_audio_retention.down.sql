DROP FUNCTION retention_report(UUID, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, BOOLEAN);
CREATE FUNCTION retention_report(
  p_tenant UUID, c_messages TIMESTAMPTZ, c_media TIMESTAMPTZ, c_copilot TIMESTAMPTZ, c_summaries TIMESTAMPTZ, c_analysis TIMESTAMPTZ, c_audit TIMESTAMPTZ)
RETURNS JSONB
LANGUAGE plpgsql VOLATILE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
AS $$
DECLARE
  tenant_hold BOOLEAN;
  held UUID[];
  r JSONB := '{}'::jsonb;
  n_all BIGINT; n_held BIGINT;
  a BIGINT; rv BIGINT; prot BIGINT; hd BIGINT; msgs BIGINT; props BIGINT;
BEGIN
  IF NOT (actor_has_permission(p_tenant, current_user_id(), 'tenant.manage') OR is_system_admin()) THEN
    RAISE EXCEPTION 'not authorized' USING ERRCODE = '42501';
  END IF;
  PERFORM set_config('statement_timeout', '60000', true);
  SELECT EXISTS (SELECT 1 FROM retention_legal_holds WHERE tenant_id = p_tenant AND released_at IS NULL AND scope = 'tenant') INTO tenant_hold;
  SELECT COALESCE(array_agg(conversation_id), '{}') INTO held FROM retention_legal_holds WHERE tenant_id = p_tenant AND released_at IS NULL AND scope = 'conversation';
  r := jsonb_build_object('tenant_hold', tenant_hold, 'held_conversations', cardinality(held));

  -- operational history (REPORT ONLY)
  SELECT count(*), count(*) FILTER (WHERE tenant_hold OR conversation_id = ANY(held)) INTO n_all, n_held FROM messages WHERE tenant_id = p_tenant AND created_at < c_messages;
  r := r || jsonb_build_object('messages', jsonb_build_object('past_retention', n_all, 'eligible', n_all - n_held, 'held', n_held));

  -- original media files (REPORT ONLY: the existing media sweep keeps its own window)
  SELECT count(*), count(*) FILTER (WHERE tenant_hold OR m.conversation_id = ANY(held)) INTO n_all, n_held
    FROM message_media mm JOIN messages m ON m.tenant_id = mm.tenant_id AND m.id = mm.message_id
   WHERE mm.tenant_id = p_tenant AND mm.file_purged_at IS NULL AND mm.created_at < c_media;
  r := r || jsonb_build_object('media_files', jsonb_build_object('past_retention', n_all, 'eligible', n_all - n_held, 'held', n_held));

  -- transcripts and media analyses (derived by AI; REPORT ONLY)
  SELECT count(*), count(*) FILTER (WHERE tenant_hold OR m.conversation_id = ANY(held)) INTO n_all, n_held
    FROM message_media_analysis ma JOIN messages m ON m.tenant_id = ma.tenant_id AND m.id = ma.message_id
   WHERE ma.tenant_id = p_tenant AND ma.created_at < c_analysis;
  r := r || jsonb_build_object('media_analysis', jsonb_build_object('past_retention', n_all, 'eligible', n_all - n_held, 'held', n_held));

  -- operational summaries (REPORT ONLY). A summary belongs to a topic thread; a conversation hold covers the thread's origin conversation.
  SELECT count(*), count(*) FILTER (WHERE tenant_hold OR tt.origin_conversation_id = ANY(held)) INTO n_all, n_held
    FROM topic_summaries ts JOIN topic_threads tt ON tt.tenant_id = ts.tenant_id AND tt.id = ts.topic_thread_id
   WHERE ts.tenant_id = p_tenant AND ts.created_at < c_summaries;
  r := r || jsonb_build_object('summaries', jsonb_build_object('past_retention', n_all, 'eligible', n_all - n_held, 'held', n_held));

  -- audit trail (REPORT ONLY, never erased by this feature: it is the evidence of what the others did)
  SELECT count(*) INTO n_all FROM audit_events WHERE tenant_id = p_tenant AND created_at < c_audit;
  r := r || jsonb_build_object('audit', jsonb_build_object('past_retention', n_all, 'eligible', CASE WHEN tenant_hold THEN 0 ELSE n_all END, 'held', CASE WHEN tenant_hold THEN n_all ELSE 0 END, 'erasable', false));

  -- the assistant's private memory (ERASABLE): sessions idle past the window, or whose author no longer has an active membership (access revoked).
  -- A session with a proposal still being decided/executed/reconciled is protected: its record is needed to settle it.
  WITH s AS (
    SELECT cs.id, cs.conversation_id,
           (cs.updated_at < c_copilot) AS aged,
           NOT EXISTS (SELECT 1 FROM memberships mb WHERE mb.tenant_id = cs.tenant_id AND mb.user_id = cs.user_id AND mb.status = 'active') AS revoked,
           (tenant_hold OR cs.conversation_id = ANY(held)) AS is_held,
           EXISTS (SELECT 1 FROM copilot_proposals p WHERE p.tenant_id = cs.tenant_id AND p.session_id = cs.id AND p.state IN ('confirmed','executing','uncertain')) AS pending
      FROM copilot_sessions cs WHERE cs.tenant_id = p_tenant
  )
  SELECT count(*) FILTER (WHERE aged AND NOT revoked AND NOT is_held AND NOT pending),
         count(*) FILTER (WHERE revoked AND NOT is_held AND NOT pending),
         count(*) FILTER (WHERE (aged OR revoked) AND pending AND NOT is_held),
         count(*) FILTER (WHERE (aged OR revoked) AND is_held)
    INTO a, rv, prot, hd FROM s;
  SELECT count(*) INTO msgs FROM copilot_messages cm JOIN copilot_sessions cs ON cs.tenant_id = cm.tenant_id AND cs.id = cm.session_id
   WHERE cm.tenant_id = p_tenant AND NOT (tenant_hold OR cs.conversation_id = ANY(held))
     AND (cs.updated_at < c_copilot OR NOT EXISTS (SELECT 1 FROM memberships mb WHERE mb.tenant_id = cs.tenant_id AND mb.user_id = cs.user_id AND mb.status = 'active'))
     AND NOT EXISTS (SELECT 1 FROM copilot_proposals p WHERE p.tenant_id = cs.tenant_id AND p.session_id = cs.id AND p.state IN ('confirmed','executing','uncertain'));
  SELECT count(*) INTO props FROM copilot_proposals cp JOIN copilot_sessions cs ON cs.tenant_id = cp.tenant_id AND cs.id = cp.session_id
   WHERE cp.tenant_id = p_tenant AND NOT (tenant_hold OR cs.conversation_id = ANY(held))
     AND (cs.updated_at < c_copilot OR NOT EXISTS (SELECT 1 FROM memberships mb WHERE mb.tenant_id = cs.tenant_id AND mb.user_id = cs.user_id AND mb.status = 'active'))
     AND NOT EXISTS (SELECT 1 FROM copilot_proposals p WHERE p.tenant_id = cs.tenant_id AND p.session_id = cs.id AND p.state IN ('confirmed','executing','uncertain'));
  r := r || jsonb_build_object('copilot_private', jsonb_build_object(
    'eligible_sessions_aged', a, 'eligible_sessions_access_revoked', rv, 'protected_by_pending_proposal', prot, 'held', hd,
    'eligible_messages', msgs, 'eligible_proposals', props, 'erasable', true));
  RETURN r;
END $$;
REVOKE ALL ON FUNCTION retention_report(UUID, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ) FROM PUBLIC, omnira_app;
GRANT EXECUTE ON FUNCTION retention_report(UUID, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ) TO omnira_app;

DROP FUNCTION retention_media_file_cutoff(UUID, TIMESTAMPTZ, BOOLEAN, TEXT, TEXT, BOOLEAN);
DROP FUNCTION retention_audio_window(TIMESTAMPTZ, BOOLEAN, TEXT, TEXT, BOOLEAN);
DROP FUNCTION retention_message_transcribed(UUID, UUID, TEXT);
