-- Rollback of 000219 (ADR-0061 G3b). The previous code expects every group message in wa_group_messages, with everything that hangs off it
-- keyed there, and a copy in `messages` for the attended ones (the G2 shape). So, before the schema goes back:
--   1. every group conversation message that exists only in `messages` (written after 000219) gets its capture row back, linked to it;
--   2. every dependent that points at a message in `messages` moves back to the linked capture row;
--   3. anything that cannot move back stops the rollback (RAISE) instead of being lost.
-- Nothing is deleted.

-- What goes back to the capture: the group conversation messages group_message_log shows that have no capture row yet. The ones before the
-- archive mark ("Apagar histórico") are not rebuilt: the owner asked to delete them from the group's archive (they stay in their attendance).
CREATE TEMP TABLE g3b_rebuild ON COMMIT DROP AS
SELECT m.id, m.tenant_id, c.wa_group_id AS group_id, m.provider_message_id, m.direction, m.message_type, m.body, m.created_at,
       m.sender_channel_participant_id, m.reply_to_external_message_id, m.reply_to_message_id, m.media_ref, m.mime_type
  FROM messages m
  JOIN conversations c ON c.tenant_id = m.tenant_id AND c.id = m.conversation_id AND c.wa_group_id IS NOT NULL
  JOIN wa_groups wg ON wg.tenant_id = c.tenant_id AND wg.id = c.wa_group_id
 WHERE m.in_group_conversation AND NOT m.private AND (m.direction = 'inbound' OR m.status IN ('sent', 'delivered', 'read'))
   AND (wg.history_cleared_at IS NULL OR m.created_at > wg.history_cleared_at)
   AND NOT EXISTS (SELECT 1 FROM wa_group_messages p WHERE p.tenant_id = m.tenant_id AND p.message_id = m.id);

-- refuse rather than lose: every one of them must fit the previous capture table, whole
DO $fit$
DECLARE n BIGINT;
BEGIN
  SELECT count(*) INTO n FROM g3b_rebuild r
   WHERE r.provider_message_id IS NULL OR char_length(r.provider_message_id) NOT BETWEEN 1 AND 300
      OR char_length(r.body) > 20000
      OR char_length(COALESCE(r.media_ref, '')) > 2000 OR char_length(COALESCE(r.mime_type, '')) > 100
      OR char_length(COALESCE(r.reply_to_external_message_id, '')) > 300
      OR r.message_type NOT IN ('text','image','video','audio','document','sticker','location','other')
      OR EXISTS (SELECT 1 FROM wa_group_messages o WHERE o.tenant_id = r.tenant_id AND o.group_id = r.group_id AND o.provider_message_id = r.provider_message_id);
  IF n <> 0 THEN
    RAISE EXCEPTION '000219 down: % group messages in attendances cannot be rebuilt in wa_group_messages (no or too long provider id, body over 20000, media reference/type or quoted id too long, unknown type, or a capture row already holds the id); use a forward fix instead', n;
  END IF;
END $fit$;

ALTER TABLE wa_group_messages DISABLE TRIGGER wa_group_messages_persisted_event; -- a rebuilt row is not a new message: no second AI event
ALTER TABLE wa_group_messages DISABLE TRIGGER wa_group_messages_media_enqueue;   -- its file is the copy's (below), not a new download

-- 1. rebuild the capture row of a message that lives only in `messages`, with its media reference and quoted message
INSERT INTO wa_group_messages (tenant_id, group_id, provider_message_id, author_jid, author_name, from_me, message_type, body, sent_at, created_at,
                               sender_channel_participant_id, reply_to_external_message_id, media_ref, mime_type, message_id)
SELECT r.tenant_id, r.group_id, r.provider_message_id, left(COALESCE(cp.external_participant_id, ''), 100), left(COALESCE(cp.display_name, ''), 200),
       r.direction = 'outbound', r.message_type, r.body, r.created_at, r.created_at, r.sender_channel_participant_id,
       COALESCE(r.reply_to_external_message_id, ''), COALESCE(r.media_ref, ''), COALESCE(r.mime_type, ''), r.id
  FROM g3b_rebuild r
  LEFT JOIN channel_participants cp ON cp.tenant_id = r.tenant_id AND cp.id = r.sender_channel_participant_id;

-- the quoted message, as the capture links it. When the conversation links it (reply_to_message_id) that link alone decides: the capture row of
-- that message (promoted or rebuilt) in the SAME group. Only without it, the capture's own rule (latest row of the group with that provider id
-- or WAHA tail).
UPDATE wa_group_messages gm SET reply_to_group_message_id = CASE
         WHEN r.reply_to_message_id IS NOT NULL THEN
           (SELECT q.id FROM wa_group_messages q WHERE q.tenant_id = r.tenant_id AND q.message_id = r.reply_to_message_id AND q.group_id = r.group_id)
         ELSE
           (SELECT q.id FROM wa_group_messages q
             WHERE q.tenant_id = r.tenant_id AND q.group_id = r.group_id AND q.id <> gm.id
               AND (q.provider_message_id = r.reply_to_external_message_id OR split_part(q.provider_message_id, '_', 3) = r.reply_to_external_message_id)
             ORDER BY q.sent_at DESC LIMIT 1)
         END
  FROM g3b_rebuild r
 WHERE gm.tenant_id = r.tenant_id AND gm.message_id = r.id
   AND (r.reply_to_message_id IS NOT NULL OR COALESCE(r.reply_to_external_message_id, '') <> '');

-- the file: the copy's inbox file stays where it is and the previous reader finds it through the twin (G3, group_twin); a media message whose
-- copy has no file gets the group pipeline's row, as the trigger would have queued it
INSERT INTO wa_group_message_media (tenant_id, group_message_id)
SELECT gm.tenant_id, gm.id FROM g3b_rebuild r
  JOIN wa_group_messages gm ON gm.tenant_id = r.tenant_id AND gm.message_id = r.id
 WHERE gm.media_ref <> '' AND NOT EXISTS (SELECT 1 FROM message_media mm WHERE mm.tenant_id = r.tenant_id AND mm.message_id = r.id)
ON CONFLICT (tenant_id, group_message_id) DO NOTHING;

ALTER TABLE wa_group_messages ENABLE TRIGGER wa_group_messages_media_enqueue;
ALTER TABLE wa_group_messages ENABLE TRIGGER wa_group_messages_persisted_event;

-- refuse rather than lose: a rebuilt row whose conversation links a quoted message must find it in the capture of the same group. The only
-- quoted message allowed to have no capture row is one of the same group that the group's history does not hold (deleted from the archive,
-- a private note, an unsent send). A quote of another group's or conversation's message is refused, never re-pointed.
DO $reply$
DECLARE n BIGINT;
BEGIN
  SELECT count(*) INTO n FROM g3b_rebuild r
    JOIN wa_group_messages gm ON gm.tenant_id = r.tenant_id AND gm.message_id = r.id
   WHERE r.reply_to_message_id IS NOT NULL AND gm.reply_to_group_message_id IS NULL
     AND NOT EXISTS (
       SELECT 1 FROM messages q
         JOIN conversations qc ON qc.tenant_id = q.tenant_id AND qc.id = q.conversation_id AND qc.wa_group_id = r.group_id
         JOIN wa_groups wg ON wg.tenant_id = qc.tenant_id AND wg.id = qc.wa_group_id
        WHERE q.tenant_id = r.tenant_id AND q.id = r.reply_to_message_id
          AND (q.private OR NOT (q.direction = 'inbound' OR q.status IN ('sent', 'delivered', 'read'))
               OR (wg.history_cleared_at IS NOT NULL AND q.created_at <= wg.history_cleared_at)));
  IF n <> 0 THEN
    RAISE EXCEPTION '000219 down: % rebuilt group messages quote a message that has no capture row in their group (another group or conversation, or a message missing from the capture); use a forward fix instead', n;
  END IF;
END $reply$;

-- 2. move the dependents back to the capture row
UPDATE wa_group_message_suggestions s SET group_message_id = gm.id, message_id = NULL
  FROM wa_group_messages gm WHERE gm.tenant_id = s.tenant_id AND gm.message_id = s.message_id;
UPDATE group_message_topic_links l SET group_message_id = gm.id, message_id = NULL
  FROM wa_group_messages gm WHERE gm.tenant_id = l.tenant_id AND gm.message_id = l.message_id;
UPDATE routing_decisions d SET group_message_id = gm.id, message_id = NULL
  FROM wa_group_messages gm WHERE gm.tenant_id = d.tenant_id AND gm.message_id = d.message_id;
UPDATE ambiguity_cases a SET group_message_id = gm.id, message_id = NULL
  FROM wa_group_messages gm WHERE gm.tenant_id = a.tenant_id AND gm.message_id = a.message_id;
UPDATE intelligence_jobs j SET group_message_id = gm.id, message_id = NULL
  FROM wa_group_messages gm WHERE gm.tenant_id = j.tenant_id AND gm.message_id = j.message_id;

-- 3. refuse rather than lose: the previous schema cannot hold a group reference to `messages`
DO $guard$
DECLARE n BIGINT;
BEGIN
  SELECT (SELECT count(*) FROM wa_group_message_suggestions WHERE message_id IS NOT NULL)
       + (SELECT count(*) FROM group_message_topic_links WHERE message_id IS NOT NULL)
       + (SELECT count(*) FROM routing_decisions d JOIN messages m ON m.tenant_id = d.tenant_id AND m.id = d.message_id WHERE m.in_group_conversation)
       + (SELECT count(*) FROM ambiguity_cases a JOIN messages m ON m.tenant_id = a.tenant_id AND m.id = a.message_id WHERE m.in_group_conversation)
       + (SELECT count(*) FROM intelligence_jobs j JOIN messages m ON m.tenant_id = j.tenant_id AND m.id = j.message_id WHERE m.in_group_conversation)
    INTO n;
  IF n <> 0 THEN
    RAISE EXCEPTION '000219 down: % group AI rows reference a message that has no capture row to return to; use a forward fix instead', n;
  END IF;
END $guard$;

-- 4. the previous schema
DROP TRIGGER messages_group_sent_event ON messages;
DROP TRIGGER messages_group_persisted_event ON messages;
DROP FUNCTION group_conversation_message_event();

CREATE OR REPLACE FUNCTION recompute_group_kind(p_tenant UUID, p_group UUID) RETURNS TEXT
LANGUAGE plpgsql AS $$
DECLARE n_i INT; n_c INT; n_o INT; n_u INT; v_kind TEXT;
BEGIN
  WITH parts AS (
    SELECT DISTINCT cp.id, cp.tenant_id, cp.contact_id, cp.provider, cp.channel_connection_id, cp.external_participant_id
    FROM wa_group_messages m
    JOIN channel_participants cp ON cp.tenant_id = m.tenant_id AND cp.id = m.sender_channel_participant_id
    WHERE m.tenant_id = p_tenant AND m.group_id = p_group
  ), classed AS (
    SELECT CASE
      WHEN EXISTS (
        SELECT 1 FROM user_channel_identities i
        JOIN memberships mb ON mb.tenant_id = i.tenant_id AND mb.user_id = i.user_id AND mb.status = 'active'
        WHERE i.tenant_id = p.tenant_id AND i.status = 'verified'
          AND ((i.identity_type = 'provider_participant' AND i.scope = lower(p.provider) || ':' || p.channel_connection_id::text
                AND i.normalized_value = lower(p.external_participant_id))
            OR (i.identity_type = 'phone' AND p.external_participant_id ~ '^[0-9]{8,15}@c\.us$'
                AND i.normalized_value = '+' || split_part(p.external_participant_id, '@', 1)))
          AND NOT EXISTS (SELECT 1 FROM identity_resolution_conflicts x WHERE x.tenant_id = i.tenant_id AND x.identity_id = i.id AND x.status = 'open')
      ) THEN 'internal'
      WHEN p.contact_id IS NOT NULL THEN
        CASE WHEN EXISTS (SELECT 1 FROM identity_resolution_conflicts x WHERE x.tenant_id = p.tenant_id AND x.contact_id = p.contact_id AND x.status = 'open') THEN 'unclassified'
        ELSE (SELECT CASE ct.kind WHEN 'customer' THEN 'customer' WHEN 'unclassified' THEN 'unclassified' ELSE 'other' END
              FROM contacts ct WHERE ct.tenant_id = p.tenant_id AND ct.id = p.contact_id) END
      ELSE 'unclassified' END AS cls
    FROM parts p
  )
  SELECT count(*) FILTER (WHERE cls = 'internal'), count(*) FILTER (WHERE cls = 'customer'),
         count(*) FILTER (WHERE cls = 'other'), count(*) FILTER (WHERE cls IS NULL OR cls = 'unclassified')
  INTO n_i, n_c, n_o, n_u FROM classed;
  v_kind := conversation_kind_from_counts(n_i, n_c, n_o, n_u);
  UPDATE wa_groups SET conversation_kind = v_kind, has_unclassified_participants = (n_u > 0)
  WHERE tenant_id = p_tenant AND id = p_group AND (conversation_kind <> v_kind OR has_unclassified_participants <> (n_u > 0));
  RETURN v_kind;
END $$;

CREATE OR REPLACE FUNCTION recompute_groups_for_contact(p_tenant UUID, p_contact UUID) RETURNS INT
LANGUAGE plpgsql AS $$
DECLARE g UUID; n INT := 0;
BEGIN
  FOR g IN SELECT DISTINCT m.group_id FROM wa_group_messages m
           JOIN channel_participants cp ON cp.tenant_id = m.tenant_id AND cp.id = m.sender_channel_participant_id
           WHERE m.tenant_id = p_tenant AND cp.contact_id = p_contact LOOP
    PERFORM recompute_group_kind(p_tenant, g); n := n + 1;
  END LOOP;
  RETURN n;
END $$;

DROP FUNCTION group_kind_writer(UUID);
DROP FUNCTION promote_group_capture(UUID, UUID);
DROP VIEW group_message_log;
ALTER TABLE wa_groups DROP COLUMN history_cleared_at;

DROP INDEX group_message_topic_links_message_id_idx;
DROP INDEX group_message_topic_links_capture_idx;
ALTER TABLE group_message_topic_links DROP CONSTRAINT group_message_topic_links_ref_uq;
ALTER TABLE group_message_topic_links DROP COLUMN message_ref;
ALTER TABLE group_message_topic_links DROP CONSTRAINT group_message_topic_links_one_ref;
ALTER TABLE group_message_topic_links DROP COLUMN message_id;
ALTER TABLE group_message_topic_links ALTER COLUMN group_message_id SET NOT NULL;
ALTER TABLE group_message_topic_links ADD CONSTRAINT group_message_topic_links_pkey PRIMARY KEY (tenant_id, group_message_id, topic_thread_id);

DROP INDEX wa_group_message_suggestions_message_id_idx;
ALTER TABLE wa_group_message_suggestions DROP CONSTRAINT wa_group_message_suggestions_ref_uq;
ALTER TABLE wa_group_message_suggestions DROP COLUMN message_ref;
ALTER TABLE wa_group_message_suggestions DROP CONSTRAINT wa_group_message_suggestions_one_ref;
ALTER TABLE wa_group_message_suggestions DROP COLUMN message_id;
ALTER TABLE wa_group_message_suggestions ALTER COLUMN group_message_id SET NOT NULL;
ALTER TABLE wa_group_message_suggestions ADD CONSTRAINT wa_group_message_suggestions_message_uq UNIQUE (tenant_id, group_message_id);

DROP INDEX wa_group_messages_message_uq;
ALTER TABLE wa_group_messages DROP CONSTRAINT wa_group_messages_message_fk;
ALTER TABLE wa_group_messages DROP COLUMN message_id;
