-- Rollback of 000210 (GROUPCONV.2). A group attendance closure is an original record (summary, note): refuse while one exists. The messages of
-- group conversations are copies of wa_group_messages (the group store keeps every one), so they are deleted: without the guard below they
-- would become readable to every member of the tenant.
DO $guard$
BEGIN
  IF EXISTS (SELECT 1 FROM conversation_closures WHERE contact_id IS NULL) THEN
    RAISE EXCEPTION '000210 down: group attendance closures exist; use a forward fix instead';
  END IF;
END $guard$;

DROP POLICY conversation_closures_group_guard ON conversation_closures;
DROP TRIGGER conversation_closures_contact_matches_kind_trg ON conversation_closures;
DROP FUNCTION conversation_closures_contact_matches_kind();
ALTER TABLE conversation_closures ALTER COLUMN contact_id SET NOT NULL;

DROP TRIGGER messages_persisted_event ON messages;
CREATE TRIGGER messages_persisted_event AFTER INSERT ON messages
  FOR EACH ROW WHEN (NEW.direction = 'inbound') EXECUTE FUNCTION inbox_message_persisted_event();

DROP POLICY message_media_analysis_group_guard ON message_media_analysis;
DROP POLICY message_media_group_guard ON message_media;
DROP POLICY messages_group_guard ON messages;

DELETE FROM messages WHERE in_group_conversation;

DROP FUNCTION message_is_group(UUID, UUID);
DROP TRIGGER messages_set_in_group_conversation_trg ON messages;
DROP FUNCTION messages_set_in_group_conversation();
ALTER TABLE messages DROP COLUMN in_group_conversation;
