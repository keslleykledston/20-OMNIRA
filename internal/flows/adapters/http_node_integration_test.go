package adapters

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	"github.com/omnira/omnira/internal/flows/application"
	"github.com/omnira/omnira/internal/flows/domain"
	"github.com/omnira/omnira/internal/flows/flowstest"
	"github.com/omnira/omnira/internal/flows/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// ADR-0019 addendum, against real PostgreSQL (RLS, column grants, SECURITY DEFINER functions) and a real HTTP server (httptest).

func newCipher(t *testing.T) *channelcrypto.AESGCM {
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	c, err := channelcrypto.NewAESGCM(key)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// addMember creates a user with the given system role in the tenant.
func addMember(t *testing.T, env *flowstest.Env, tenant uuid.UUID, role string) uuid.UUID {
	t.Helper()
	ctx := context.Background()
	u := uuid.New()
	if _, err := env.Seed.Exec(ctx, `INSERT INTO users(id, external_subject, email, status) VALUES($1,$2,$3,'active')`, u, u, u.String()+"@invalid"); err != nil {
		t.Fatal(err)
	}
	if _, err := env.Seed.Exec(ctx, `INSERT INTO memberships(tenant_id,user_id,role_id,status) SELECT $1,$2,id,'active' FROM roles WHERE key=$3 AND tenant_id IS NULL`, tenant, u, role); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = env.Seed.Exec(context.Background(), `DELETE FROM memberships WHERE user_id=$1`, u)
		_, _ = env.Seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, u)
	})
	return u
}

func call(t *testing.T, env *flowstest.Env, h *Handler, tenant, user uuid.UUID, method, path string, body any, fn http.HandlerFunc, pathVals ...string) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	rec := httptest.NewRecorder()
	// a failing handler leaves the transaction unusable; the recorder keeps the answer and the session is rolled back by the error below
	_ = platformdbSessionAs(env, tenant, user, func(ctx context.Context) error {
		r := httptest.NewRequest(method, path, &buf).WithContext(ctx)
		for i := 0; i+1 < len(pathVals); i += 2 {
			r.SetPathValue(pathVals[i], pathVals[i+1])
		}
		fn(rec, r)
		if rec.Code >= 400 {
			return errors.New("rollback")
		}
		return nil
	})
	return rec
}

func platformdbSessionAs(env *flowstest.Env, tenant, user uuid.UUID, fn func(ctx context.Context) error) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return platformdb.WithTenantSession(ctx, env.App, user, false, func(sc context.Context) error {
		return fn(withTenant(sc, tenant, user))
	})
}

func TestHTTPDestinationsAreTheAdministratorsAndStayInTheirCompany(t *testing.T) {
	env := flowstest.New(t)
	h := NewHandler(env.App, nil).WithHTTPDestinations(newCipher(t), nil)
	supervisorA := addMember(t, env, env.TenantA, "tenant_supervisor")
	base := "/api/v1/tenants/x/flow-http-destinations"

	// the administrator of A registers a destination with a credential; the answer never carries it
	rec := call(t, env, h, env.TenantA, env.UserA, "POST", base, map[string]any{"name": "ERP", "base_url": "https://erp.example.com/api", "auth_kind": "bearer", "secret": "s3cr3t-token"}, h.CreateHTTPDestination)
	if rec.Code != http.StatusCreated || strings.Contains(rec.Body.String(), "s3cr3t") {
		t.Fatalf("create: %d %s", rec.Code, rec.Body)
	}
	var created httpDestinationDTO
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	if !created.HasSecret || created.AuthKind != "bearer" {
		t.Fatalf("created: %+v", created)
	}
	var stored []byte
	if err := env.Seed.QueryRow(context.Background(), `SELECT secret_ciphertext FROM flow_http_destinations WHERE id=$1`, created.ID).Scan(&stored); err != nil || bytes.Contains(stored, []byte("s3cr3t")) {
		t.Fatalf("the secret must be stored sealed: %v", err)
	}

	// refused at save time: loopback, metadata, credentials in the URL, a port outside the list, a secret for "none"
	for _, bad := range []map[string]any{
		{"name": "x1", "base_url": "http://127.0.0.1/"}, {"name": "x2", "base_url": "http://169.254.169.254/latest"}, {"name": "x3", "base_url": "https://u:p@erp.example.com"},
		{"name": "x4", "base_url": "https://erp.example.com:6379"}, {"name": "x5", "base_url": "https://erp.example.com", "secret": "abc"}, {"name": "x6", "base_url": "https://erp.example.com", "auth_kind": "bearer"},
		{"name": "x7", "base_url": "https://2130706433/"},
	} {
		if rec := call(t, env, h, env.TenantA, env.UserA, "POST", base, bad, h.CreateHTTPDestination); rec.Code != http.StatusBadRequest {
			t.Errorf("%v: want 400, got %d %s", bad, rec.Code, rec.Body)
		}
	}

	// a person who edits flows but is not the administrator sees the list (no secret) and cannot add or change destinations
	rec = call(t, env, h, env.TenantA, supervisorA, "GET", base, nil, h.ListHTTPDestinations)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), created.ID.String()) || strings.Contains(rec.Body.String(), "s3cr3t") {
		t.Fatalf("supervisor list: %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, env, h, env.TenantA, supervisorA, "POST", base, map[string]any{"name": "mine", "base_url": "https://evil.example.com"}, h.CreateHTTPDestination); rec.Code != http.StatusForbidden {
		t.Fatalf("supervisor create: want 403, got %d", rec.Code)
	}
	if rec := call(t, env, h, env.TenantA, supervisorA, "PATCH", base+"/"+created.ID.String(), map[string]any{"base_url": "https://evil.example.com"}, h.UpdateHTTPDestination, "destination_id", created.ID.String()); rec.Code != http.StatusForbidden {
		t.Fatalf("supervisor update: want 403, got %d", rec.Code)
	}
	// and RLS says the same if the handler check were bypassed
	err := platformdbSessionAs(env, env.TenantA, supervisorA, func(ctx context.Context) error {
		_, err := platformdb.QuerierFromContext(ctx, env.App).Exec(ctx, `INSERT INTO flow_http_destinations (tenant_id, name, base_url) VALUES ($1,'rls','https://evil.example.com')`, env.TenantA)
		return err
	})
	var pe *pgconn.PgError
	if !errors.As(err, &pe) || pe.Code != "42501" {
		t.Fatalf("RLS must refuse a supervisor's insert: %v", err)
	}

	// the application role can never read the ciphertext, not even the administrator's session; nor call the worker's function
	err = platformdbSessionAs(env, env.TenantA, env.UserA, func(ctx context.Context) error {
		var b []byte
		return platformdb.QuerierFromContext(ctx, env.App).QueryRow(ctx, `SELECT secret_ciphertext FROM flow_http_destinations WHERE id=$1`, created.ID).Scan(&b)
	})
	if !errors.As(err, &pe) || pe.Code != "42501" {
		t.Fatalf("the ciphertext column must not be selectable: %v", err)
	}
	_ = platformdbSessionAs(env, env.TenantA, env.UserA, func(ctx context.Context) error {
		var n int
		if err := platformdb.QuerierFromContext(ctx, env.App).QueryRow(ctx, `SELECT count(*) FROM flow_http_destination_for_call($1,$2)`, env.TenantA, created.ID).Scan(&n); err != nil || n != 0 {
			t.Fatalf("a human session must get nothing from the worker's function: %d %v", n, err)
		}
		return nil
	})

	// company B: does not see A's destination, cannot change it, and can reuse the same name for its own
	rec = call(t, env, h, env.TenantB, env.UserB, "GET", base, nil, h.ListHTTPDestinations)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), created.ID.String()) {
		t.Fatalf("B lists A's destination: %s", rec.Body)
	}
	if rec := call(t, env, h, env.TenantB, env.UserB, "PATCH", base+"/x", map[string]any{"active": false}, h.UpdateHTTPDestination, "destination_id", created.ID.String()); rec.Code != http.StatusNotFound {
		t.Fatalf("B patches A's destination: want 404, got %d", rec.Code)
	}
	if rec := call(t, env, h, env.TenantB, env.UserB, "POST", base, map[string]any{"name": "ERP", "base_url": "https://erp-b.example.com"}, h.CreateHTTPDestination); rec.Code != http.StatusCreated {
		t.Fatalf("B creates its own: %d %s", rec.Code, rec.Body)
	}

	// changing the host without re-entering the secret is refused: a credential follows its destination
	if rec := call(t, env, h, env.TenantA, env.UserA, "PATCH", base+"/x", map[string]any{"base_url": "https://other.example.com"}, h.UpdateHTTPDestination, "destination_id", created.ID.String()); rec.Code != http.StatusBadRequest {
		t.Fatalf("host change keeping the secret: want 400, got %d %s", rec.Code, rec.Body)
	}
	if rec := call(t, env, h, env.TenantA, env.UserA, "PATCH", base+"/x", map[string]any{"name": "ERP principal"}, h.UpdateHTTPDestination, "destination_id", created.ID.String()); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"has_secret":true`) {
		t.Fatalf("rename keeps the secret: %d %s", rec.Code, rec.Body)
	}

	// a revoked membership sees nothing
	if _, err := env.Seed.Exec(context.Background(), `UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, env.TenantA, supervisorA); err != nil {
		t.Fatal(err)
	}
	if rec := call(t, env, h, env.TenantA, supervisorA, "GET", base, nil, h.ListHTTPDestinations); rec.Code != http.StatusForbidden {
		t.Fatalf("revoked member lists: want 403, got %d", rec.Code)
	}
	_ = platformdbSessionAs(env, env.TenantA, supervisorA, func(ctx context.Context) error {
		var n int
		_ = platformdb.QuerierFromContext(ctx, env.App).QueryRow(ctx, `SELECT count(*) FROM flow_http_destinations`).Scan(&n)
		if n != 0 {
			t.Fatalf("RLS: a revoked member reads %d destinations", n)
		}
		return nil
	})
}

func TestPublishingRefusesAnotherCompanysOrAnInactiveDestination(t *testing.T) {
	env := flowstest.New(t)
	ctx := context.Background()
	var destA, destB, inactiveA uuid.UUID
	_ = env.Seed.QueryRow(ctx, `INSERT INTO flow_http_destinations (tenant_id,name,base_url) VALUES ($1,'a','https://a.example.com') RETURNING id`, env.TenantA).Scan(&destA)
	_ = env.Seed.QueryRow(ctx, `INSERT INTO flow_http_destinations (tenant_id,name,base_url,active) VALUES ($1,'off','https://off.example.com',false) RETURNING id`, env.TenantA).Scan(&inactiveA)
	_ = env.Seed.QueryRow(ctx, `INSERT INTO flow_http_destinations (tenant_id,name,base_url) VALUES ($1,'b','https://b.example.com') RETURNING id`, env.TenantB).Scan(&destB)
	repo := NewPostgresFlowRepository(env.App)
	cp := application.NewControlPlane(repo, repo, nil)
	def := func(id uuid.UUID) *domain.Definition {
		d, err := domain.ParseDefinition([]byte(`{"schema_version":1,"nodes":[{"id":"t","type":"trigger"},{"id":"h","type":"http_request","config":{"destination":"` + id.String() + `","method":"GET"}},{"id":"e","type":"end"}],
		 "edges":[{"id":"1","source":"t","sourcePort":"next","target":"h"},{"id":"2","source":"h","sourcePort":"success","target":"e"},{"id":"3","source":"h","sourcePort":"error","target":"e"}]}`))
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	env.AsUser(t, env.TenantA, env.UserA, func(ctx context.Context) {
		for id, want := range map[uuid.UUID]bool{destA: true, destB: false, inactiveA: false, uuid.New(): false} {
			issues, err := cp.CheckDefinition(ctx, def(id), false)
			if err != nil {
				t.Fatal(err)
			}
			if ok := !domain.HasErrors(issues); ok != want {
				t.Errorf("destination %s: publishable=%v want %v (%+v)", id, ok, want, issues)
			}
		}
	})
}

type fakeHTTP struct {
	srv  *httptest.Server
	hits atomic.Int32
	last atomic.Value // *http.Request snapshot: method, path, query, auth
}

func newFake(t *testing.T, fn func(w http.ResponseWriter, r *http.Request)) *fakeHTTP {
	f := &fakeHTTP{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		f.last.Store(r.Clone(context.Background()))
		fn(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func TestHTTPGatewayAgainstRealPostgresAndARealServer(t *testing.T) {
	env := flowstest.New(t)
	ctx := context.Background()
	cipher := newCipher(t)
	sealed, _ := cipher.Encrypt([]byte("s3cr3t-token"))

	var bodySeen atomic.Value
	erp := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		b := new(bytes.Buffer)
		_, _ = b.ReadFrom(r.Body)
		bodySeen.Store(b.String())
		switch r.URL.Path {
		case "/api/ok/123":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"data":{"id":"C-1"}}`))
		case "/api/fail":
			w.WriteHeader(http.StatusInternalServerError)
		case "/api/slow":
			time.Sleep(2500 * time.Millisecond)
		case "/api/big":
			_, _ = w.Write(bytes.Repeat([]byte("x"), domain.MaxHTTPResponseBytes+10))
		}
	})
	inner := newFake(t, func(w http.ResponseWriter, r *http.Request) {})
	redirector := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, inner.srv.URL+"/steal", http.StatusFound)
	})
	port := func(f *fakeHTTP) string { u, _ := url.Parse(f.srv.URL); return u.Port() }
	allowedPorts := map[string]bool{port(erp): true, port(redirector): true, port(inner): true, "80": true}

	insert := func(tenant uuid.UUID, name, base, kind string, secret []byte) uuid.UUID {
		var id uuid.UUID
		if err := env.Seed.QueryRow(ctx, `INSERT INTO flow_http_destinations (tenant_id,name,base_url,auth_kind,secret_ciphertext) VALUES ($1,$2,$3,$4,$5) RETURNING id`, tenant, name, base, kind, secret).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	erpA := insert(env.TenantA, "erp", "http://erp-a.test:"+port(erp)+"/api", "bearer", sealed)
	redirA := insert(env.TenantA, "redir", "http://redir-a.test:"+port(redirector), "none", nil)
	evilA := insert(env.TenantA, "evil", "http://rebind.test", "none", nil)
	pubA := insert(env.TenantA, "pub", "http://public.test", "bearer", sealed)

	resolve := func(_ context.Context, host string) ([]net.IP, error) {
		switch host {
		case "erp-a.test", "redir-a.test":
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		case "rebind.test": // one public and one private record: refused as a whole
			return []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("10.0.0.5")}, nil
		case "public.test":
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		}
		return nil, errors.New("no such host")
	}
	// the httptest servers live on loopback: ONLY 127.0.0.1/32 is added, everything else is the production policy
	g := NewHTTPGateway(env.App, cipher, HTTPGatewayOptions{Resolve: resolve, Ports: allowedPorts, ExtraAllowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}, PerMinute: 100})
	run := uuid.New()
	do := func(tenant uuid.UUID, c ports.HTTPCall) ports.HTTPResult {
		var res ports.HTTPResult
		env.AsSystem(t, tenant, func(ctx context.Context) {
			if c.Timeout == 0 {
				c.Timeout = 5 * time.Second
			}
			c.RunID, c.NodeID = run, "h"
			var err error
			if res, err = g.CallHTTP(ctx, c); err != nil {
				t.Fatal(err)
			}
		})
		return res
	}

	// success: the credential is added by the platform, the path stays under the destination, the body is JSON
	res := do(env.TenantA, ports.HTTPCall{DestinationID: erpA, Method: "POST", Path: "/ok/123", Query: [][2]string{{"q", "a b&c"}}, Headers: [][2]string{{"X-Origem", "omnira"}}, Body: []byte(`{"a":1}`)})
	if res.Outcome != ports.HTTPSuccess || res.Status != 200 || string(res.Body) != `{"data":{"id":"C-1"}}` || res.Host != "erp-a.test" {
		t.Fatalf("success: %+v", res)
	}
	r := erp.last.Load().(*http.Request)
	if r.Header.Get("Authorization") != "Bearer s3cr3t-token" || r.URL.Query().Get("q") != "a b&c" || r.Header.Get("X-Origem") != "omnira" || r.Header.Get("Content-Type") != "application/json" || bodySeen.Load() != `{"a":1}` {
		t.Fatalf("request seen by the server: %v %v %v", r.Header, r.URL, bodySeen.Load())
	}

	for name, c := range map[string]struct {
		call    ports.HTTPCall
		outcome string
		status  int
	}{
		"500":                              {ports.HTTPCall{DestinationID: erpA, Method: "GET", Path: "/fail"}, ports.HTTPStatusError, 500},
		"timeout":                          {ports.HTTPCall{DestinationID: erpA, Method: "GET", Path: "/slow", Timeout: time.Second}, ports.HTTPTimeout, 0},
		"too large":                        {ports.HTTPCall{DestinationID: erpA, Method: "GET", Path: "/big"}, ports.HTTPTooLarge, 200},
		"redirect":                         {ports.HTTPCall{DestinationID: redirA, Method: "GET", Path: "/x"}, ports.HTTPStatusError, 302},
		"rebinding":                        {ports.HTTPCall{DestinationID: evilA, Method: "GET"}, ports.HTTPBlocked, 0},
		"clear credential to the internet": {ports.HTTPCall{DestinationID: pubA, Method: "GET"}, ports.HTTPBlocked, 0},
		"unknown destination":              {ports.HTTPCall{DestinationID: uuid.New(), Method: "GET"}, ports.HTTPUnavailable, 0},
	} {
		res := do(env.TenantA, c.call)
		if res.Outcome != c.outcome || res.Status != c.status || (c.outcome != ports.HTTPSuccess && res.Body != nil) {
			t.Errorf("%s: got %s %d (body %d bytes), want %s %d", name, res.Outcome, res.Status, len(res.Body), c.outcome, c.status)
		}
	}
	if inner.hits.Load() != 0 {
		t.Fatal("a redirect must never be followed")
	}

	// company B cannot use A's destination: same answer as an unknown one, and the server is not called
	before := erp.hits.Load()
	if res := do(env.TenantB, ports.HTTPCall{DestinationID: erpA, Method: "GET", Path: "/ok/123"}); res.Outcome != ports.HTTPUnavailable || erp.hits.Load() != before {
		t.Fatalf("B used A's destination: %+v", res)
	}

	// a deactivated destination is not called
	if _, err := env.Seed.Exec(ctx, `UPDATE flow_http_destinations SET active=false WHERE id=$1`, erpA); err != nil {
		t.Fatal(err)
	}
	if res := do(env.TenantA, ports.HTTPCall{DestinationID: erpA, Method: "GET", Path: "/ok/123"}); res.Outcome != ports.HTTPUnavailable || erp.hits.Load() != before {
		t.Fatalf("inactive destination called: %+v", res)
	}

	// the audit trail: one row per call, host/method/status/outcome; nothing else exists to hold a body or a secret
	var rows int
	var cols []string
	_ = env.Seed.QueryRow(ctx, `SELECT count(*) FROM flow_http_calls WHERE tenant_id=$1 AND flow_run_id=$2`, env.TenantA, run).Scan(&rows)
	_ = env.Seed.QueryRow(ctx, `SELECT array_agg(column_name::text ORDER BY column_name) FROM information_schema.columns WHERE table_name='flow_http_calls'`).Scan(&cols)
	if rows != 9 {
		t.Fatalf("audit rows of A: %d, want 9", rows)
	}
	if strings.Join(cols, ",") != "created_at,destination_id,duration_ms,flow_run_id,host,id,method,node_id,outcome,status_code,tenant_id" {
		t.Fatalf("audit columns changed: %v", cols)
	}
	var host, outcome string
	var status *int
	_ = env.Seed.QueryRow(ctx, `SELECT host, outcome, status_code FROM flow_http_calls WHERE tenant_id=$1 AND outcome='success'`, env.TenantA).Scan(&host, &outcome, &status)
	if host != "erp-a.test" || status == nil || *status != 200 {
		t.Fatalf("success row: %s %s %v", host, outcome, status)
	}
	var bRows int
	_ = env.Seed.QueryRow(ctx, `SELECT count(*) FROM flow_http_calls WHERE tenant_id=$1`, env.TenantB).Scan(&bRows)
	if bRows != 1 {
		t.Fatalf("B's refused call is recorded under B: %d", bRows)
	}
	// a member of B cannot read A's call records
	env.AsUser(t, env.TenantB, env.UserB, func(ctx context.Context) {
		var n int
		_ = platformdb.QuerierFromContext(ctx, env.App).QueryRow(ctx, `SELECT count(*) FROM flow_http_calls WHERE tenant_id=$1`, env.TenantA).Scan(&n)
		if n != 0 {
			t.Fatalf("B reads %d of A's call records", n)
		}
	})
}

func TestHTTPGatewayPerCompanyPerMinuteLimit(t *testing.T) {
	env := flowstest.New(t)
	ctx := context.Background()
	srv := newFake(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(`{}`)) })
	u, _ := url.Parse(srv.srv.URL)
	var destA, destB uuid.UUID
	_ = env.Seed.QueryRow(ctx, `INSERT INTO flow_http_destinations (tenant_id,name,base_url) VALUES ($1,'a',$2) RETURNING id`, env.TenantA, "http://limit.test:"+u.Port()).Scan(&destA)
	_ = env.Seed.QueryRow(ctx, `INSERT INTO flow_http_destinations (tenant_id,name,base_url) VALUES ($1,'b',$2) RETURNING id`, env.TenantB, "http://limit.test:"+u.Port()).Scan(&destB)
	loop := func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("127.0.0.1")}, nil }
	g := NewHTTPGateway(env.App, nil, HTTPGatewayOptions{PerMinute: 3, Resolve: loop, Ports: map[string]bool{u.Port(): true}, ExtraAllowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}})
	outcomes := func(tenant, dest uuid.UUID, n int) []string {
		var out []string
		for i := 0; i < n; i++ {
			env.AsSystem(t, tenant, func(ctx context.Context) {
				res, err := g.CallHTTP(ctx, ports.HTTPCall{DestinationID: dest, Method: "GET", Timeout: 5 * time.Second})
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, res.Outcome)
			})
		}
		return out
	}
	if got := strings.Join(outcomes(env.TenantA, destA, 5), ","); got != "success,success,success,rate_limited,rate_limited" {
		t.Fatalf("A: %s", got)
	}
	if got := strings.Join(outcomes(env.TenantB, destB, 1), ","); got != "success" {
		t.Fatalf("A's limit must not touch B: %s", got)
	}
	if srv.hits.Load() != 4 {
		t.Fatalf("server hits: %d", srv.hits.Load())
	}
}

// The per-minute limit is strict: N concurrent steps of one company never send more than the ceiling (the slot is reserved atomically
// before the request leaves), whatever the interleaving.
func TestHTTPGatewayPerMinuteLimitHoldsUnderConcurrency(t *testing.T) {
	env := flowstest.New(t)
	ctx := context.Background()
	srv := newFake(t, func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(300 * time.Millisecond)
		_, _ = w.Write([]byte(`{}`))
	})
	u, _ := url.Parse(srv.srv.URL)
	var dest uuid.UUID
	if err := env.Seed.QueryRow(ctx, `INSERT INTO flow_http_destinations (tenant_id,name,base_url) VALUES ($1,'a',$2) RETURNING id`, env.TenantA, "http://limit.test:"+u.Port()).Scan(&dest); err != nil {
		t.Fatal(err)
	}
	loop := func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("127.0.0.1")}, nil }
	const ceiling, n = 4, 12
	g := NewHTTPGateway(env.App, nil, HTTPGatewayOptions{PerMinute: ceiling, Resolve: loop, Ports: map[string]bool{u.Port(): true}, ExtraAllowed: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}})
	start := make(chan struct{})
	outcomes := make(chan string, n)
	for i := 0; i < n; i++ {
		go func() {
			<-start
			cctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			err := platformdb.WithSystemTenantSession(cctx, env.App, env.TenantA, func(sc context.Context) error {
				res, err := g.CallHTTP(sc, ports.HTTPCall{DestinationID: dest, Method: "GET", Timeout: 10 * time.Second})
				if err == nil {
					outcomes <- res.Outcome
				}
				return err
			})
			if err != nil {
				outcomes <- "err:" + err.Error()
			}
		}()
	}
	close(start)
	count := map[string]int{}
	for i := 0; i < n; i++ {
		count[<-outcomes]++
	}
	if srv.hits.Load() > ceiling || count[ports.HTTPSuccess] != ceiling || count[ports.HTTPRateLimited] != n-ceiling {
		t.Fatalf("ceiling %d: server hits %d, outcomes %v", ceiling, srv.hits.Load(), count)
	}
	var pending int
	_ = env.Seed.QueryRow(ctx, `SELECT count(*) FROM flow_http_calls WHERE tenant_id=$1 AND outcome='pending'`, env.TenantA).Scan(&pending)
	if pending != 0 {
		t.Fatalf("%d reservations were never finished", pending)
	}
}
