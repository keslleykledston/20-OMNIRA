-- Rollback of 000258: restores the definitions of 000254 exactly. analyzed_ids is a cache of the Copilot's reading (the previous version ignores it): dropping it only means the next
-- reading starts from the watermark alone.
SET LOCAL lock_timeout = '5s';
DROP FUNCTION IF EXISTS group_open_subject_pending(UUID, UUID);
CREATE OR REPLACE FUNCTION service_case_message_in_scope(p_tenant UUID, p_case UUID, p_message UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT EXISTS (SELECT 1 FROM public.messages m
                  WHERE m.tenant_id = p_tenant AND m.id = p_message AND NOT m.private
                    AND public.service_case_in_conversation(p_tenant, p_case, m.conversation_id))
$$;
CREATE OR REPLACE FUNCTION topic_in_conversation(p_tenant UUID, p_topic UUID, p_conversation UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_topic IS NOT NULL AND p_conversation IS NOT NULL AND (
    EXISTS (SELECT 1 FROM public.topic_threads t WHERE t.tenant_id = p_tenant AND t.id = p_topic AND t.origin_conversation_id = p_conversation)
    OR EXISTS (SELECT 1 FROM public.topic_conversation_links l WHERE l.tenant_id = p_tenant AND l.topic_thread_id = p_topic AND l.conversation_id = p_conversation))
$$;
ALTER TABLE group_copilot_watermarks DROP COLUMN IF EXISTS analyzed_floor;
ALTER TABLE group_copilot_watermarks DROP COLUMN IF EXISTS analyzed_ids;
DROP FUNCTION IF EXISTS erp_write_equivalent_guard(UUID, UUID, TEXT, TEXT, TEXT, TEXT, TIMESTAMPTZ);
DROP INDEX IF EXISTS erp_write_intents_equivalent_idx;
DROP FUNCTION IF EXISTS group_ops_flag_since(UUID, TEXT);
