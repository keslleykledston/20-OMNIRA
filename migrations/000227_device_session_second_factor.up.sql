-- Two-step verification for administrators (docs/ops/KEYCLOAK-2FA.md): a native-app installation remembers whether the login that opened
-- it proved a second factor (amr otp), so a person who becomes an administrator while the app is open is refused at the next use/refresh
-- until they sign in again with the code. NULL = not proven (every installation that existed before this column).
ALTER TABLE auth_families ADD COLUMN second_factor_at TIMESTAMPTZ;
