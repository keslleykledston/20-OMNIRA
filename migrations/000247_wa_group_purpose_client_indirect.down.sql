-- A group tagged 'client_indirect' falls back to 'client_support' (still a client group) so the restored
-- constraint holds.
UPDATE wa_groups SET purpose = 'client_support' WHERE purpose = 'client_indirect';
ALTER TABLE wa_groups DROP CONSTRAINT wa_groups_purpose_check;
ALTER TABLE wa_groups ADD CONSTRAINT wa_groups_purpose_check
  CHECK (purpose IN ('client_management','client_support','internal_management','internal_team','partner','supplier','other'));
