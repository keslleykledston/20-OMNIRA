-- A Hub agent (delegated context: acting_hub() set by lock_served_tenant, a live grant + contract) CONCLUDES the company's tasks (service_tasks) it can
-- see, in private conversations and in groups (ADR-0062 "Tarefas pelo Hub"). Until now the row guard of 000152 accepted a completion only by an ACTIVE
-- MEMBER of the company, so a delegate holding service.close in the grant AND the ceiling still got 23514 ("a task is completed by an active member").
--
-- Only that one test changes, and only for the delegated context: the completer must be the person of the context (current_user_id(), already
-- required for every non-system completion), for the instance the context acts for. Everything else stays where it was:
--   * the key: service.close through actor_has_permission() (grant AND ceiling; never a membership while acting) - unchanged in this function;
--   * which tasks: service_tasks_acting_scope (000154: a task hanging from a session or a case the delegate sees, i.e. the contract's queues) and
--     service_tasks_group_guard (000212/000217: group.read delegated) - not redefined here;
--   * the person in charge of a task (service_tasks_assignee_check) still has to be an active member: a delegate is never made responsible for a task.
-- Rollback: the down restores the 000152 body (tasks a delegate already completed stay completed; only new completions are refused again).
SET LOCAL lock_timeout = '5s';

CREATE OR REPLACE FUNCTION service_tasks_before_update() RETURNS trigger AS $$
BEGIN
  IF NEW.id IS DISTINCT FROM OLD.id OR NEW.tenant_id IS DISTINCT FROM OLD.tenant_id OR NEW.origin_type IS DISTINCT FROM OLD.origin_type
     OR NEW.session_id IS DISTINCT FROM OLD.session_id OR NEW.case_id IS DISTINCT FROM OLD.case_id OR NEW.contact_id IS DISTINCT FROM OLD.contact_id
     OR NEW.flow_run_id IS DISTINCT FROM OLD.flow_run_id OR NEW.flow_seq IS DISTINCT FROM OLD.flow_seq
     OR NEW.created_by_user_id IS DISTINCT FROM OLD.created_by_user_id OR NEW.created_at IS DISTINCT FROM OLD.created_at THEN
    RAISE EXCEPTION 'the identity and the origin of a task never change' USING ERRCODE = '23514';
  END IF;
  IF OLD.status = 'cancelled' THEN
    RAISE EXCEPTION 'a cancelled task is final' USING ERRCODE = '23514';
  END IF;
  IF NEW.status <> OLD.status AND NOT (
        (OLD.status = 'open'        AND NEW.status IN ('in_progress', 'done', 'cancelled'))
     OR (OLD.status = 'in_progress' AND NEW.status IN ('open', 'done', 'cancelled'))
     OR (OLD.status = 'done'        AND NEW.status = 'open')) THEN
    RAISE EXCEPTION 'service task: % -> % is not an allowed transition', OLD.status, NEW.status USING ERRCODE = '23514';
  END IF;
  -- the KEY of what is being changed comes first, so a person without it is told so before anything else
  IF NOT public.is_system_admin() THEN
    IF (NEW.assigned_user_id IS DISTINCT FROM OLD.assigned_user_id OR NEW.assigned_team_id IS DISTINCT FROM OLD.assigned_team_id)
       AND NOT public.actor_has_permission(NEW.tenant_id, public.current_user_id(), 'service.assign') THEN
      RAISE EXCEPTION 'service task: service.assign required' USING ERRCODE = '42501';
    END IF;
    IF (NEW.status IS DISTINCT FROM OLD.status AND (NEW.status IN ('done', 'cancelled') OR OLD.status = 'done'))
       AND NOT public.actor_has_permission(NEW.tenant_id, public.current_user_id(), 'service.close') THEN
      RAISE EXCEPTION 'service task: service.close required' USING ERRCODE = '42501';
    END IF;
    IF (NEW.title IS DISTINCT FROM OLD.title OR NEW.description IS DISTINCT FROM OLD.description OR NEW.priority IS DISTINCT FROM OLD.priority
        OR NEW.due_at IS DISTINCT FROM OLD.due_at
        OR (NEW.status IS DISTINCT FROM OLD.status AND NEW.status IN ('open', 'in_progress') AND OLD.status <> 'done'))
       AND NOT public.actor_has_permission(NEW.tenant_id, public.current_user_id(), 'service.update') THEN
      RAISE EXCEPTION 'service task: service.update required' USING ERRCODE = '42501';
    END IF;
  END IF;
  IF OLD.status = 'done' AND NEW.status = 'done' AND (NEW.title IS DISTINCT FROM OLD.title OR NEW.description IS DISTINCT FROM OLD.description
     OR NEW.priority IS DISTINCT FROM OLD.priority OR NEW.due_at IS DISTINCT FROM OLD.due_at OR NEW.assigned_user_id IS DISTINCT FROM OLD.assigned_user_id
     OR NEW.assigned_team_id IS DISTINCT FROM OLD.assigned_team_id) THEN
    RAISE EXCEPTION 'a completed task is not edited; reopen it first' USING ERRCODE = '23514';
  END IF;
  IF OLD.status = 'done' AND NEW.status = 'open' THEN
    IF NEW.reopen_count <> OLD.reopen_count + 1 THEN
      RAISE EXCEPTION 'reopening counts exactly once' USING ERRCODE = '23514';
    END IF;
    IF NEW.last_reopen_reason IS NULL OR char_length(btrim(NEW.last_reopen_reason)) < 3 THEN
      RAISE EXCEPTION 'reopening a task needs a reason' USING ERRCODE = '23514';
    END IF;
  ELSIF NEW.reopen_count <> OLD.reopen_count OR NEW.last_reopen_reason IS DISTINCT FROM OLD.last_reopen_reason THEN
    RAISE EXCEPTION 'the reopening count and reason only move when a completed task is reopened' USING ERRCODE = '23514';
  END IF;
  IF NEW.status = OLD.status AND (NEW.completed_at IS DISTINCT FROM OLD.completed_at OR NEW.completed_by_user_id IS DISTINCT FROM OLD.completed_by_user_id
     OR NEW.cancelled_at IS DISTINCT FROM OLD.cancelled_at OR NEW.cancel_reason IS DISTINCT FROM OLD.cancel_reason) THEN
    RAISE EXCEPTION 'completion and cancellation facts only change with the status' USING ERRCODE = '23514';
  END IF;
  -- whoever completes a task signs it with their OWN id (the system session, which is not a person, is the one exception)
  IF NEW.status = 'done' AND OLD.status <> 'done' AND NOT public.is_system_admin() AND NEW.completed_by_user_id IS DISTINCT FROM public.current_user_id() THEN
    RAISE EXCEPTION 'a task is completed in the name of whoever completes it' USING ERRCODE = '23514';
  END IF;
  -- (a system session may complete a task on behalf of a person, never of somebody who does not belong to the company)
  -- 000220: or the Hub agent attending this company in the delegated context, signing with their own id (checked above); the key (service.close) was asked
  -- above through actor_has_permission, which in that context answers from the live grant AND the contract's ceiling; which tasks it reaches is the
  -- restrictive service_tasks_acting_scope (000154) and the group guard (000212/000217). The agent does not become a member.
  IF NEW.status = 'done' AND OLD.status <> 'done' AND NEW.completed_by_user_id IS NOT NULL AND NOT public.service_active_member(NEW.tenant_id, NEW.completed_by_user_id)
     AND NOT (public.acting_hub() IS NOT NULL AND NEW.tenant_id = public.acting_tenant() AND NEW.completed_by_user_id = public.current_user_id()) THEN
    RAISE EXCEPTION 'a task is completed by an active member of the company' USING ERRCODE = '23514';
  END IF;
  IF NEW.status IN ('done', 'cancelled') AND NEW.status IS DISTINCT FROM OLD.status
     AND GREATEST(COALESCE(NEW.completed_at, '-infinity'), COALESCE(NEW.cancelled_at, '-infinity')) > clock_timestamp() + interval '1 minute' THEN
    RAISE EXCEPTION 'a task cannot be completed or cancelled in the future' USING ERRCODE = '23514';
  END IF;
  NEW.version := OLD.version + 1;
  NEW.updated_at := now();
  RETURN NEW;
END;
$$ LANGUAGE plpgsql SET search_path = pg_catalog, public, pg_temp;
