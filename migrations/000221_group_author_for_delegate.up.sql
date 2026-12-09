-- Who wrote each message of a WhatsApp group, for a Hub agent attending the group (ADR-0062 "Autor da mensagem de grupo pelo Hub").
--
-- The author of a group message is the channel participant the message names (messages.sender_channel_participant_id, written by the system from
-- the group store). channel_participants had read policies for members of the company only, so for a delegate the join came back empty and every
-- group message showed without a name.
--
-- The rule (one, the same for every surface that lists messages): a participant row is readable by whoever can read, under their OWN row-level
-- rules, a message of a group conversation that this participant wrote. The EXISTS below runs with the caller's policies on messages (the group
-- guard of 000213/000217: group.read; the delegated reading of 000114: the contract's queues; one instance at a time), so it widens nothing beyond
-- the messages already on the caller's screen:
--   * a participant of a private conversation, of a group in a queue the contract does not cover, of another company, or of a group the caller
--     cannot read stays invisible;
--   * a revoked grant / a contract no longer in force / group.read withdrawn: the messages vanish, and their authors with them;
--   * members keep their own policy (unchanged); for them this adds nothing they did not already read.
-- Read only: writing participants stays the company's own (members' policies of 000064, the group administration).
-- The contact behind a participant (contacts) is NOT opened: the delegate sees the participant's own name and channel id, never the personal record.
--
-- Index: the EXISTS looks the participant up among group messages; a partial index keeps it a probe (group messages only).
SET LOCAL lock_timeout = '5s';

CREATE INDEX messages_group_sender_idx ON messages (tenant_id, sender_channel_participant_id)
  WHERE in_group_conversation AND sender_channel_participant_id IS NOT NULL;

CREATE POLICY channel_participants_read_group_author ON channel_participants FOR SELECT
  USING (EXISTS (SELECT 1 FROM messages m
                 WHERE m.tenant_id = channel_participants.tenant_id
                   AND m.sender_channel_participant_id = channel_participants.id
                   AND m.in_group_conversation));
