-- The control plane (ADR-0038, hub/companies) gives a NEW company its first administrator by invitation when the e-mail has no account yet
-- (docs/product/AUDIT-AUTH-ONBOARDING-ADMIN.md, priority 1). That insert runs in the operator's system session, after the server checked
-- that the caller is an active platform operator administering a hub that has a contract with the company. Nobody in the company can
-- insert it (it has no administrator yet), and 000135's policy stays exactly as it is for every ordinary session.
CREATE POLICY membership_invitations_insert_system ON membership_invitations FOR INSERT
  WITH CHECK (is_system_admin());
