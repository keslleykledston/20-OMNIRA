package authn

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/platform/opsmetrics"
)

// Two-step verification for administrators (docs/ops/KEYCLOAK-2FA.md). Keycloak is the only place a second factor exists: the realm's
// browser flow (deploy/keycloak/configure-2fa.sh) asks the code (TOTP) of every member of the group omnira-mfa-required and lets them
// register an authenticator at that sign-in when they have none (CONFIGURE_TOTP). OMNIRA only decides WHO belongs there - the people who
// administer something in OMNIRA (AdminMFAPolicy) - and, in enforce mode, checks the result in the ID token (amr).
//
//	off      nothing changes (default).
//	sync     at every sign-in of an administrator their Keycloak account is put in the group; Keycloak asks the code from the next
//	         sign-in on. Never blocks a sign-in.
//	enforce  sync, and an administrator's sign-in whose token does not carry a second factor (amr "otp") gets no session: the browser is
//	         sent through a fresh sign-in (prompt=login), which now asks the code - at most twice (registering an authenticator with
//	         CONFIGURE_TOTP does not put "otp" in amr, so a new one types its first code in the second); then the login screen.
type AdminMFAMode string

const (
	AdminMFAOff     AdminMFAMode = "off"
	AdminMFASync    AdminMFAMode = "sync"
	AdminMFAEnforce AdminMFAMode = "enforce"

	// oidcStepUpCookie marks the one fresh sign-in enforce asks for, so a realm that still does not ask the code cannot loop the browser.
	oidcStepUpCookie = "omnira_oidc_stepup"
	// maxStepUps: fresh sign-ins enforce asks before giving up (one to register the authenticator, one to type its code).
	maxStepUps = 2
)

// ParseAdminMFAMode reads OMNIRA_AUTH_ADMIN_MFA ("" = off).
func ParseAdminMFAMode(raw string) (AdminMFAMode, error) {
	switch m := AdminMFAMode(strings.ToLower(strings.TrimSpace(raw))); m {
	case "", AdminMFAOff:
		return AdminMFAOff, nil
	case AdminMFASync, AdminMFAEnforce:
		return m, nil
	default:
		return "", fmt.Errorf("OMNIRA_AUTH_ADMIN_MFA=%q: use off, sync or enforce", raw)
	}
}

// AdminMFAPolicy answers whether the person must sign in with a second factor (PostgresIdentityResolver.RequiresAdminMFA).
type AdminMFAPolicy interface {
	RequiresAdminMFA(ctx context.Context, userID uuid.UUID) (bool, error)
}

// MFAEnroller puts the Keycloak account (the token subject) in the group whose sign-in asks the code (KeycloakLogins.RequireMFA).
type MFAEnroller interface {
	RequireMFA(ctx context.Context, subject string) (changed bool, err error)
}

// secondFactorAMR: the amr references configure-2fa.sh gives Keycloak's second-factor steps ("otp"; "hwk" kept for a WebAuthn step).
var secondFactorAMR = map[string]bool{"otp": true, "hwk": true}

func (c oidcClaims) usedSecondFactor() bool {
	for _, v := range c.AMR {
		if secondFactorAMR[v] {
			return true
		}
	}
	return false
}

// ErrAdminMFARequired: an administrator's credential does not prove a second factor (enforce). Boundaries answer 403 admin_mfa_required.
var ErrAdminMFARequired = errors.New("admin_mfa_required: administrators must sign in with two-step verification")

// adminMFAGate is THE administrator rule, shared by every door into OMNIRA: the browser callback, an OIDC access token (Bearer), the native
// app's login, each use of its access token and its refresh. secondFactor is what the credential proves (amr of the token; for a device
// session, what its login proved). subject is the Keycloak account to put in the group (sync) - only at a sign-in, "" on routine requests.
type adminMFAGate struct {
	mode     AdminMFAMode
	policy   AdminMFAPolicy
	enroller MFAEnroller
}

func (g adminMFAGate) passes(ctx context.Context, userID uuid.UUID, subject string, secondFactor bool) bool {
	if g.mode != AdminMFASync && g.mode != AdminMFAEnforce || g.policy == nil {
		return true
	}
	enforce := g.mode == AdminMFAEnforce
	// a routine request (no sign-in to sync) only needs the policy when enforce could refuse it
	if subject == "" && (!enforce || secondFactor) {
		return true
	}
	required, err := g.policy.RequiresAdminMFA(ctx, userID)
	if err != nil {
		log.Printf("admin mfa: could not tell whether user %s administers something: %v", userID, err)
		// enforce fails closed, but a credential that already proves a second factor needs no answer
		return !enforce || secondFactor
	}
	if !required {
		return true
	}
	if subject != "" && g.enroller != nil {
		if changed, err := g.enroller.RequireMFA(ctx, subject); err != nil {
			log.Printf("admin mfa: Keycloak account of user %s not put in the two-step group: %v", userID, err)
		} else if changed {
			log.Printf("admin mfa: Keycloak account of user %s put in the two-step group (code asked from the next sign-in)", userID)
		}
	}
	return !enforce || secondFactor
}

// WithAdminMFA turns the check on (see AdminMFAMode). policy and enroller are required for sync and enforce.
func (h *OIDCHandler) WithAdminMFA(mode AdminMFAMode, policy AdminMFAPolicy, enroller MFAEnroller) *OIDCHandler {
	h.mfa = adminMFAGate{mode: mode, policy: policy, enroller: enroller}
	return h
}

// adminMFAPasses runs after the identity is provisioned. false: no session; the caller sends the browser through a fresh sign-in (once).
func (h *OIDCHandler) adminMFAPasses(ctx context.Context, userID uuid.UUID, claims *oidcClaims) bool {
	return h.mfa.passes(ctx, userID, claims.Subject, claims.usedSecondFactor())
}

// WithAdminMFA applies the rule to OIDC access tokens presented as Bearer (dev tooling, API clients). No Keycloak call per request: the
// group is kept by the sign-ins (browser callback, app login).
func (a *OIDCAuthenticator) WithAdminMFA(mode AdminMFAMode, policy AdminMFAPolicy) *OIDCAuthenticator {
	a.mfa = adminMFAGate{mode: mode, policy: policy}
	return a
}

// WithAdminMFA applies the rule to every use of a device access token: a session opened without a second factor stops working when its
// person becomes an administrator (the inner OIDC authenticator carries its own WithAdminMFA).
func (a *DeviceAuthenticator) WithAdminMFA(mode AdminMFAMode, policy AdminMFAPolicy) *DeviceAuthenticator {
	a.mfa = adminMFAGate{mode: mode, policy: policy}
	return a
}

// WithAdminMFA applies the rule to the app's login (with the group sync) and to its refresh.
func (h *MobileHandler) WithAdminMFA(mode AdminMFAMode, policy AdminMFAPolicy, enroller MFAEnroller) *MobileHandler {
	h.mfa = adminMFAGate{mode: mode, policy: policy, enroller: enroller}
	return h
}

// adminMFAEnforcedGauge: 1 when this api refuses administrators without a second factor (enforce), 0 otherwise.
var adminMFAEnforcedGauge = opsmetrics.NewGauge("omnira_auth_admin_mfa_enforced",
	"1 when two-step verification is enforced for administrators (OMNIRA_AUTH_ADMIN_MFA=enforce), 0 when it is not")

// ReportAdminMFAMode publishes the mode on /metrics and returns the boot warning for production without enforce ("" otherwise).
// Production may run without enforce (the owner turns it on), but never silently: "2FA active" is only true with enforce.
func ReportAdminMFAMode(env string, mode AdminMFAMode) string {
	if mode == AdminMFAEnforce {
		adminMFAEnforcedGauge.Set(1)
		return ""
	}
	adminMFAEnforcedGauge.Set(0)
	if env != "production" {
		return ""
	}
	if mode == "" {
		mode = AdminMFAOff
	}
	return fmt.Sprintf("WARN: two-step verification for administrators is NOT enforced (OMNIRA_AUTH_ADMIN_MFA=%s); administrators can "+
		"sign in without a code. See docs/ops/KEYCLOAK-2FA.md (only enforce counts as 2FA active)", mode)
}

// authFailure writes a boundary's refusal: 403 admin_mfa_required for the administrator rule, 401 otherwise.
func authFailure(w http.ResponseWriter, err error) {
	if errors.Is(err, ErrAdminMFARequired) {
		http.Error(w, ErrAdminMFARequired.Error(), http.StatusForbidden)
		return
	}
	http.Error(w, fmt.Sprintf("authentication failed: %v", err), http.StatusUnauthorized)
}
