package adapters

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// fakeMFAKeycloak answers the calls RequireMFA makes: the group search, the account's groups and the join.
type fakeMFAKeycloak struct {
	mu       sync.Mutex
	groupID  string          // "" = the realm has no omnira-mfa-required group (configure-2fa.sh prepare not run)
	members  map[string]bool // account ids in the group
	accounts map[string]bool // account ids that exist
	joins    []string        // PUT paths
	searches int
}

func newFakeMFAKeycloak(t *testing.T) (*fakeMFAKeycloak, *KeycloakLogins) {
	t.Helper()
	f := &fakeMFAKeycloak{groupID: "g-mfa", members: map[string]bool{}, accounts: map[string]bool{"kc-1": true, "kc-2": true}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		p := r.URL.Path
		switch {
		case strings.HasSuffix(p, "/protocol/openid-connect/token"):
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok", "expires_in": 300})
		case r.Method == http.MethodGet && p == "/admin/realms/omnira/groups":
			f.searches++
			if r.URL.Query().Get("search") != mfaGroup || r.URL.Query().Get("exact") != "true" {
				t.Errorf("group search %q", r.URL.RawQuery)
			}
			out := []any{map[string]any{"id": "g-other", "name": mfaGroup + "-old", "path": "/" + mfaGroup + "-old"}}
			if f.groupID != "" {
				out = append(out, map[string]any{"id": f.groupID, "name": mfaGroup, "path": "/" + mfaGroup})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodGet && strings.HasSuffix(p, "/groups") && strings.HasPrefix(p, "/admin/realms/omnira/users/"):
			id := strings.TrimSuffix(strings.TrimPrefix(p, "/admin/realms/omnira/users/"), "/groups")
			if !f.accounts[id] {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			out := []any{map[string]any{"id": "g-x", "name": "other"}}
			if f.members[id] {
				out = append(out, map[string]any{"id": f.groupID, "name": mfaGroup})
			}
			_ = json.NewEncoder(w).Encode(out)
		case r.Method == http.MethodPut && strings.HasPrefix(p, "/admin/realms/omnira/users/"):
			parts := strings.Split(strings.TrimPrefix(p, "/admin/realms/omnira/users/"), "/")
			if len(parts) != 3 || parts[1] != "groups" || parts[2] != f.groupID || !f.accounts[parts[0]] {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			f.joins = append(f.joins, p)
			f.members[parts[0]] = true
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusTeapot)
		}
	}))
	t.Cleanup(srv.Close)
	return f, NewKeycloakLogins(srv.URL, "omnira", "omnira-provisioner", fakeSecret)
}

func TestRequireMFAPutsTheAccountInTheGroupOnce(t *testing.T) {
	f, k := newFakeMFAKeycloak(t)
	ctx := context.Background()
	if changed, err := k.RequireMFA(ctx, "kc-1"); err != nil || !changed {
		t.Fatalf("first RequireMFA = %v, %v; want joined", changed, err)
	}
	if changed, err := k.RequireMFA(ctx, "kc-1"); err != nil || changed {
		t.Fatalf("second RequireMFA = %v, %v; want unchanged", changed, err)
	}
	if len(f.joins) != 1 || f.joins[0] != "/admin/realms/omnira/users/kc-1/groups/g-mfa" {
		t.Fatalf("joins = %v", f.joins)
	}
	if _, err := k.RequireMFA(ctx, "kc-2"); err != nil {
		t.Fatal(err)
	}
	if f.searches != 1 {
		t.Fatalf("the group id is looked up once and kept: %d searches", f.searches)
	}
}

func TestRequireMFAFailsWithoutTheGroupOrTheAccount(t *testing.T) {
	f, k := newFakeMFAKeycloak(t)
	f.groupID = ""
	if _, err := k.RequireMFA(context.Background(), "kc-1"); err == nil || !strings.Contains(err.Error(), "configure-2fa.sh") {
		t.Fatalf("without the group the error says how to create it: %v", err)
	}
	f.groupID = "g-mfa"
	if _, err := k.RequireMFA(context.Background(), "nobody"); err == nil {
		t.Fatal("an unknown account is an error")
	}
	if _, err := k.RequireMFA(context.Background(), ""); err == nil {
		t.Fatal("an empty subject is an error")
	}
	if _, err := k.RequireMFA(context.Background(), "../kc-1"); err == nil {
		t.Fatal("a subject that is not a plain id is refused")
	}
	// the group was recreated (new id): the stale id is dropped and the next call finds the new one
	if _, err := k.RequireMFA(context.Background(), "kc-1"); err != nil {
		t.Fatal(err)
	}
	f.groupID = "g-new"
	if _, err := k.RequireMFA(context.Background(), "kc-2"); err == nil {
		t.Fatal("a join to a vanished group fails")
	}
	if changed, err := k.RequireMFA(context.Background(), "kc-2"); err != nil || !changed {
		t.Fatalf("after a failure the group is looked up again: %v, %v", changed, err)
	}
}
