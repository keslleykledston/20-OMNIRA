-- The control plane (ADR-0038, hub/companies) gives a NEW company its first administrator by invitation
-- (docs/product/AUDIT-AUTH-ONBOARDING-ADMIN.md, priority 1). Every e-mail goes through the invitation, with or without an account: the
-- answer and the work done are the same either way, and only an e-mail verified by the identity provider can accept it.

-- One first administrator per company: such an invitation is marked, at most one is pending per company (a new request revokes the
-- previous one, whatever its e-mail), and accepting it re-checks that the company still has no administrator.
ALTER TABLE membership_invitations ADD COLUMN first_admin BOOLEAN NOT NULL DEFAULT false;
CREATE UNIQUE INDEX idx_membership_invitations_first_admin_pending
  ON membership_invitations(tenant_id) WHERE first_admin AND status = 'pending';

-- The insert runs in the operator's system session, after the server checked that the caller is an active platform operator administering a
-- hub that has a contract with the company. Nobody in the company can insert it (it has no administrator yet), and 000135's policy stays
-- exactly as it is for every ordinary session. Even the system session writes only this kind: a first-administrator tenant_admin invitation
-- made by an active platform operator.
CREATE POLICY membership_invitations_insert_system ON membership_invitations FOR INSERT
  WITH CHECK (is_system_admin() AND first_admin AND is_platform_operator(created_by)
              AND EXISTS (SELECT 1 FROM roles r WHERE r.id = role_id AND r.key = 'tenant_admin' AND r.tenant_id IS NULL));

-- Accepting runs in the invitee's own session, which cannot read the company's memberships yet. This answers one question only, for a
-- first-administrator invitation the caller can read (their own e-mail): does the company already have an active administrator?
CREATE OR REPLACE FUNCTION first_admin_invitation_taken(p_invitation UUID) RETURNS BOOLEAN AS $$
  SELECT EXISTS (
    SELECT 1 FROM public.membership_invitations i
    JOIN public.memberships m ON m.tenant_id = i.tenant_id AND m.status = 'active'
    JOIN public.roles r ON r.id = m.role_id AND r.key = 'tenant_admin'
    WHERE i.id = p_invitation AND i.first_admin AND (public.can_read_invitation(i.tenant_id, i.email) OR public.is_system_admin())
  );
$$ LANGUAGE SQL STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;

REVOKE EXECUTE ON FUNCTION first_admin_invitation_taken(UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION first_admin_invitation_taken(UUID) TO omnira_app;

-- The rule the direct promotion had, kept for the first-administrator invitation (it replaces the ADR-0039 "works in another instance"
-- refusal of ordinary invitations, so a person who already administers other companies takes a new one): the caller is the one and only
-- active account with the invitation's e-mail.
CREATE OR REPLACE FUNCTION first_admin_account_eligible(p_invitation UUID) RETURNS BOOLEAN AS $$
  SELECT EXISTS (
    SELECT 1 FROM public.membership_invitations i
    WHERE i.id = p_invitation AND i.first_admin AND public.can_read_invitation(i.tenant_id, i.email)
      AND (SELECT array_agg(u.id) FROM public.users u WHERE lower(u.email) = lower(i.email) AND u.status = 'active')
          = ARRAY[public.current_user_id()]
  );
$$ LANGUAGE SQL STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp;

REVOKE EXECUTE ON FUNCTION first_admin_account_eligible(UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION first_admin_account_eligible(UUID) TO omnira_app;

-- The ordinary insert (000135: membership.manage in the invitation's own tenant) never writes a first-administrator invitation: only the
-- control plane does, through the system-session policy above.
DROP POLICY IF EXISTS membership_invitations_insert ON membership_invitations;
CREATE POLICY membership_invitations_insert ON membership_invitations FOR INSERT
  WITH CHECK (
    NOT first_admin
    AND EXISTS (
      SELECT 1 FROM memberships m
      JOIN role_permissions rp ON rp.role_id = m.role_id
      WHERE m.tenant_id = membership_invitations.tenant_id AND m.user_id = current_user_id()
        AND m.status = 'active' AND rp.permission_key = 'membership.manage'
    )
  );
