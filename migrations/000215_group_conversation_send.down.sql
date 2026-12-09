-- Restores migration 000212's rule: nothing is sent to a group conversation. Rows already written stay.
-- ORDER (Codex MEDIUM): roll back the api/worker to a build without G2b FIRST, then run this down. With G2b code still running, the group
-- intake writes phone-typed ("device") outbound rows; this trigger refuses them and the whole group message transaction is lost.
CREATE OR REPLACE FUNCTION messages_no_group_outbound() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF public.conversation_is_group(NEW.tenant_id, NEW.conversation_id) THEN
    RAISE EXCEPTION 'nothing is sent to a group conversation' USING ERRCODE = '42501';
  END IF;
  RETURN NEW;
END $$;
