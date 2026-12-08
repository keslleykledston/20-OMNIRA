-- service_command_receipts in the delegated context (review finding L1 of the Hub/groups audit; the owner decided it is a defect, not a compatibility
-- to keep). Until now the restrictive policy of 000154 only pinned the instance: a Hub delegate with service.read read EVERY idempotency receipt of the
-- company — the receipts of sessions, cases and tasks of queues its contract does not cover, private and group alike (a group receipt only needed
-- group.read), and the receipts of system steps (flows, ERP deliveries).
--
-- What a receipt holds: the command (scope), the client's Idempotency-Key, a fingerprint of the request (request_hash), the id of the session / case /
-- task / ERP record it produced and its time. No message, no name, no contact. The application reads it only by (tenant, scope, key) to replay a command
-- (servicectx ReceiptFor) and then reads the target UNDER RLS, so through the API the leak was an oracle: "this key exists for another request" (409)
-- and the id of an invisible target (the read of the target itself returned nothing). Severity LOW; fixed at the source anyway.
--
-- The rule, the same for private and group: a delegate reads (and writes) a receipt only when the resource it points at is visible to it right now
-- (the EXISTS runs under the caller's RLS, so contract ∩ grant ∩ queues, groups only with group.read, revocation and scope changes all follow without
-- a second definition). Receipts of system-only steps (flow.step, external.update) are never a delegate's. Members and the system: unchanged.
-- PL/pgSQL (plans cached per session; a SQL body is set up again per row: ~16 us vs ~160 us, see 000213).

CREATE FUNCTION service_command_receipt_visible(p_tenant UUID, p_scope TEXT, p_session UUID, p_case UUID, p_task UUID) RETURNS BOOLEAN
LANGUAGE plpgsql STABLE SET search_path = pg_catalog, public, pg_temp AS $$
BEGIN
  IF p_scope = 'session.open' THEN
    RETURN p_session IS NOT NULL AND EXISTS (SELECT 1 FROM public.service_sessions s WHERE s.tenant_id = p_tenant AND s.id = p_session);
  ELSIF p_scope = 'case.open' THEN
    RETURN p_case IS NOT NULL AND EXISTS (SELECT 1 FROM public.service_cases c WHERE c.tenant_id = p_tenant AND c.id = p_case);
  ELSIF p_scope = 'task.create' THEN
    RETURN p_task IS NOT NULL AND EXISTS (SELECT 1 FROM public.service_tasks t WHERE t.tenant_id = p_tenant AND t.id = p_task);
  END IF;
  RETURN false; -- flow.step, external.update: written by the system only
END $$;

ALTER POLICY service_command_receipts_acting_pin ON service_command_receipts
  USING (acting_hub() IS NULL OR (tenant_id = acting_tenant() AND service_command_receipt_visible(tenant_id, scope, session_id, case_id, task_id)));
