package authn

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

const (
	oidcStateCookie    = "omnira_oidc_state"
	oidcVerifierCookie = "omnira_oidc_verifier"
	oidcNonceCookie    = "omnira_oidc_nonce"
	oidcReturnToCookie = "omnira_oidc_return_to"
)

// allowedOIDCReturnPath é a única forma de path que Start aceita como retorno
// pós-login além do padrão (h.postLoginURL). Sem allowlist, um return_to
// arbitrário na query vindo do navegador viraria open redirect — o servidor
// mandaria o usuário, já autenticado, para qualquer origem que o parâmetro
// apontasse.
var allowedOIDCReturnPath = regexp.MustCompile(`^/invite/[A-Za-z0-9_-]{16,}$`)

func sanitizeOIDCReturnTo(raw string) string {
	if allowedOIDCReturnPath.MatchString(raw) {
		return raw
	}
	return ""
}

type OIDCDiscovery struct {
	AuthorizationEndpoint string `json:"authorization_endpoint"`
	TokenEndpoint         string `json:"token_endpoint"`
	JWKSURI               string `json:"jwks_uri"`
	EndSessionEndpoint    string `json:"end_session_endpoint,omitempty"`
}

type OIDCIdentityResolver interface {
	// ResolveUserID takes the validated issuer and the subject: an identity is
	// the pair, never the subject alone.
	ResolveUserID(ctx context.Context, issuer, subject string) (uuid.UUID, error)
	ResolveIdentity(context.Context, string, string) (uuid.UUID, error)
	// emailVerified só é true quando o IdP afirmou explicitamente email_verified=true.
	ProvisionIdentity(ctx context.Context, issuer, subject, email, displayName string, emailVerified bool) (uuid.UUID, error)
	SessionProfile(context.Context, uuid.UUID) (SessionProfile, error)
}

type SessionProfile struct {
	User   SessionUser   `json:"user"`
	Tenant SessionTenant `json:"tenant"`
	// HubOnly is true for a person who belongs to no company of their own but to a live Service Hub: Tenant is then empty and their place is "Conversas"
	// (the instances the Hub delegated to them). It decides nothing server-side; every request is still authorized by the Hub relationship.
	HubOnly bool `json:"hub_only,omitempty"`
}

type SessionUser struct {
	ID    string `json:"id"`
	Email string `json:"email,omitempty"`
	Name  string `json:"name,omitempty"`
	// PasswordExpiresAt is no longer filled (the password lives only in Keycloak); kept so older clients keep decoding the same shape.
	PasswordExpiresAt *time.Time `json:"password_expires_at,omitempty"`
}

type SessionTenant struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type oidcClaims struct {
	Nonce string `json:"nonce,omitempty"`
	Email string `json:"email,omitempty"`
	// email_verified: bool no padrão OIDC, mas alguns IdPs enviam a string "true".
	EmailVerified any    `json:"email_verified,omitempty"`
	Name          string `json:"name,omitempty"`
	// Azp: authorized party (the OIDC client the token was issued to); the native flow requires it to be the mobile client.
	Azp        string `json:"azp,omitempty"`
	GivenName  string `json:"given_name,omitempty"`
	FamilyName string `json:"family_name,omitempty"`
	// AMR: how the person authenticated (Keycloak's AMR mapper with the references deploy/keycloak/configure-2fa.sh sets: "pwd", "otp").
	AMR []string `json:"amr,omitempty"`
	jwt.RegisteredClaims
}

// emailVerified interpreta o claim de forma estrita: só true (bool) ou "true" (string)
// contam; ausente, false ou qualquer outro valor é "não verificado".
func (c oidcClaims) emailVerified() bool {
	switch v := c.EmailVerified.(type) {
	case bool:
		return v
	case string:
		return v == "true"
	}
	return false
}

type OIDCAuthenticator struct {
	issuer   string
	audience string
	jwksURI  string
	client   *http.Client
	resolver OIDCIdentityResolver
	mu       sync.RWMutex
	keys     map[string]*rsa.PublicKey
	mfa      adminMFAGate // administrator rule on Bearer tokens (WithAdminMFA)
}

func NewOIDCAuthenticator(ctx context.Context, issuer, audience string, client *http.Client, resolver OIDCIdentityResolver) (*OIDCAuthenticator, OIDCDiscovery, error) {
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	issuer = strings.TrimRight(issuer, "/")
	var discovery OIDCDiscovery
	if err := getJSON(ctx, client, issuer+"/.well-known/openid-configuration", &discovery); err != nil {
		return nil, discovery, fmt.Errorf("oidc discovery: %w", err)
	}
	if discovery.AuthorizationEndpoint == "" || discovery.TokenEndpoint == "" || discovery.JWKSURI == "" {
		return nil, discovery, errors.New("oidc discovery is missing required endpoints")
	}
	a := &OIDCAuthenticator{issuer: issuer, audience: audience, jwksURI: discovery.JWKSURI, client: client, resolver: resolver, keys: map[string]*rsa.PublicKey{}}
	if err := a.refreshKeys(ctx); err != nil {
		return nil, discovery, err
	}
	return a, discovery, nil
}

func getJSON(ctx context.Context, client *http.Client, endpoint string, target any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("unexpected status %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(target)
}

func (a *OIDCAuthenticator) refreshKeys(ctx context.Context) error {
	var set struct {
		Keys []struct {
			KTY string `json:"kty"`
			KID string `json:"kid"`
			ALG string `json:"alg"`
			N   string `json:"n"`
			E   string `json:"e"`
		} `json:"keys"`
	}
	if err := getJSON(ctx, a.client, a.jwksURI, &set); err != nil {
		return fmt.Errorf("oidc jwks: %w", err)
	}
	keys := make(map[string]*rsa.PublicKey)
	for _, key := range set.Keys {
		if key.KTY != "RSA" || key.KID == "" || (key.ALG != "" && key.ALG != "RS256") {
			continue
		}
		n, err := base64.RawURLEncoding.DecodeString(key.N)
		if err != nil {
			continue
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(key.E)
		if err != nil || len(eBytes) == 0 || len(eBytes) > 4 {
			continue
		}
		e := 0
		for _, b := range eBytes {
			e = e<<8 | int(b)
		}
		if e < 3 {
			continue
		}
		keys[key.KID] = &rsa.PublicKey{N: new(big.Int).SetBytes(n), E: e}
	}
	if len(keys) == 0 {
		return errors.New("oidc jwks contains no usable RS256 keys")
	}
	a.mu.Lock()
	a.keys = keys
	a.mu.Unlock()
	return nil
}

func (a *OIDCAuthenticator) Verify(ctx context.Context, tokenString string) (*Principal, error) {
	principal, claims, _, err := a.verify(ctx, tokenString)
	if err != nil {
		return nil, err
	}
	principal.SecondFactor = claims.usedSecondFactor()
	if !a.mfa.passes(ctx, principal.UserID, "", principal.SecondFactor) {
		return nil, ErrAdminMFARequired
	}
	return principal, nil
}

func (a *OIDCAuthenticator) VerifyIDToken(ctx context.Context, tokenString, expectedNonce string) (*oidcClaims, time.Time, error) {
	return a.verifyIDTokenClaims(ctx, tokenString, expectedNonce)
}

// VerifyIDTokenWithClaims valida assinatura, issuer, audience, expiração e
// nonce do ID token, mas NÃO exige que a identidade (issuer, subject) já
// exista. Ela é usada pelo callback OIDC, cujo próprio propósito inclui o
// primeiro login de um usuário: resolver a identidade aqui, antes do
// callback ter a chance de chamar ProvisionIdentity, bloquearia
// permanentemente qualquer primeiro login (a identidade nunca chegaria a
// ser criada). O callback chama ProvisionIdentity com claims.Subject e usa
// o UserID que ela retorna.
func (a *OIDCAuthenticator) VerifyIDTokenWithClaims(ctx context.Context, tokenString, expectedNonce string) (*oidcClaims, time.Time, error) {
	return a.verifyIDTokenClaims(ctx, tokenString, expectedNonce)
}

func (a *OIDCAuthenticator) verifyIDTokenClaims(ctx context.Context, tokenString, expectedNonce string) (*oidcClaims, time.Time, error) {
	claims, err := a.verifyToken(ctx, tokenString)
	if err != nil {
		return nil, time.Time{}, err
	}
	if expectedNonce == "" || subtle.ConstantTimeCompare([]byte(claims.Nonce), []byte(expectedNonce)) != 1 {
		return nil, time.Time{}, errors.New("oidc nonce mismatch")
	}
	expiry := time.Time{}
	if claims.ExpiresAt != nil {
		expiry = claims.ExpiresAt.Time
	}
	return claims, expiry, nil
}

func (a *OIDCAuthenticator) verify(ctx context.Context, tokenString string) (*Principal, *oidcClaims, time.Time, error) {
	claims, err := a.verifyToken(ctx, tokenString)
	if err != nil {
		return nil, nil, time.Time{}, err
	}
	// a.issuer, not a claim: the token was just validated against it, so the
	// client cannot steer which identity is resolved.
	userID, err := a.resolver.ResolveUserID(ctx, a.issuer, claims.Subject)
	if err != nil || userID == uuid.Nil {
		return nil, nil, time.Time{}, errors.New("oidc identity is not provisioned")
	}
	expiry := time.Time{}
	if claims.ExpiresAt != nil {
		expiry = claims.ExpiresAt.Time
	}
	return &Principal{UserID: userID, Subject: claims.Subject}, claims, expiry, nil
}

// verifyToken valida apenas a assinatura, issuer, audience e expiração do
// JWT — sem resolver identidade. Compartilhada por verify() (que resolve a
// identidade em seguida, para requisições autenticadas de rotina) e por
// verifyIDTokenClaims() (que não pode exigir a identidade, ver comentário
// acima de VerifyIDTokenWithClaims).
func (a *OIDCAuthenticator) verifyToken(ctx context.Context, tokenString string) (*oidcClaims, error) {
	claims := &oidcClaims{}
	keyFunc := func(token *jwt.Token) (any, error) {
		if token.Method.Alg() != jwt.SigningMethodRS256.Alg() {
			return nil, fmt.Errorf("oidc signing algorithm %q is not allowed", token.Method.Alg())
		}
		kid, _ := token.Header["kid"].(string)
		a.mu.RLock()
		key := a.keys[kid]
		a.mu.RUnlock()
		if key == nil {
			if err := a.refreshKeys(ctx); err != nil {
				return nil, err
			}
			a.mu.RLock()
			key = a.keys[kid]
			a.mu.RUnlock()
		}
		if key == nil {
			return nil, errors.New("oidc signing key not found")
		}
		return key, nil
	}
	token, err := jwt.ParseWithClaims(tokenString, claims, keyFunc,
		jwt.WithValidMethods([]string{jwt.SigningMethodRS256.Alg()}), jwt.WithIssuer(a.issuer), jwt.WithAudience(a.audience), jwt.WithExpirationRequired())
	if err != nil {
		return nil, fmt.Errorf("invalid oidc token: %w", err)
	}
	if !token.Valid || claims.Subject == "" {
		return nil, errors.New("invalid oidc token")
	}
	return claims, nil
}

type OIDCHandler struct {
	auth         *OIDCAuthenticator
	discovery    OIDCDiscovery
	resolver     OIDCIdentityResolver
	sessionStore SessionStore
	issuer       string
	clientID     string
	clientSecret string
	redirectURL  string
	postLoginURL string
	secureCookie bool
	sessionTTL   time.Duration
	sessionMax   time.Duration
	mfa          adminMFAGate
}

func NewOIDCHandler(auth *OIDCAuthenticator, discovery OIDCDiscovery, resolver OIDCIdentityResolver, sessionStore SessionStore, issuer, clientID, clientSecret, redirectURL, postLoginURL string, secureCookie bool) *OIDCHandler {
	return &OIDCHandler{auth: auth, discovery: discovery, resolver: resolver, sessionStore: sessionStore, issuer: issuer, clientID: clientID, clientSecret: clientSecret,
		redirectURL: redirectURL, postLoginURL: postLoginURL, secureCookie: secureCookie, sessionTTL: 15 * time.Minute}
}

// WithSessionLifetime sets how long a signed-in browser session lasts: idle without use (the session store pushes the expiry on each use,
// see PostgresSessionStore.WithLifetime) and at most max after sign-in, which is also how long the cookie is kept. Non-positive values keep
// the defaults (15 minutes, no separate ceiling).
func (h *OIDCHandler) WithSessionLifetime(idle, max time.Duration) *OIDCHandler {
	if idle > 0 {
		h.sessionTTL = idle
	}
	if max > 0 {
		h.sessionMax = max
	}
	return h
}

// cookieLifetime: the browser keeps the cookie as long as the session can live; the server decides when it ends.
func (h *OIDCHandler) cookieLifetime() time.Duration {
	if h.sessionMax > h.sessionTTL {
		return h.sessionMax
	}
	return h.sessionTTL
}

func randomURLSafe(size int) (string, error) {
	b := make([]byte, size)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func (h *OIDCHandler) cookie(name, value string, maxAge int) *http.Cookie {
	return &http.Cookie{Name: name, Value: value, Path: "/", MaxAge: maxAge, HttpOnly: true, Secure: h.secureCookie, SameSite: http.SameSiteLaxMode}
}

func (h *OIDCHandler) Start(w http.ResponseWriter, r *http.Request) {
	extra := url.Values{}
	// "Trocar senha" (/settings/password): the password lives only in Keycloak, so the screen sends the person through this same sign-in
	// with Keycloak's UPDATE_PASSWORD action (application initiated action). "Verificação em duas etapas": CONFIGURE_TOTP, the same way.
	// Only these values are accepted; nothing else from the request reaches the identity provider.
	switch r.URL.Query().Get("action") {
	case "password":
		extra.Set("kc_action", "UPDATE_PASSWORD")
	case "totp":
		extra.Set("kc_action", "CONFIGURE_TOTP")
	}
	h.redirectToIdP(w, r, sanitizeOIDCReturnTo(r.URL.Query().Get("return_to")), extra)
}

// redirectToIdP starts an authorization code + PKCE sign-in: fresh state, verifier and nonce cookies, then the identity provider. returnTo
// (already sanitized) is cookied when not empty; an earlier one is left alone. extra holds only server-chosen parameters.
func (h *OIDCHandler) redirectToIdP(w http.ResponseWriter, r *http.Request, returnTo string, extra url.Values) {
	state, err := randomURLSafe(32)
	if err != nil {
		http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
		return
	}
	verifier, err := randomURLSafe(48)
	if err != nil {
		http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
		return
	}
	nonce, err := randomURLSafe(32)
	if err != nil {
		http.Error(w, "authentication unavailable", http.StatusServiceUnavailable)
		return
	}
	challenge := sha256.Sum256([]byte(verifier))
	// 1800s (30min), não 600s: um login com MFA ou um usuário buscando a senha pode
	// facilmente passar de 10 minutos na tela do IdP; visto em produção (2026-11-12)
	// um callback chegar ~29min depois do /start com os três cookies já expirados,
	// rejeitado com "invalid oidc callback" mesmo sendo um login legítimo.
	const oidcFlowCookieTTL = 1800
	for _, cookie := range []*http.Cookie{h.cookie(oidcStateCookie, state, oidcFlowCookieTTL), h.cookie(oidcVerifierCookie, verifier, oidcFlowCookieTTL), h.cookie(oidcNonceCookie, nonce, oidcFlowCookieTTL)} {
		http.SetCookie(w, cookie)
	}
	if returnTo != "" {
		http.SetCookie(w, h.cookie(oidcReturnToCookie, returnTo, oidcFlowCookieTTL))
	}
	params := url.Values{
		"response_type": {"code"}, "client_id": {h.clientID}, "redirect_uri": {h.redirectURL},
		"scope": {"openid email profile"}, "state": {state}, "nonce": {nonce},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])}, "code_challenge_method": {"S256"},
	}
	for k, v := range extra {
		params[k] = v
	}
	http.Redirect(w, r, h.discovery.AuthorizationEndpoint+"?"+params.Encode(), http.StatusFound)
}

// failCallback loga a causa técnica (nunca exposta ao navegador) e manda o usuário de volta a
// h.postLoginURL — o mesmo destino do login bem-sucedido (ex.: "/login?oidc=complete"), que o
// frontend já trata: sem sessão válida nesse endereço, ele mostra a mensagem de erro genérica em
// vez de insistir sozinho (ver Login.tsx, branch `returning=true`). Isso substitui um
// http.Error cru, que deixava a pessoa numa página de texto sem qualquer saída — era o que
// acontecia quando os cookies de state/verifier/nonce expiravam (visto em produção, 2026-11-12).
func (h *OIDCHandler) failCallback(w http.ResponseWriter, r *http.Request, logMsg string) {
	if logMsg != "" {
		log.Printf("oidc callback: %s", logMsg)
	}
	for _, name := range []string{oidcStateCookie, oidcVerifierCookie, oidcNonceCookie, oidcReturnToCookie, oidcStepUpCookie} {
		http.SetCookie(w, h.cookie(name, "", -1))
	}
	http.Redirect(w, r, h.postLoginURL, http.StatusFound)
}

func (h *OIDCHandler) Callback(w http.ResponseWriter, r *http.Request) {
	stateCookie, stateErr := r.Cookie(oidcStateCookie)
	verifierCookie, verifierErr := r.Cookie(oidcVerifierCookie)
	nonceCookie, nonceErr := r.Cookie(oidcNonceCookie)
	state := r.URL.Query().Get("state")
	code := r.URL.Query().Get("code")
	if stateErr != nil || verifierErr != nil || nonceErr != nil || code == "" || subtle.ConstantTimeCompare([]byte(state), []byte(stateCookie.Value)) != 1 {
		h.failCallback(w, r, "missing or mismatched state/verifier/nonce cookie (expired flow or replayed callback url)")
		return
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {h.redirectURL},
		"client_id": {h.clientID}, "client_secret": {h.clientSecret}, "code_verifier": {verifierCookie.Value}}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, h.discovery.TokenEndpoint, strings.NewReader(form.Encode()))
	if err != nil {
		h.failCallback(w, r, fmt.Sprintf("building token request: %v", err))
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := h.auth.client.Do(req)
	if err != nil {
		h.failCallback(w, r, fmt.Sprintf("token endpoint request failed: %v", err))
		return
	}
	defer resp.Body.Close()
	var tokens struct {
		IDToken string `json:"id_token"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tokens) != nil || tokens.IDToken == "" {
		h.failCallback(w, r, fmt.Sprintf("token endpoint returned status %d or a malformed body", resp.StatusCode))
		return
	}
	claims, expiry, err := h.auth.VerifyIDTokenWithClaims(r.Context(), tokens.IDToken, nonceCookie.Value)
	if err != nil {
		h.failCallback(w, r, fmt.Sprintf("id token verification failed: %v", err))
		return
	}
	maxAge := int(time.Until(expiry).Seconds())
	if maxAge <= 0 {
		h.failCallback(w, r, "id token already expired on arrival")
		return
	}
	displayName := claims.Name
	if displayName == "" && claims.GivenName != "" {
		displayName = claims.GivenName
		if claims.FamilyName != "" {
			displayName += " " + claims.FamilyName
		}
	}
	userID, err := h.resolver.ProvisionIdentity(r.Context(), h.issuer, claims.Subject, claims.Email, displayName, claims.emailVerified())
	if err != nil {
		// the cause (constraint names, schema, infrastructure) goes to the log, never to the browser
		h.failCallback(w, r, fmt.Sprintf("identity provisioning failed: %v", err))
		return
	}
	// Administrators sign in with a second factor (oidc_admin_mfa.go). Without it (enforce): a fresh sign-in, which Keycloak now completes
	// with the code. Two at most: an administrator with no authenticator yet registers it in the first (Keycloak's CONFIGURE_TOTP, which
	// does not count as a code in amr) and types it in the second. After that, the login screen instead of a loop.
	if !h.adminMFAPasses(r.Context(), userID, claims) {
		round := 0
		if c, err := r.Cookie(oidcStepUpCookie); err == nil {
			round, _ = strconv.Atoi(c.Value)
			if round < 1 {
				round = maxStepUps // unreadable mark: no more rounds
			}
		}
		if round >= maxStepUps {
			h.failCallback(w, r, fmt.Sprintf("administrator %s signed in without a second factor even after %d fresh sign-ins; is the realm's browser flow omnira-browser-mfa (deploy/keycloak/configure-2fa.sh enforce)?", userID, maxStepUps))
			return
		}
		http.SetCookie(w, h.cookie(oidcStepUpCookie, strconv.Itoa(round+1), 1800))
		h.redirectToIdP(w, r, "", url.Values{"prompt": {"login"}})
		return
	}

	// Create server-side session (opaque session ID, not ID Token)
	sessionID, err := h.sessionStore.CreateSession(r.Context(), userID, "oidc", h.sessionTTL)
	if err != nil {
		h.failCallback(w, r, fmt.Sprintf("session creation failed: %v", err))
		return
	}

	http.SetCookie(w, h.cookie(SessionCookieName, sessionID, int(h.cookieLifetime().Seconds())))
	// Revalidado aqui mesmo vindo de um cookie HttpOnly próprio: nunca confiar
	// cegamente num valor que atravessou um redirect externo (o IdP), mesmo
	// que o caminho normal não permita adulteração.
	redirectTo := h.postLoginURL
	if returnCookie, err := r.Cookie(oidcReturnToCookie); err == nil {
		if sanitized := sanitizeOIDCReturnTo(returnCookie.Value); sanitized != "" {
			redirectTo = sanitized
		}
	}
	for _, name := range []string{oidcStateCookie, oidcVerifierCookie, oidcNonceCookie, oidcReturnToCookie, oidcStepUpCookie} {
		http.SetCookie(w, h.cookie(name, "", -1))
	}
	http.Redirect(w, r, redirectTo, http.StatusFound)
}

func (h *OIDCHandler) Session(w http.ResponseWriter, r *http.Request) {
	principal, err := FromContext(r.Context())
	if err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	profile, err := h.resolver.SessionProfile(r.Context(), principal.UserID)
	if err != nil {
		http.Error(w, "no active tenant membership", http.StatusForbidden)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(profile)
}

func (h *OIDCHandler) Logout(w http.ResponseWriter, r *http.Request) {
	if cookie, err := r.Cookie(SessionCookieName); err == nil {
		_ = h.sessionStore.RevokeSession(r.Context(), cookie.Value)
	}
	http.SetCookie(w, h.cookie(SessionCookieName, "", -1))
	// Clearing OUR cookie is not enough: the identity provider keeps its own SSO
	// session, so the next login would silently reuse the previous account and the
	// user could never switch accounts. When the provider advertises an
	// end-session endpoint, hand the browser its address so it can end that
	// session too.
	if endSession := h.endSessionURL(); endSession != "" {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]string{"end_session_url": endSession})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// endSessionURL builds the RP-initiated logout address from server-side
// configuration only (discovery, client id and the public origin taken from the
// registered callback URL); no request value goes into it, so it cannot be used
// as an open redirect. Without an id_token_hint the provider asks the user to
// confirm, then returns to /login. Empty when the provider has no end-session
// endpoint or the callback URL has no usable origin.
func (h *OIDCHandler) endSessionURL() string {
	if h.discovery.EndSessionEndpoint == "" || h.clientID == "" {
		return ""
	}
	callback, err := url.Parse(h.redirectURL)
	if err != nil || callback.Scheme == "" || callback.Host == "" {
		return ""
	}
	endpoint, err := url.Parse(h.discovery.EndSessionEndpoint)
	if err != nil {
		return ""
	}
	q := endpoint.Query()
	q.Set("client_id", h.clientID)
	q.Set("post_logout_redirect_uri", callback.Scheme+"://"+callback.Host+"/login")
	endpoint.RawQuery = q.Encode()
	return endpoint.String()
}
