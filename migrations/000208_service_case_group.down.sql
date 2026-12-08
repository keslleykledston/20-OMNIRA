-- Rollback loses group associations. Back them up first; prefer a forward fix once used.
DROP TRIGGER IF EXISTS service_case_session_check_group ON service_case_sessions;
DROP FUNCTION IF EXISTS service_case_session_check_group();
DROP POLICY IF EXISTS service_cases_group_direct_read ON service_cases;
ALTER TABLE service_cases DROP CONSTRAINT IF EXISTS service_cases_one_origin_kind;
DROP TRIGGER IF EXISTS service_case_group_immutable ON service_cases;
DROP FUNCTION IF EXISTS service_case_group_immutable();
DROP POLICY IF EXISTS service_cases_group_read_permission ON service_cases;
DROP POLICY IF EXISTS service_cases_group_direct_only ON service_cases;
DROP INDEX IF EXISTS service_cases_origin_group_idx;
ALTER TABLE service_cases DROP CONSTRAINT IF EXISTS service_cases_origin_group_fk;
ALTER TABLE service_cases DROP COLUMN IF EXISTS origin_group_id;
