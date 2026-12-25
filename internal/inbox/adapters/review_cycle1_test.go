package adapters_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// group-operations, review cycle 1 (C1, C2, C3, C6): on a real PostgreSQL, through the same middleware the routes use.

// C1: a person who NEVER read a group keeps seeing the message that arrived after the company turned the switch on, however much time passes; the history from before does not count.
func TestReviewC1_UnreadWithoutCursorIsPinnedToTheActivation(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF3Env(t, now)
	tenant, other := e.tenant(), e.tenant()
	ana := e.member(tenant, "tenant_admin")
	e.flags(tenant, "inbox_group_views", "group_reply_obligations")
	e.flags(other, "inbox_group_views")
	// the company turned the switch ON at `now`
	e.exec(`UPDATE tenant_entitlements SET updated_at=$2 WHERE tenant_id=$1 AND capability='inbox_group_views'`, tenant, now)
	conn := e.connection(tenant)
	fresh, old := e.group(tenant, conn.ID, "Fresh"), e.group(tenant, conn.ID, "Old")
	e.msg(tenant, fresh, "inbound", "text", now.Add(-2*time.Hour)) // before the activation: history, never counted
	m1 := e.msg(tenant, fresh, "inbound", "text", now.Add(time.Hour))
	e.msg(tenant, old, "inbound", "text", now.Add(-3*time.Hour))

	e.clock = now.Add(2 * time.Hour)
	if n := e.unread(tenant, ana, fresh); n != 1 {
		t.Fatalf("unread of the message after the activation = %d, want 1 (the one before is history)", n)
	}
	if n := e.unread(tenant, ana, old); n != 0 {
		t.Fatalf("a group with nothing after the activation reads %d unread, want 0", n)
	}

	// 72 hours later the window (24h) is long gone: the never-read message still counts and still holds the group in Todos; the history-only group stays out
	e.clock = now.Add(72 * time.Hour)
	if n := e.unread(tenant, ana, fresh); n != 1 {
		t.Fatalf("72h later the never-read message counts %d, want 1 (the reference must not walk with the clock)", n)
	}
	e.order(tenant, ana, "?view=all", fresh)
	e.order(tenant, ana, "?view=group", fresh, old)
	code, body := e.call(ana, "GET", base(tenant)+"/counts", nil)
	if code != 200 || !contains(string(body), `"all":{"unread_conversations":1`) {
		t.Fatalf("counts after 72h = %d %s, want 1 unread group in all", code, body)
	}

	// reading it releases the group from Todos (the window rule takes over again)
	if code, r := e.markRead(tenant, ana, fresh, m1); code != 200 || r["advanced"] != true {
		t.Fatalf("mark read = %d %v", code, r)
	}
	e.order(tenant, ana, "?view=all")

	// no row on record (the switch of a company that never had one): the old fallback now - window applies, nothing breaks
	e.exec(`DELETE FROM tenant_entitlements WHERE tenant_id=$1 AND capability='inbox_group_views'`, other)
}

// C2: a group an older version left `closed` stays in the views when inbox_group_views AND group_lifecycle_policy are ON; an individual closed one stays out; either switch OFF = as before.
func TestReviewC2_LegacyClosedGroupStaysInTheViews(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF3Env(t, now)
	tenant := e.tenant()
	ana := e.member(tenant, "tenant_admin")
	conn := e.connection(tenant)
	g, openG, i := e.group(tenant, conn.ID, "Legacy"), e.group(tenant, conn.ID, "Open"), e.indiv(tenant, "Closed individual")
	e.msg(tenant, g, "inbound", "text", now.Add(-time.Hour))
	e.msg(tenant, openG, "inbound", "text", now.Add(-2*time.Hour))
	e.msg(tenant, i, "inbound", "text", now.Add(-90*time.Minute))
	e.exec(`UPDATE conversations SET status='closed' WHERE id=ANY($1)`, []uuid.UUID{g, i})

	e.flags(tenant, "inbox_group_views", "group_lifecycle_policy")
	e.order(tenant, ana, "?view=group", g, openG)
	e.order(tenant, ana, "?view=all", g, openG)
	e.order(tenant, ana, "?view=private")
	e.order(tenant, ana, "?view=all&status=closed", g, i) // explicit closed keeps its meaning: every closed one
	// the aggregates use the same scope
	code, body := e.call(ana, "GET", base(tenant)+"/counts", nil)
	if code != 200 {
		t.Fatalf("counts = %d %s", code, body)
	}

	// lifecycle policy OFF: exactly the old behaviour (the closed group is out)
	e.flags(tenant, "inbox_group_views")
	e.order(tenant, ana, "?view=group", openG)
	e.order(tenant, ana, "?view=all", openG)
	// views OFF: the plain list is as before too
	e.flags(tenant, "group_lifecycle_policy")
	e.order(tenant, ana, "", openG)
}

// C3: a subject waiting for the TEAM (open / investigating, not classified) keeps an old, read group in Todos; waiting, classified, cancelled or the switch OFF do not.
func TestReviewC3_PendingSubjectKeepsTheGroupInTodos(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF3Env(t, now)
	tenant := e.tenant()
	ana := e.member(tenant, "tenant_admin")
	conn := e.connection(tenant)
	e.flags(tenant, "inbox_group_views", "group_reply_obligations", "group_case_subjects")
	seq := 0
	// each group is old (40-50h), has no obligation and nothing unread for Ana (before her baseline)
	newGroup := func(name string, ageH int) uuid.UUID {
		g := e.group(tenant, conn.ID, name)
		e.msg(tenant, g, "inbound", "text", now.Add(-time.Duration(ageH)*time.Hour))
		return g
	}
	subject := func(g uuid.UUID, status, classification string) {
		seq++
		var class any
		if classification != "" {
			class = classification
		}
		e.sys(`INSERT INTO service_cases(id,tenant_id,case_number,case_sequence,title,conversation_id,status,classification,cancelled_at,cancel_reason)
		        VALUES($1,$2,$3,$4,'Link caiu',$5,$6::text,$7,CASE WHEN $6::text='cancelled' THEN now() END,CASE WHEN $6::text='cancelled' THEN 'duplicado' END)`,
			uuid.New(), tenant, fmt.Sprintf("GC-%d", seq), seq, g, status, class)
	}
	gNone, gInv, gOpen, gWait, gInfo, gCancelled, gSess := newGroup("none", 40), newGroup("investigating", 41), newGroup("open", 42), newGroup("waiting", 43), newGroup("informative", 44), newGroup("cancelled", 45), newGroup("session", 46)
	_ = gNone
	subject(gInv, "investigating", "")
	subject(gOpen, "open", "")
	subject(gWait, "waiting", "")
	subject(gInfo, "investigating", "informative")
	subject(gCancelled, "cancelled", "")
	// a subject tied by its origin session (not directly) counts too
	sess, cas := uuid.New(), uuid.New()
	e.sys(`INSERT INTO service_sessions(id,tenant_id,protocol,protocol_sequence,conversation_id,opened_source) VALUES($1,$2,'GS-1',1,$3,'system')`, sess, tenant, gSess)
	e.sys(`INSERT INTO service_cases(id,tenant_id,case_number,case_sequence,title,origin_session_id) VALUES($1,$2,'GS-1',99,'Via sessao',$3)`, cas, tenant, sess)
	e.sys(`INSERT INTO service_case_sessions(tenant_id,case_id,session_id,relation) VALUES($1,$2,$3,'origin')`, tenant, cas, sess)

	e.order(tenant, ana, "?view=all", gInv, gOpen, gSess)
	e.order(tenant, ana, "?view=group", gNone, gInv, gOpen, gWait, gInfo, gCancelled, gSess)

	// the subject moves to waiting for the customer: the group leaves Todos; classified as duplicate: too
	e.sys(`UPDATE service_cases SET status='waiting' WHERE conversation_id=$1`, gInv)
	e.order(tenant, ana, "?view=all", gOpen, gSess)
	e.sys(`UPDATE service_cases SET classification='duplicate' WHERE conversation_id=$1`, gOpen)
	e.order(tenant, ana, "?view=all", gSess)

	// switch OFF: the subject is no reason
	e.flags(tenant, "inbox_group_views", "group_reply_obligations")
	e.order(tenant, ana, "?view=all")
}

// C6: a send that FAILED never reaches the customer, so it does not reposition the conversation nor become its last message; a sent one does.
func TestReviewC6_FailedSendDoesNotRepositionTheConversation(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF3Env(t, now)
	tenant := e.tenant()
	ana := e.member(tenant, "tenant_admin")
	a, b := e.indiv(tenant, "A"), e.indiv(tenant, "B")
	e.msg(tenant, a, "inbound", "text", now.Add(-3*time.Hour))
	e.msg(tenant, b, "inbound", "text", now.Add(-2*time.Hour))
	e.flags(tenant, "inbox_group_views")
	e.order(tenant, ana, "", b, a)

	e.exec(`INSERT INTO messages(tenant_id,conversation_id,direction,message_type,body,status,created_at) VALUES($1,$2,'outbound','text','falhou','failed',$3)`, tenant, a, now.Add(-time.Hour))
	e.flags(tenant)
	e.order(tenant, ana, "", a, b) // switch OFF: the list is what it always was (the failed send still counts)
	e.flags(tenant, "inbox_group_views")
	e.order(tenant, ana, "", b, a) // A did not move
	if code, body := e.call(ana, "GET", base(tenant)+"/conversations", nil); code != 200 || contains(string(body), "falhou") {
		t.Fatalf("the failed send became the last message: %d %s", code, body)
	}

	e.exec(`INSERT INTO messages(tenant_id,conversation_id,direction,message_type,body,status,provider_message_id,created_at) VALUES($1,$2,'outbound','text','foi','sent','wamid-ok',$3)`, tenant, a, now.Add(-30*time.Minute))
	e.order(tenant, ana, "", a, b) // a sent one does
}

// C7: topic_in_conversation and service_case_message_in_scope (000254) are SECURITY DEFINER helpers; they answer only to the callers group_ops_flag answers to.
func TestReviewC7_AuxiliaryFunctionsCheckTheCaller(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF3Env(t, now)
	tenantA, tenantB := e.tenant(), e.tenant()
	memberA, memberB := e.member(tenantA, "tenant_admin"), e.member(tenantB, "tenant_admin")
	conn := e.connection(tenantA)
	g := e.group(tenantA, conn.ID, "G")
	msg := e.msg(tenantA, g, "inbound", "text", now.Add(-time.Hour))
	topic, cas := uuid.New(), uuid.New()
	e.exec(`INSERT INTO topic_threads(id,tenant_id,origin_conversation_id,title,source) VALUES($1,$2,$3,'t','manual')`, topic, tenantA, g)
	e.sys(`INSERT INTO service_cases(id,tenant_id,case_number,case_sequence,title,conversation_id) VALUES($1,$2,'GC-1',1,'x',$3)`, cas, tenantA, g)

	ask := func(user uuid.UUID, tenant uuid.UUID, sql string, args ...any) *bool {
		t.Helper()
		var ok *bool
		err := platformdb.WithTenantSession(context.Background(), e.app, user, false, func(ctx context.Context) error {
			return platformdb.QuerierFromContext(ctx, e.app).QueryRow(ctx, sql, args...).Scan(&ok)
		})
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	for _, c := range []struct {
		name string
		sql  string
		args []any
	}{
		{"topic_in_conversation", `SELECT topic_in_conversation($1,$2,$3)`, []any{tenantA, topic, g}},
		{"service_case_message_in_scope", `SELECT service_case_message_in_scope($1,$2,$3)`, []any{tenantA, cas, msg}},
	} {
		if r := ask(memberA, tenantA, c.sql, c.args...); r == nil || !*r {
			t.Errorf("%s: a member of the company gets %v, want true", c.name, r)
		}
		if r := ask(memberB, tenantB, c.sql, c.args...); r != nil && *r {
			t.Errorf("%s: another company's member learned it: %v", c.name, *r)
		}
		var bare *bool // a connection that never named a person
		if err := e.app.QueryRow(context.Background(), c.sql, c.args...).Scan(&bare); err != nil {
			t.Fatal(err)
		}
		if bare != nil && *bare {
			t.Errorf("%s: a connection with no person learned it", c.name)
		}
		e.exec(`UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, tenantA, memberA)
		if r := ask(memberA, tenantA, c.sql, c.args...); r != nil && *r {
			t.Errorf("%s: a revoked member still gets true", c.name)
		}
		e.exec(`UPDATE memberships SET status='active' WHERE tenant_id=$1 AND user_id=$2`, tenantA, memberA)
	}
}
