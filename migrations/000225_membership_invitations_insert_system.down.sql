-- Refused while a first-administrator invitation is pending: dropping first_admin would turn it into an ordinary tenant_admin invitation
-- (no one-per-company rule, no re-check at acceptance). Revoke or let them be accepted first.
DO $$
BEGIN
  IF EXISTS (SELECT 1 FROM membership_invitations WHERE first_admin AND status = 'pending') THEN
    RAISE EXCEPTION '000225 down refused: % pending first-administrator invitation(s) in membership_invitations; revoke them first',
      (SELECT count(*) FROM membership_invitations WHERE first_admin AND status = 'pending');
  END IF;
END $$;

-- 000135's ordinary insert policy, as it was
DROP POLICY IF EXISTS membership_invitations_insert ON membership_invitations;
CREATE POLICY membership_invitations_insert ON membership_invitations FOR INSERT
  WITH CHECK (
    EXISTS (
      SELECT 1 FROM memberships m
      JOIN role_permissions rp ON rp.role_id = m.role_id
      WHERE m.tenant_id = membership_invitations.tenant_id AND m.user_id = current_user_id()
        AND m.status = 'active' AND rp.permission_key = 'membership.manage'
    )
  );
DROP FUNCTION IF EXISTS first_admin_account_eligible(UUID);
DROP FUNCTION IF EXISTS first_admin_invitation_taken(UUID);
DROP POLICY IF EXISTS membership_invitations_insert_system ON membership_invitations;
DROP INDEX IF EXISTS idx_membership_invitations_first_admin_pending;
ALTER TABLE membership_invitations DROP COLUMN IF EXISTS first_admin;
