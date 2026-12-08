-- docs/product/AUDIT-CRM-AUTOMATION-INSTALL-API.md, "Perdas silenciosas": a customer message without text or media
-- (location, shared contact, poll) used to be dropped (Meta) or acknowledged and lost (WAHA). It is now stored as a readable
-- body with its own type, so the screen can say "o cliente enviou uma localização". 'unsupported' is the placeholder for
-- anything the channel adapters cannot show ("veja no celular"), never a silent drop.
ALTER TABLE messages DROP CONSTRAINT messages_message_type_check;
ALTER TABLE messages ADD CONSTRAINT messages_message_type_check
  CHECK (message_type IN ('text', 'image', 'video', 'audio', 'document', 'sticker', 'location', 'contact', 'poll', 'unsupported'));
