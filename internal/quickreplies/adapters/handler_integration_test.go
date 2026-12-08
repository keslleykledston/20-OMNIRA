package adapters

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	auditports "github.com/omnira/omnira/internal/audit/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/testhelpers"
)

// Real Postgres, runtime role under RLS (FORCE), a real tenant session per call. Tenant A is the caller; tenant B owns data that must stay apart.

type env struct {
	seed, app *pgxpool.Pool
	h         *Handler
}

func newEnv(t *testing.T) *env {
	t.Helper()
	open := func(url string) *pgxpool.Pool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		p, err := pgxpool.New(ctx, url)
		if err != nil {
			t.Fatal(err)
		}
		if err := p.Ping(ctx); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(p.Close)
		return p
	}
	owner, app := testhelpers.RequireIntegrationDatabase(t)
	e := &env{seed: open(owner), app: open(app)}
	var bypass bool
	if err := e.app.QueryRow(context.Background(), `SELECT rolsuper OR rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&bypass); err != nil || bypass {
		t.Fatalf("the application role must not bypass RLS (bypass=%v err=%v)", bypass, err)
	}
	e.h = NewHandler(e.app, auditadapters.NewPostgresAuditEventRepository(e.app))
	return e
}

func (e *env) tenant(t *testing.T) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := e.seed.Exec(context.Background(), `INSERT INTO tenants (id, legal_name, isolation_profile, status) VALUES ($1,$2,'shared_strong_isolation','active')`, id, "qr-"+id.String()[:8]); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = e.seed.Exec(context.Background(), `DELETE FROM tenants WHERE id=$1`, id) })
	return id
}

func (e *env) member(t *testing.T, tenant uuid.UUID, role string) uuid.UUID {
	t.Helper()
	u := uuid.New()
	if _, err := e.seed.Exec(context.Background(), `INSERT INTO users (id, external_subject, email, display_name, status) VALUES ($1,$2,$3,'m','active')`, u, u.String(), u.String()+"@example.com"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = e.seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, u) })
	var roleID uuid.UUID
	if err := e.seed.QueryRow(context.Background(), `SELECT id FROM roles WHERE key=$1 AND tenant_id IS NULL LIMIT 1`, role).Scan(&roleID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.seed.Exec(context.Background(), `INSERT INTO memberships (id, tenant_id, user_id, role_id, status) VALUES ($1,$2,$3,$4,'active')`, uuid.New(), tenant, u, roleID); err != nil {
		t.Fatal(err)
	}
	return u
}

func (e *env) queue(t *testing.T, tenant uuid.UUID, name string) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := e.seed.Exec(context.Background(), `INSERT INTO queues (id, tenant_id, name, mode, is_default) VALUES ($1,$2,$3,'manual',false)`, id, tenant, name); err != nil {
		t.Fatal(err)
	}
	return id
}

type reply struct {
	code int
	raw  string
}

func (r reply) item(t *testing.T) QuickReply {
	t.Helper()
	var v QuickReply
	if err := json.Unmarshal([]byte(r.raw), &v); err != nil {
		t.Fatalf("decode: %v (%s)", err, r.raw)
	}
	return v
}

func (r reply) items(t *testing.T) []QuickReply {
	t.Helper()
	var v struct {
		Items []QuickReply `json:"items"`
	}
	if err := json.Unmarshal([]byte(r.raw), &v); err != nil {
		t.Fatalf("decode: %v (%s)", err, r.raw)
	}
	return v.Items
}

func shortcuts(items []QuickReply) map[string]int {
	m := map[string]int{}
	for _, it := range items {
		m[it.Shortcut]++
	}
	return m
}

// call runs one handler as `actor` in `tenant`, inside the same kind of tenant session the middleware opens (the transaction commits on return).
func (e *env) call(t *testing.T, tenant, actor uuid.UUID, method, target string, fn http.HandlerFunc, id string, body any) reply {
	t.Helper()
	var raw []byte
	if s, ok := body.(string); ok {
		raw = []byte(s)
	} else if body != nil {
		raw, _ = json.Marshal(body)
	}
	var rec *httptest.ResponseRecorder
	err := platformdb.WithTenantSession(context.Background(), e.app, actor, false, func(sessionCtx context.Context) error {
		tc, err := tenancydomain.NewTenantContext(tenant, actor, tenancydomain.AccessSourceDirect)
		if err != nil {
			return err
		}
		req := httptest.NewRequestWithContext(tenancydomain.WithTenantContext(sessionCtx, tc), method, target, bytes.NewReader(raw))
		if id != "" {
			req.SetPathValue("quick_reply_id", id)
		}
		rec = httptest.NewRecorder()
		fn(rec, req)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return reply{rec.Code, rec.Body.String()}
}

// try runs one statement inside a savepoint, so a refusal by RLS does not abort the session's transaction.
func try(ctx context.Context, q platformdb.Querier, sql string, args ...any) (int64, error) {
	if _, err := q.Exec(ctx, "SAVEPOINT try"); err != nil {
		return 0, err
	}
	tag, err := q.Exec(ctx, sql, args...)
	if err != nil {
		_, _ = q.Exec(ctx, "ROLLBACK TO SAVEPOINT try")
		return 0, err
	}
	_, _ = q.Exec(ctx, "RELEASE SAVEPOINT try")
	return tag.RowsAffected(), nil
}

func TestQuickRepliesManageAndScope(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	admin := e.member(t, a, "tenant_admin")
	agent := e.member(t, a, "tenant_agent")
	fin := e.queue(t, a, "Financeiro")
	sup := e.queue(t, a, "Suporte")

	r := e.call(t, a, admin, "POST", "/", e.h.Create, "", map[string]any{"shortcut": "/Ola", "title": "Saudação", "body": "Olá {nome_cliente}, aqui é {nome_agente}."})
	if r.code != http.StatusCreated {
		t.Fatalf("create tenant-wide = %d %s", r.code, r.raw)
	}
	ola := r.item(t)
	if ola.Shortcut != "ola" || ola.QueueID != nil || !ola.Active {
		t.Fatalf("the shortcut is normalized (no slash, lower case) and the reply is tenant-wide and active: %+v", ola)
	}
	if r := e.call(t, a, admin, "POST", "/", e.h.Create, "", map[string]any{"shortcut": "ola", "title": "Outra", "body": "x"}); r.code != http.StatusConflict {
		t.Fatalf("same shortcut in the same scope = %d, want 409", r.code)
	}
	r = e.call(t, a, admin, "POST", "/", e.h.Create, "", map[string]any{"shortcut": "ola", "title": "Saudação financeiro", "body": "Olá, financeiro.", "queue_id": fin})
	if r.code != http.StatusCreated {
		t.Fatalf("the same shortcut for a queue is another scope = %d %s", r.code, r.raw)
	}
	if r := e.call(t, a, admin, "POST", "/", e.h.Create, "", map[string]any{"shortcut": "boleto", "title": "2ª via", "body": "Segue o link.", "queue_id": fin}); r.code != http.StatusCreated {
		t.Fatalf("create queue reply = %d %s", r.code, r.raw)
	}
	if r := e.call(t, a, admin, "POST", "/", e.h.Create, "", map[string]any{"shortcut": "reinicie", "title": "Reiniciar", "body": "Reinicie o roteador.", "queue_id": sup}); r.code != http.StatusCreated {
		t.Fatalf("create queue reply = %d %s", r.code, r.raw)
	}
	for name, body := range map[string]map[string]any{
		"bad shortcut":   {"shortcut": "com espaço", "title": "x", "body": "x"},
		"empty body":     {"shortcut": "vazio", "title": "x", "body": "   "},
		"empty title":    {"shortcut": "semtitulo", "title": "", "body": "x"},
		"unknown queue":  {"shortcut": "fila", "title": "x", "body": "x", "queue_id": uuid.New()},
		"body too large": {"shortcut": "grande", "title": "x", "body": string(bytes.Repeat([]byte("a"), 4001))},
	} {
		if r := e.call(t, a, admin, "POST", "/", e.h.Create, "", body); r.code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", name, r.code, r.raw)
		}
	}

	// whoever attends reads; the list follows the conversation's queue
	if r := e.call(t, a, agent, "GET", "/", e.h.List, "", nil); r.code != http.StatusOK || len(r.items(t)) != 4 {
		t.Fatalf("an agent reads every active reply of the company = %d %s", r.code, r.raw)
	}
	got := shortcuts(e.call(t, a, agent, "GET", "/?queue_id="+fin.String(), e.h.List, "", nil).items(t))
	if got["ola"] != 2 || got["boleto"] != 1 || got["reinicie"] != 0 {
		t.Fatalf("queue Financeiro: tenant-wide + its own, never another queue's: %v", got)
	}
	got = shortcuts(e.call(t, a, agent, "GET", "/?queue_id=none", e.h.List, "", nil).items(t))
	if len(got) != 1 || got["ola"] != 1 {
		t.Fatalf("a conversation without a queue sees only the tenant-wide replies: %v", got)
	}
	got = shortcuts(e.call(t, a, agent, "GET", "/?q=ROTEADOR", e.h.List, "", nil).items(t))
	if len(got) != 1 || got["reinicie"] != 1 {
		t.Fatalf("search looks at shortcut, title and body, case-insensitive: %v", got)
	}
	if r := e.call(t, a, agent, "GET", "/?q=%25", e.h.List, "", nil); r.code != http.StatusOK || len(r.items(t)) != 0 {
		t.Fatalf("a LIKE wildcard is a literal character: %d %s", r.code, r.raw)
	}
	if r := e.call(t, a, agent, "GET", "/?queue_id=nope", e.h.List, "", nil); r.code != http.StatusBadRequest {
		t.Fatalf("invalid queue_id = %d", r.code)
	}

	// writing needs tenant.manage: the handler refuses and the database refuses on its own
	if r := e.call(t, a, agent, "POST", "/", e.h.Create, "", map[string]any{"shortcut": "agente", "title": "x", "body": "x"}); r.code != http.StatusForbidden {
		t.Fatalf("agent create = %d, want 403", r.code)
	}
	if r := e.call(t, a, agent, "PATCH", "/", e.h.Update, ola.ID.String(), map[string]any{"body": "mudado"}); r.code != http.StatusForbidden {
		t.Fatalf("agent update = %d, want 403", r.code)
	}
	if err := platformdb.WithTenantSession(context.Background(), e.app, agent, false, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, e.app)
		if _, err := try(ctx, q, `INSERT INTO quick_replies (tenant_id, shortcut, title, body) VALUES ($1,'direto','x','x')`, a); err == nil {
			t.Error("RLS lets an agent insert a quick reply directly")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := platformdb.WithTenantSession(context.Background(), e.app, agent, false, func(ctx context.Context) error {
		n, err := try(ctx, platformdb.QuerierFromContext(ctx, e.app), `UPDATE quick_replies SET body='hack' WHERE tenant_id=$1`, a)
		if err == nil && n != 0 {
			t.Errorf("RLS lets an agent update %d quick replies directly", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// edit, move to another scope, deactivate, reactivate
	r = e.call(t, a, admin, "PATCH", "/", e.h.Update, ola.ID.String(), map[string]any{"title": "Saudação geral", "body": "Bom dia!"})
	if r.code != http.StatusOK || r.item(t).Body != "Bom dia!" || r.item(t).Title != "Saudação geral" {
		t.Fatalf("update = %d %s", r.code, r.raw)
	}
	if r := e.call(t, a, admin, "PATCH", "/", e.h.Update, ola.ID.String(), map[string]any{"queue_id": fin}); r.code != http.StatusConflict {
		t.Fatalf("moving into a scope where the shortcut exists = %d, want 409", r.code)
	}
	if r := e.call(t, a, admin, "PATCH", "/", e.h.Update, ola.ID.String(), map[string]any{"queue_id": sup}); r.code != http.StatusOK || r.item(t).QueueID == nil || *r.item(t).QueueID != sup {
		t.Fatalf("move to Suporte = %d %s", r.code, r.raw)
	}
	if r := e.call(t, a, admin, "PATCH", "/", e.h.Update, ola.ID.String(), `{"queue_id":null}`); r.code != http.StatusOK || r.item(t).QueueID != nil {
		t.Fatalf("back to the whole company = %d %s", r.code, r.raw)
	}
	if r := e.call(t, a, admin, "PATCH", "/", e.h.Update, ola.ID.String(), map[string]any{"active": false}); r.code != http.StatusOK || r.item(t).Active {
		t.Fatalf("deactivate = %d %s", r.code, r.raw)
	}
	if got := shortcuts(e.call(t, a, agent, "GET", "/?queue_id=none", e.h.List, "", nil).items(t)); len(got) != 0 {
		t.Fatalf("an inactive reply is not offered: %v", got)
	}
	if got := e.call(t, a, admin, "GET", "/?include_inactive=true", e.h.List, "", nil).items(t); len(got) != 4 {
		t.Fatalf("the management list shows the inactive ones too: %d", len(got))
	}
	if r := e.call(t, a, admin, "PATCH", "/", e.h.Update, uuid.NewString(), map[string]any{"active": true}); r.code != http.StatusNotFound {
		t.Fatalf("unknown id = %d, want 404", r.code)
	}
	var created, updated int
	_ = e.seed.QueryRow(context.Background(), `SELECT count(*) FILTER (WHERE action='quick_reply.created'), count(*) FILTER (WHERE action='quick_reply.updated') FROM audit_events WHERE tenant_id=$1`, a).Scan(&created, &updated)
	if created != 4 || updated != 4 {
		t.Fatalf("audit: created=%d updated=%d, want 4/4", created, updated)
	}
	var by uuid.UUID
	_ = e.seed.QueryRow(context.Background(), `SELECT updated_by FROM quick_replies WHERE id=$1`, ola.ID).Scan(&by)
	if by != admin {
		t.Fatalf("updated_by = %s, want the admin", by)
	}
}

func TestQuickRepliesTenantIsolationAndRevokedMembership(t *testing.T) {
	e := newEnv(t)
	a, b := e.tenant(t), e.tenant(t)
	adminA, adminB := e.member(t, a, "tenant_admin"), e.member(t, b, "tenant_admin")
	agentA := e.member(t, a, "tenant_agent")
	queueA := e.queue(t, a, "Financeiro")

	r := e.call(t, a, adminA, "POST", "/", e.h.Create, "", map[string]any{"shortcut": "segredo", "title": "Só da A", "body": "texto interno da A", "queue_id": queueA})
	if r.code != http.StatusCreated {
		t.Fatalf("create = %d %s", r.code, r.raw)
	}
	idA := r.item(t).ID

	// B never sees, edits nor points at A's data
	if got := e.call(t, b, adminB, "GET", "/?include_inactive=true", e.h.List, "", nil).items(t); len(got) != 0 {
		t.Fatalf("tenant B reads tenant A's replies: %v", got)
	}
	if r := e.call(t, b, adminB, "PATCH", "/", e.h.Update, idA.String(), map[string]any{"body": "x"}); r.code != http.StatusNotFound {
		t.Fatalf("tenant B edits A's reply = %d, want 404", r.code)
	}
	if r := e.call(t, b, adminB, "POST", "/", e.h.Create, "", map[string]any{"shortcut": "fila", "title": "x", "body": "x", "queue_id": queueA}); r.code != http.StatusBadRequest {
		t.Fatalf("tenant B uses A's queue = %d, want 400", r.code)
	}
	// an administrator of A acting in B (no membership there) is nobody: reads nothing, writes nothing
	if got := e.call(t, b, adminA, "GET", "/", e.h.List, "", nil).items(t); len(got) != 0 {
		t.Fatalf("a non-member reads B: %v", got)
	}
	if r := e.call(t, b, adminA, "POST", "/", e.h.Create, "", map[string]any{"shortcut": "intruso", "title": "x", "body": "x"}); r.code != http.StatusForbidden {
		t.Fatalf("a non-member writes in B = %d, want 403", r.code)
	}
	// raw SQL as B's admin against A's row, and inserting a row for A
	if err := platformdb.WithTenantSession(context.Background(), e.app, adminB, false, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, e.app)
		n, err := try(ctx, q, `UPDATE quick_replies SET body='hack' WHERE id=$1`, idA)
		if err == nil && n != 0 {
			t.Error("B's admin updated A's reply through SQL")
		}
		if _, err := try(ctx, q, `INSERT INTO quick_replies (tenant_id, shortcut, title, body) VALUES ($1,'plantado','x','x')`, a); err == nil {
			t.Error("B's admin planted a reply in A")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// membership revoked: the same person reads nothing and writes nothing
	if got := e.call(t, a, agentA, "GET", "/", e.h.List, "", nil).items(t); len(got) != 1 {
		t.Fatalf("active agent reads A: %d", len(got))
	}
	if _, err := e.seed.Exec(context.Background(), `UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id IN ($2,$3)`, a, agentA, adminA); err != nil {
		t.Fatal(err)
	}
	if got := e.call(t, a, agentA, "GET", "/", e.h.List, "", nil).items(t); len(got) != 0 {
		t.Fatalf("revoked agent still reads: %d", len(got))
	}
	if r := e.call(t, a, adminA, "PATCH", "/", e.h.Update, idA.String(), map[string]any{"body": "x"}); r.code != http.StatusForbidden {
		t.Fatalf("revoked admin updates = %d, want 403", r.code)
	}
	var body string
	_ = e.seed.QueryRow(context.Background(), `SELECT body FROM quick_replies WHERE id=$1`, idA).Scan(&body)
	if body != "texto interno da A" {
		t.Fatalf("A's reply changed: %q", body)
	}
}

func (e *env) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := e.seed.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// ADR-0043 S3: with the company's sector scope on, a person without conversation.read_all_queues reads only the replies of the queues they are an ACTIVE
// member of (plus the company-wide ones); tenant.manage (the management screen) and conversation.read_all_queues see all.
func TestQuickRepliesFollowTheSectorScope(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	admin := e.member(t, a, "tenant_admin")
	agent := e.member(t, a, "tenant_agent")
	fin, sup := e.queue(t, a, "Financeiro"), e.queue(t, a, "Suporte")
	e.exec(t, `INSERT INTO queue_members(tenant_id,queue_id,user_id,active) VALUES($1,$2,$3,true)`, a, fin, agent)
	for _, b := range []map[string]any{
		{"shortcut": "ola", "title": "t", "body": "b"},
		{"shortcut": "fin", "title": "t", "body": "b", "queue_id": fin},
		{"shortcut": "sup", "title": "t", "body": "b", "queue_id": sup},
	} {
		if r := e.call(t, a, admin, "POST", "/", e.h.Create, "", b); r.code != http.StatusCreated {
			t.Fatalf("create = %d %s", r.code, r.raw)
		}
	}
	if got := shortcuts(e.call(t, a, agent, "GET", "/", e.h.List, "", nil).items(t)); len(got) != 3 {
		t.Fatalf("scope off: the agent reads all: %v", got)
	}
	e.exec(t, `INSERT INTO tenant_entitlements(tenant_id,capability,enabled) VALUES($1,'sector_scope',true)`, a)
	got := shortcuts(e.call(t, a, agent, "GET", "/", e.h.List, "", nil).items(t))
	if len(got) != 2 || got["ola"] != 1 || got["fin"] != 1 {
		t.Fatalf("scope on: company-wide + own queue only: %v", got)
	}
	if got := shortcuts(e.call(t, a, agent, "GET", "/?queue_id="+sup.String(), e.h.List, "", nil).items(t)); len(got) != 1 || got["ola"] != 1 {
		t.Fatalf("asking for another queue gives only the company's: %v", got)
	}
	e.exec(t, `UPDATE queue_members SET active=false WHERE tenant_id=$1 AND user_id=$2`, a, agent)
	if got := shortcuts(e.call(t, a, agent, "GET", "/", e.h.List, "", nil).items(t)); len(got) != 1 || got["ola"] != 1 {
		t.Fatalf("inactive queue membership: %v", got)
	}
	if got := e.call(t, a, admin, "GET", "/?include_inactive=true", e.h.List, "", nil).items(t); len(got) != 3 {
		t.Fatalf("the manager sees all: %d", len(got))
	}
}

// A queue is deleted for real (queues_http.go); its replies must neither vanish nor become company-wide: the delete is refused while any reply points at it.
func TestDeletingAQueueWithQuickRepliesIsRefused(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	admin := e.member(t, a, "tenant_admin")
	fin := e.queue(t, a, "Financeiro")
	r := e.call(t, a, admin, "POST", "/", e.h.Create, "", map[string]any{"shortcut": "fin", "title": "t", "body": "b", "queue_id": fin})
	if r.code != http.StatusCreated {
		t.Fatalf("create = %d", r.code)
	}
	queues := tenancyadapters.NewQueuesHandler(e.app, nil)
	var rec *httptest.ResponseRecorder
	if err := platformdb.WithTenantSession(context.Background(), e.app, admin, false, func(ctx context.Context) error {
		tc, _ := tenancydomain.NewTenantContext(a, admin, tenancydomain.AccessSourceDirect)
		req := httptest.NewRequestWithContext(tenancydomain.WithTenantContext(ctx, tc), "DELETE", "/", nil)
		req.SetPathValue("queue_id", fin.String())
		rec = httptest.NewRecorder()
		queues.Delete(rec, req)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if rec.Code != http.StatusConflict {
		t.Fatalf("delete a queue with quick replies = %d %s, want 409", rec.Code, rec.Body.String())
	}
	if _, err := e.seed.Exec(context.Background(), `DELETE FROM queues WHERE id=$1`, fin); err == nil {
		t.Fatal("the database let the queue go with its quick replies")
	}
	var n int
	_ = e.seed.QueryRow(context.Background(), `SELECT count(*) FROM quick_replies WHERE queue_id=$1`, fin).Scan(&n)
	if n != 1 {
		t.Fatalf("reply lost or moved: %d", n)
	}
}

type failingAudit struct {
	auditports.AuditEventRepository
} // only Store is called

func (failingAudit) Store(context.Context, *auditdomain.AuditEvent) error {
	return errors.New("audit down")
}

// No success without its audit trail: the write and the audit are one unit.
func TestAQuickReplyIsNotWrittenWhenItsAuditFails(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	admin := e.member(t, a, "tenant_admin")
	ok := e.call(t, a, admin, "POST", "/", e.h.Create, "", map[string]any{"shortcut": "ola", "title": "t", "body": "antes"}).item(t)
	broken := NewHandler(e.app, failingAudit{})
	if r := e.call(t, a, admin, "POST", "/", broken.Create, "", map[string]any{"shortcut": "nova", "title": "t", "body": "b"}); r.code != http.StatusInternalServerError {
		t.Fatalf("create with the audit down = %d, want 500", r.code)
	}
	if r := e.call(t, a, admin, "PATCH", "/", broken.Update, ok.ID.String(), map[string]any{"body": "depois"}); r.code != http.StatusInternalServerError {
		t.Fatalf("update with the audit down = %d, want 500", r.code)
	}
	var n int
	var body string
	_ = e.seed.QueryRow(context.Background(), `SELECT count(*), max(body) FROM quick_replies WHERE tenant_id=$1`, a).Scan(&n, &body)
	if n != 1 || body != "antes" {
		t.Fatalf("a write without audit stayed: n=%d body=%q", n, body)
	}
}

// A retried create (same shortcut, scope, title and body) answers the existing reply instead of a conflict; a different body is still a conflict.
func TestARetriedCreateReturnsTheSameReply(t *testing.T) {
	e := newEnv(t)
	a := e.tenant(t)
	admin := e.member(t, a, "tenant_admin")
	body := map[string]any{"shortcut": "/Ola", "title": " Saudação ", "body": "Bom dia"}
	first := e.call(t, a, admin, "POST", "/", e.h.Create, "", body)
	again := e.call(t, a, admin, "POST", "/", e.h.Create, "", body)
	if first.code != http.StatusCreated || again.code != http.StatusOK || again.item(t).ID != first.item(t).ID {
		t.Fatalf("retry: %d %d %s", first.code, again.code, again.raw)
	}
	if r := e.call(t, a, admin, "POST", "/", e.h.Create, "", map[string]any{"shortcut": "ola", "title": "Saudação", "body": "Boa tarde"}); r.code != http.StatusConflict {
		t.Fatalf("same shortcut, other text = %d, want 409", r.code)
	}
	var created int
	_ = e.seed.QueryRow(context.Background(), `SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='quick_reply.created'`, a).Scan(&created)
	if created != 1 {
		t.Fatalf("a retry is not a second creation: %d", created)
	}
}
