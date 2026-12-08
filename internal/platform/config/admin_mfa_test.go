package config

import "testing"

// OMNIRA_AUTH_ADMIN_MFA (docs/ops/KEYCLOAK-2FA.md): off by default; sync/enforce only with OIDC and the Keycloak provisioner.
func TestAdminMFANeedsOIDCAndTheProvisioner(t *testing.T) {
	c := oidcBase()
	if err := c.Validate(); err != nil {
		t.Fatalf("default (empty = off) must be valid: %v", err)
	}
	withProvisioner := func(c *Config) {
		c.InviteProvisionLogin, c.KeycloakProvisionerClientID, c.KeycloakProvisionerSecret = true, "omnira-provisioner", "s"
		c.KeycloakAdminURL = "http://keycloak:8888"
	}
	for _, mode := range []string{"sync", "enforce"} {
		c := oidcBase()
		c.AuthAdminMFA = mode
		if err := c.Validate(); err == nil {
			t.Errorf("%s without the provisioner must be refused", mode)
		}
		withProvisioner(c)
		if err := c.Validate(); err != nil {
			t.Errorf("%s with the provisioner: %v", mode, err)
		}
	}
	c = oidcBase()
	c.AuthAdminMFA = "yes"
	if err := c.Validate(); err == nil {
		t.Error("an unknown value must be refused")
	}
}
