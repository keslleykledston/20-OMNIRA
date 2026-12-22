-- Rollback of 000248: the per-row expressions of 000057/000181/000201.
ALTER POLICY wa_groups_read_tenant ON wa_groups
  USING (has_active_membership(tenant_id, current_user_id()) OR is_system_admin());
ALTER POLICY wa_group_messages_read_tenant ON wa_group_messages
  USING (has_active_membership(tenant_id, current_user_id()) OR is_system_admin());
ALTER POLICY wa_group_message_suggestions_read_tenant ON wa_group_message_suggestions
  USING (has_active_membership(tenant_id, current_user_id()) OR is_system_admin());
ALTER POLICY wa_group_message_analysis_read_tenant ON wa_group_message_analysis
  USING (has_active_membership(tenant_id, current_user_id()) OR is_system_admin());
