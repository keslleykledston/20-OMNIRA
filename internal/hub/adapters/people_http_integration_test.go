package adapters_test

// POST /api/v1/platform/people/{deactivate,reactivate} through the real handler and the caller's own RLS session: only a platform
// operator gets past it (uniform 404 otherwise), and the person's next request is refused.

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/hub/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
)

type recordingSignIn struct{ calls []string }

func (r *recordingSignIn) SetAccountEnabled(_ context.Context, email string, enabled bool) (bool, error) {
	r.calls = append(r.calls, map[bool]string{true: "on ", false: "off "}[enabled]+email)
	return true, nil
}

func TestPlatformPeople_OnlyAnOperatorDeactivatesAndTheSessionEnds(t *testing.T) {
	w := newWorld(t)
	idp := &recordingSignIn{}
	h, err := adapters.NewPeopleHandler(w.app, idp)
	w.must(err)
	api := newAdminAPI(t, w)
	mux := http.NewServeMux()
	shim := func(next http.HandlerFunc) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			r = r.WithContext(contextWithPrincipal(r, uuid.MustParse(r.Header.Get("X-Test-User"))))
			tenancyadapters.UserSessionMiddleware(w.app)(next).ServeHTTP(rw, r)
		})
	}
	mux.Handle("POST /api/v1/platform/people/deactivate", shim(h.Deactivate))
	mux.Handle("POST /api/v1/platform/people/reactivate", shim(h.Reactivate))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	api.srv = srv

	op := w.operator("op", true, true)
	hubAdminOnly := w.operator("hub-admin", true, false)
	victim := w.user("victim")
	email := "victim-" + victim.String()[:8] + "@example.test"
	w.exec(`UPDATE users SET email = $2 WHERE id = $1`, victim, email)
	tenantAdmin := w.user("tenant-admin")
	w.exec(`INSERT INTO memberships (tenant_id, user_id, role_id) SELECT $1, $2, id FROM roles WHERE key = 'tenant_admin' AND tenant_id IS NULL`, w.tenant["A"], tenantAdmin)
	w.directMember(victim, "A")
	sessions := authn.NewPostgresSessionStore(w.app)
	sid, err := sessions.CreateSession(w.ctx, victim, "oidc", 3600e9)
	w.must(err)

	for name, u := range map[string]uuid.UUID{"tenant_admin of the person's company": tenantAdmin, "hub admin who is not an operator": hubAdminOnly, "the person": victim} {
		if code, body, _ := api.call("POST", "/api/v1/platform/people/deactivate", u, map[string]any{"email": email}, nil); code != 404 {
			t.Errorf("%s: %d %s", name, code, body)
		}
	}
	if _, err := sessions.ResolveSession(w.ctx, sid); err != nil || len(idp.calls) != 0 {
		t.Fatal("a refused call touched the person")
	}
	if code, _, _ := api.call("POST", "/api/v1/platform/people/deactivate", op, map[string]any{"email": "nobody-" + uuid.NewString() + "@example.test"}, nil); code != 422 {
		t.Errorf("unknown e-mail: %d", code)
	}
	code, body, _ := api.call("POST", "/api/v1/platform/people/deactivate", op, map[string]any{"email": email}, nil)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	if _, err := sessions.ResolveSession(w.ctx, sid); err == nil {
		t.Fatal("the person's session still resolves after the deactivation")
	}
	if code, body, _ := api.call("POST", "/api/v1/platform/people/reactivate", op, map[string]any{"email": email}, nil); code != 200 {
		t.Fatalf("reactivate: %d %s", code, body)
	}
	if len(idp.calls) != 2 || idp.calls[0] != "off "+email || idp.calls[1] != "on "+email {
		t.Errorf("identity provider calls: %v", idp.calls)
	}
}
