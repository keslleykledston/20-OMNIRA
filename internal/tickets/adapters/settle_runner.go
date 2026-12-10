package adapters

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
)

// settleTimeout bounds one settle session (it also bounds the wait for a pool connection). It is detached from the request: see NewSettleRunner.
const settleTimeout = 30 * time.Second

// NewActRunner is the "act" runner of the short-session flows (CP.09 R9): every call is its OWN short session as `user`, re-authorized when the request acts
// for a Hub (tenancyadapters.ShortSession), and the connection goes back to the pool when fn returns. It satisfies ticketsapplication.SessionRunner.
func NewActRunner(pool *pgxpool.Pool, user uuid.UUID) ticketsapplication.SessionRunner {
	return func(ctx context.Context, fn func(ctx context.Context) error) error {
		return tenancyadapters.ShortSession(ctx, pool, user, fn)
	}
}

// NewSettleRunner is the "settle" runner: it runs fn in a SYSTEM session (platformdb.WithSystemTenantSession) of the tenant it is given. The tenant MUST be
// the one stored in the attempt row phase A committed, never anything the request says; the stores filter by that tenant too (WHERE tenant_id = ...), so an
// attempt id of another tenant matches no row. The RLS of the attempt tables accepts is_system_admin() on INSERT/UPDATE (000047, 000050, 000234).
//
// The session does NOT depend on the caller's context staying alive: a client that hung up while the CRM answered must still get the result recorded. It keeps
// the context's values and drops its cancellation, with settleTimeout as the bound.
func NewSettleRunner(pool *pgxpool.Pool) ticketsapplication.SettleRunner {
	return func(ctx context.Context, tenantID uuid.UUID, fn func(ctx context.Context) error) error {
		sctx, stop := context.WithTimeout(context.WithoutCancel(ctx), settleTimeout)
		defer stop()
		return platformdb.WithSystemTenantSession(sctx, pool, tenantID, fn)
	}
}
