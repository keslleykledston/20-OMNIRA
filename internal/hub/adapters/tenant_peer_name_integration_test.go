package adapters_test

import (
	"context"
	"testing"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// tenant_peer_name (000251): a member reads the name of a colleague of the same company, and nothing else opens with it.
func TestTenantPeerNameAnswersOnlyTheNameAndOnlyInsideTheCompany(t *testing.T) {
	g := newGroupConvWorld(t)
	ana, reader := g.tenantMember("A", "tenant_agent", "active"), g.tenantMember("A", "tenant_agent", "active")
	left, mail, nameless := g.tenantMember("A", "tenant_agent", "revoked"), g.tenantMember("A", "tenant_agent", "active"), g.tenantMember("A", "tenant_agent", "active")
	foreign := g.tenantMember("B", "tenant_agent", "active")
	for user, name := range map[uuid.UUID]string{ana: " Ana Souza ", left: "Caio Lima", mail: "ana@example.invalid", nameless: "  ", foreign: "Bia B"} {
		g.exec(`UPDATE users SET display_name = $2 WHERE id = $1`, user, name)
	}
	g.queueScope("A", g.queue1["A"])
	g.ceiling("A", "conversation.read")
	agent := g.hubAgent("peer-name-delegate")
	g.grantKeys(g.grant(agent, "A"), "conversation.read")
	a, b := g.tenant["A"], g.tenant["B"]
	name := func(q platformdb.Querier, ctx context.Context, tenant, user uuid.UUID) string {
		var n *string
		g.must(q.QueryRow(ctx, `SELECT tenant_peer_name($1, $2)`, tenant, user).Scan(&n))
		if n == nil {
			return ""
		}
		return *n
	}
	for _, c := range []struct {
		what         string
		as           uuid.UUID
		tenant, user uuid.UUID
		want         string
	}{
		{"a colleague", reader, a, ana, "Ana Souza"},
		{"who left the company still signs what they did", reader, a, left, "Caio Lima"},
		{"an e-mail as display name", reader, a, mail, ""},
		{"a colleague without a name", reader, a, nameless, ""},
		{"somebody of another company, under ours", reader, a, foreign, ""},
		{"somebody of another company, under theirs", reader, b, foreign, ""},
		{"a member of another company about ours", foreign, a, ana, ""},
		{"a revoked member", left, a, ana, ""},
		{"a Hub agent, no member", agent, a, ana, ""},
	} {
		g.inSession(c.as, func(ctx context.Context, q platformdb.Querier) {
			if got := name(q, ctx, c.tenant, c.user); got != c.want {
				t.Errorf("%s: %q, want %q", c.what, got, c.want)
			}
		})
	}
	g.inSession(agent, func(ctx context.Context, q platformdb.Querier) {
		if !g.enter(ctx, q, agent, "A") {
			t.Fatal("could not enter the delegated context")
		}
		if got := name(q, ctx, a, ana); got != "" {
			t.Errorf("a delegated Hub agent read %q", got)
		}
	})

	// the row itself stays closed: neither the e-mail nor the identity, and nothing to write
	g.inSession(reader, func(ctx context.Context, q platformdb.Querier) {
		var rows int
		g.must(q.QueryRow(ctx, `SELECT (SELECT count(*) FROM users WHERE id = $1) + (SELECT count(*) FROM user_identities WHERE user_id = $1)`, ana).Scan(&rows))
		if rows != 0 {
			t.Errorf("an agent reads %d rows of a colleague's registration, want 0", rows)
		}
		if tag, err := q.Exec(ctx, `UPDATE users SET display_name = 'x' WHERE id = $1`, ana); err == nil && tag.RowsAffected() != 0 {
			t.Error("an agent renamed a colleague")
		}
	})
}
