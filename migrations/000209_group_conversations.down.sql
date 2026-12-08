-- Rollback of 000209 (GROUPCONV.1). Refuses while business records hang off a group conversation: deleting them silently would lose
-- attendance history. Group conversations without such records are deleted (they hold no messages: wa_group_messages stays the store).
DO $guard$
BEGIN
  IF EXISTS (SELECT 1 FROM tickets t JOIN conversations c ON c.tenant_id = t.tenant_id AND c.id = t.conversation_id WHERE c.wa_group_id IS NOT NULL) THEN
    RAISE EXCEPTION '000209 down: tickets reference group conversations; move or close them with a forward fix first';
  END IF;
  IF EXISTS (SELECT 1 FROM service_sessions s JOIN conversations c ON c.tenant_id = s.tenant_id AND c.id = s.conversation_id WHERE c.wa_group_id IS NOT NULL) THEN
    RAISE EXCEPTION '000209 down: service sessions reference group conversations; use a forward fix instead';
  END IF;
END $guard$;

-- Any other row hanging off a group conversation (assignment/control events, receipts, ... every table with a foreign key to
-- conversations, found from the catalog so a later table is covered too) would be erased by ON DELETE CASCADE: refuse instead.
DO $cascade_guard$
DECLARE
  fk RECORD;
  hit BOOLEAN;
BEGIN
  FOR fk IN
    SELECT con.conrelid::regclass AS tbl, a.attname AS col
      FROM pg_constraint con
      JOIN LATERAL unnest(con.conkey, con.confkey) AS k(local, remote) ON true
      JOIN pg_attribute a  ON a.attrelid = con.conrelid  AND a.attnum = k.local
      JOIN pg_attribute ra ON ra.attrelid = con.confrelid AND ra.attnum = k.remote
     WHERE con.contype = 'f' AND con.confrelid = 'public.conversations'::regclass AND ra.attname = 'id'
       AND con.conrelid <> 'public.conversations'::regclass
  LOOP
    EXECUTE format('SELECT EXISTS (SELECT 1 FROM %s x WHERE x.%I IN (SELECT id FROM conversations WHERE wa_group_id IS NOT NULL))', fk.tbl, fk.col) INTO hit;
    IF hit THEN
      RAISE EXCEPTION '000209 down: % references group conversations (column %); deleting them would erase that history — use a forward fix', fk.tbl, fk.col;
    END IF;
  END LOOP;
END $cascade_guard$;

CREATE OR REPLACE FUNCTION external_conversation_visible(p_tenant UUID, p_conversation UUID)
RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER
SET search_path = pg_catalog, public, pg_temp
AS $$
  SELECT EXISTS (
    SELECT 1 FROM conversations c
     WHERE c.tenant_id = p_tenant AND c.id = p_conversation
       AND c.internal_user_id IS NULL AND c.conversation_kind <> 'internal'
       AND EXISTS (SELECT 1 FROM contacts vc WHERE vc.tenant_id = c.tenant_id AND vc.id = c.contact_id AND vc.kind NOT IN ('internal', 'spam')))
$$;

-- the journal function exactly as 000164 left it (it calls the helpers dropped below)
CREATE OR REPLACE FUNCTION public.domain_events_service_context()
 RETURNS trigger
 LANGUAGE plpgsql
 SECURITY DEFINER
 SET search_path TO 'pg_catalog', 'public', 'pg_temp'
AS $function$
DECLARE
  to_state TEXT := NEW.payload->>'to';
  public_type TEXT;
  origin TEXT;
  links JSONB;
  body JSONB;
  safe JSONB;
BEGIN
  public_type := CASE NEW.event_type
    WHEN 'service_case.opened' THEN 'service_case.created.v1'
    WHEN 'service_case.status_changed' THEN CASE WHEN to_state = 'resolved' THEN 'service_case.resolved.v1' ELSE 'service_case.updated.v1' END
    WHEN 'service_task.status_changed' THEN CASE WHEN to_state = 'done' THEN 'service_task.completed.v1' ELSE 'service_task.status_changed.v1' END
    ELSE NEW.event_type || '.v1' END;
  IF public_type NOT IN ('service_session.opened.v1', 'service_session.classified.v1', 'service_session.status_changed.v1', 'service_session.closed.v1', 'service_session.reopened.v1', 'service_case.created.v1', 'service_case.updated.v1', 'service_case.resolved.v1', 'service_case.assigned.v1', 'service_case.session_linked.v1', 'service_task.created.v1', 'service_task.updated.v1', 'service_task.status_changed.v1', 'service_task.completed.v1', 'service_task.assigned.v1', 'external_record.linked.v1', 'external_record.unlinked.v1', 'external_record.status_changed.v1', 'external_request.created.v1', 'external_request.state_changed.v1') THEN
    RETURN NULL;
  END IF;
  -- nobody who may read it, nothing journaled (emit_domain_event also requires a live installation and a visible conversation)
  IF NOT EXISTS (SELECT 1 FROM external_app_installations i WHERE i.tenant_id = NEW.tenant_id AND i.status <> 'revoked' AND 'service.read' = ANY (i.scopes)) THEN
    RETURN NULL;
  END IF;
  origin := CASE NEW.actor_type
    WHEN 'user' THEN CASE WHEN NEW.source_system = 'hub' THEN 'hub' ELSE 'workspace' END
    WHEN 'flow' THEN 'automation'
    WHEN 'ai' THEN 'automation'
    WHEN 'integration' THEN 'crm'
    ELSE 'system' END;
  links := jsonb_strip_nulls(jsonb_build_object('session_id', NEW.session_id, 'case_id', NEW.case_id, 'contact_id', NEW.contact_id, 'customer_id', NEW.customer_id));
  -- the module's payload is ids, enums and counts, but the database does not take that on trust (Codex 2026-10-17, HIGH): only booleans, numbers, uuids and short
  -- lower-case tokens survive; any other string (a sentence, a name, a number with spaces), an object or an array is dropped
  safe := COALESCE((SELECT jsonb_object_agg(k, v) FROM jsonb_each(NEW.payload) AS e(k, v)
                     WHERE k ~ '^[a-z][a-z0-9_]{0,39}$'
                       AND (jsonb_typeof(v) IN ('boolean', 'number')
                            OR (jsonb_typeof(v) = 'string' AND (v #>> '{}') ~ '^([a-z0-9][a-z0-9_.:-]{0,63}|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$'))), '{}'::jsonb);
  body := jsonb_build_object('links', links, 'actor_type', NEW.actor_type, 'data', safe);
  IF octet_length(body::text) > 2000 THEN   -- the column caps the payload at 2048 bytes: the links and the actor always fit, the module's own payload goes when it does not
    body := jsonb_build_object('links', links, 'actor_type', NEW.actor_type);
  END IF;
  -- the aggregate is what the public name says it is (never a free column of the source row); and a courtesy to external applications never breaks the write of
  -- the module's own journal: a failure here is a warning, not an aborted attendance
  BEGIN
    PERFORM emit_domain_event(NEW.tenant_id, public_type, split_part(public_type, '.', 1), NEW.entity_id, NEW.conversation_id, NULL, origin, NULL, body);
  EXCEPTION WHEN OTHERS THEN
    RAISE WARNING 'service fact % not journaled for external applications (sqlstate %)', public_type, SQLSTATE;
  END;
  RETURN NULL;
END $function$;

DROP TRIGGER IF EXISTS messages_no_group_outbound_trg ON messages;
DROP FUNCTION IF EXISTS messages_no_group_outbound();
DROP TRIGGER IF EXISTS hub_inbox_items_no_group_trg ON hub_inbox_items;
DROP FUNCTION IF EXISTS hub_inbox_items_no_group();
DROP TRIGGER IF EXISTS context_events_kind_guard_trg ON context_events;
DROP TRIGGER IF EXISTS external_record_requests_kind_guard_trg ON external_record_requests;
DROP TRIGGER IF EXISTS service_tasks_kind_guard_trg ON service_tasks;
DROP FUNCTION IF EXISTS service_session_case_kind_guard();
DROP TRIGGER IF EXISTS service_cases_kind_guard_trg ON service_cases;
DROP TRIGGER IF EXISTS service_case_sessions_kind_guard_trg ON service_case_sessions;
DROP FUNCTION IF EXISTS service_case_kind_guard();

DROP POLICY IF EXISTS service_session_episodes_group_guard ON service_session_episodes;
DROP POLICY IF EXISTS service_command_receipts_group_guard ON service_command_receipts;
DROP POLICY IF EXISTS service_external_links_group_guard ON service_external_links;
DROP POLICY IF EXISTS external_record_requests_group_guard ON external_record_requests;
DROP POLICY IF EXISTS context_events_group_guard ON context_events;
DROP POLICY IF EXISTS service_tasks_group_guard ON service_tasks;
DROP POLICY IF EXISTS service_cases_group_guard ON service_cases;
DROP POLICY IF EXISTS service_case_sessions_group_guard ON service_case_sessions;
DROP POLICY IF EXISTS service_sessions_group_guard ON service_sessions;
DROP POLICY IF EXISTS conversations_group_guard ON conversations;

DROP FUNCTION IF EXISTS service_task_is_group(UUID, UUID);
DROP FUNCTION IF EXISTS service_case_is_group(UUID, UUID);
DROP FUNCTION IF EXISTS service_case_links_group(UUID, UUID);
DROP FUNCTION IF EXISTS service_session_is_group(UUID, UUID);
DROP FUNCTION IF EXISTS conversation_is_group(UUID, UUID);
DROP FUNCTION IF EXISTS group_conversation_readable(UUID);

DROP TRIGGER IF EXISTS conversations_wa_group_immutable_trg ON conversations;
DROP FUNCTION IF EXISTS conversations_wa_group_immutable();

-- the group conversations themselves (no ticket/session references them: checked above)
DELETE FROM conversations WHERE wa_group_id IS NOT NULL;

DROP INDEX IF EXISTS conversations_group_idx;
DROP INDEX IF EXISTS conversations_open_group_uq;
ALTER TABLE conversations DROP CONSTRAINT IF EXISTS conversations_group_no_automation_chk;
ALTER TABLE conversations DROP CONSTRAINT IF EXISTS conversations_party_chk;
ALTER TABLE conversations ADD CONSTRAINT conversations_party_chk CHECK ((contact_id IS NOT NULL) <> (internal_user_id IS NOT NULL));
ALTER TABLE conversations DROP CONSTRAINT IF EXISTS conversations_group_kind_chk;
ALTER TABLE conversations DROP CONSTRAINT IF EXISTS conversations_conversation_kind_check;
ALTER TABLE conversations ADD CONSTRAINT conversations_conversation_kind_check
  CHECK (conversation_kind IN ('internal', 'customer_service', 'external_other', 'unclassified'));
ALTER TABLE conversations DROP CONSTRAINT IF EXISTS conversations_wa_group_fk;
ALTER TABLE conversations DROP COLUMN IF EXISTS wa_group_id;
