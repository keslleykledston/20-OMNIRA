-- GROUPCONV.2b (ADR-0062 stage G2b): a person answers a WhatsApp group from the inbox composer, through the ordinary outbound pipeline
-- (POST .../messages -> outbox -> delivery worker -> WAHA). Migration 000212 refused EVERY outbound row in a group conversation; this one
-- narrows the refusal to what must stay impossible, and keeps the same function and trigger names.
--
-- An outbound row in a group conversation is accepted only when it is:
--   * written by a person (sent_by_user_id set, no external installation). Whether that person may write there at all is RLS:
--     messages_group_guard (000213) requires group.read through an active membership, never a Hub delegation, and the send path re-checks
--     the claim/assignment rules under a row lock. Automatic notices that a person's action triggers (ticket opened, protocol, farewell) are
--     refused by the application, which never builds them for a group conversation;
--   * the copy of a message typed on the phone of the tenant's own number ("device"): no person, no installation, no idempotency key, already
--     carrying the provider's id and never queued (the delivery worker only sends queued rows, and only a person's: see LockOutbound).
-- Everything else stays refused: the bot, flows, menus, reminders and notices (sent_by_user_id NULL with an idempotency key), external
-- applications (sent_by_installation_id), and any queued row without a person.
--
-- Rollback: the down migration restores 000212's function (refuse every outbound row). Rows already written stay; nothing new is accepted.

CREATE OR REPLACE FUNCTION messages_no_group_outbound() RETURNS TRIGGER
LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF public.conversation_is_group(NEW.tenant_id, NEW.conversation_id) THEN
    IF NEW.sent_by_installation_id IS NULL AND NEW.sent_by_user_id IS NOT NULL THEN
      RETURN NEW; -- a person, through the composer (RLS decides whether this person may)
    END IF;
    IF NEW.sent_by_installation_id IS NULL AND NEW.sent_by_user_id IS NULL AND NEW.idempotency_key IS NULL
       AND NEW.status <> 'queued' AND NEW.provider_message_id <> '' THEN
      RETURN NEW; -- typed on the phone of the tenant's own number, copied from the provider's echo
    END IF;
    RAISE EXCEPTION 'only a person sends to a group conversation' USING ERRCODE = '42501';
  END IF;
  RETURN NEW;
END $$;
