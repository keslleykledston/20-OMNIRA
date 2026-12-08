-- Restores migration 000209's rule: nothing is sent to a group conversation. Rows already written stay.
CREATE OR REPLACE FUNCTION messages_no_group_outbound() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF public.conversation_is_group(NEW.tenant_id, NEW.conversation_id) THEN
    RAISE EXCEPTION 'nothing is sent to a group conversation' USING ERRCODE = '42501';
  END IF;
  RETURN NEW;
END $$;
