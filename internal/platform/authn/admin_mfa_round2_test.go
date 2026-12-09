package authn

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/platform/opsmetrics"
)

// Production without enforce is allowed (the owner turns it on), but never silent: a boot warning and a metric say so.
func TestReportAdminMFAModeWarnsInProductionWithoutEnforce(t *testing.T) {
	for _, tc := range []struct {
		env  string
		mode AdminMFAMode
		warn bool
		want float64
	}{
		{"production", AdminMFAOff, true, 0},
		{"production", AdminMFASync, true, 0},
		{"production", AdminMFAEnforce, false, 1},
		{"development", AdminMFAOff, false, 0},
		{"staging", AdminMFASync, false, 0},
	} {
		msg := ReportAdminMFAMode(tc.env, tc.mode)
		if (msg != "") != tc.warn {
			t.Fatalf("%s/%s: warning %q", tc.env, tc.mode, msg)
		}
		if tc.warn && !strings.Contains(msg, "NOT enforced") {
			t.Fatalf("%s/%s: the warning must say 2FA is not enforced: %q", tc.env, tc.mode, msg)
		}
		if v, ok := adminMFAEnforcedGauge.Value(); !ok || v != tc.want {
			t.Fatalf("%s/%s: gauge %v (set=%v), want %v", tc.env, tc.mode, v, ok, tc.want)
		}
		if !strings.Contains(opsmetrics.Render(), "omnira_auth_admin_mfa_enforced") {
			t.Fatal("the metric is not on /metrics")
		}
	}
}

// failingOwnerStore is a real device store whose RefreshOwner fails unexpectedly (database down for that query).
type failingOwnerStore struct {
	DeviceStore
	err error
}

func (f failingOwnerStore) RefreshOwner(context.Context, string) (uuid.UUID, bool, error) {
	return uuid.Nil, false, f.err
}

func TestMobileRefreshFailsClosedWhenTheOwnerCannotBeRead(t *testing.T) {
	m := newMobileMFARig(t, AdminMFAEnforce)
	m.idp.amr = []string{"pwd"}
	pair := decodePair(t, m.do("POST", "/token", "", goodTokenRequest()))
	refresh := pair["refresh_token"].(string)

	m.handler.devices = failingOwnerStore{DeviceStore: m.store, err: errors.New("connection reset")}
	if rr := m.do("POST", "/refresh", "", map[string]string{"refresh_token": refresh}); rr.Code != http.StatusServiceUnavailable ||
		strings.Contains(rr.Body.String(), "access_token") {
		t.Fatalf("store error: %d %q, want 503 without tokens", rr.Code, rr.Body.String())
	}
	m.handler.devices = failingOwnerStore{DeviceStore: m.store, err: ErrInvalidToken}
	if rr := m.do("POST", "/refresh", "", map[string]string{"refresh_token": "omr_unknown"}); rr.Code != http.StatusUnauthorized {
		t.Fatalf("invalid token: %d, want 401", rr.Code)
	}
	// nothing was rotated by the failed attempt: the token still renews once the store answers again
	m.handler.devices = m.store
	decodePair(t, m.do("POST", "/refresh", "", map[string]string{"refresh_token": refresh}))
}

// SSE: a stream opened by someone who becomes an administrator without a second factor ends at the next recheck (Bearer and device).
func TestStreamRecheckAppliesTheAdministratorRule(t *testing.T) {
	ctx := context.Background()

	// device token
	m := newMobileMFARig(t, AdminMFAEnforce)
	m.idp.amr = []string{"pwd"}
	pair := decodePair(t, m.do("POST", "/token", "", goodTokenRequest()))
	devAuth := NewDeviceAuthenticator(nil, m.store).WithAdminMFA(AdminMFAEnforce, m.policy)
	devPrincipal, err := devAuth.Verify(ctx, pair["access_token"].(string))
	if err != nil {
		t.Fatal(err)
	}
	checker := NewSessionChecker(nil, m.store).WithAdminMFA(AdminMFAEnforce, m.policy)
	if err := checker.StillValid(ctx, devPrincipal); err != nil {
		t.Fatalf("device stream, agent: %v", err)
	}
	m.policy.admin.Store(true)
	if err := checker.StillValid(ctx, devPrincipal); !errors.Is(err, ErrAdminMFARequired) {
		t.Fatalf("device stream after the promotion: %v, want ErrAdminMFARequired", err)
	}

	// Bearer token
	idp := newMFAFakeIdP(t)
	policy := &switchPolicy{}
	auth, _, err := NewOIDCAuthenticator(ctx, idp.issuer, "omnira-web", idp.srv.Client(), fakeOIDCResolver{userID: uuid.New()})
	if err != nil {
		t.Fatal(err)
	}
	auth.WithAdminMFA(AdminMFAEnforce, policy)
	bearer, err := auth.Verify(ctx, mintToken(t, idp, "idp-user-1", "omnira-web", []string{"pwd"}))
	if err != nil {
		t.Fatal(err)
	}
	withOTP, err := auth.Verify(ctx, mintToken(t, idp, "idp-user-1", "omnira-web", []string{"pwd", "otp"}))
	if err != nil {
		t.Fatal(err)
	}
	bChecker := NewSessionChecker(nil, nil).WithAdminMFA(AdminMFAEnforce, policy)
	if err := bChecker.StillValid(ctx, bearer); err != nil {
		t.Fatalf("Bearer stream, agent: %v", err)
	}
	policy.admin.Store(true)
	if err := bChecker.StillValid(ctx, bearer); !errors.Is(err, ErrAdminMFARequired) {
		t.Fatalf("Bearer stream after the promotion: %v", err)
	}
	if err := bChecker.StillValid(ctx, withOTP); err != nil {
		t.Fatalf("Bearer stream of an administrator with the code: %v", err)
	}
	// sync never ends a stream
	if err := NewSessionChecker(nil, nil).WithAdminMFA(AdminMFASync, policy).StillValid(ctx, bearer); err != nil {
		t.Fatalf("sync: %v", err)
	}
}
