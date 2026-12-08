package adapters

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
)

// Two-step verification for administrators (docs/ops/KEYCLOAK-2FA.md): the realm's browser flow asks the code of every member of this
// group (deploy/keycloak/configure-2fa.sh creates it with the realm role omnira-mfa-required). OMNIRA only adds members; nobody is taken
// out automatically (a former administrator keeps the code until an administrator removes them in the console: stricter, never weaker).
const mfaGroup = "omnira-mfa-required"

var errMFAGroupMissing = errors.New("keycloak: group " + mfaGroup + " not found; run deploy/keycloak/configure-2fa.sh prepare")

// RequireMFA puts the Keycloak account subject (the ID token's sub: the Keycloak user id) in the group omnira-mfa-required, so Keycloak
// asks it the code from its next sign-in. changed=false: it was already there. The provisioner's realm-management manage-users covers it.
func (k *KeycloakLogins) RequireMFA(ctx context.Context, subject string) (bool, error) {
	if subject == "" || strings.ContainsAny(subject, "/?#%") || subject == "." || subject == ".." {
		return false, errors.New("keycloak: not an account id")
	}
	gid, err := k.mfaGroupID(ctx)
	if err != nil {
		return false, err
	}
	var groups []struct {
		ID string `json:"id"`
	}
	user := "/users/" + url.PathEscape(subject)
	if err := k.call(ctx, http.MethodGet, user+"/groups?briefRepresentation=true&search="+url.QueryEscape(mfaGroup), nil, &groups); err != nil {
		return false, err
	}
	for _, g := range groups {
		if g.ID == gid {
			return false, nil
		}
	}
	if err := k.call(ctx, http.MethodPut, user+"/groups/"+url.PathEscape(gid), nil, nil); err != nil {
		k.mu.Lock()
		k.mfaGroupIDCache = "" // the group may have been recreated: look it up again next time
		k.mu.Unlock()
		return false, err
	}
	return true, nil
}

func (k *KeycloakLogins) mfaGroupID(ctx context.Context) (string, error) {
	k.mu.Lock()
	cached := k.mfaGroupIDCache
	k.mu.Unlock()
	if cached != "" {
		return cached, nil
	}
	var groups []struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Path string `json:"path"`
	}
	if err := k.call(ctx, http.MethodGet, "/groups?briefRepresentation=true&exact=true&search="+url.QueryEscape(mfaGroup), nil, &groups); err != nil {
		return "", err
	}
	for _, g := range groups {
		if g.Name == mfaGroup && g.Path == "/"+mfaGroup && g.ID != "" {
			k.mu.Lock()
			k.mfaGroupIDCache = g.ID
			k.mu.Unlock()
			return g.ID, nil
		}
	}
	return "", errMFAGroupMissing
}
