-- GROUPCONV.2 (ADR-0061 stage G2): the messages of an ENABLED WhatsApp group are also written into `messages` of the group's conversation, so the
-- group is worked in the ordinary inbox. wa_group_messages stays the group store (AI observer, alerts, archive); `messages` is the attendance copy.
--
-- What this migration adds:
--   1. messages.in_group_conversation: true for a message of a group conversation. Kept by a BEFORE trigger from the conversation itself (a
--      conversation never changes party, migration 000209), never by the writer. It exists so the guards below are a column test, not a
--      per-row lookup on the largest table.
--   2. RESTRICTIVE guards (same rule as conversations_group_guard, migration 000209) on messages and on what hangs off a message with content
--      (message_media, message_media_analysis): only who may read groups (group.read through an active membership, never a Hub delegation) or a
--      system session reads or writes them. A member without group.read, a Hub delegate and another tenant see nothing.
--   3. The intelligence/context-window event (job.inbox.message_persisted.v1, migration 000066) is not emitted for a group conversation's
--      message: the same message already emits it once as kind 'group' from wa_group_messages, and groups stay on the group AI path until G3.
--   4. conversation_closures.contact_id becomes optional, for a group conversation only (a group has no contact): finalizing a group attendance
--      keeps its closure record. A closure without a contact is guarded like the group conversation it belongs to.
--
-- Rollback: the down migration refuses while a group attendance closure exists (it is not a copy of anything); the messages of group
-- conversations ARE copies of wa_group_messages, so the down deletes them (nothing is lost: the group store still has every one).

-- ------------------------------------------------------------------------------------------------------------------------ 1. the column
ALTER TABLE messages ADD COLUMN in_group_conversation BOOLEAN NOT NULL DEFAULT false;

UPDATE messages m SET in_group_conversation = true
  FROM conversations c
 WHERE c.tenant_id = m.tenant_id AND c.id = m.conversation_id AND c.wa_group_id IS NOT NULL;

-- SECURITY DEFINER through conversation_is_group (000209): the answer must not depend on what the writer can see.
CREATE FUNCTION messages_set_in_group_conversation() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  NEW.in_group_conversation := public.conversation_is_group(NEW.tenant_id, NEW.conversation_id);
  RETURN NEW;
END $$;
-- BEFORE: RLS WITH CHECK runs on the row as the BEFORE triggers left it, so a forged in_group_conversation=false never passes the guard below.
CREATE TRIGGER messages_set_in_group_conversation_trg BEFORE INSERT OR UPDATE OF conversation_id, tenant_id, in_group_conversation ON messages
  FOR EACH ROW EXECUTE FUNCTION messages_set_in_group_conversation();

-- Is this message a group conversation's? Only a boolean leaves (same reasoning as conversation_is_group).
CREATE FUNCTION message_is_group(p_tenant UUID, p_message UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT p_message IS NOT NULL AND EXISTS (
    SELECT 1 FROM public.messages m WHERE m.tenant_id = p_tenant AND m.id = p_message AND m.in_group_conversation)
$$;

-- ------------------------------------------------------------------------------------------------------------------------ 2. RLS guards
CREATE POLICY messages_group_guard ON messages AS RESTRICTIVE FOR ALL
  USING (NOT in_group_conversation OR group_conversation_readable(tenant_id));

CREATE POLICY message_media_group_guard ON message_media AS RESTRICTIVE FOR ALL
  USING (group_conversation_readable(tenant_id) OR NOT message_is_group(tenant_id, message_id));

CREATE POLICY message_media_analysis_group_guard ON message_media_analysis AS RESTRICTIVE FOR ALL
  USING (group_conversation_readable(tenant_id) OR NOT message_is_group(tenant_id, message_id));

-- ------------------------------------------------------------------------------------------------------------------------ 3. one AI event per message
DROP TRIGGER messages_persisted_event ON messages;
CREATE TRIGGER messages_persisted_event AFTER INSERT ON messages
  FOR EACH ROW WHEN (NEW.direction = 'inbound' AND NOT NEW.in_group_conversation) EXECUTE FUNCTION inbox_message_persisted_event();

-- ------------------------------------------------------------------------------------------------------------------------ 4. group closures
ALTER TABLE conversation_closures ALTER COLUMN contact_id DROP NOT NULL;

-- A closure has a contact exactly when its conversation is not a group's.
CREATE FUNCTION conversation_closures_contact_matches_kind() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF (NEW.contact_id IS NULL) <> public.conversation_is_group(NEW.tenant_id, NEW.conversation_id) THEN
    RAISE EXCEPTION 'a closure names a contact exactly when its conversation is not a group''s' USING ERRCODE = '23514';
  END IF;
  RETURN NEW;
END $$;
CREATE TRIGGER conversation_closures_contact_matches_kind_trg BEFORE INSERT ON conversation_closures
  FOR EACH ROW EXECUTE FUNCTION conversation_closures_contact_matches_kind();

-- a contact-less closure is a group's (trigger above): it carries the summary and the note of a group attendance
CREATE POLICY conversation_closures_group_guard ON conversation_closures AS RESTRICTIVE FOR ALL
  USING (contact_id IS NOT NULL OR group_conversation_readable(tenant_id));
