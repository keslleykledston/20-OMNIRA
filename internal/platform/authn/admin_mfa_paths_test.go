package authn

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// The callback is not the only door: an OIDC access token (Bearer, dev tooling / API clients) and the native app's device session must
// meet the same administrator rule (adminMFAGate), or an administrator could skip the code by not using the browser.

// switchPolicy is an AdminMFAPolicy whose answer a test can change (a promotion while a session is open).
type switchPolicy struct {
	admin atomic.Bool
	err   error
	calls atomic.Int32
}

func (p *switchPolicy) RequiresAdminMFA(context.Context, uuid.UUID) (bool, error) {
	p.calls.Add(1)
	return p.admin.Load(), p.err
}

func mintToken(t *testing.T, f *mfaFakeIdP, subject, aud string, amr []string) string {
	t.Helper()
	claims := oidcClaims{AMR: amr, RegisteredClaims: jwt.RegisteredClaims{
		Issuer: f.issuer, Subject: subject, Audience: []string{aud},
		ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)), IssuedAt: jwt.NewNumericDate(time.Now()),
	}}
	token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	token.Header["kid"] = "key-1"
	raw, err := token.SignedString(f.key)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func callBearer(h http.Handler, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", "/whoami", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func TestBearerTokenMeetsTheAdministratorTwoStepRule(t *testing.T) {
	idp := newMFAFakeIdP(t)
	user := uuid.New()
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	for _, tc := range []struct {
		name   string
		mode   AdminMFAMode
		admin  bool
		policy error
		amr    []string
		want   int
	}{
		{"admin without a second factor is refused", AdminMFAEnforce, true, nil, []string{"pwd"}, http.StatusForbidden},
		{"admin without amr at all is refused", AdminMFAEnforce, true, nil, nil, http.StatusForbidden},
		{"admin with otp is accepted", AdminMFAEnforce, true, nil, []string{"pwd", "otp"}, http.StatusOK},
		{"agent without a second factor is accepted", AdminMFAEnforce, false, nil, []string{"pwd"}, http.StatusOK},
		{"policy error fails closed without a second factor", AdminMFAEnforce, false, errors.New("db down"), []string{"pwd"}, http.StatusForbidden},
		{"policy error with otp is accepted", AdminMFAEnforce, false, errors.New("db down"), []string{"otp"}, http.StatusOK},
		{"sync never refuses", AdminMFASync, true, nil, []string{"pwd"}, http.StatusOK},
		{"off never refuses", AdminMFAOff, true, nil, nil, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			policy := &switchPolicy{err: tc.policy}
			policy.admin.Store(tc.admin)
			auth, _, err := NewOIDCAuthenticator(context.Background(), idp.issuer, "omnira-web", idp.srv.Client(), fakeOIDCResolver{userID: user})
			if err != nil {
				t.Fatal(err)
			}
			auth.WithAdminMFA(tc.mode, policy)
			token := mintToken(t, idp, "idp-user-1", "omnira-web", tc.amr)
			sessions := &fakeSessionStore{sessions: map[string]uuid.UUID{}}
			// both API boundaries, and through the device wrapper main.go puts in front when the app is enabled
			for name, h := range map[string]http.Handler{
				"web":    WebMiddleware(auth, sessions)(ok),
				"api":    Middleware(auth)(ok),
				"device": WebMiddleware(NewDeviceAuthenticator(auth, nil), sessions)(ok),
			} {
				rr := callBearer(h, token)
				if rr.Code != tc.want {
					t.Fatalf("%s: status %d, want %d (%q)", name, rr.Code, tc.want, rr.Body.String())
				}
				if tc.want == http.StatusForbidden && !strings.Contains(rr.Body.String(), "admin_mfa_required") {
					t.Fatalf("%s: the refusal must carry the code admin_mfa_required: %q", name, rr.Body.String())
				}
			}
			if _, err := auth.Verify(context.Background(), token); (tc.want == http.StatusForbidden) != errors.Is(err, ErrAdminMFARequired) {
				t.Fatalf("Verify error %v", err)
			}
		})
	}
}

// A token that proves the second factor never costs a policy query; outside enforce the Bearer path never asks the policy either.
func TestBearerTwoStepRuleAsksThePolicyOnlyWhenItMatters(t *testing.T) {
	idp := newMFAFakeIdP(t)
	for _, tc := range []struct {
		mode  AdminMFAMode
		amr   []string
		calls int32
	}{
		{AdminMFAEnforce, []string{"otp"}, 0},
		{AdminMFAEnforce, []string{"pwd"}, 1},
		{AdminMFASync, []string{"pwd"}, 0},
	} {
		policy := &switchPolicy{}
		auth, _, err := NewOIDCAuthenticator(context.Background(), idp.issuer, "omnira-web", idp.srv.Client(), fakeOIDCResolver{userID: uuid.New()})
		if err != nil {
			t.Fatal(err)
		}
		auth.WithAdminMFA(tc.mode, policy)
		if _, err := auth.Verify(context.Background(), mintToken(t, idp, "idp-user-1", "omnira-web", tc.amr)); err != nil {
			t.Fatal(err)
		}
		if got := policy.calls.Load(); got != tc.calls {
			t.Fatalf("%s amr=%v: %d policy queries, want %d", tc.mode, tc.amr, got, tc.calls)
		}
	}
}

// --- native app (ADR-0022): login, every use of the access token and every refresh ---

type mobileMFARig struct {
	*mobileRig
	policy   *switchPolicy
	enroller *mfaEnroller
}

func newMobileMFARig(t *testing.T, mode AdminMFAMode) *mobileMFARig {
	t.Helper()
	store, _, newUser := deviceStoreForTest(t)
	user := newUser()
	idp := newFakeIdP(t)
	resolver := fakeOIDCResolver{userID: user}
	auth, discovery, err := NewOIDCAuthenticator(context.Background(), idp.issuer, testMobileClient, idp.srv.Client(), resolver)
	if err != nil {
		t.Fatal(err)
	}
	policy, enroller := &switchPolicy{}, &mfaEnroller{}
	h := NewMobileHandler(auth, discovery, resolver, store, idp.issuer, MobileConfig{ClientID: testMobileClient, RedirectURIs: []string{testMobileRedirect}}).
		WithAdminMFA(mode, policy, enroller)
	boundary := WebMiddleware(NewDeviceAuthenticator(nil, store).WithAdminMFA(mode, policy), &fakeSessionStore{sessions: map[string]uuid.UUID{}})
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", h.Token)
	mux.HandleFunc("POST /refresh", h.Refresh)
	mux.Handle("GET /whoami", boundary(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, _ := FromContext(r.Context())
		_ = json.NewEncoder(w).Encode(map[string]string{"user": p.UserID.String()})
	})))
	return &mobileMFARig{mobileRig: &mobileRig{idp: idp, handler: h, store: store, user: user, mux: mux}, policy: policy, enroller: enroller}
}

func TestMobileLoginOfAnAdministratorNeedsASecondFactorAndJoinsTheGroup(t *testing.T) {
	m := newMobileMFARig(t, AdminMFAEnforce)
	m.policy.admin.Store(true)

	m.idp.amr = []string{"pwd"}
	rr := m.do("POST", "/token", "", goodTokenRequest())
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "admin_mfa_required") {
		t.Fatalf("admin without a second factor: %d %q", rr.Code, rr.Body.String())
	}
	if strings.Contains(rr.Body.String(), "access_token") {
		t.Fatal("a refused login must not carry tokens")
	}
	if devices, _ := m.store.ListDevices(context.Background(), m.user, uuid.Nil); len(devices) != 0 {
		t.Fatal("a refused administrator got an installation")
	}
	if len(m.enroller.subjects) != 1 || m.enroller.subjects[0] != "idp-user-1" {
		t.Fatalf("the administrator's Keycloak account must be put in the two-step group: %v", m.enroller.subjects)
	}

	m.idp.amr = []string{"pwd", "otp"}
	pair := decodePair(t, m.do("POST", "/token", "", goodTokenRequest()))
	if who := m.do("GET", "/whoami", pair["access_token"].(string), nil); who.Code != 200 {
		t.Fatalf("admin with otp, access: %d %q", who.Code, who.Body.String())
	}
	next := decodePair(t, m.do("POST", "/refresh", "", map[string]string{"refresh_token": pair["refresh_token"].(string)}))
	if who := m.do("GET", "/whoami", next["access_token"].(string), nil); who.Code != 200 {
		t.Fatalf("admin with otp, after refresh: %d %q", who.Code, who.Body.String())
	}
}

func TestMobileSyncPutsAdministratorsInTheGroupButNeverRefuses(t *testing.T) {
	m := newMobileMFARig(t, AdminMFASync)
	m.policy.admin.Store(true)
	m.idp.amr = []string{"pwd"}
	pair := decodePair(t, m.do("POST", "/token", "", goodTokenRequest()))
	if who := m.do("GET", "/whoami", pair["access_token"].(string), nil); who.Code != 200 {
		t.Fatalf("sync access: %d", who.Code)
	}
	if len(m.enroller.subjects) != 1 {
		t.Fatalf("sync must put the administrator in the group: %v", m.enroller.subjects)
	}
}

// Someone who signs in on the app as an agent (no code) and is made an administrator afterwards: the open installation stops working at
// its next use and its next refresh, until they sign in again with the code. Made an agent again, it works again (nothing was destroyed).
func TestMobileSessionOpenedWithoutASecondFactorIsRefusedAfterAPromotion(t *testing.T) {
	m := newMobileMFARig(t, AdminMFAEnforce)
	m.idp.amr = []string{"pwd"}
	pair := decodePair(t, m.do("POST", "/token", "", goodTokenRequest()))
	access, refresh := pair["access_token"].(string), pair["refresh_token"].(string)
	if who := m.do("GET", "/whoami", access, nil); who.Code != 200 {
		t.Fatalf("agent: %d", who.Code)
	}
	if len(m.enroller.subjects) != 0 {
		t.Fatalf("an agent is never put in the group: %v", m.enroller.subjects)
	}

	m.policy.admin.Store(true) // promoted while the app is open
	who := m.do("GET", "/whoami", access, nil)
	if who.Code != http.StatusForbidden || !strings.Contains(who.Body.String(), "admin_mfa_required") {
		t.Fatalf("promoted, next use: %d %q", who.Code, who.Body.String())
	}
	rr := m.do("POST", "/refresh", "", map[string]string{"refresh_token": refresh})
	if rr.Code != http.StatusForbidden || !strings.Contains(rr.Body.String(), "admin_mfa_required") || strings.Contains(rr.Body.String(), "access_token") {
		t.Fatalf("promoted, refresh: %d %q", rr.Code, rr.Body.String())
	}

	m.policy.admin.Store(false) // the refused refresh did not spend the token
	if who := m.do("GET", "/whoami", access, nil); who.Code != 200 {
		t.Fatalf("demoted again, use: %d", who.Code)
	}
	decodePair(t, m.do("POST", "/refresh", "", map[string]string{"refresh_token": refresh}))
}
