-- Rollback keeps `enabled` as it is (it was kept coherent the whole time), so no group changes reading.
-- Lost on rollback: the difference between 'pending' and 'excluded' (both go back to enabled=false), and
-- messages already captured for pending groups stay stored (they are only dropped from new intake).
-- Deploy the previous application version first: it does not know reading_state.
DROP TRIGGER IF EXISTS wa_groups_sync_reading_state ON wa_groups;
DROP FUNCTION IF EXISTS wa_groups_sync_reading_state();
ALTER TABLE wa_groups
  DROP CONSTRAINT IF EXISTS wa_groups_reading_state_matches_enabled,
  DROP CONSTRAINT IF EXISTS wa_groups_reading_state_values,
  DROP COLUMN IF EXISTS reading_state;
