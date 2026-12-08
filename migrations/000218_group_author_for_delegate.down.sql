-- Rollback of 000218: participants are read by members of the company only again (000064); the author of a group message goes back to empty for a delegate.
SET LOCAL lock_timeout = '5s';

DROP POLICY channel_participants_read_group_author ON channel_participants;
DROP INDEX messages_group_sender_idx;
