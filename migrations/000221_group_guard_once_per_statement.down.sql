-- Rollback of 000221: every group guard back to its per-row call (the expressions of 000209/000210/000213/000214/000215), then the two helpers go.
ALTER POLICY conversations_group_guard ON conversations
  USING (wa_group_id IS NULL OR group_conversation_access(tenant_id, queue_id, true));
ALTER POLICY messages_group_guard ON messages
  USING (NOT in_group_conversation OR group_conversation_readable(tenant_id));
ALTER POLICY conversation_closures_group_guard ON conversation_closures
  USING (contact_id IS NOT NULL OR group_conversation_readable(tenant_id));
ALTER POLICY service_sessions_group_guard ON service_sessions
  USING (NOT in_group_conversation OR group_conversation_readable(tenant_id));
ALTER POLICY message_media_group_guard ON message_media
  USING (group_conversation_readable(tenant_id) OR NOT message_is_group(tenant_id, message_id));
ALTER POLICY message_media_analysis_group_guard ON message_media_analysis
  USING (group_conversation_readable(tenant_id) OR NOT message_is_group(tenant_id, message_id));
ALTER POLICY service_case_sessions_group_guard ON service_case_sessions
  USING (group_conversation_readable(tenant_id) OR NOT service_session_is_group(tenant_id, session_id));
ALTER POLICY service_cases_group_guard ON service_cases
  USING (group_conversation_readable(tenant_id) OR NOT (service_session_is_group(tenant_id, origin_session_id) OR service_case_links_group(tenant_id, id)));
ALTER POLICY service_tasks_group_guard ON service_tasks
  USING (group_conversation_readable(tenant_id) OR NOT (service_session_is_group(tenant_id, session_id) OR service_case_is_group(tenant_id, case_id)));
ALTER POLICY context_events_group_guard ON context_events
  USING (group_conversation_readable(tenant_id) OR NOT (conversation_is_group(tenant_id, conversation_id) OR service_session_is_group(tenant_id, session_id) OR service_case_is_group(tenant_id, case_id)));
ALTER POLICY external_record_requests_group_guard ON external_record_requests
  USING (group_conversation_readable(tenant_id) OR NOT (service_session_is_group(tenant_id, session_id) OR service_case_is_group(tenant_id, case_id)));
ALTER POLICY service_external_links_group_guard ON service_external_links
  USING (group_conversation_readable(tenant_id) OR NOT (service_session_is_group(tenant_id, session_id) OR service_case_is_group(tenant_id, case_id) OR service_task_is_group(tenant_id, task_id)));
ALTER POLICY service_command_receipts_group_guard ON service_command_receipts
  USING (group_conversation_readable(tenant_id) OR NOT (service_session_is_group(tenant_id, session_id) OR service_case_is_group(tenant_id, case_id) OR service_task_is_group(tenant_id, task_id)));
ALTER POLICY service_session_episodes_group_guard ON service_session_episodes
  USING (group_conversation_readable(tenant_id) OR NOT service_session_is_group(tenant_id, session_id));

DROP FUNCTION group_readable_tenants(BOOLEAN);
DROP FUNCTION group_candidate_tenants();
