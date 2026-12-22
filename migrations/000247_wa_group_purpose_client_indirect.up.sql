-- ADR-0015 addendum 4 (2026-12-22): the groups settings area sorts a group into five categories (direct client, indirect
-- client, supplier, internal, other). Four of them are already told apart by wa_groups.purpose
-- (client_*, supplier, internal_*, other/partner); the missing one is the group held with a client OF a
-- client (ex.: Uplink, cliente da 4WNET), so the same closed list now also accepts 'client_indirect'.
-- No management/support split for it, same as 'partner'/'supplier' (migration 000190).
ALTER TABLE wa_groups DROP CONSTRAINT wa_groups_purpose_check;
ALTER TABLE wa_groups ADD CONSTRAINT wa_groups_purpose_check
  CHECK (purpose IN ('client_management','client_support','client_indirect','internal_management','internal_team','partner','supplier','other'));
