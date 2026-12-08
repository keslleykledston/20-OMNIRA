DROP FUNCTION IF EXISTS first_admin_account_eligible(UUID);
DROP FUNCTION IF EXISTS first_admin_invitation_taken(UUID);
DROP POLICY IF EXISTS membership_invitations_insert_system ON membership_invitations;
DROP INDEX IF EXISTS idx_membership_invitations_first_admin_pending;
ALTER TABLE membership_invitations DROP COLUMN IF EXISTS first_admin;
