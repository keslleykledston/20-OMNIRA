package authn

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

// Two-step verification for administrators (docs/ops/KEYCLOAK-2FA.md). Keycloak asks the code of members of omnira-mfa-required; the
// callback (1) puts every administrator in that group (sync) and (2) with enforce refuses an administrator's sign-in whose token does not
// say a second factor was used (amr), sending them once through a fresh sign-in (prompt=login) that now asks the code.

type mfaFakeIdP struct {
	srv    *httptest.Server
	key    *rsa.PrivateKey
	nonce  string
	amr    []string
	issuer string
}

func newMFAFakeIdP(t *testing.T) *mfaFakeIdP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	f := &mfaFakeIdP{key: key}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(OIDCDiscovery{AuthorizationEndpoint: f.issuer + "/authorize", TokenEndpoint: f.issuer + "/token", JWKSURI: f.issuer + "/jwks"})
		case "/jwks":
			_ = json.NewEncoder(w).Encode(map[string]any{"keys": []any{map[string]any{
				"kty": "RSA", "kid": "key-1", "alg": "RS256", "n": jwkInt(key.N), "e": jwkInt(big.NewInt(int64(key.E))),
			}}})
		case "/token":
			claims := oidcClaims{Nonce: f.nonce, AMR: f.amr, RegisteredClaims: jwt.RegisteredClaims{
				Issuer: f.issuer, Subject: "kc-user-1", Audience: []string{"omnira-web"},
				ExpiresAt: jwt.NewNumericDate(time.Now().Add(time.Hour)), IssuedAt: jwt.NewNumericDate(time.Now()),
			}}
			token := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
			token.Header["kid"] = "key-1"
			raw, _ := token.SignedString(key)
			_ = json.NewEncoder(w).Encode(map[string]string{"id_token": raw})
		default:
			http.NotFound(w, r)
		}
	}))
	f.issuer = f.srv.URL
	t.Cleanup(f.srv.Close)
	return f
}

type mfaPolicy struct {
	admin bool
	err   error
}

func (p mfaPolicy) RequiresAdminMFA(context.Context, uuid.UUID) (bool, error) { return p.admin, p.err }

type mfaEnroller struct {
	subjects []string
	err      error
}

func (e *mfaEnroller) RequireMFA(_ context.Context, subject string) (bool, error) {
	e.subjects = append(e.subjects, subject)
	return e.err == nil, e.err
}

type mfaCase struct {
	h        *OIDCHandler
	idp      *mfaFakeIdP
	enroller *mfaEnroller
	sessions *fakeSessionStore
}

func newMFACase(t *testing.T, mode AdminMFAMode, policy mfaPolicy, amr []string) *mfaCase {
	t.Helper()
	idp := newMFAFakeIdP(t)
	idp.amr = amr
	resolver := &firstLoginResolver{provisionedUserID: uuid.New()}
	auth, discovery, err := NewOIDCAuthenticator(context.Background(), idp.issuer, "omnira-web", idp.srv.Client(), resolver)
	if err != nil {
		t.Fatal(err)
	}
	c := &mfaCase{idp: idp, enroller: &mfaEnroller{}, sessions: &fakeSessionStore{sessions: map[string]uuid.UUID{}}}
	c.h = NewOIDCHandler(auth, discovery, resolver, c.sessions, idp.issuer, "client", "secret", "https://app.example/api/v1/auth/oidc/callback",
		"/login?oidc=complete", true).WithAdminMFA(mode, policy, c.enroller)
	return c
}

// signIn runs start + callback; extra are cookies the browser still carries (e.g. from an earlier callback).
func (c *mfaCase) signIn(t *testing.T, startQuery string, extra ...*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	start := httptest.NewRecorder()
	c.h.Start(start, httptest.NewRequest(http.MethodGet, "https://app.example/api/v1/auth/oidc/start"+startQuery, nil))
	return c.callback(t, append(extra, start.Result().Cookies()...))
}

func (c *mfaCase) callback(t *testing.T, cookies []*http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	jar := map[string]*http.Cookie{}
	for _, ck := range cookies {
		if ck.MaxAge < 0 {
			delete(jar, ck.Name)
			continue
		}
		jar[ck.Name] = ck
	}
	c.idp.nonce = jar[oidcNonceCookie].Value
	req := httptest.NewRequest(http.MethodGet, "https://app.example/api/v1/auth/oidc/callback?code=ok&state="+url.QueryEscape(jar[oidcStateCookie].Value), nil)
	for _, ck := range jar {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	c.h.Callback(rec, req)
	return rec
}

func sessionSet(rec *httptest.ResponseRecorder) bool {
	for _, ck := range rec.Result().Cookies() {
		if ck.Name == SessionCookieName && ck.MaxAge > 0 {
			return true
		}
	}
	return false
}

func TestAdminMFAOffKeepsTheSignInAsItWas(t *testing.T) {
	c := newMFACase(t, AdminMFAOff, mfaPolicy{admin: true}, []string{"pwd"})
	rec := c.signIn(t, "")
	if rec.Code != http.StatusFound || !sessionSet(rec) || len(c.enroller.subjects) != 0 {
		t.Fatalf("off: status=%d session=%v enroller=%v", rec.Code, sessionSet(rec), c.enroller.subjects)
	}
}

func TestAdminMFASyncPutsAdministratorsInTheGroupAndSignsThemIn(t *testing.T) {
	c := newMFACase(t, AdminMFASync, mfaPolicy{admin: true}, []string{"pwd"})
	rec := c.signIn(t, "")
	if !sessionSet(rec) {
		t.Fatalf("sync never blocks a sign-in: status=%d location=%s", rec.Code, rec.Header().Get("Location"))
	}
	if len(c.enroller.subjects) != 1 || c.enroller.subjects[0] != "kc-user-1" {
		t.Fatalf("the administrator's Keycloak account (the token subject) must be put in the group: %v", c.enroller.subjects)
	}
	// not an administrator: nothing is asked of Keycloak
	c2 := newMFACase(t, AdminMFASync, mfaPolicy{admin: false}, []string{"pwd"})
	if rec := c2.signIn(t, ""); !sessionSet(rec) || len(c2.enroller.subjects) != 0 {
		t.Fatalf("sync, not an administrator: session=%v enroller=%v", sessionSet(rec), c2.enroller.subjects)
	}
	// Keycloak unreachable: the sign-in still goes through in sync (the next one will try again)
	c3 := newMFACase(t, AdminMFASync, mfaPolicy{admin: true}, []string{"pwd"})
	c3.enroller.err = errors.New("keycloak: unreachable")
	if rec := c3.signIn(t, ""); !sessionSet(rec) {
		t.Fatal("sync: an enroller failure must not block the sign-in")
	}
	c4 := newMFACase(t, AdminMFASync, mfaPolicy{err: errors.New("db down")}, []string{"pwd"})
	if rec := c4.signIn(t, ""); !sessionSet(rec) {
		t.Fatal("sync: a policy failure must not block the sign-in")
	}
}

func TestAdminMFAEnforceSendsAnAdministratorWithoutASecondFactorThroughAFreshSignInOnce(t *testing.T) {
	c := newMFACase(t, AdminMFAEnforce, mfaPolicy{admin: true}, []string{"pwd"})
	first := c.signIn(t, "?return_to=/invite/abcdefghijklmnop1234")
	if sessionSet(first) {
		t.Fatal("enforce: an administrator without a second factor must not get a session")
	}
	loc, err := url.Parse(first.Header().Get("Location"))
	if err != nil || !strings.HasPrefix(loc.String(), c.idp.issuer+"/authorize") {
		t.Fatalf("enforce: must go back to the identity provider, got %q", first.Header().Get("Location"))
	}
	if loc.Query().Get("prompt") != "login" || loc.Query().Get("code_challenge") == "" || loc.Query().Get("kc_action") != "" {
		t.Fatalf("enforce: a fresh PKCE sign-in (prompt=login) is asked, nothing else: %v", loc.Query())
	}
	if len(c.enroller.subjects) != 1 {
		t.Fatalf("the group is set before the fresh sign-in (so Keycloak asks the code): %v", c.enroller.subjects)
	}
	var stepUp, returnTo bool
	for _, ck := range first.Result().Cookies() {
		stepUp = stepUp || (ck.Name == oidcStepUpCookie && ck.MaxAge > 0)
		returnTo = returnTo || (ck.Name == oidcReturnToCookie && ck.MaxAge < 0)
	}
	if !stepUp || returnTo {
		t.Fatalf("enforce: the step-up is marked (stepUp=%v) and the invitation return is kept (cleared=%v)", stepUp, returnTo)
	}

	carry := func(rec *httptest.ResponseRecorder) []*http.Cookie {
		var out []*http.Cookie
		for _, ck := range rec.Result().Cookies() {
			if ck.MaxAge > 0 {
				out = append(out, ck)
			}
		}
		return append(out, &http.Cookie{Name: oidcReturnToCookie, Value: "/invite/abcdefghijklmnop1234"})
	}
	// Second round: the first fresh sign-in registered the authenticator (CONFIGURE_TOTP: no "otp" in amr yet) -> one more fresh sign-in.
	second := c.callback(t, carry(first))
	if sessionSet(second) || !strings.HasPrefix(second.Header().Get("Location"), c.idp.issuer+"/authorize") {
		t.Fatalf("enforce: a second fresh sign-in is allowed (to type the new code); got %d %q", second.Code, second.Header().Get("Location"))
	}
	// The identity provider still says no second factor (realm not enforcing): refused, no loop.
	third := c.callback(t, carry(second))
	if sessionSet(third) || third.Header().Get("Location") != "/login?oidc=complete" {
		t.Fatalf("enforce: after two step-ups still no second factor -> back to the login screen, no session; got %d %q", third.Code, third.Header().Get("Location"))
	}
	for _, ck := range third.Result().Cookies() {
		if ck.Name == oidcStepUpCookie && ck.MaxAge > 0 {
			t.Fatal("the step-up mark must be cleared after the refusal")
		}
	}
	forged := c.callback(t, append(carry(first), &http.Cookie{Name: oidcStepUpCookie, Value: "x"}))
	if sessionSet(forged) || forged.Header().Get("Location") != "/login?oidc=complete" {
		t.Fatalf("an unreadable step-up mark ends the rounds; got %q", forged.Header().Get("Location"))
	}
	carried := carry(first)

	// With the code: signed in, back to the invitation.
	c.idp.amr = []string{"pwd", "otp"}
	done := c.callback(t, carried)
	if !sessionSet(done) || done.Header().Get("Location") != "/invite/abcdefghijklmnop1234" {
		t.Fatalf("enforce: with otp in amr the administrator is signed in and returns to the invitation; got %d %q", done.Code, done.Header().Get("Location"))
	}
}

func TestAdminMFAEnforceLetsEverybodyElseInAndFailsClosedOnPolicyErrors(t *testing.T) {
	c := newMFACase(t, AdminMFAEnforce, mfaPolicy{admin: false}, []string{"pwd"})
	if rec := c.signIn(t, ""); !sessionSet(rec) || len(c.enroller.subjects) != 0 {
		t.Fatalf("enforce: an agent signs in with the password alone: session=%v", sessionSet(rec))
	}
	c2 := newMFACase(t, AdminMFAEnforce, mfaPolicy{admin: true}, []string{"pwd", "otp"})
	c2.enroller.err = errors.New("keycloak: unreachable")
	if rec := c2.signIn(t, ""); !sessionSet(rec) {
		t.Fatal("enforce: an administrator who used the code signs in even when the group could not be checked")
	}
	c3 := newMFACase(t, AdminMFAEnforce, mfaPolicy{err: errors.New("db down")}, []string{"pwd"})
	if rec := c3.signIn(t, ""); sessionSet(rec) {
		t.Fatal("enforce: when it cannot tell whether the person is an administrator, a sign-in without a second factor is refused")
	}
	c4 := newMFACase(t, AdminMFAEnforce, mfaPolicy{err: errors.New("db down")}, []string{"pwd", "otp"})
	if rec := c4.signIn(t, ""); !sessionSet(rec) {
		t.Fatal("enforce: a sign-in with a second factor needs no policy answer")
	}
}

func TestStartAsksKeycloakToRegisterAnAuthenticatorOnlyWhenRequested(t *testing.T) {
	h := &OIDCHandler{discovery: OIDCDiscovery{AuthorizationEndpoint: "https://idp.test/authorize"}, clientID: "client"}
	for query, want := range map[string]string{"?action=totp": "CONFIGURE_TOTP", "?action=password": "UPDATE_PASSWORD", "?action=CONFIGURE_TOTP": ""} {
		rec := httptest.NewRecorder()
		h.Start(rec, httptest.NewRequest("GET", "/api/v1/auth/oidc/start"+query, nil))
		loc, _ := url.Parse(rec.Header().Get("Location"))
		if got := loc.Query().Get("kc_action"); got != want {
			t.Errorf("start%s: kc_action=%q, want %q", query, got, want)
		}
		if loc.Query().Get("prompt") != "" {
			t.Errorf("start%s: no prompt on a normal start", query)
		}
	}
}

func TestParseAdminMFAMode(t *testing.T) {
	for in, want := range map[string]AdminMFAMode{"": AdminMFAOff, "off": AdminMFAOff, "sync": AdminMFASync, "ENFORCE": AdminMFAEnforce} {
		if got, err := ParseAdminMFAMode(in); err != nil || got != want {
			t.Errorf("ParseAdminMFAMode(%q) = %q, %v", in, got, err)
		}
	}
	if _, err := ParseAdminMFAMode("yes"); err == nil {
		t.Error("an unknown mode must be refused")
	}
}
