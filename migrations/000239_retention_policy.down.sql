DROP TRIGGER IF EXISTS copilot_proposals_guard_session ON copilot_proposals;
DROP FUNCTION IF EXISTS copilot_proposals_guard_session();
DROP FUNCTION IF EXISTS retention_copilot_purge(UUID, TIMESTAMPTZ, INTEGER);
DROP FUNCTION IF EXISTS retention_report(UUID, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ, TIMESTAMPTZ);
DROP TABLE IF EXISTS retention_runs;
DROP TABLE IF EXISTS retention_legal_holds;
DROP TABLE IF EXISTS tenant_retention_policies;
DROP FUNCTION IF EXISTS retention_hold_serialize();
