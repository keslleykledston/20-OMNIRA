-- Hub grants: from "can_reply only" to the keys the Workspace reads (decisão do dono 2026-12-08, W5/W6 passo 2).
--
-- Until now the Access panel (modes ler/responder) wrote only effective_access_grants.can_reply and never permissions. Such a grant is served by the
-- Hub's own text inbox (has_active_hub_access / hub_reach: grant + contract + queue scope, no key), but NOT by the Workspace, which needs
-- conversation.read (lock_served_tenant, Delegable routes, /me/operations). This migration gives every LIVE grant without keys exactly the keys
-- that reproduce what the legacy inbox already let that person do, and nothing more:
--
--   legacy "ler"       (can_reply = false): list + open + read the text            -> conversation.read
--   legacy "responder" (can_reply = true):  + claim, reply (text and outbound files),
--                                            hand over to a hub colleague / release  -> + conversation.claim, conversation.reply, conversation.transfer
--
-- What the legacy inbox did NOT reach is never granted here: inbound files (media.read: the Hub view shows "Anexo (não exibido no Hub)"), the
-- contact card (contact.read: the Hub view shows only the name projected in hub_inbox_items), WhatsApp groups (group.read), finalizing
-- (conversation.finalize), tickets, notes, AI. The keys the panel's mode would give today (preset leitura / atendimento) but the person did not
-- have are recorded in serving_review_withheld and the grant is marked serving_review_pending, so a hub admin decides (Acessos). Every key also
-- stays inside the contract's ceiling (delegable_permissions, grant AND contract): a key the ceiling does not hold is withheld and marked too
-- (raising a ceiling is a platform decision, hubctl serving ceiling). No membership, no administrative permission, no legacy_all is created.
--
-- A live grant that already has keys but not conversation.read (set by hubctl) keeps its keys; it is only marked, with what is missing.
--
-- Also here: tenant_internal_contact_ids(). The Workspace hid the conversations of contacts declared internal by reading contacts.kind under the
-- caller's RLS; a delegate without a contact-domain key (exactly what the backfill creates: conversation.read alone) does not see contacts, so the
-- filter let those conversations through (the Hub inbox never projected them). The ids come from a SECURITY DEFINER function, answered only to
-- whoever works in that company (acting in it, member of it, or the system).
--
-- Rollback: the down gives back '{}' to every grant whose keys are still exactly what this migration wrote, and drops the columns and functions.

ALTER TABLE effective_access_grants
  ADD COLUMN serving_review_pending   BOOLEAN NOT NULL DEFAULT false,
  ADD COLUMN serving_review_withheld  TEXT[]  NOT NULL DEFAULT '{}',
  ADD COLUMN serving_review_marked_at TIMESTAMPTZ,
  ADD COLUMN serving_backfilled_keys  TEXT[];
COMMENT ON COLUMN effective_access_grants.serving_review_pending IS
  'Set by migration 000229 when a legacy grant got only the keys the Hub inbox already gave; a hub admin reviews it (Acessos). Cleared by any explicit write of the keys (panel mode, hubctl serving grant).';
COMMENT ON COLUMN effective_access_grants.serving_review_withheld IS
  'Keys the panel mode would give (preset leitura/atendimento) or the legacy needed, NOT granted: new resources (files, contact card) or outside the contract ceiling.';
COMMENT ON COLUMN effective_access_grants.serving_backfilled_keys IS 'The keys migration 000229 wrote, while nobody chose keys since (rollback: the down gives ''{}'' back only to these). NULL = not backfilled, or a person wrote the keys afterwards (panel mode, hubctl serving grant, review keep): an explicit decision the down keeps.';

-- The legacy capability of a grant, as keys (one definition; the Go mirror is provisioning.LegacyServingKeys).
CREATE FUNCTION hub_legacy_serving_keys(p_can_reply BOOLEAN) RETURNS TEXT[]
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN p_can_reply
              THEN ARRAY['conversation.claim', 'conversation.read', 'conversation.reply', 'conversation.transfer']
              ELSE ARRAY['conversation.read'] END
$$;

-- The panel modes today (provisioning.ServingPresets leitura / atendimento): what is withheld is measured against them.
CREATE FUNCTION hub_panel_mode_keys(p_can_reply BOOLEAN) RETURNS TEXT[]
LANGUAGE sql IMMUTABLE AS $$
  SELECT CASE WHEN p_can_reply
              THEN ARRAY['contact.read', 'conversation.claim', 'conversation.read', 'conversation.reply', 'conversation.transfer', 'media.read']
              ELSE ARRAY['contact.read', 'conversation.read', 'media.read'] END
$$;

-- The backfill, as a function so the integration tests prove the very statement the migration ran. Idempotent: a grant it already wrote or
-- marked (serving_review_marked_at set, never cleared) is left alone, even after a person answered its review.
-- Not callable by the application role.
CREATE FUNCTION hub_backfill_legacy_serving() RETURNS TABLE (backfilled INT, marked INT)
LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp AS $$
DECLARE
  r RECORD;
  k TEXT[];
  wanted TEXT[];
  n_back INT := 0;
  n_mark INT := 0;
BEGIN
  FOR r IN
    SELECT g.id, g.can_reply, g.permissions, g.serving_review_pending AS pending, g.serving_backfilled_keys AS backfilled, c.delegable_permissions AS ceiling
    FROM effective_access_grants g JOIN hub_tenant_service_contracts c ON c.id = g.service_contract_id
    WHERE g.status = 'active' AND (g.valid_until IS NULL OR g.valid_until > now())
      AND NOT ('conversation.read' = ANY (g.permissions))
      AND g.serving_review_marked_at IS NULL
    ORDER BY g.id
    FOR UPDATE OF g
  LOOP
    wanted := hub_legacy_serving_keys(r.can_reply);
    IF cardinality(r.permissions) = 0 THEN
      -- legacy keys, inside the ceiling, delegable at all
      SELECT COALESCE(array_agg(x ORDER BY x), '{}') INTO k FROM unnest(wanted) x
       WHERE x = ANY (r.ceiling) AND EXISTS (SELECT 1 FROM permission_domains d WHERE d.permission_key = x);
      -- the invariants of SetServing: claim needs read, reply needs claim, handing over needs holding (claim)
      IF NOT ('conversation.read' = ANY (k)) THEN k := '{}'; END IF;
      IF NOT ('conversation.claim' = ANY (k)) THEN k := array_remove(array_remove(k, 'conversation.reply'), 'conversation.transfer'); END IF;
      UPDATE effective_access_grants SET
        permissions = k,
        serving_backfilled_keys = k,
        serving_review_pending = true,
        serving_review_withheld = (SELECT COALESCE(array_agg(DISTINCT x ORDER BY x), '{}') FROM unnest(wanted || hub_panel_mode_keys(r.can_reply)) x WHERE NOT (x = ANY (k))),
        serving_review_marked_at = now(),
        grant_version = grant_version + 1, updated_at = now()
      WHERE id = r.id;
      n_back := n_back + 1;
    ELSIF NOT r.pending THEN
      -- keys chosen by hubctl, without reading: untouched, only marked with what the legacy inbox needed and the keys lack
      UPDATE effective_access_grants SET
        serving_review_pending = true,
        serving_review_withheld = (SELECT COALESCE(array_agg(DISTINCT x ORDER BY x), '{}') FROM unnest(wanted) x WHERE NOT (x = ANY (r.permissions))),
        serving_review_marked_at = now()
      WHERE id = r.id;
      n_mark := n_mark + 1;
    END IF;
  END LOOP;
  RETURN QUERY SELECT n_back, n_mark;
END $$;
REVOKE EXECUTE ON FUNCTION hub_backfill_legacy_serving() FROM PUBLIC;

SELECT * FROM hub_backfill_legacy_serving();

-- The contacts declared internal of one company, for whoever works in it now (acting in it through a hub, active member, or the system); empty for
-- anybody else. Lets the Workspace keep those conversations out of a delegate's reach even when the delegate cannot read contacts.
CREATE FUNCTION tenant_internal_contact_ids(p_tenant UUID) RETURNS UUID[]
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT CASE
    WHEN public.is_system_admin()
      OR (public.acting_hub() IS NOT NULL AND public.acting_tenant() = p_tenant)
      OR (public.acting_hub() IS NULL AND public.has_active_membership(p_tenant, public.current_user_id()))
    THEN COALESCE((SELECT array_agg(co.id) FROM public.contacts co WHERE co.tenant_id = p_tenant AND co.kind = 'internal'), '{}'::uuid[])
    ELSE '{}'::uuid[] END
$$;
REVOKE EXECUTE ON FUNCTION tenant_internal_contact_ids(UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION tenant_internal_contact_ids(UUID) TO omnira_app;
