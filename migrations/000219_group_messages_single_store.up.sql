-- ADR-0061 G3b: one stored row per group message. Until now (G2) a message of an ENABLED group in attendance was written twice: into
-- wa_group_messages (the group store) and into `messages` of the group's conversation. From here on:
--   * a message that goes into a group conversation is written ONLY into `messages` (the intake stops writing the group store for it);
--   * wa_group_messages keeps one distinct job: the CAPTURE of what has no conversation (a pending group, history from before the
--     attendance, a phone message while no attendance is open). It is never written for a message that is in a conversation.
--   * when a conversation is opened, the recent capture is copied into it (the G2 backfill) and each copied capture row is PROMOTED:
--     wa_group_messages.message_id points at its copy, the copy becomes the message's identity, and everything that hung off the capture
--     row is moved onto the copy. The capture row itself is kept (never deleted here): it still holds the file of the group media pipeline
--     and is the source the rollback rebuilds from.
--
-- What hangs off a group message (FKs to wa_group_messages(tenant_id, id), checked against the live schema):
--   intelligence_jobs, routing_decisions, ambiguity_cases   already have message_id (to messages): a group message in `messages` uses it.
--   group_message_topic_links, wa_group_message_suggestions  gain message_id (to messages); exactly one of the two references is set.
--   wa_group_message_media, wa_group_message_analysis        stay on the capture: they exist only for capture rows (the inbox pipeline owns
--                                                            the file of a message written into `messages`, G2/G3). A promoted row keeps them.
--   wa_group_messages.reply_to_group_message_id              capture-internal; a message in `messages` resolves its reply inside the conversation.
--
-- Readers see one row per message through the view group_message_log (capture rows that were not promoted + group conversation messages that
-- a group would have seen: not private notes, not unsent sends). It is security_invoker: the RLS of each table applies to the caller.
--
-- Data: every capture row that already has its copy (the G3 twin rule: tenant + the group's connection + provider id, the copy in a conversation
-- of THE SAME group; a phone echo of our own send also by the bare WAHA id) is promoted, and its dependents are moved. Counts are checked
-- below: nothing is deleted, every dependent row still exists and points at a visible message. A capture row without a copy is untouched.
--
-- Rollback (down): rebuilds a capture row for every message that exists only in `messages`, moves every dependent back to the capture and
-- restores the previous schema. It refuses (instead of losing a row) when a dependent cannot be moved back.

-- ------------------------------------------------------------------------------------------------------------------------ 1. promotion link
ALTER TABLE wa_group_messages ADD COLUMN message_id UUID;
ALTER TABLE wa_group_messages ADD CONSTRAINT wa_group_messages_message_fk
  FOREIGN KEY (tenant_id, message_id) REFERENCES messages (tenant_id, id) ON DELETE SET NULL (message_id);
CREATE UNIQUE INDEX wa_group_messages_message_uq ON wa_group_messages (tenant_id, message_id) WHERE message_id IS NOT NULL;

-- ------------------------------------------------------------------------------------------------------------------------ 2. dependents
-- message_ref is the reference whichever table holds the message: one uniqueness rule for both.
ALTER TABLE wa_group_message_suggestions ALTER COLUMN group_message_id DROP NOT NULL;
ALTER TABLE wa_group_message_suggestions ADD COLUMN message_id UUID;
ALTER TABLE wa_group_message_suggestions ADD CONSTRAINT wa_group_message_suggestions_message_id_fk
  FOREIGN KEY (tenant_id, message_id) REFERENCES messages (tenant_id, id) ON DELETE CASCADE;
ALTER TABLE wa_group_message_suggestions ADD CONSTRAINT wa_group_message_suggestions_one_ref CHECK (num_nonnulls(group_message_id, message_id) = 1);
ALTER TABLE wa_group_message_suggestions ADD COLUMN message_ref UUID GENERATED ALWAYS AS (COALESCE(group_message_id, message_id)) STORED;
ALTER TABLE wa_group_message_suggestions DROP CONSTRAINT wa_group_message_suggestions_message_uq;
ALTER TABLE wa_group_message_suggestions ADD CONSTRAINT wa_group_message_suggestions_ref_uq UNIQUE (tenant_id, message_ref);
CREATE INDEX wa_group_message_suggestions_message_id_idx ON wa_group_message_suggestions (tenant_id, message_id) WHERE message_id IS NOT NULL;

ALTER TABLE group_message_topic_links DROP CONSTRAINT group_message_topic_links_pkey;
ALTER TABLE group_message_topic_links ALTER COLUMN group_message_id DROP NOT NULL;
ALTER TABLE group_message_topic_links ADD COLUMN message_id UUID;
ALTER TABLE group_message_topic_links ADD CONSTRAINT group_message_topic_links_message_id_fk
  FOREIGN KEY (tenant_id, message_id) REFERENCES messages (tenant_id, id) ON DELETE CASCADE;
ALTER TABLE group_message_topic_links ADD CONSTRAINT group_message_topic_links_one_ref CHECK (num_nonnulls(group_message_id, message_id) = 1);
ALTER TABLE group_message_topic_links ADD COLUMN message_ref UUID GENERATED ALWAYS AS (COALESCE(group_message_id, message_id)) STORED;
ALTER TABLE group_message_topic_links ADD CONSTRAINT group_message_topic_links_ref_uq UNIQUE (tenant_id, message_ref, topic_thread_id);
CREATE INDEX group_message_topic_links_capture_idx ON group_message_topic_links (tenant_id, group_message_id) WHERE group_message_id IS NOT NULL;
CREATE INDEX group_message_topic_links_message_id_idx ON group_message_topic_links (tenant_id, message_id) WHERE message_id IS NOT NULL;

-- ------------------------------------------------------------------------------------------------------------------------ 3. one view
-- The archive mark: "Apagar histórico" empties the group's archive (Groups tab, external API, group AI) up to that moment. The capture rows are
-- deleted as before; the attendance's messages are NOT (they are the conversation's history and follow its retention): the log simply stops
-- showing them as the group's. archive_purge_requested_at is not this mark: it is a request to the archive job, cleared once the files are gone.
ALTER TABLE wa_groups ADD COLUMN history_cleared_at TIMESTAMPTZ;

-- external_id is the id the external API (and any client that kept one) knows the message by: a promoted capture row keeps lending its id to
-- its copy, so an id handed out before the promotion still names the same message after it.
CREATE VIEW group_message_log WITH (security_invoker = true) AS
SELECT gm.id, gm.tenant_id, gm.group_id, NULL::uuid AS conversation_id, 'capture'::text AS source,
       gm.provider_message_id, gm.author_jid, gm.author_name, gm.from_me, gm.message_type, gm.body, gm.sent_at, gm.created_at,
       gm.sender_channel_participant_id, gm.reply_to_group_message_id AS reply_to_id, gm.reply_to_external_message_id, gm.media_ref, gm.mime_type,
       gm.id AS external_id
  FROM wa_group_messages gm
 WHERE gm.message_id IS NULL
UNION ALL
-- a promoted capture row lends its original author name and type (a location stays a location) and its id; sent_at is the copy's created_at,
-- which the backfill sets to the capture's sent_at
SELECT m.id, m.tenant_id, c.wa_group_id, m.conversation_id, 'conversation'::text,
       m.provider_message_id, COALESCE(p.author_jid, cp.external_participant_id, ''), COALESCE(p.author_name, cp.display_name, ''),
       m.direction = 'outbound', COALESCE(p.message_type, m.message_type), m.body, m.created_at, m.created_at,
       m.sender_channel_participant_id, m.reply_to_message_id, m.reply_to_external_message_id, m.media_ref, m.mime_type,
       COALESCE(p.id, m.id)
  FROM messages m
  JOIN conversations c ON c.tenant_id = m.tenant_id AND c.id = m.conversation_id AND c.wa_group_id IS NOT NULL
  JOIN wa_groups wg ON wg.tenant_id = c.tenant_id AND wg.id = c.wa_group_id
  LEFT JOIN channel_participants cp ON cp.tenant_id = m.tenant_id AND cp.id = m.sender_channel_participant_id
  LEFT JOIN wa_group_messages p ON p.tenant_id = m.tenant_id AND p.message_id = m.id
 WHERE m.in_group_conversation AND NOT m.private AND (m.direction = 'inbound' OR m.status IN ('sent', 'delivered', 'read'))
   AND (wg.history_cleared_at IS NULL OR m.created_at > wg.history_cleared_at);

GRANT SELECT ON group_message_log TO omnira_app;

-- ------------------------------------------------------------------------------------------------------------------------ 4. promotion
-- Links the capture rows of one group to their copies in the group's conversations and moves what hung off them. Runs in the caller's
-- session (RLS applies): the intake (system) and the attendance endpoint (a person with group.read) call it right after the backfill.
-- intelligence_jobs only admits system writers: a person's call leaves those rows on the capture, and the job store resolves a promoted
-- capture id to its copy when it claims the job.
CREATE FUNCTION promote_group_capture(p_tenant UUID, p_group UUID) RETURNS INT
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n INT; n2 INT;
BEGIN
  -- the G3 twin rule: same tenant, the group's connection, the same provider id, a copy in a conversation of THIS group
  UPDATE wa_group_messages gm SET message_id = m.id
    FROM wa_groups wg, messages m, conversations c
   WHERE gm.tenant_id = p_tenant AND gm.group_id = p_group AND gm.message_id IS NULL
     AND wg.tenant_id = gm.tenant_id AND wg.id = gm.group_id
     AND m.tenant_id = gm.tenant_id AND m.channel_connection_id = wg.channel_connection_id AND m.provider_message_id = gm.provider_message_id
     AND m.in_group_conversation
     AND c.tenant_id = m.tenant_id AND c.id = m.conversation_id AND c.wa_group_id = gm.group_id
     AND NOT EXISTS (SELECT 1 FROM wa_group_messages o WHERE o.tenant_id = m.tenant_id AND o.message_id = m.id);
  GET DIAGNOSTICS n = ROW_COUNT;
  -- WAHA's echo of our own send carries the serialized id; the send stored the bare id (reserved) or a serialized one with another suffix
  UPDATE wa_group_messages gm SET message_id = x.mid
    FROM (SELECT DISTINCT ON (m.id) g.id AS cid, m.id AS mid
            FROM wa_group_messages g
            JOIN conversations c ON c.tenant_id = g.tenant_id AND c.wa_group_id = g.group_id
            JOIN messages m ON m.tenant_id = c.tenant_id AND m.conversation_id = c.id AND m.direction = 'outbound'
           WHERE g.tenant_id = p_tenant AND g.group_id = p_group AND g.message_id IS NULL AND g.from_me
             AND split_part(g.provider_message_id, '_', 3) <> ''
             AND (m.reserved_provider_message_id = split_part(g.provider_message_id, '_', 3)
                  OR split_part(m.provider_message_id, '_', 3) = split_part(g.provider_message_id, '_', 3))
             AND NOT EXISTS (SELECT 1 FROM wa_group_messages o WHERE o.tenant_id = m.tenant_id AND o.message_id = m.id)
           ORDER BY m.id, g.sent_at, g.id) x
   WHERE gm.tenant_id = p_tenant AND gm.id = x.cid AND gm.message_id IS NULL;
  GET DIAGNOSTICS n2 = ROW_COUNT;

  -- move the dependents of every promoted row of the group (a row already on the copy wins: nothing is duplicated)
  UPDATE wa_group_message_suggestions s SET message_id = gm.message_id, group_message_id = NULL
    FROM wa_group_messages gm
   WHERE gm.tenant_id = p_tenant AND gm.group_id = p_group AND gm.message_id IS NOT NULL
     AND s.tenant_id = gm.tenant_id AND s.group_message_id = gm.id
     AND NOT EXISTS (SELECT 1 FROM wa_group_message_suggestions x WHERE x.tenant_id = gm.tenant_id AND x.message_id = gm.message_id);
  UPDATE group_message_topic_links l SET message_id = gm.message_id, group_message_id = NULL
    FROM wa_group_messages gm
   WHERE gm.tenant_id = p_tenant AND gm.group_id = p_group AND gm.message_id IS NOT NULL
     AND l.tenant_id = gm.tenant_id AND l.group_message_id = gm.id
     AND NOT EXISTS (SELECT 1 FROM group_message_topic_links x WHERE x.tenant_id = gm.tenant_id AND x.message_id = gm.message_id
                                                              AND x.topic_thread_id = l.topic_thread_id);
  UPDATE routing_decisions d SET message_id = gm.message_id, group_message_id = NULL
    FROM wa_group_messages gm
   WHERE gm.tenant_id = p_tenant AND gm.group_id = p_group AND gm.message_id IS NOT NULL
     AND d.tenant_id = gm.tenant_id AND d.group_message_id = gm.id
     AND NOT EXISTS (SELECT 1 FROM routing_decisions x WHERE x.tenant_id = gm.tenant_id AND x.message_id = gm.message_id);
  UPDATE ambiguity_cases a SET message_id = gm.message_id, group_message_id = NULL
    FROM wa_group_messages gm
   WHERE gm.tenant_id = p_tenant AND gm.group_id = p_group AND gm.message_id IS NOT NULL
     AND a.tenant_id = gm.tenant_id AND a.group_message_id = gm.id
     AND NOT EXISTS (SELECT 1 FROM ambiguity_cases x WHERE x.tenant_id = gm.tenant_id AND x.message_id = gm.message_id);
  UPDATE intelligence_jobs j SET message_id = gm.message_id, group_message_id = NULL, updated_at = now()
    FROM wa_group_messages gm
   WHERE gm.tenant_id = p_tenant AND gm.group_id = p_group AND gm.message_id IS NOT NULL
     AND j.tenant_id = gm.tenant_id AND j.group_message_id = gm.id
     AND NOT EXISTS (SELECT 1 FROM intelligence_jobs x WHERE x.tenant_id = gm.tenant_id AND x.message_id = gm.message_id
                                                      AND x.pipeline_version = j.pipeline_version);
  RETURN n + n2;
END $$;

-- ------------------------------------------------------------------------------------------------------------------------ 5. group kind
-- The kind of a group is computed from EVERY sender: the capture and the messages of its attendances (after the archive mark, like the log).
-- SECURITY DEFINER so the answer does not depend on whether the caller may read group conversations (a contact reclassification by a member
-- without group.read must not recompute from half the participants). No participant or group id leaves. The row is updated only for who may
-- change it (the wa_groups UPDATE policy: an active member of the tenant, or a system session) or a login that already bypasses RLS
-- (superuser/BYPASSRLS: an operator or seed script; omnira_app is neither); the kind is returned only to a system session, that login or a
-- member with group.read acting as themself, never inside a Hub delegation. Anyone else gets NULL.
CREATE FUNCTION group_kind_writer(p_tenant UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT public.is_system_admin() OR public.has_active_membership(p_tenant, public.current_user_id())
      OR EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolname = session_user AND (r.rolsuper OR r.rolbypassrls));
$$;

CREATE OR REPLACE FUNCTION recompute_group_kind(p_tenant UUID, p_group UUID) RETURNS TEXT
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE n_i INT; n_c INT; n_o INT; n_u INT; v_kind TEXT;
BEGIN
  IF NOT public.group_kind_writer(p_tenant) THEN
    RETURN NULL;
  END IF;
  WITH senders AS (
    SELECT gm.sender_channel_participant_id AS id FROM public.wa_group_messages gm
     WHERE gm.tenant_id = p_tenant AND gm.group_id = p_group AND gm.sender_channel_participant_id IS NOT NULL
    UNION
    SELECT m.sender_channel_participant_id FROM public.conversations c
      JOIN public.wa_groups wg ON wg.tenant_id = c.tenant_id AND wg.id = c.wa_group_id
      JOIN public.messages m ON m.tenant_id = c.tenant_id AND m.conversation_id = c.id
     WHERE c.tenant_id = p_tenant AND c.wa_group_id = p_group AND m.in_group_conversation AND m.sender_channel_participant_id IS NOT NULL
       AND (wg.history_cleared_at IS NULL OR m.created_at > wg.history_cleared_at)
  ), parts AS (
    SELECT DISTINCT cp.id, cp.tenant_id, cp.contact_id, cp.provider, cp.channel_connection_id, cp.external_participant_id
    FROM senders s
    JOIN public.channel_participants cp ON cp.tenant_id = p_tenant AND cp.id = s.id
  ), classed AS (
    SELECT CASE
      WHEN EXISTS (
        SELECT 1 FROM public.user_channel_identities i
        JOIN public.memberships mb ON mb.tenant_id = i.tenant_id AND mb.user_id = i.user_id AND mb.status = 'active'
        WHERE i.tenant_id = p.tenant_id AND i.status = 'verified'
          AND ((i.identity_type = 'provider_participant' AND i.scope = lower(p.provider) || ':' || p.channel_connection_id::text
                AND i.normalized_value = lower(p.external_participant_id))
            OR (i.identity_type = 'phone' AND p.external_participant_id ~ '^[0-9]{8,15}@c\.us$'
                AND i.normalized_value = '+' || split_part(p.external_participant_id, '@', 1)))
          AND NOT EXISTS (SELECT 1 FROM public.identity_resolution_conflicts x WHERE x.tenant_id = i.tenant_id AND x.identity_id = i.id AND x.status = 'open')
      ) THEN 'internal'
      WHEN p.contact_id IS NOT NULL THEN
        CASE WHEN EXISTS (SELECT 1 FROM public.identity_resolution_conflicts x WHERE x.tenant_id = p.tenant_id AND x.contact_id = p.contact_id AND x.status = 'open') THEN 'unclassified'
        ELSE (SELECT CASE ct.kind WHEN 'customer' THEN 'customer' WHEN 'unclassified' THEN 'unclassified' ELSE 'other' END
              FROM public.contacts ct WHERE ct.tenant_id = p.tenant_id AND ct.id = p.contact_id) END
      ELSE 'unclassified' END AS cls
    FROM parts p
  )
  SELECT count(*) FILTER (WHERE cls = 'internal'), count(*) FILTER (WHERE cls = 'customer'),
         count(*) FILTER (WHERE cls = 'other'), count(*) FILTER (WHERE cls IS NULL OR cls = 'unclassified')
  INTO n_i, n_c, n_o, n_u FROM classed;
  v_kind := public.conversation_kind_from_counts(n_i, n_c, n_o, n_u);
  UPDATE public.wa_groups SET conversation_kind = v_kind, has_unclassified_participants = (n_u > 0)
  WHERE tenant_id = p_tenant AND id = p_group AND (conversation_kind <> v_kind OR has_unclassified_participants <> (n_u > 0));
  -- the update happens for any legitimate writer (a member without group.read editing a contact); the kind is told only to a system session,
  -- a login that bypasses RLS, or a member with group.read acting as themself. Never inside a delegated (Hub) context: its queue scope is
  -- not something a tenant-level kind can honour.
  IF public.ctx_acting_present() OR public.acting_hub() IS NOT NULL THEN
    RETURN NULL;
  END IF;
  IF public.is_system_admin()
     OR COALESCE(public.actor_has_permission(p_tenant, public.current_user_id(), 'group.read'), false)
     OR EXISTS (SELECT 1 FROM pg_catalog.pg_roles r WHERE r.rolname = session_user AND (r.rolsuper OR r.rolbypassrls)) THEN
    RETURN v_kind;
  END IF;
  RETURN NULL;
END $$;

CREATE OR REPLACE FUNCTION recompute_groups_for_contact(p_tenant UUID, p_contact UUID) RETURNS INT
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE g UUID; n INT := 0;
BEGIN
  IF NOT public.group_kind_writer(p_tenant) THEN
    RETURN 0;
  END IF;
  FOR g IN
    SELECT gm.group_id FROM public.wa_group_messages gm
      JOIN public.channel_participants cp ON cp.tenant_id = gm.tenant_id AND cp.id = gm.sender_channel_participant_id
     WHERE gm.tenant_id = p_tenant AND cp.contact_id = p_contact
    UNION
    SELECT c.wa_group_id FROM public.channel_participants cp
      JOIN public.messages m ON m.tenant_id = cp.tenant_id AND m.sender_channel_participant_id = cp.id AND m.in_group_conversation
      JOIN public.conversations c ON c.tenant_id = m.tenant_id AND c.id = m.conversation_id AND c.wa_group_id IS NOT NULL
     WHERE cp.tenant_id = p_tenant AND cp.contact_id = p_contact
  LOOP
    PERFORM public.recompute_group_kind(p_tenant, g); n := n + 1;
  END LOOP;
  RETURN n;
END $$;

-- ------------------------------------------------------------------------------------------------------------------------ 6. group AI event
-- The group AI (intelligence, kind 'group') used to be fed by the INSERT into wa_group_messages. A message that now lives only in `messages`
-- feeds it from here, with the same payload (kind 'group', container = the group): an inbound message, a phone message (stored as sent), or
-- our own send once it reaches the group (the old feed saw it as WAHA's echo). A backfill copy does not: its capture row already did.
CREATE FUNCTION group_conversation_message_event() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
  evt UUID := uuid_generate_v4();
  grp UUID;
BEGIN
  SELECT c.wa_group_id INTO grp FROM public.conversations c WHERE c.tenant_id = NEW.tenant_id AND c.id = NEW.conversation_id;
  IF grp IS NULL THEN
    RETURN NEW;
  END IF;
  IF NEW.provider_message_id <> '' AND EXISTS (SELECT 1 FROM public.wa_group_messages g
       WHERE g.tenant_id = NEW.tenant_id AND g.group_id = grp AND g.provider_message_id = NEW.provider_message_id) THEN
    RETURN NEW;
  END IF;
  INSERT INTO public.outbox_events (id, tenant_id, event_type, aggregate_type, aggregate_id, correlation_id, payload)
  VALUES (evt, NEW.tenant_id, 'job.inbox.message_persisted.v1', 'message', NEW.id::text, evt::text,
          jsonb_build_object('event_id', evt, 'tenant_id', NEW.tenant_id, 'message_id', NEW.id, 'kind', 'group',
                             'container_id', grp, 'occurred_at', now()));
  RETURN NEW;
END $$;
CREATE TRIGGER messages_group_persisted_event AFTER INSERT ON messages
  FOR EACH ROW WHEN (NEW.in_group_conversation AND NOT NEW.private AND (NEW.direction = 'inbound' OR NEW.status = 'sent'))
  EXECUTE FUNCTION group_conversation_message_event();
CREATE TRIGGER messages_group_sent_event AFTER UPDATE OF status ON messages
  FOR EACH ROW WHEN (NEW.in_group_conversation AND NOT NEW.private AND NEW.direction = 'outbound' AND NEW.status = 'sent'
                     AND OLD.status NOT IN ('sent', 'delivered', 'read'))
  EXECUTE FUNCTION group_conversation_message_event();

-- ------------------------------------------------------------------------------------------------------------------------ 7. existing data
DO $data$
DECLARE
  r RECORD;
  before_s BIGINT; before_l BIGINT; before_d BIGINT; before_a BIGINT; before_j BIGINT; before_g BIGINT; before_m BIGINT;
  promoted BIGINT := 0; left_over BIGINT;
BEGIN
  SELECT count(*) INTO before_s FROM wa_group_message_suggestions;
  SELECT count(*) INTO before_l FROM group_message_topic_links;
  SELECT count(*) INTO before_d FROM routing_decisions;
  SELECT count(*) INTO before_a FROM ambiguity_cases;
  SELECT count(*) INTO before_j FROM intelligence_jobs;
  SELECT count(*) INTO before_g FROM wa_group_messages;
  SELECT count(*) INTO before_m FROM messages;
  FOR r IN SELECT DISTINCT tenant_id, wa_group_id FROM conversations WHERE wa_group_id IS NOT NULL LOOP
    promoted := promoted + promote_group_capture(r.tenant_id, r.wa_group_id);
  END LOOP;
  -- nothing deleted, nothing added
  IF (SELECT count(*) FROM wa_group_message_suggestions) <> before_s OR (SELECT count(*) FROM group_message_topic_links) <> before_l
     OR (SELECT count(*) FROM routing_decisions) <> before_d OR (SELECT count(*) FROM ambiguity_cases) <> before_a
     OR (SELECT count(*) FROM intelligence_jobs) <> before_j OR (SELECT count(*) FROM wa_group_messages) <> before_g
     OR (SELECT count(*) FROM messages) <> before_m THEN
    RAISE EXCEPTION '000219: row counts changed during the promotion';
  END IF;
  -- every dependent of a promoted row moved (a conflict would have left it behind)
  SELECT (SELECT count(*) FROM wa_group_message_suggestions s JOIN wa_group_messages g ON g.tenant_id = s.tenant_id AND g.id = s.group_message_id WHERE g.message_id IS NOT NULL)
       + (SELECT count(*) FROM group_message_topic_links l JOIN wa_group_messages g ON g.tenant_id = l.tenant_id AND g.id = l.group_message_id WHERE g.message_id IS NOT NULL)
       + (SELECT count(*) FROM routing_decisions d JOIN wa_group_messages g ON g.tenant_id = d.tenant_id AND g.id = d.group_message_id WHERE g.message_id IS NOT NULL)
       + (SELECT count(*) FROM ambiguity_cases a JOIN wa_group_messages g ON g.tenant_id = a.tenant_id AND g.id = a.group_message_id WHERE g.message_id IS NOT NULL)
       + (SELECT count(*) FROM intelligence_jobs j JOIN wa_group_messages g ON g.tenant_id = j.tenant_id AND g.id = j.group_message_id WHERE g.message_id IS NOT NULL)
    INTO left_over;
  IF left_over <> 0 THEN
    RAISE EXCEPTION '000219: % dependent rows still reference a promoted capture row', left_over;
  END IF;
  -- one visible row per message: no capture row left visible next to its copy
  IF EXISTS (SELECT 1 FROM wa_group_messages gm JOIN wa_groups wg ON wg.tenant_id = gm.tenant_id AND wg.id = gm.group_id
               JOIN messages m ON m.tenant_id = gm.tenant_id AND m.channel_connection_id = wg.channel_connection_id AND m.provider_message_id = gm.provider_message_id
               JOIN conversations c ON c.tenant_id = m.tenant_id AND c.id = m.conversation_id AND c.wa_group_id = gm.group_id
              WHERE gm.message_id IS NULL) THEN
    RAISE EXCEPTION '000219: a capture row with a copy was not promoted';
  END IF;
  RAISE NOTICE '000219: % capture rows promoted to their conversation copy', promoted;
END $data$;
