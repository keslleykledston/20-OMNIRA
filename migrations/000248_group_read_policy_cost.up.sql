-- Read policies of the group message tables evaluated once per statement for the system session (same pattern as 000114 and 000224).
--
-- The group AI observer (ADR-0055) runs its claim as system every 5 seconds over the whole group log. These policies called
-- has_active_membership(), current_user_id() and is_system_admin() for EVERY row of every table joined: 48 018 calls and ~2 s per pass over
-- 8 000 stored messages (TestObserverClaimDoesNotPayThePolicyPerMessage), which kept about one core of PostgreSQL busy all the time.
--
-- Same meaning: the two answers that do not depend on the row move into uncorrelated sub-selects (InitPlans), and the system term comes first
-- so a system session never calls the membership function. A person still pays one has_active_membership() per row. The write policies and
-- the delegated policy of wa_groups do not change. Rollback restores the exact expressions of 000057/000181/000201.
ALTER POLICY wa_groups_read_tenant ON wa_groups
  USING ((SELECT public.is_system_admin()) OR has_active_membership(tenant_id, (SELECT public.current_user_id())));
ALTER POLICY wa_group_messages_read_tenant ON wa_group_messages
  USING ((SELECT public.is_system_admin()) OR has_active_membership(tenant_id, (SELECT public.current_user_id())));
ALTER POLICY wa_group_message_suggestions_read_tenant ON wa_group_message_suggestions
  USING ((SELECT public.is_system_admin()) OR has_active_membership(tenant_id, (SELECT public.current_user_id())));
ALTER POLICY wa_group_message_analysis_read_tenant ON wa_group_message_analysis
  USING ((SELECT public.is_system_admin()) OR has_active_membership(tenant_id, (SELECT public.current_user_id())));
