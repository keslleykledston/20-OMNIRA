DROP POLICY IF EXISTS copilot_proposals_acting_pin ON copilot_proposals;
DROP POLICY IF EXISTS copilot_messages_acting_pin ON copilot_messages;
DROP POLICY IF EXISTS copilot_sessions_acting_pin ON copilot_sessions;
DROP POLICY IF EXISTS copilot_proposals_delegated ON copilot_proposals;
DROP POLICY IF EXISTS copilot_messages_delegated ON copilot_messages;
DROP POLICY IF EXISTS copilot_sessions_delegated ON copilot_sessions;
DELETE FROM permission_domains WHERE permission_key = 'copilot.use';
