package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// Claim runs every few seconds over the whole group log, so its RLS must not cost one function call per stored message (migration 000248).
// The oracle is the number of policy function calls, not the clock: the host load does not change it.
func TestObserverClaimDoesNotPayThePolicyPerMessage(t *testing.T) {
	e := newEnv(t)
	const groups, perGroup = 10, 400
	want := map[uuid.UUID]uuid.UUID{} // pending message -> its tenant
	base := time.Now().UTC().Truncate(time.Second).Add(-24 * time.Hour)
	for i := 0; i < 2; i++ {
		tenant, conn := e.tenant()
		for g := 0; g < groups; g++ {
			id := e.group(tenant, conn, fmt.Sprintf("1203630000000%02d%02d@g.us", i, g), "Grupo", true)
			if g%2 == 0 {
				e.exec(`UPDATE wa_groups SET ai_observer_enabled=true WHERE id=$1`, id)
			}
			e.exec(`INSERT INTO wa_group_messages(id,tenant_id,group_id,provider_message_id,author_name,from_me,message_type,body,sent_at)
				SELECT uuid_generate_v4(),$1,$2,'h'||n,'Cliente',false,'text','histórico '||n,$3::timestamptz + n * interval '1 second' FROM generate_series(1,$4::int) n`,
				tenant, id, base, perGroup)
			e.exec(`INSERT INTO wa_group_message_suggestions(tenant_id,group_message_id,category)
				SELECT tenant_id,id,'other' FROM wa_group_messages WHERE tenant_id=$1 AND group_id=$2`, tenant, id)
			if g == 0 {
				want[e.msg(tenant, id, "novo", "mensagem nova", false, base.Add(time.Hour))] = tenant
			}
		}
	}
	e.exec(`ANALYZE`)

	e.exec(`ALTER ROLE omnira_app SET track_functions = 'all'`)
	t.Cleanup(func() { _, _ = e.seed.Exec(context.Background(), `ALTER ROLE omnira_app RESET track_functions`) })
	calls := func() int {
		return e.count(`SELECT COALESCE(sum(calls),0)::int FROM pg_stat_user_functions
			WHERE funcname IN ('has_active_membership','is_system_admin','current_user_id')`)
	}
	before := calls()
	app, err := pgxpool.New(e.ctx, os.Getenv("OMNIRA_APP_DATABASE_URL"))
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	got, err := NewPostgresObserverRepository(app).Claim(e.ctx, 20)
	took := time.Since(start)
	app.Close() // the backend reports its function counters when it exits
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	if len(got) != len(want) {
		t.Fatalf("claimed %d messages, want the %d pending ones", len(got), len(want))
	}
	for _, c := range got {
		if want[c.ID] != c.TenantID {
			t.Fatalf("unexpected candidate %+v", c)
		}
	}
	n := 0
	for deadline := time.Now().Add(10 * time.Second); n == 0 && time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		n = calls() - before
	}
	t.Logf("claim over %d messages: %s, %d policy function calls", 2*groups*perGroup, took, n)
	if n == 0 {
		t.Fatal("no policy function call was counted: the oracle is not measuring")
	}
	if n > 2*groups*perGroup/10 {
		t.Fatalf("%d policy function calls for %d stored messages: the policy is paid per row", n, 2*groups*perGroup)
	}
}

// Migration 000248 only moves work: who reads which tenant's group rows stays the same, for reads and writes, and a revoked membership or a
// session without identity reads nothing.
func TestGroupReadPoliciesKeepTenantIsolation(t *testing.T) {
	e := newEnv(t)
	tenantA, connA := e.tenant()
	tenantB, connB := e.tenant()
	at := time.Now().UTC().Add(-time.Hour)
	seed := func(tenant uuid.UUID, group uuid.UUID) {
		m := e.msg(tenant, group, "m1", "oi", false, at)
		e.exec(`INSERT INTO wa_group_message_suggestions(tenant_id,group_message_id,category) VALUES($1,$2,'info')`, tenant, m)
		e.exec(`INSERT INTO wa_group_message_analysis(tenant_id,group_message_id,kind,status,body) VALUES($1,$2,'description','done','x')`, tenant, m)
	}
	groupB := e.group(tenantB, connB, jid1, "B", true)
	seed(tenantA, e.group(tenantA, connA, jid1, "A", true))
	seed(tenantB, groupB)

	subjects := []struct {
		name         string
		user         uuid.UUID
		system       bool
		seesA, seesB int
	}{
		{"member of A", e.member(tenantA, "tenant_admin", "active"), false, 1, 0},
		{"member of B", e.member(tenantB, "tenant_admin", "active"), false, 0, 1},
		{"revoked member of A", e.member(tenantA, "tenant_admin", "revoked"), false, 0, 0},
		{"no identity", uuid.Nil, false, 0, 0},
		{"system", uuid.Nil, true, 1, 1},
	}
	for _, s := range subjects {
		for _, table := range []string{"wa_groups", "wa_group_messages", "wa_group_message_suggestions", "wa_group_message_analysis"} {
			err := platformdb.WithTenantSession(e.ctx, e.app, s.user, s.system, func(ctx context.Context) error {
				q := platformdb.QuerierFromContext(ctx, e.app)
				for tenant, want := range map[uuid.UUID]int{tenantA: s.seesA, tenantB: s.seesB} {
					var n int
					if err := q.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE tenant_id=$1`, tenant).Scan(&n); err != nil {
						return err
					}
					if n != want {
						t.Errorf("%s reads %d rows of %s, want %d", s.name, n, table, want)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatalf("%s on %s: %v", s.name, table, err)
			}
		}
	}

	// writes across tenants: an UPDATE finds nothing, an INSERT is refused
	err := platformdb.WithTenantSession(e.ctx, e.app, subjects[0].user, false, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, e.app)
		tag, err := q.Exec(ctx, `UPDATE wa_groups SET name='invadido' WHERE id=$1`, groupB)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 0 {
			t.Error("a member of A updated a group of B")
		}
		_, err = q.Exec(ctx, `INSERT INTO wa_group_messages(tenant_id,group_id,provider_message_id,body,sent_at) VALUES($1,$2,'x','x',now())`, tenantB, groupB)
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("a member of A writing a message into B: %v, want an RLS refusal (42501)", err)
	}
}
