-- Volta ao schema de 000227. Recusa enquanto houver resposta cadastrada (o down nunca apaga dado do cliente): exporte/remova antes, de propósito.
SET LOCAL lock_timeout = '5s';
DO $$
DECLARE n BIGINT;
BEGIN
  SELECT count(*) INTO n FROM quick_replies;
  IF n > 0 THEN
    RAISE EXCEPTION '000228 down: % quick replies exist; refusing to drop them', n;
  END IF;
END $$;
DROP TABLE quick_replies;
DROP FUNCTION quick_reply_queue_readable(UUID, UUID);
