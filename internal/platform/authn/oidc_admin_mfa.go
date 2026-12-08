package authn

import (
	"context"
	"fmt"
	"log"
	"strings"

	"github.com/google/uuid"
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

// WithAdminMFA turns the check on (see AdminMFAMode). policy and enroller are required for sync and enforce.
func (h *OIDCHandler) WithAdminMFA(mode AdminMFAMode, policy AdminMFAPolicy, enroller MFAEnroller) *OIDCHandler {
	h.mfaMode, h.mfaPolicy, h.mfaEnroller = mode, policy, enroller
	return h
}

// adminMFAPasses runs after the identity is provisioned. false: no session; the caller sends the browser through a fresh sign-in (once).
func (h *OIDCHandler) adminMFAPasses(ctx context.Context, userID uuid.UUID, claims *oidcClaims) bool {
	if h.mfaMode != AdminMFASync && h.mfaMode != AdminMFAEnforce || h.mfaPolicy == nil {
		return true
	}
	enforce := h.mfaMode == AdminMFAEnforce
	required, err := h.mfaPolicy.RequiresAdminMFA(ctx, userID)
	if err != nil {
		log.Printf("oidc admin mfa: could not tell whether user %s administers something: %v", userID, err)
		// enforce fails closed, but a token that already proves a second factor needs no answer
		return !enforce || claims.usedSecondFactor()
	}
	if !required {
		return true
	}
	if h.mfaEnroller != nil {
		if changed, err := h.mfaEnroller.RequireMFA(ctx, claims.Subject); err != nil {
			log.Printf("oidc admin mfa: Keycloak account of user %s not put in the two-step group: %v", userID, err)
		} else if changed {
			log.Printf("oidc admin mfa: Keycloak account of user %s put in the two-step group (code asked from the next sign-in)", userID)
		}
	}
	return !enforce || claims.usedSecondFactor()
}
