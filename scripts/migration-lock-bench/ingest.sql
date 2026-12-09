\set k random(1, :nopen)
BEGIN;
UPDATE conversations SET updated_at = now() WHERE id = md5('cv' || (:k * 10))::uuid;
INSERT INTO messages(tenant_id, conversation_id, direction, message_type, body, provider_message_id, channel_connection_id)
  SELECT tenant_id, id, 'inbound', 'text', 'mensagem recebida durante a migracao', 'ing.' || gen_random_uuid(), channel_connection_id
    FROM conversations WHERE id = md5('cv' || (:k * 10))::uuid;
COMMIT;
