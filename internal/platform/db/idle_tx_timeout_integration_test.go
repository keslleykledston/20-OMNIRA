package db_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/testhelpers"
)

// HML.03: the homologation api connects with idle_in_transaction_session_timeout (a runtime parameter of its database URL). This proves, on a real PostgreSQL,
// what the setting does to the pool and to request sessions, so the 60 s value is a measured safety net and not a guess:
//   - a request transaction left idle past the limit is terminated by the server; the handler's next statement fails and WithTenantSession returns that error
//     (nothing is committed, nothing hangs);
//   - the dead connection leaves the pool and the next request gets a healthy one;
//   - a transaction that keeps working, and a pooled connection that is idle OUTSIDE a transaction, are not touched;
//   - a short transaction under the limit commits normally.
func TestIdleInTransactionTimeoutOfTheAPIPoolRecovers(t *testing.T) {
	_, appURL := testhelpers.RequireIntegrationDatabase(t)
	sep := "?"
	if strings.Contains(appURL, "?") {
		sep = "&"
	}
	cfgURL := appURL + sep + "idle_in_transaction_session_timeout=1000&application_name=idle-tx-" + uuid.NewString()[:8]
	cfg, err := pgxpool.ParseConfig(cfgURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = 2
	ctx := context.Background()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	user := uuid.New()

	// 1. a request that waits (an external call held open by a bug) longer than the limit
	err = platformdb.WithTenantSession(ctx, pool, user, false, func(c context.Context) error {
		if _, e := platformdb.QuerierFromContext(c, pool).Exec(c, `SELECT 1`); e != nil {
			return e
		}
		time.Sleep(1800 * time.Millisecond) // idle in transaction past the 1 s limit
		_, e := platformdb.QuerierFromContext(c, pool).Exec(c, `SELECT 2`)
		return e
	})
	if err == nil {
		t.Fatal("the transaction idle past the limit was not terminated")
	}
	var one int
	// 2. the pool recovers: the server-side termination leaves at most one dead connection, which the pool drops on first use; the next acquire is healthy
	var last error
	for i := 0; i < 2; i++ {
		if last = pool.QueryRow(ctx, `SELECT 1`).Scan(&one); last == nil {
			break
		}
	}
	if last != nil {
		t.Fatalf("the pool did not recover: %v", last)
	}
	if err := platformdb.WithTenantSession(ctx, pool, user, false, func(c context.Context) error {
		_, e := platformdb.QuerierFromContext(c, pool).Exec(c, `SELECT 1`)
		return e
	}); err != nil {
		t.Fatalf("a request after the termination failed: %v", err)
	}

	// 3. a transaction that keeps issuing statements is not idle: it lives past the limit
	if err := platformdb.WithTenantSession(ctx, pool, user, false, func(c context.Context) error {
		for i := 0; i < 5; i++ {
			if _, e := platformdb.QuerierFromContext(c, pool).Exec(c, `SELECT pg_sleep(0.4)`); e != nil {
				return e
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("a busy transaction (2 s of work) must not be cut: %v", err)
	}

	// 4. a pooled connection idle OUTSIDE a transaction is untouched, however long it waits
	time.Sleep(1500 * time.Millisecond)
	if err := pool.QueryRow(ctx, `SELECT 1`).Scan(&one); err != nil {
		t.Fatalf("a connection idle outside a transaction was affected: %v", err)
	}
}
