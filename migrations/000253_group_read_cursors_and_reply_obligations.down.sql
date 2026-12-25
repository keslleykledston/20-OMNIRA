-- Rollback of 000253. An obligation is the team's own record of who still owes an answer, and a cursor a person's reading position: with real rows the path is a
-- FORWARD FIX, so the down REFUSES while any obligation exists; cursors are reproducible (the person reads again) and are dropped.
DO $guard$
BEGIN
  IF EXISTS (SELECT 1 FROM group_reply_obligations) THEN
    RAISE EXCEPTION '000253 down: group_reply_obligations holds rows; use a forward fix instead';
  END IF;
END $guard$;
SET LOCAL lock_timeout = '5s';
DROP TABLE IF EXISTS group_reply_obligations;
DROP TABLE IF EXISTS conversation_read_cursors;
DROP FUNCTION IF EXISTS group_reply_obligations_guard();
DROP FUNCTION IF EXISTS group_reply_obligations_realtime();
DROP FUNCTION IF EXISTS conversation_read_cursors_guard();
DROP FUNCTION IF EXISTS conversation_read_cursors_realtime();
DROP FUNCTION IF EXISTS message_created_at_in_conversation(UUID, UUID, UUID);
DROP FUNCTION IF EXISTS group_reply_obligations_enabled(UUID);
DROP FUNCTION IF EXISTS group_ops_flag(UUID, TEXT);
