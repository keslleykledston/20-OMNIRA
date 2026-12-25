package adapters_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	grouptriageadapters "github.com/omnira/omnira/internal/grouptriage/adapters"
	grouptriageapplication "github.com/omnira/omnira/internal/grouptriage/application"
	grouptriagedomain "github.com/omnira/omnira/internal/grouptriage/domain"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/sessionctx"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

// group-operations F3 (P04/P06): the read cursor per agent, the reply obligation of a group, the window with every exception, the aggregates and the capabilities,
// on a real PostgreSQL, through the same middleware the routes use (membership, RLS, tenant context).

type f3Env struct {
	*viewsEnv
	h *inboxadapters.InboxAPIHandler
}

func newF3Env(t *testing.T, clock time.Time) *f3Env {
	e := &f3Env{viewsEnv: newViewsEnv(t, clock)}
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(e.app), tenancyadapters.NewPostgresTenantRepository(e.app))
	session := tenancyadapters.AuthorizationMiddleware(e.app, authz)
	h := inboxadapters.NewInboxAPIHandler(e.app).WithGroupConversations(true).WithClock(func() time.Time { return e.clock })
	e.h = h
	triage := grouptriageadapters.NewHandler(grouptriageapplication.NewService(grouptriageadapters.NewStore(e.app), auditadapters.NewPostgresAuditEventRepository(e.app)))
	const c = "/api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}"
	e.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}", session(http.HandlerFunc(h.GetConversation)))
	e.mux.Handle("POST "+c+"/read", session(http.HandlerFunc(h.MarkRead)))
	e.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/counts", session(http.HandlerFunc(h.Counts)))
	e.mux.Handle("GET "+c+"/reply-obligations", session(http.HandlerFunc(triage.List)))
	e.mux.Handle("POST "+c+"/reply-obligations", session(http.HandlerFunc(triage.Create)))
	e.mux.Handle("POST "+c+"/reply-obligations/{obligation_id}/resolve", session(http.HandlerFunc(triage.Resolve)))
	e.mux.Handle("POST "+c+"/reply-obligations/{obligation_id}/dismiss", session(http.HandlerFunc(triage.Dismiss)))
	e.mux.Handle("POST "+c+"/reply-obligations/{obligation_id}/reopen", session(http.HandlerFunc(triage.Reopen)))
	e.mux.Handle("PATCH "+c+"/reply-obligations/{obligation_id}", session(http.HandlerFunc(triage.Update)))
	return e
}

func (e *f3Env) flags(tenant uuid.UUID, keys ...string) {
	for _, k := range []string{"inbox_group_views", "group_reply_obligations", "group_lifecycle_policy", "group_case_subjects"} {
		on := false
		for _, want := range keys {
			on = on || want == k
		}
		// the harness turns the switch ON one window before its clock (see viewsEnv.flag): the unread baseline of a person without a cursor is that instant (C1)
		e.exec(`INSERT INTO tenant_entitlements(tenant_id,capability,enabled,updated_at) VALUES($1,$2,$3,$4) ON CONFLICT (tenant_id,capability) DO UPDATE SET enabled=EXCLUDED.enabled, updated_at=EXCLUDED.updated_at`,
			tenant, k, on, e.clock.Add(-inboxadapters.DefaultGroupWindow))
	}
}

// call runs a request as `user` and returns the status and the raw body.
func (e *f3Env) call(user uuid.UUID, method, path string, body any) (int, []byte) {
	e.t.Helper()
	var rd *bytes.Reader
	switch b := body.(type) {
	case nil:
		rd = bytes.NewReader(nil)
	case string:
		rd = bytes.NewReader([]byte(b))
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			e.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	req = req.WithContext(authn.WithPrincipal(req.Context(), &authn.Principal{UserID: user, Subject: user.String()}))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func base(tenant uuid.UUID) string { return "/api/v1/tenants/" + tenant.String() + "/inbox" }

type listRow struct {
	ID           string `json:"id"`
	UnreadCount  *int   `json:"unread_count"`
	UnreadCapped bool   `json:"unread_capped"`
	Capabilities *struct {
		CanClaim         bool `json:"can_claim"`
		CanTransfer      bool `json:"can_transfer"`
		CanFinalize      bool `json:"can_finalize"`
		SessionLifecycle bool `json:"session_lifecycle"`
		CanTriage        bool `json:"can_triage"`
		ERPEnabled       bool `json:"erp_enabled"`
	} `json:"capabilities"`
}

func (e *f3Env) rows(tenant, user uuid.UUID, query string) (map[string]listRow, []string, bool) {
	e.t.Helper()
	code, body := e.call(user, "GET", base(tenant)+"/conversations"+query, nil)
	if code != 200 {
		e.t.Fatalf("list %q = %d %s", query, code, body)
	}
	var page struct {
		Items        []listRow `json:"items"`
		ViewsEnabled *bool     `json:"views_enabled"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		e.t.Fatal(err)
	}
	m, order := map[string]listRow{}, []string{}
	for _, it := range page.Items {
		m[it.ID] = it
		order = append(order, it.ID)
	}
	if page.ViewsEnabled == nil {
		e.t.Fatalf("views_enabled missing from %s", body)
	}
	return m, order, *page.ViewsEnabled
}

func (e *f3Env) unread(tenant, user, conv uuid.UUID) int {
	e.t.Helper()
	m, _, _ := e.rows(tenant, user, "?view=group")
	r, ok := m[conv.String()]
	if !ok || r.UnreadCount == nil {
		e.t.Fatalf("conversation %s without unread_count in %v", conv, m)
	}
	return *r.UnreadCount
}

func (e *f3Env) markRead(tenant, user, conv, msg uuid.UUID) (int, map[string]any) {
	code, body := e.call(user, "POST", base(tenant)+"/conversations/"+conv.String()+"/read", map[string]any{"up_to_message_id": msg})
	var out map[string]any
	_ = json.Unmarshal(body, &out)
	return code, out
}

type obl struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Version int    `json:"version"`
	Origin  string `json:"origin_message_id"`
	Closed  string `json:"closed_by_user_id"`
	Created string `json:"created_by_user_id"`
	Case    string `json:"service_case_id"`
	Assign  string `json:"assigned_user_id"`
}

func (e *f3Env) createObl(tenant, user, conv, msg uuid.UUID, extra map[string]any) (int, obl) {
	e.t.Helper()
	body := map[string]any{"origin_message_id": msg}
	for k, v := range extra {
		body[k] = v
	}
	code, raw := e.call(user, "POST", base(tenant)+"/conversations/"+conv.String()+"/reply-obligations", body)
	var o obl
	_ = json.Unmarshal(raw, &o)
	return code, o
}

func (e *f3Env) oblCmd(tenant, user, conv uuid.UUID, id string, cmd string, version int) (int, obl) {
	e.t.Helper()
	code, raw := e.call(user, "POST", base(tenant)+"/conversations/"+conv.String()+"/reply-obligations/"+id+"/"+cmd, map[string]any{"version": version})
	var o obl
	_ = json.Unmarshal(raw, &o)
	return code, o
}

func (e *f3Env) oblCount(sql string, args ...any) int {
	var n int
	if err := e.seed.QueryRow(e.ctx, sql, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func ids(m map[string]listRow) string {
	var s []string
	for k := range m {
		s = append(s, k[:8])
	}
	return strings.Join(s, ",")
}

// Ana reads, Bruno keeps his own cursor; reading resolves nothing and moves nothing of another conversation or person; the cursor never regresses; it is typed to its conversation.
func TestF3_ReadCursorIsPerAgent(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF3Env(t, now)
	tenant, other := e.tenant(), e.tenant()
	ana, bruno := e.member(tenant, "tenant_admin"), e.member(tenant, "tenant_agent")
	e.flags(tenant, "inbox_group_views", "group_reply_obligations")
	conn := e.connection(tenant)
	g1, g2 := e.group(tenant, conn.ID, "G1"), e.group(tenant, conn.ID, "G2")
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	m1 := e.msg(tenant, g1, "inbound", "text", ago(3*time.Hour))
	m2 := e.msg(tenant, g1, "inbound", "text", ago(2*time.Hour))
	m3 := e.msg(tenant, g1, "inbound", "text", ago(time.Hour))
	e.msg(tenant, g1, "outbound", "text", ago(30*time.Minute)) // ours: never unread
	e.msg(tenant, g1, "inbound", "text", ago(40*time.Hour))    // before the baseline and before any cursor: the old backlog does not count
	g2m := e.msg(tenant, g2, "inbound", "text", ago(time.Hour))
	e.exec(`INSERT INTO messages(tenant_id,conversation_id,direction,message_type,body,status,private,sent_by_user_id,created_at) VALUES($1,$2,'outbound','text','nota','noted',true,$3,$4)`, tenant, g1, ana, ago(10*time.Minute))

	if a, b := e.unread(tenant, ana, g1), e.unread(tenant, bruno, g1); a != 3 || b != 3 {
		t.Fatalf("before any reading: Ana %d, Bruno %d, want 3 and 3 (the 40h backlog, our reply and the private note do not count)", a, b)
	}
	// an obligation is open; reading must not touch it
	code, o := e.createObl(tenant, ana, g1, m2, nil)
	if code != 201 || o.Status != "open" || o.Created != ana.String() {
		t.Fatalf("create = %d %+v", code, o)
	}

	if code, r := e.markRead(tenant, ana, g1, m2); code != 200 || r["advanced"] != true {
		t.Fatalf("Ana reads up to m2: %d %v", code, r)
	}
	if a, b := e.unread(tenant, ana, g1), e.unread(tenant, bruno, g1); a != 1 || b != 3 {
		t.Fatalf("after Ana's reading: Ana %d (want 1), Bruno %d (want 3: his cursor is his own)", a, b)
	}
	if e.unread(tenant, ana, g2) != 1 {
		t.Fatalf("Ana's reading of G1 moved G2's counter")
	}
	// never regresses; the same message again is a no-op too
	for _, back := range []uuid.UUID{m1, m2} {
		if code, r := e.markRead(tenant, ana, g1, back); code != 200 || r["advanced"] != false || r["last_read_message_id"] != m2.String() {
			t.Fatalf("an older or equal message moved the cursor: %d %v", code, r)
		}
	}
	if e.unread(tenant, ana, g1) != 1 {
		t.Fatal("the cursor regressed")
	}
	// Bruno reads everything: Ana keeps hers
	if code, _ := e.markRead(tenant, bruno, g1, m3); code != 200 {
		t.Fatal("Bruno read")
	}
	if a, b := e.unread(tenant, ana, g1), e.unread(tenant, bruno, g1); a != 1 || b != 0 {
		t.Fatalf("Ana %d, Bruno %d, want 1 and 0", a, b)
	}
	// reading resolved nothing
	if n := e.oblCount(`SELECT count(*) FROM group_reply_obligations WHERE tenant_id=$1 AND status='open'`, tenant); n != 1 {
		t.Fatalf("reading changed the obligation: %d open", n)
	}
	// a message of another conversation, a private note, an unknown message and another company's message: 404, nothing written
	if code, _ := e.markRead(tenant, ana, g1, g2m); code != 404 {
		t.Fatalf("message of another conversation = %d", code)
	}
	var note uuid.UUID
	if err := e.seed.QueryRow(e.ctx, `SELECT id FROM messages WHERE tenant_id=$1 AND private LIMIT 1`, tenant).Scan(&note); err != nil {
		t.Fatal(err)
	}
	if code, _ := e.markRead(tenant, ana, g1, note); code != 404 {
		t.Fatalf("private note = %d", code)
	}
	if code, _ := e.markRead(tenant, ana, g1, uuid.New()); code != 404 {
		t.Fatalf("unknown message = %d", code)
	}
	connB := e.connection(other)
	gB := e.group(other, connB.ID, "GB")
	mB := e.msg(other, gB, "inbound", "text", ago(time.Hour))
	if code, _ := e.markRead(tenant, ana, gB, mB); code != 404 {
		t.Fatalf("another company's conversation = %d, want 404", code)
	}
	if n := e.oblCount(`SELECT count(*) FROM conversation_read_cursors WHERE tenant_id=$1`, other); n != 0 {
		t.Fatalf("a cursor was written in the other company: %d", n)
	}
	// the database itself refuses a regression, a foreign message and somebody else's cursor
	if _, err := e.seed.Exec(e.ctx, `UPDATE conversation_read_cursors SET last_read_message_id=$3 WHERE tenant_id=$1 AND conversation_id=$2 AND user_id=$4`, tenant, g1, m1, ana); err == nil {
		t.Fatal("the database let a cursor move back")
	}
	if _, err := e.seed.Exec(e.ctx, `UPDATE conversation_read_cursors SET last_read_message_id=$3 WHERE tenant_id=$1 AND conversation_id=$2 AND user_id=$4`, tenant, g1, g2m, ana); err == nil {
		t.Fatal("the database accepted a message of another conversation")
	}

	// cap: more than 99 unread is "99" with the flag
	for i := 0; i < 105; i++ {
		e.msg(tenant, g2, "inbound", "text", ago(30*time.Minute+time.Duration(i)*time.Second))
	}
	m, _, _ := e.rows(tenant, bruno, "?view=group")
	if r := m[g2.String()]; r.UnreadCount == nil || *r.UnreadCount != 99 || !r.UnreadCapped {
		t.Fatalf("cap: %+v", r)
	}
}

// With the switch OFF nothing is written, nothing is added to the list but the additive fields, and the commands answer 403.
func TestF3_FlagOffIsTheOldBehaviour(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF3Env(t, now)
	tenant := e.tenant()
	ana := e.member(tenant, "tenant_admin")
	conn := e.connection(tenant)
	g := e.group(tenant, conn.ID, "G")
	i := e.indiv(tenant, "I")
	m := e.msg(tenant, g, "inbound", "text", now.Add(-time.Hour))
	e.msg(tenant, i, "inbound", "text", now.Add(-time.Hour))
	rows, order, views := e.rows(tenant, ana, "")
	if views || len(order) != 2 {
		t.Fatalf("views_enabled=%v rows=%v", views, order)
	}
	for id, r := range rows {
		if r.UnreadCount != nil {
			t.Fatalf("%s carries unread_count with the switch off", id)
		}
		c := r.Capabilities
		if c == nil || !c.CanClaim || !c.CanTransfer || !c.CanFinalize || !c.SessionLifecycle || c.CanTriage {
			t.Fatalf("%s capabilities with the switches off: %+v", id, c)
		}
	}
	if !rows[i.String()].Capabilities.ERPEnabled || rows[g.String()].Capabilities.ERPEnabled {
		t.Fatalf("erp_enabled: individual %v, group without company %v", rows[i.String()].Capabilities.ERPEnabled, rows[g.String()].Capabilities.ERPEnabled)
	}
	if code, _ := e.markRead(tenant, ana, g, m); code != 403 {
		t.Fatalf("read with the switch off = %d, want 403", code)
	}
	if code, _ := e.createObl(tenant, ana, g, m, nil); code != 403 {
		t.Fatalf("create with the switch off = %d, want 403", code)
	}
	if n := e.oblCount(`SELECT (SELECT count(*) FROM conversation_read_cursors WHERE tenant_id=$1) + (SELECT count(*) FROM group_reply_obligations WHERE tenant_id=$1)`, tenant); n != 0 {
		t.Fatalf("%d rows written with the switch off", n)
	}
	code, body := e.call(ana, "GET", base(tenant)+"/counts", nil)
	var c struct {
		Views map[string]struct {
			U int `json:"unread_conversations"`
			O int `json:"open_reply_obligation_groups"`
		}
	}
	if code != 200 || json.Unmarshal(body, &c) != nil || c.Views["all"].U != 0 || c.Views["group"].O != 0 {
		t.Fatalf("counts with the switch off: %d %s", code, body)
	}
	// views on, obligations still off: the F2 pendency (customers wrote last) still keeps an old group in Todos, and now unread is a reason too
	e.flags(tenant, "inbox_group_views")
	old := e.group(tenant, conn.ID, "Velho")
	e.msg(tenant, old, "inbound", "text", now.Add(-30*time.Hour))
	if _, order, _ := e.rows(tenant, ana, "?view=all"); !has(order, old.String()) {
		t.Fatalf("with obligations off the F2 pendency must still keep the group in Todos: %v", order)
	}
	if code, _ := e.createObl(tenant, ana, g, m, nil); code != 403 {
		t.Fatalf("obligations off: create = %d", code)
	}
}

func has(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// Scenario 2 and 3 of the pack, on the window: an old group with an obligation / unread stays in Todos and leaves after resolve + read; an open ticket without pendency does not
// force it in; the customers' last message alone is not a reason once obligations are on; answering topic X leaves the obligation on topic Y; nothing is automatic.
func TestF3_WindowKeepsEveryPendencyAndNothingIsAutomatic(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF3Env(t, now)
	tenant := e.tenant()
	ana, bruno := e.member(tenant, "tenant_admin"), e.member(tenant, "tenant_agent")
	e.flags(tenant, "inbox_group_views", "group_reply_obligations")
	conn := e.connection(tenant)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	g1 := e.group(tenant, conn.ID, "G1") // 25h, two topics A and B
	g2 := e.group(tenant, conn.ID, "G2") // 48h, open ticket, nothing pending
	g3 := e.group(tenant, conn.ID, "G3") // 30h, the customers wrote last, nobody marked anything
	i1 := e.indiv(tenant, "I1")          // 48h individual: always in
	a := e.msg(tenant, g1, "inbound", "text", ago(26*time.Hour))
	b := e.msg(tenant, g1, "inbound", "text", ago(25*time.Hour+30*time.Minute))
	e.msg(tenant, g1, "outbound", "text", ago(25*time.Hour)) // the team answers A in the group
	e.msg(tenant, g2, "outbound", "text", ago(48*time.Hour))
	e.exec(`INSERT INTO tickets(tenant_id,conversation_id,status,priority) VALUES($1,$2,'open','low')`, tenant, g2)
	e.msg(tenant, g3, "inbound", "text", ago(30*time.Hour))
	e.msg(tenant, i1, "outbound", "text", ago(48*time.Hour))
	// greetings and chatter create nothing by themselves
	e.msg(tenant, g1, "inbound", "text", ago(25*time.Hour+10*time.Minute))
	if n := e.oblCount(`SELECT count(*) FROM group_reply_obligations WHERE tenant_id=$1`, tenant); n != 0 {
		t.Fatalf("messages alone created %d obligations", n)
	}

	_, order, _ := e.rows(tenant, ana, "?view=all")
	if len(order) != 1 || order[0] != i1.String() {
		t.Fatalf("no pendency marked, nothing unread past the baseline: Todos = %v, want only I1 (the open ticket and the customers' last message are not reasons)", order)
	}
	// triage by hand: A and B both need an answer
	_, oa := e.createObl(tenant, ana, g1, a, nil)
	cb, ob := e.createObl(tenant, bruno, g1, b, map[string]any{"note": "pedir print do erro"})
	if oa.Status != "open" || cb != 201 {
		t.Fatalf("create: %v %d", oa, cb)
	}
	if code, again := e.createObl(tenant, ana, g1, b, nil); code != 200 || again.ID != ob.ID {
		t.Fatalf("a second mark of the same message must return the open one: %d %+v", code, again)
	}
	e.order(tenant, ana, "?view=all", g1, i1) // G1 (25h) is back because of the obligations

	// the team answers A in the group AGAIN: nothing is closed by it
	e.msg(tenant, g1, "outbound", "text", ago(24*time.Hour+30*time.Minute))
	if n := e.oblCount(`SELECT count(*) FROM group_reply_obligations WHERE tenant_id=$1 AND status='open'`, tenant); n != 2 {
		t.Fatalf("an answer in the group closed an obligation: %d open", n)
	}
	// resolving A keeps B: the group stays in Todos
	if code, r := e.oblCmd(tenant, ana, g1, oa.ID, "resolve", oa.Version); code != 200 || r.Status != "resolved" || r.Closed != ana.String() {
		t.Fatalf("resolve A: %d %+v", code, r)
	}
	e.order(tenant, ana, "?view=all", g1, i1)
	// a stale resolve and a repeated one
	if code, _ := e.oblCmd(tenant, ana, g1, oa.ID, "resolve", oa.Version); code != 409 {
		t.Fatalf("stale resolve = %d, want 409", code)
	}
	// B is dismissed by Bruno: no obligation left, nothing unread past the cutoff: G1 leaves Todos and stays in Grupos
	if code, r := e.oblCmd(tenant, bruno, g1, ob.ID, "dismiss", ob.Version); code != 200 || r.Status != "dismissed" {
		t.Fatalf("dismiss B: %d %+v", code, r)
	}
	e.order(tenant, ana, "?view=all", i1)
	if _, grp, _ := e.rows(tenant, ana, "?view=group"); len(grp) != 3 {
		t.Fatalf("Grupos lists every group: %v", grp)
	}
	// reopen brings it back; the count of reopenings is kept
	code, re := e.oblCmd(tenant, ana, g1, ob.ID, "reopen", 2)
	if code != 200 || re.Status != "open" {
		t.Fatalf("reopen: %d %+v", code, re)
	}
	e.order(tenant, ana, "?view=all", g1, i1)
	if code, _ := e.oblCmd(tenant, ana, g1, ob.ID, "reopen", re.Version); code != 409 {
		t.Fatalf("reopening an open obligation = %d, want 409", code)
	}
	if code, r := e.oblCmd(tenant, ana, g1, ob.ID, "resolve", re.Version); code != 200 || r.Status != "resolved" {
		t.Fatalf("resolve B: %d", code)
	}
	e.order(tenant, ana, "?view=all", i1)

	// unread is a reason on its own: a message after the caller's cursor keeps the OLD group in Todos for that caller only, until they read it
	e.msg(tenant, g3, "inbound", "text", ago(29*time.Hour)) // still before the baseline, no cursor: nothing
	e.order(tenant, ana, "?view=all", i1)
	first := e.msg(tenant, g3, "inbound", "text", ago(28*time.Hour))
	e.exec(`INSERT INTO conversation_read_cursors(tenant_id,conversation_id,user_id,last_read_message_id,last_read_at) VALUES($1,$2,$3,$4,$5)`, tenant, g3, bruno, first, ago(28*time.Hour))
	late := e.msg(tenant, g3, "inbound", "text", ago(27*time.Hour)) // after Bruno's cursor
	e.order(tenant, bruno, "?view=all", g3, i1)                     // for Bruno it is unread: in Todos although 27h old
	e.order(tenant, ana, "?view=all", i1)                           // Ana has no cursor: the 27h message is before her baseline
	if code, _ := e.markRead(tenant, bruno, g3, late); code != 200 {
		t.Fatal("Bruno reads")
	}
	e.order(tenant, bruno, "?view=all", i1) // read: leaves Todos, no obligation, nothing pending

	// "ticket open without action, last message 48h ago": never by itself
	e.order(tenant, ana, "?view=all", i1)
	// obligations switch OFF again: the F2 rule returns (the customers' last message keeps G3 in Todos)
	e.flags(tenant, "inbox_group_views")
	if _, order, _ := e.rows(tenant, ana, "?view=all"); !has(order, g3.String()) {
		t.Fatalf("with group_reply_obligations OFF the customers' last message must keep G3 in Todos: %v", order)
	}
}

func (e *f3Env) order(tenant, user uuid.UUID, query string, want ...uuid.UUID) {
	e.t.Helper()
	_, got, _ := e.rows(tenant, user, query)
	var w []string
	for _, id := range want {
		w = append(w, id.String())
	}
	if strings.Join(got, ",") != strings.Join(w, ",") {
		e.t.Fatalf("GET %q = %v\nwant %v", query, got, w)
	}
}

// The aggregates count DISTINCT conversations, per caller, never messages.
func TestF3_CountsAreDistinctConversationsPerCaller(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF3Env(t, now)
	tenant, other := e.tenant(), e.tenant()
	ana, bruno := e.member(tenant, "tenant_admin"), e.member(tenant, "tenant_agent")
	e.flags(tenant, "inbox_group_views", "group_reply_obligations")
	e.flags(other, "inbox_group_views", "group_reply_obligations")
	conn := e.connection(tenant)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }
	g1, g2, g3 := e.group(tenant, conn.ID, "G1"), e.group(tenant, conn.ID, "G2"), e.group(tenant, conn.ID, "G3")
	i1 := e.indiv(tenant, "I1")
	var g1msgs []uuid.UUID
	for k := 0; k < 5; k++ { // five messages in ONE group is one group
		g1msgs = append(g1msgs, e.msg(tenant, g1, "inbound", "text", ago(time.Duration(5-k)*time.Hour)))
	}
	e.msg(tenant, g2, "inbound", "text", ago(time.Hour))
	e.msg(tenant, g3, "inbound", "text", ago(time.Hour))
	e.msg(tenant, i1, "inbound", "text", ago(time.Hour))
	e.createObl(tenant, ana, g1, g1msgs[0], nil)
	e.createObl(tenant, ana, g1, g1msgs[1], nil) // two obligations in ONE group is one group
	// another company: its own numbers never reach this one
	connB := e.connection(other)
	gB := e.group(other, connB.ID, "GB")
	e.msg(other, gB, "inbound", "text", ago(time.Hour))

	type counts struct {
		Unit     string
		Features struct {
			Unread           bool `json:"unread"`
			ReplyObligations bool `json:"reply_obligations"`
		}
		Views map[string]struct {
			U int `json:"unread_conversations"`
			O int `json:"open_reply_obligation_groups"`
		}
	}
	get := func(user uuid.UUID) counts {
		code, body := e.call(user, "GET", base(tenant)+"/counts", nil)
		var c counts
		if code != 200 || json.Unmarshal(body, &c) != nil {
			t.Fatalf("counts: %d %s", code, body)
		}
		return c
	}
	c := get(ana)
	if c.Unit != "distinct_conversations" || !c.Features.Unread || !c.Features.ReplyObligations {
		t.Fatalf("header: %+v", c)
	}
	if v := c.Views["group"]; v.U != 3 || v.O != 1 {
		t.Fatalf("group view: %+v, want 3 groups with unread and 1 group with an obligation", v)
	}
	if v := c.Views["private"]; v.U != 1 || v.O != 0 {
		t.Fatalf("private view: %+v", v)
	}
	if v := c.Views["all"]; v.U != 4 || v.O != 1 {
		t.Fatalf("all view: %+v", v)
	}
	// Ana reads G2 and G1 completely: her numbers fall, Bruno's do not
	e.markRead(tenant, ana, g1, g1msgs[4])
	var g2m uuid.UUID
	if err := e.seed.QueryRow(e.ctx, `SELECT id FROM messages WHERE tenant_id=$1 AND conversation_id=$2`, tenant, g2).Scan(&g2m); err != nil {
		t.Fatal(err)
	}
	e.markRead(tenant, ana, g2, g2m)
	if v := get(ana).Views["group"]; v.U != 1 || v.O != 1 {
		t.Fatalf("Ana after reading: %+v (reading does not resolve the obligation)", v)
	}
	if v := get(bruno).Views["group"]; v.U != 3 || v.O != 1 {
		t.Fatalf("Bruno must not see Ana's reading: %+v", v)
	}
	// the same numbers the list shows
	_, rows, _ := e.rows(tenant, ana, "?view=group")
	if len(rows) != 3 {
		t.Fatalf("list %v", rows)
	}
	// the other company's path is closed to Ana
	if code, _ := e.call(ana, "GET", base(other)+"/counts", nil); code == 200 {
		t.Fatal("counts of another company answered 200")
	}
}

// Isolation: companies A and B, cross access on reading and writing, a revoked membership, a role without group.read, and the rows the database holds.
func TestF3_TenantIsolationAndPermissions(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF3Env(t, now)
	a, b := e.tenant(), e.tenant()
	ana, bia := e.member(a, "tenant_admin"), e.member(b, "tenant_admin")
	e.flags(a, "inbox_group_views", "group_reply_obligations")
	e.flags(b, "inbox_group_views", "group_reply_obligations")
	connA, connB := e.connection(a), e.connection(b)
	gA, gB := e.group(a, connA.ID, "GA"), e.group(b, connB.ID, "GB")
	mA := e.msg(a, gA, "inbound", "text", now.Add(-time.Hour))
	mB := e.msg(b, gB, "inbound", "text", now.Add(-time.Hour))
	_, oB := e.createObl(b, bia, gB, mB, nil)
	if oB.ID == "" {
		t.Fatal("fixture: B's obligation")
	}
	// write: Ana (A) tries B's conversation through her own company's path
	if code, _ := e.createObl(a, ana, gB, mB, nil); code != 404 {
		t.Fatalf("create on B's conversation through A = %d, want 404", code)
	}
	// ... and B's message on A's conversation
	if code, _ := e.createObl(a, ana, gA, mB, nil); code != 404 {
		t.Fatalf("create with B's message on A's conversation = %d, want 404", code)
	}
	// read: list, resolve, patch of B's obligation through A
	if code, _ := e.call(ana, "GET", base(a)+"/conversations/"+gB.String()+"/reply-obligations", nil); code != 404 {
		t.Fatalf("list B's obligations through A = %d", code)
	}
	if code, _ := e.oblCmd(a, ana, gB, oB.ID, "resolve", 1); code != 404 {
		t.Fatalf("resolve B's obligation through A = %d", code)
	}
	if code, _ := e.oblCmd(a, ana, gA, oB.ID, "resolve", 1); code != 404 {
		t.Fatalf("resolve B's obligation with A's conversation id = %d", code)
	}
	if code, _ := e.call(ana, "PATCH", base(a)+"/conversations/"+gA.String()+"/reply-obligations/"+oB.ID, map[string]any{"version": 1, "note": "x"}); code != 404 {
		t.Fatalf("patch B's obligation = %d", code)
	}
	// Ana on B's own path
	if code, _ := e.createObl(b, ana, gB, mB, nil); code == 201 || code == 200 {
		t.Fatalf("Ana wrote in B's path: %d", code)
	}
	if code, _ := e.markRead(b, ana, gB, mB); code == 200 {
		t.Fatalf("Ana read in B's path")
	}
	if n := e.oblCount(`SELECT count(*) FROM group_reply_obligations WHERE tenant_id=$1`, a); n != 0 {
		t.Fatalf("A holds %d obligations", n)
	}
	// RLS itself (not only the handlers): Ana's session sees none of B's rows
	if n := e.oblCountAs(ana, `SELECT count(*) FROM group_reply_obligations`); n != 0 {
		t.Fatalf("Ana's session sees %d obligations of B", n)
	}

	// a custom role that may triage (service.create) but has no group.read: the group is invisible, so nothing is readable or writable
	nogroup := e.memberWithKeys(a, "conversation.read", "service.create", "service.read")
	if code, _ := e.createObl(a, nogroup, gA, mA, nil); code != 404 {
		t.Fatalf("a user without group.read created an obligation: %d, want 404", code)
	}
	if code, _ := e.markRead(a, nogroup, gA, mA); code != 404 {
		t.Fatalf("a user without group.read marked read: %d, want 404", code)
	}
	// ... a user with group.read but without service.create may read, not write
	readonly := e.memberWithKeys(a, "conversation.read", "group.read", "service.read")
	_, oA := e.createObl(a, ana, gA, mA, nil)
	if code, _ := e.call(readonly, "GET", base(a)+"/conversations/"+gA.String()+"/reply-obligations", nil); code != 200 {
		t.Fatalf("a reader could not list: %d", code)
	}
	if code, _ := e.oblCmd(a, readonly, gA, oA.ID, "resolve", oA.Version); code != 403 {
		t.Fatalf("resolve without service.create = %d, want 403", code)
	}
	if code, _ := e.createObl(a, readonly, gA, e.msg(a, gA, "inbound", "text", now), nil); code != 403 {
		t.Fatalf("create without service.create = %d, want 403", code)
	}
	// assigning somebody else needs service.assign
	other := e.member(a, "tenant_agent")
	agent := e.memberWithKeys(a, "conversation.read", "group.read", "service.read", "service.create")
	m2 := e.msg(a, gA, "inbound", "text", now)
	if code, _ := e.createObl(a, agent, gA, m2, map[string]any{"assigned_user_id": other}); code != 403 {
		t.Fatalf("assigning another person without service.assign = %d, want 403", code)
	}
	if code, o := e.createObl(a, agent, gA, m2, map[string]any{"assigned_user_id": agent}); code != 201 || o.Assign != agent.String() {
		t.Fatalf("assigning yourself = %d %+v", code, o)
	}
	// an assignee of another company is refused (422)
	m3 := e.msg(a, gA, "inbound", "text", now)
	if code, _ := e.createObl(a, ana, gA, m3, map[string]any{"assigned_user_id": bia}); code != 422 {
		t.Fatalf("assignee of another company = %d, want 422", code)
	}
	// an individual conversation takes no obligation
	ind := e.indiv(a, "Ind")
	mi := e.msg(a, ind, "inbound", "text", now)
	if code, _ := e.createObl(a, ana, ind, mi, nil); code != 409 {
		t.Fatalf("obligation on an individual conversation = %d, want 409", code)
	}

	// membership revoked: nothing reads, nothing writes
	e.exec(`UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, a, ana)
	if code, _ := e.createObl(a, ana, gA, e.msg(a, gA, "inbound", "text", now), nil); code == 201 || code == 200 {
		t.Fatalf("revoked member created: %d", code)
	}
	if code, _ := e.markRead(a, ana, gA, mA); code == 200 {
		t.Fatalf("revoked member marked read")
	}
	if code, _ := e.call(ana, "GET", base(a)+"/counts", nil); code == 200 {
		t.Fatalf("revoked member read the counts")
	}
}

func (e *f3Env) memberWithKeys(tenant uuid.UUID, keys ...string) uuid.UUID {
	role, u := uuid.New(), uuid.New()
	e.exec(`INSERT INTO roles(id,tenant_id,key,name) VALUES($1,$2,$3,'custom')`, role, tenant, "c"+role.String()[:8])
	for _, k := range keys {
		e.exec(`INSERT INTO role_permissions(role_id,permission_key) VALUES($1,$2)`, role, k)
	}
	e.exec(`INSERT INTO users(id,external_subject,email,status) VALUES($1,$2,$3,'active')`, u, u, u.String()+"@invalid")
	e.t.Cleanup(func() { _, _ = e.seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, u) })
	e.exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) VALUES($1,$2,$3,'active')`, tenant, u, role)
	return u
}

// oblCountAs counts as the application role with the user's identity (RLS enforced), not as the owner.
func (e *f3Env) oblCountAs(user uuid.UUID, sql string) int {
	var n int
	err := platformdb.WithTenantSession(e.ctx, e.app, user, false, func(ctx context.Context) error {
		return platformdb.QuerierFromContext(ctx, e.app).QueryRow(ctx, sql).Scan(&n)
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return n
}

// Optimistic concurrency: two people edit the same obligation at the same version; exactly one wins and nothing is lost. Links, assignment and notes go through the same door.
func TestF3_ConcurrentEditsDoNotLoseAnUpdate(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF3Env(t, now)
	tenant := e.tenant()
	ana, bruno := e.member(tenant, "tenant_admin"), e.member(tenant, "tenant_agent")
	e.flags(tenant, "inbox_group_views", "group_reply_obligations")
	conn := e.connection(tenant)
	g := e.group(tenant, conn.ID, "G")
	m := e.msg(tenant, g, "inbound", "text", now.Add(-time.Hour))
	_, o := e.createObl(tenant, ana, g, m, nil)
	// an occurrence of this company to link (a case needs a session in the group)
	sess, cas := uuid.New(), uuid.New()
	e.sys(`INSERT INTO service_sessions(id,tenant_id,protocol,protocol_sequence,conversation_id,opened_source) VALUES($1,$2,'GC-1',1,$3,'system')`, sess, tenant, g)
	e.sys(`INSERT INTO service_cases(id,tenant_id,case_number,case_sequence,title,origin_session_id) VALUES($1,$2,'GC-1',1,'Link caiu',$3)`, cas, tenant, sess)
	e.sys(`INSERT INTO service_case_sessions(tenant_id,case_id,session_id,relation) VALUES($1,$2,$3,'origin')`, tenant, cas, sess)

	var wg sync.WaitGroup
	codes := make([]int, 2)
	patch := func(i int, user uuid.UUID, body map[string]any) {
		defer wg.Done()
		body["version"] = o.Version
		codes[i], _ = e.call(user, "PATCH", base(tenant)+"/conversations/"+g.String()+"/reply-obligations/"+o.ID, body)
	}
	wg.Add(2)
	go patch(0, ana, map[string]any{"service_case_id": cas})
	go patch(1, bruno, map[string]any{"note": "ligar para o cliente"})
	wg.Wait()
	wins := 0
	for _, c := range codes {
		switch c {
		case 200:
			wins++
		case 409:
		default:
			t.Fatalf("unexpected status %v", codes)
		}
	}
	if wins != 1 {
		t.Fatalf("two edits at the same version: statuses %v, want exactly one 200 and one 409", codes)
	}
	// the loser re-reads and re-applies: both edits end up in the row
	code, raw := e.call(ana, "GET", base(tenant)+"/conversations/"+g.String()+"/reply-obligations?status=open", nil)
	var list struct{ Items []obl }
	if code != 200 || json.Unmarshal(raw, &list) != nil || len(list.Items) != 1 {
		t.Fatalf("list: %d %s", code, raw)
	}
	cur := list.Items[0]
	if codes[0] == 409 { // Ana lost: link now
		if c, _ := e.call(ana, "PATCH", base(tenant)+"/conversations/"+g.String()+"/reply-obligations/"+o.ID, map[string]any{"version": cur.Version, "service_case_id": cas}); c != 200 {
			t.Fatalf("retry: %d", c)
		}
	} else if c, _ := e.call(bruno, "PATCH", base(tenant)+"/conversations/"+g.String()+"/reply-obligations/"+o.ID, map[string]any{"version": cur.Version, "note": "ligar para o cliente"}); c != 200 {
		t.Fatalf("retry: %d", c)
	}
	var caseID *uuid.UUID
	var note *string
	var version int
	if err := e.seed.QueryRow(e.ctx, `SELECT service_case_id, note, version FROM group_reply_obligations WHERE id=$1`, o.ID).Scan(&caseID, &note, &version); err != nil {
		t.Fatal(err)
	}
	if caseID == nil || *caseID != cas || note == nil || *note != "ligar para o cliente" || version != o.Version+2 {
		t.Fatalf("an edit was lost: case=%v note=%v version=%d", caseID, note, version)
	}
	// clearing a link: present with null
	if c, _ := e.call(ana, "PATCH", base(tenant)+"/conversations/"+g.String()+"/reply-obligations/"+o.ID, map[string]any{"version": version, "service_case_id": nil}); c != 200 {
		t.Fatalf("clear link: %d", c)
	}
	// an occurrence that does not exist for this company is refused; unknown fields and a missing version are 400
	if c, _ := e.call(ana, "PATCH", base(tenant)+"/conversations/"+g.String()+"/reply-obligations/"+o.ID, map[string]any{"version": version + 1, "service_case_id": uuid.New()}); c != 422 {
		t.Fatalf("link to nothing = %d, want 422", c)
	}
	if c, _ := e.call(ana, "PATCH", base(tenant)+"/conversations/"+g.String()+"/reply-obligations/"+o.ID, map[string]any{"note": "x"}); c != 400 {
		t.Fatalf("patch without version = %d", c)
	}
	if c, _ := e.call(ana, "PATCH", base(tenant)+"/conversations/"+g.String()+"/reply-obligations/"+o.ID, `{"version":1,"tenant_id":"`+uuid.New().String()+`"}`); c != 400 {
		t.Fatalf("a tenant_id in the payload = %d, want 400 (never accepted)", c)
	}
}

// Capabilities come from the server (kind, switches, company link, permission); the detail carries them too.
func TestF3_CapabilitiesFollowKindAndSwitches(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF3Env(t, now)
	tenant := e.tenant()
	ana := e.member(tenant, "tenant_admin")
	conn := e.connection(tenant)
	g, gc, i := e.group(tenant, conn.ID, "Sem empresa"), e.group(tenant, conn.ID, "Com empresa"), e.indiv(tenant, "I")
	acc := uuid.New()
	e.exec(`INSERT INTO customer_accounts(id,tenant_id,name) VALUES($1,$2,'ISP A')`, acc, tenant)
	e.exec(`UPDATE wa_groups SET account_id=$2 WHERE id=(SELECT wa_group_id FROM conversations WHERE id=$1)`, gc, acc)
	for _, c := range []uuid.UUID{g, gc, i} {
		e.msg(tenant, c, "inbound", "text", now.Add(-time.Hour))
	}
	e.flags(tenant, "inbox_group_views", "group_reply_obligations", "group_lifecycle_policy")
	rows, _, views := e.rows(tenant, ana, "")
	if !views {
		t.Fatal("views_enabled")
	}
	want := func(id uuid.UUID, claim, session, triage, erp bool) {
		t.Helper()
		c := rows[id.String()].Capabilities
		if c == nil || c.CanClaim != claim || c.CanTransfer != claim || c.CanFinalize != claim || c.SessionLifecycle != session || c.CanTriage != triage || c.ERPEnabled != erp {
			t.Fatalf("%s: %+v, want claim=%v session=%v triage=%v erp=%v", id, c, claim, session, triage, erp)
		}
	}
	want(g, false, false, true, false)
	want(gc, false, false, true, true)
	want(i, true, true, false, true)
	// the detail says the same
	code, body := e.call(ana, "GET", base(tenant)+"/conversations/"+g.String(), nil)
	var d struct {
		Capabilities struct {
			CanClaim   bool `json:"can_claim"`
			CanTriage  bool `json:"can_triage"`
			ERPEnabled bool `json:"erp_enabled"`
		} `json:"capabilities"`
	}
	if code != 200 || json.Unmarshal(body, &d) != nil || d.Capabilities.CanClaim || !d.Capabilities.CanTriage || d.Capabilities.ERPEnabled {
		t.Fatalf("detail: %d %s", code, body)
	}
	// without the person's service.create the triage is not offered
	viewer := e.memberWithKeys(tenant, "conversation.read", "group.read")
	rows, _, _ = e.rows(tenant, viewer, "")
	want2 := rows[g.String()].Capabilities
	if want2 == nil || want2.CanTriage {
		t.Fatalf("can_triage for a caller without service.create: %+v", want2)
	}
	// lifecycle switch off: claim is back, triage stays
	e.flags(tenant, "inbox_group_views", "group_reply_obligations")
	rows, _, _ = e.rows(tenant, ana, "")
	want(g, true, true, true, false)
}

// Audit (the real person), the counters and the real-time events (references only, the group marker is the bridge's).
func TestF3_AuditMetricsAndEvents(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF3Env(t, now)
	tenant := e.tenant()
	ana := e.member(tenant, "tenant_admin")
	e.flags(tenant, "inbox_group_views", "group_reply_obligations")
	conn := e.connection(tenant)
	g := e.group(tenant, conn.ID, "G")
	m := e.msg(tenant, g, "inbound", "text", now.Add(-time.Hour))

	ctx, cancel := context.WithTimeout(e.ctx, 20*time.Second)
	defer cancel()
	lc, err := e.seed.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer lc.Release()
	if _, err := lc.Exec(ctx, "LISTEN omnira_inbox_events"); err != nil {
		t.Fatal(err)
	}
	created := grouptriageapplication.Commands(grouptriagedomain.CmdCreate)
	resolved := grouptriageapplication.Commands(grouptriagedomain.CmdResolve)
	_, o := e.createObl(tenant, ana, g, m, nil)
	e.markRead(tenant, ana, g, m)
	e.oblCmd(tenant, ana, g, o.ID, "resolve", o.Version)

	reasons := map[string]bool{}
	for len(reasons) < 2 {
		n, err := lc.Conn().WaitForNotification(ctx)
		if err != nil {
			t.Fatalf("events seen %v: %v", reasons, err)
		}
		var ev struct {
			TenantID       uuid.UUID `json:"tenant_id"`
			ConversationID uuid.UUID `json:"conversation_id"`
			Type           string    `json:"type"`
			Data           map[string]any
		}
		if json.Unmarshal([]byte(n.Payload), &ev) != nil || ev.TenantID != tenant || ev.ConversationID != g {
			continue
		}
		if r, _ := ev.Data["reason"].(string); ev.Type == "conversation_updated" && (r == "read" || r == "reply_obligation") {
			if strings.Contains(n.Payload, ana.String()) {
				t.Fatalf("an event names the person: %s", n.Payload)
			}
			reasons[r] = true
		}
	}
	if grouptriageapplication.Commands(grouptriagedomain.CmdCreate) != created+1 || grouptriageapplication.Commands(grouptriagedomain.CmdResolve) != resolved+1 {
		t.Fatal("the command counters did not move")
	}
	var actions []string
	rows, err := e.seed.Query(e.ctx, `SELECT action FROM audit_events WHERE tenant_id=$1 AND actor_id=$2 AND resource_id=$3 ORDER BY created_at`, tenant, ana, g)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			t.Fatal(err)
		}
		actions = append(actions, a)
	}
	if fmt.Sprint(actions) != "[group.reply_obligation_created group.reply_obligation_resolved]" {
		t.Fatalf("audit trail: %v", actions)
	}
}

// sys runs one fixture statement in a system session (the way a worker would), for the tables whose triggers ask for it.
func (e *f3Env) sys(sql string, args ...any) {
	e.t.Helper()
	tx, err := e.seed.Begin(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	defer tx.Rollback(e.ctx)
	if err := sessionctx.Set(e.ctx, tx, uuid.Nil, true); err != nil {
		e.t.Fatal(err)
	}
	if _, err := tx.Exec(e.ctx, sql, args...); err != nil {
		e.t.Fatalf("%s: %v", sql, err)
	}
	if err := tx.Commit(e.ctx); err != nil {
		e.t.Fatal(err)
	}
}
