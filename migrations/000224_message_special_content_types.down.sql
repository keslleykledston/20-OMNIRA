-- Refused while a message of the new types exists: turning them into 'text' would silently change what the customer sent.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM messages WHERE message_type IN ('location', 'contact', 'poll', 'unsupported')) THEN
    RAISE EXCEPTION '000224 down refused: % message(s) of type location/contact/poll/unsupported; keep them or convert them deliberately first',
      (SELECT count(*) FROM messages WHERE message_type IN ('location', 'contact', 'poll', 'unsupported'));
  END IF;
END $$;
ALTER TABLE messages DROP CONSTRAINT messages_message_type_check;
ALTER TABLE messages ADD CONSTRAINT messages_message_type_check
  CHECK (message_type IN ('text', 'image', 'video', 'audio', 'document', 'sticker'));
