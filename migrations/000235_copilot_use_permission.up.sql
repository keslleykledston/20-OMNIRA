-- OMNIRA Copilot: who may use the agent's private assistant. Granted by default to every role that can already ATTEND conversations (conversation.claim; the assistant reads nothing
-- beyond what the person sees, scoped to one conversation), so nobody loses or gains reach by default; an administrator can take the key away from a role.
-- It is NOT delegable (no permission_domains row): a Hub agent does not reach the assistant.
INSERT INTO permissions (key, description) VALUES ('copilot.use', 'Use the OMNIRA Copilot (private AI assistant) in a conversation you can see')
ON CONFLICT (key) DO NOTHING;
INSERT INTO role_permissions (role_id, permission_key)
SELECT role_id, 'copilot.use' FROM role_permissions WHERE permission_key = 'conversation.claim'
ON CONFLICT DO NOTHING;
