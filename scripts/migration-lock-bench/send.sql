\set k random(1, :nopen)
\set j random(0, :nmsg / 5 - 1)
\set r random(1, 2000000000)
BEGIN;
SELECT tenant_id, channel_connection_id FROM conversations WHERE id = md5('cv' || (:k * 10))::uuid;
INSERT INTO messages(tenant_id, conversation_id, direction, message_type, body, status, channel_connection_id, sent_by_user_id, reserved_provider_message_id)
  SELECT tenant_id, id, 'outbound', 'text', 'resposta do atendente', 'queued', channel_connection_id, '00000000-0000-0000-0000-0000000000aa', 'res.' || :client_id || '.' || :r
    FROM conversations WHERE id = md5('cv' || (:k * 10))::uuid;
COMMIT;
BEGIN;
SELECT m.id FROM messages m JOIN conversations c ON c.tenant_id = m.tenant_id AND c.id = m.conversation_id
 WHERE c.id = md5('cv' || (:k * 10))::uuid AND m.reserved_provider_message_id = 'res.' || :client_id || '.' || :r FOR UPDATE OF m;
UPDATE messages m SET status = 'sent', provider_message_id = 'snd.' || :client_id || '.' || :r, updated_at = now()
  FROM conversations c WHERE c.id = md5('cv' || (:k * 10))::uuid AND m.tenant_id = c.tenant_id AND m.channel_connection_id = c.channel_connection_id
   AND m.reserved_provider_message_id = 'res.' || :client_id || '.' || :r;
COMMIT;
UPDATE messages SET status = 'delivered', updated_at = now() WHERE id = md5('m' || (5 * :j + 4))::uuid AND direction = 'outbound';
