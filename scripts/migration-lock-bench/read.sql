\set k random(1, :nopen)
SELECT id, body, status FROM messages WHERE tenant_id = (SELECT tenant_id FROM conversations WHERE id = md5('cv' || (:k * 10))::uuid)
   AND conversation_id = md5('cv' || (:k * 10))::uuid ORDER BY created_at DESC LIMIT 50;
