package adapters_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	messagedomain "github.com/omnira/omnira/internal/messages/domain"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// group-operations F2 (P02/P03): the list views Todos / Individuais / Grupos, behind the company's inbox_group_views switch, on a real PostgreSQL.

type viewsEnv struct {
	*kindEnv
	clock time.Time
	mux   *http.ServeMux
	n     int
	lh    *inboxadapters.InboxAPIHandler // the handler of the list route (tests that need to switch a handler option)
}

func newViewsEnv(t *testing.T, clock time.Time) *viewsEnv {
	e := &viewsEnv{kindEnv: newKindEnv(t), clock: clock}
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(e.app), tenancyadapters.NewPostgresTenantRepository(e.app))
	h := inboxadapters.NewInboxAPIHandler(e.app).WithGroupConversations(true).WithClock(func() time.Time { return e.clock })
	e.mux = http.NewServeMux()
	e.lh = h
	e.mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations", tenancyadapters.AuthorizationMiddleware(e.app, authz)(http.HandlerFunc(h.ListConversations)))
	return e
}

func (e *viewsEnv) flag(tenant uuid.UUID, on bool) {
	// C1: the unread baseline of a person without a cursor is the instant the company turned the switch ON; the harness turns it ON one window before its clock (what "now - window"
	// used to be), so the scenarios written for that rule keep their meaning
	e.exec(`INSERT INTO tenant_entitlements(tenant_id,capability,enabled,updated_at) VALUES($1,'inbox_group_views',$2,$3)
	        ON CONFLICT (tenant_id,capability) DO UPDATE SET enabled=EXCLUDED.enabled, updated_at=EXCLUDED.updated_at`, tenant, on, e.clock.Add(-inboxadapters.DefaultGroupWindow))
}

// group seeds a WhatsApp group and its conversation.
func (e *viewsEnv) group(tenant, conn uuid.UUID, name string) uuid.UUID {
	e.n++
	g, conv := uuid.New(), uuid.New()
	e.exec(`INSERT INTO wa_groups(id,tenant_id,channel_connection_id,provider_group_id,name,enabled) VALUES($1,$2,$3,$4,$5,true)`, g, tenant, conn, fmt.Sprintf("1203641%011d@g.us", uuid.New().ID()), name)
	e.exec(`INSERT INTO conversations(id,tenant_id,wa_group_id,channel_connection_id,conversation_kind,title,status,created_at) VALUES($1,$2,$3,$4,'group',$5,'open',$6)`, conv, tenant, g, conn, name, e.clock.Add(-400*time.Hour))
	return conv
}

func (e *viewsEnv) indiv(tenant uuid.UUID, name string) uuid.UUID {
	e.n++
	c := e.conversation(tenant, name, "other", fmt.Sprintf("+55929%08d", uuid.New().ID()%100000000))
	e.exec(`UPDATE conversations SET created_at=$2 WHERE id=$1`, c, e.clock.Add(-400*time.Hour))
	return c
}

func (e *viewsEnv) msg(tenant, conv uuid.UUID, direction, typ string, at time.Time) uuid.UUID {
	id := uuid.New()
	status := "received"
	if direction == "outbound" {
		status = "sent"
	}
	// an outbound row in a group is the echo of what was typed on the company's own phone (provider id, not queued): the only way besides a person's composer
	provider := ""
	if direction == "outbound" {
		provider = "echo-" + id.String()
	}
	e.exec(`INSERT INTO messages(id,tenant_id,conversation_id,direction,message_type,body,status,provider_message_id,created_at) VALUES($1,$2,$3,$4,$5,'x',$6,$7,$8)`, id, tenant, conv, direction, typ, status, provider, at)
	return id
}

type listed struct {
	IDs  []string
	Next string
	More bool
	Code int
}

func (e *viewsEnv) list(tenant, user uuid.UUID, query string) listed {
	e.t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/"+tenant.String()+"/inbox/conversations"+query, nil)
	req = req.WithContext(authn.WithPrincipal(req.Context(), &authn.Principal{UserID: user, Subject: user.String()}))
	rec := httptest.NewRecorder()
	e.mux.ServeHTTP(rec, req)
	out := listed{Code: rec.Code}
	if rec.Code != 200 {
		return out
	}
	var page struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
		Next string `json:"next_cursor"`
		More bool   `json:"has_more"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		e.t.Fatal(err)
	}
	for _, it := range page.Items {
		out.IDs = append(out.IDs, it.ID)
	}
	out.Next, out.More = page.Next, page.More
	return out
}

func (e *viewsEnv) order(tenant, user uuid.UUID, query string, want ...uuid.UUID) {
	e.t.Helper()
	got := e.list(tenant, user, query)
	var w []string
	for _, id := range want {
		w = append(w, id.String())
	}
	if got.Code != 200 || strings.Join(got.IDs, ",") != strings.Join(w, ",") {
		e.t.Fatalf("GET %q = %d %v\nwant %v", query, got.Code, got.IDs, w)
	}
}

// Scenario 1 (matrix): ordering by the last valid message; an imported old message, a duplicated event, a ticket update, a private note and a read receipt do not move it.
func TestListViews_Scenario1_OrderByLastValidMessage(t *testing.T) {
	day := time.Date(2026, 6, 10, 0, 0, 0, 0, time.UTC)
	at := func(h, m int) time.Time { return day.Add(time.Duration(h)*time.Hour + time.Duration(m)*time.Minute) }
	e := newViewsEnv(t, at(10, 5))
	tenant := e.tenant()
	user := e.member(tenant, "tenant_admin")
	e.flag(tenant, true)
	conn := e.connection(tenant)
	g1, g2, i1 := e.group(tenant, conn.ID, "G1"), e.group(tenant, conn.ID, "G2"), e.indiv(tenant, "I1")

	e.msg(tenant, g1, "inbound", "image", at(10, 0))
	e.msg(tenant, i1, "inbound", "text", at(10, 1))
	e.msg(tenant, g2, "inbound", "text", at(10, 2))
	e.order(tenant, user, "?view=all", g2, i1, g1)
	e.order(tenant, user, "?view=group", g2, g1)
	e.order(tenant, user, "?view=private", i1)

	// G1 receives a text at 10:03 (through the real ingestion store, with a provider id): G1 goes to the top.
	store := inboxadapters.NewPostgresInboundStore(e.app)
	ingest := func(conv uuid.UUID, provider string, when time.Time) bool {
		m := &messagedomain.Message{ID: uuid.New(), TenantID: tenant, ConversationID: conv, ChannelConnectionID: &conn.ID, Direction: messagedomain.DirectionInbound, MessageType: "text",
			Body: "oi", ProviderMessageID: provider, Status: messagedomain.StatusReceived, CreatedAt: when, UpdatedAt: when}
		var dup bool
		err := platformdb.WithTenantSession(e.ctx, e.app, user, false, func(ctx context.Context) error {
			tc, err := tenancydomain.NewTenantContext(tenant, user, tenancydomain.AccessSourceDirect)
			if err != nil {
				return err
			}
			_, dup, err = store.StoreInbound(tenancydomain.WithTenantContext(ctx, tc), m)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return dup
	}
	if ingest(g1, "wamid-g1-1003", at(10, 3)) {
		t.Fatal("first delivery is not a duplicate")
	}
	e.order(tenant, user, "?view=all", g1, g2, i1)

	var before int
	count := func() int {
		var n int
		if err := e.seed.QueryRow(e.ctx, `SELECT count(*) FROM messages WHERE tenant_id=$1`, tenant).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before = count()
	// a message of G2 imported with an old timestamp (09:00) and the same G1 event delivered twice: nothing moves, nothing is counted twice
	ingest(g2, "wamid-g2-0900", at(9, 0))
	if !ingest(g1, "wamid-g1-1003", at(10, 3)) {
		t.Fatal("the redelivery must be reported as a duplicate")
	}
	if n := count(); n != before+1 { // only the imported 09:00 message is new
		t.Fatalf("messages = %d, want %d (the duplicate must not create a row)", n, before+1)
	}
	e.order(tenant, user, "?view=all", g1, g2, i1)

	// a ticket updated on G2, a private note on I1, and a read receipt on G2's message do not reposition anything
	tk := uuid.New()
	e.exec(`INSERT INTO tickets(id,tenant_id,conversation_id,status,priority) VALUES($1,$2,$3,'open','low')`, tk, tenant, g2)
	e.exec(`UPDATE tickets SET status='in_progress', updated_at=$2 WHERE id=$1`, tk, at(10, 4))
	e.exec(`UPDATE conversations SET updated_at=$2 WHERE id=$1`, g2, at(10, 4))
	e.exec(`INSERT INTO messages(tenant_id,conversation_id,direction,message_type,body,status,private,created_at) VALUES($1,$2,'outbound','text','nota','noted',true,$3)`, tenant, i1, at(10, 4))
	e.exec(`UPDATE messages SET status='read', updated_at=$2 WHERE tenant_id=$1 AND provider_message_id=''  AND conversation_id=$3`, tenant, at(10, 4), g2)
	e.order(tenant, user, "?view=all", g1, g2, i1)
	e.order(tenant, user, "", g1, g2, i1) // no view: the same list, as before
}

// Scenario 2 (window): a group out of the window leaves Todos and stays in Grupos, unless it has a known pendency; the limit is inclusive; individuals are never windowed.
func TestListViews_Scenario2_WindowAndPendency(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newViewsEnv(t, now)
	tenant := e.tenant()
	user := e.member(tenant, "tenant_admin")
	e.flag(tenant, true)
	conn := e.connection(tenant)
	ago := func(d time.Duration) time.Time { return now.Add(-d) }

	g1 := e.group(tenant, conn.ID, "G1")   // 25h, customers wrote last: pendency
	g2 := e.group(tenant, conn.ID, "G2")   // 48h, answered, with an open ticket and no pendency
	i1 := e.indiv(tenant, "I1")            // 48h individual
	gIn := e.group(tenant, conn.ID, "Gin") // exactly 24h
	gOut := e.group(tenant, conn.ID, "Gout")
	e.msg(tenant, g1, "inbound", "text", ago(25*time.Hour))
	e.msg(tenant, g2, "inbound", "text", ago(49*time.Hour))
	e.msg(tenant, g2, "outbound", "text", ago(48*time.Hour))
	e.exec(`INSERT INTO tickets(tenant_id,conversation_id,status,priority) VALUES($1,$2,'open','low')`, tenant, g2)
	e.msg(tenant, i1, "outbound", "text", ago(48*time.Hour))
	e.msg(tenant, gIn, "outbound", "text", ago(24*time.Hour))
	e.msg(tenant, gOut, "outbound", "text", ago(24*time.Hour+time.Microsecond)) // PostgreSQL's finest unit

	e.order(tenant, user, "?view=all", gIn, g1, i1) // g1 (pendency) stays, i1 stays; g2 (ticket only) and gOut are out; gIn is exactly at the limit
	e.order(tenant, user, "?view=group", gIn, gOut, g1, g2)
	e.order(tenant, user, "?view=private", i1)

	// the team answers G1: no pendency left, so it leaves Todos and stays in Grupos
	e.msg(tenant, g1, "outbound", "text", ago(24*time.Hour+30*time.Minute))
	e.order(tenant, user, "?view=all", gIn, i1)
	e.order(tenant, user, "?view=group", gIn, gOut, g1, g2)

	// the search is the same in every view and is not limited by the window
	e.order(tenant, user, "?view=group&q=Gout", gOut)
	e.order(tenant, user, "?view=all&q=Gout")
	e.order(tenant, user, "?view=all&q=I1", i1)

	// the clock moves a minute: Gin leaves Todos; a private note on it never brings it back
	e.clock = now.Add(time.Minute)
	e.exec(`INSERT INTO messages(tenant_id,conversation_id,direction,message_type,body,status,private,sent_by_user_id,created_at) VALUES($1,$2,'outbound','text','nota','noted',true,$3,$4)`, tenant, gIn, user, now)
	e.order(tenant, user, "?view=all", i1)

	if got := e.list(tenant, user, "?view=nope"); got.Code != http.StatusBadRequest {
		t.Fatalf("unknown view = %d, want 400", got.Code)
	}
}

// Pagination keeps (last message, id) in every view: pages of equal timestamps neither lose nor repeat, and the union of Individuais and Grupos is Todos when nothing is outside the window.
func TestListViews_PaginationStableWithEqualTimestamps(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newViewsEnv(t, now)
	tenant := e.tenant()
	user := e.member(tenant, "tenant_admin")
	e.flag(tenant, true)
	conn := e.connection(tenant)
	same := now.Add(-time.Hour)
	var all []string
	for i := 0; i < 5; i++ {
		g := e.group(tenant, conn.ID, fmt.Sprintf("G%d", i))
		e.msg(tenant, g, "outbound", "text", same)
		all = append(all, g.String())
		c := e.indiv(tenant, fmt.Sprintf("I%d", i))
		e.msg(tenant, c, "outbound", "text", same)
		all = append(all, c.String())
	}
	// one more with a different time, in the middle of the pack of equals when walking by cursor
	extra := e.indiv(tenant, "Extra")
	e.msg(tenant, extra, "outbound", "text", same.Add(-time.Minute))
	all = append(all, extra.String())

	walk := func(view string) []string {
		var got []string
		cursor := ""
		for page := 0; page < 20; page++ {
			q := "?limit=3&view=" + view
			if cursor != "" {
				q += "&cursor=" + cursor
			}
			l := e.list(tenant, user, q)
			if l.Code != 200 {
				t.Fatalf("page %d of %s: %d", page, view, l.Code)
			}
			got = append(got, l.IDs...)
			if !l.More {
				return got
			}
			cursor = l.Next
		}
		t.Fatal("pagination did not end")
		return nil
	}
	check := func(view string, got []string, wantCount int) {
		t.Helper()
		seen := map[string]bool{}
		for _, id := range got {
			if seen[id] {
				t.Fatalf("%s: %s repeated", view, id)
			}
			seen[id] = true
		}
		if len(got) != wantCount {
			t.Fatalf("%s: %d items, want %d", view, len(got), wantCount)
		}
		// equal timestamps come out by id DESC; the older one is last
		for i := 1; i < len(got)-1; i++ {
			if got[i-1] < got[i] && i+1 < len(got) && got[i] != extra.String() && got[i-1] != extra.String() {
				t.Fatalf("%s: ids not descending at %d: %s then %s", view, i, got[i-1], got[i])
			}
		}
	}
	allView := walk("all")
	check("all", allView, 11)
	check("private", walk("private"), 6)
	check("group", walk("group"), 5)
	sorted := append([]string(nil), allView...)
	sort.Strings(sorted)
	sort.Strings(all)
	if strings.Join(sorted, ",") != strings.Join(all, ",") {
		t.Fatalf("pagination lost or invented items: %v vs %v", sorted, all)
	}

	// the window moves between two pages (the clock advances past the pack of equals): the rows already shown are not repeated and the page continues after the cursor
	first := e.list(tenant, user, "?limit=3&view=all")
	e.clock = now.Add(30 * time.Hour)
	second := e.list(tenant, user, "?limit=3&view=all&cursor="+first.Next)
	for _, id := range second.IDs {
		for _, prev := range first.IDs {
			if id == prev {
				t.Fatalf("%s repeated after the window moved", id)
			}
		}
	}
}

// With the switch OFF (the default) `view` is ignored; one company's switch never touches another's; a user of one company gets nothing from the other, nor after the membership is revoked.
func TestListViews_FlagOffAndTenantIsolation(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newViewsEnv(t, now)
	a, b := e.tenant(), e.tenant()
	ua, ub := e.member(a, "tenant_admin"), e.member(b, "tenant_admin")
	connA, connB := e.connection(a), e.connection(b)
	oldA, oldB := e.group(a, connA.ID, "Velho A"), e.group(b, connB.ID, "Velho B")
	iA, iB := e.indiv(a, "Ind A"), e.indiv(b, "Ind B")
	for _, c := range []struct {
		t, conv uuid.UUID
	}{{a, oldA}, {b, oldB}, {a, iA}, {b, iB}} {
		e.msg(c.t, c.conv, "outbound", "text", now.Add(-72*time.Hour))
	}
	// off everywhere: every view is the plain list
	plain := e.list(a, ua, "")
	for _, v := range []string{"all", "group", "private"} {
		if got := e.list(a, ua, "?view="+v); strings.Join(got.IDs, ",") != strings.Join(plain.IDs, ",") || len(plain.IDs) != 2 {
			t.Fatalf("flag off: view=%s = %v, plain = %v", v, got.IDs, plain.IDs)
		}
	}
	// A turns it on: A's old group leaves Todos; B (still off) keeps everything
	e.flag(a, true)
	e.order(a, ua, "?view=all", iA)
	e.order(a, ua, "?view=group", oldA)
	if got := e.list(b, ub, "?view=all"); len(got.IDs) != 2 {
		t.Fatalf("A's switch changed B's list: %v", got.IDs)
	}
	// explicit off row behaves as off
	e.flag(a, false)
	if got := e.list(a, ua, "?view=all"); len(got.IDs) != 2 {
		t.Fatalf("switch turned off again: %v", got.IDs)
	}
	e.flag(a, true)
	// cross access: A's user on B's path; nothing of B in A's views
	if got := e.list(b, ua, "?view=group"); got.Code == 200 {
		t.Fatalf("cross-tenant read answered %d with %v", got.Code, got.IDs)
	}
	// revoked membership: no list at all
	e.exec(`UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, a, ua)
	if got := e.list(a, ua, "?view=group"); got.Code == 200 {
		t.Fatalf("revoked membership still lists: %v", got.IDs)
	}
}
