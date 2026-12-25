package adapters_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// group-operations F8/B5: message_created_at_in_conversation (000253) was SECURITY DEFINER with no check of the caller: knowing three UUIDs was enough to learn that a message exists in
// another company's conversation and when it was written. Now it answers only to the callers group_ops_flag answers to; the triggers that use it (read cursor, reply obligation,
// evidence) keep working in the caller's own session.
func TestF8_MessageTimestampIsNoCrossTenantOracle(t *testing.T) {
	now := time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC)
	e := newF3Env(t, now)
	tenantA, tenantB := e.tenant(), e.tenant()
	memberA, memberB := e.member(tenantA, "tenant_admin"), e.member(tenantB, "tenant_admin")
	e.flags(tenantA, "inbox_group_views", "group_reply_obligations")
	conn := e.connection(tenantA)
	g := e.group(tenantA, conn.ID, "G")
	msg := e.msg(tenantA, g, "inbound", "text", now.Add(-time.Hour))

	ask := func(user uuid.UUID, tenant uuid.UUID) *time.Time {
		t.Helper()
		var at *time.Time
		err := platformdb.WithTenantSession(context.Background(), e.app, user, false, func(ctx context.Context) error {
			return platformdb.QuerierFromContext(ctx, e.app).QueryRow(ctx, `SELECT message_created_at_in_conversation($1,$2,$3)`, tenantA, g, msg).Scan(&at)
		})
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	if at := ask(memberA, tenantA); at == nil || !at.Equal(now.Add(-time.Hour)) {
		t.Fatalf("a member of the company gets the timestamp: %v", at)
	}
	if at := ask(memberB, tenantB); at != nil {
		t.Fatalf("another company's member learned the timestamp of a message of A: %v", at)
	}
	// no session at all (an application connection that never named a person)
	var bare *time.Time
	if err := e.app.QueryRow(context.Background(), `SELECT message_created_at_in_conversation($1,$2,$3)`, tenantA, g, msg).Scan(&bare); err != nil {
		t.Fatal(err)
	}
	if bare != nil {
		t.Fatalf("a connection with no person learned the timestamp: %v", bare)
	}
	// a revoked member is no member
	e.exec(`UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, tenantA, memberA)
	if at := ask(memberA, tenantA); at != nil {
		t.Fatalf("a revoked member still gets the timestamp: %v", at)
	}
	e.exec(`UPDATE memberships SET status='active' WHERE tenant_id=$1 AND user_id=$2`, tenantA, memberA)
	// the triggers keep working in the caller's session: marking read through the API
	if code, r := e.markRead(tenantA, memberA, g, msg); code != 200 || r["advanced"] != true {
		t.Fatalf("the read cursor trigger (uses the function) broke: %d %v", code, r)
	}
	if code, _ := e.markRead(tenantB, memberB, g, msg); code == 200 {
		t.Fatal("another company's member moved a cursor in A's conversation")
	}
}
