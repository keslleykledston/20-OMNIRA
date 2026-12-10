package adapters

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
)

// ShortRunner adapts tenancyadapters.ShortSession to the ticket services' SessionRunner: every call is its own short database session for `user` (re-authorized
// through the Hub when the request acts for one), so a handler can release the request's transaction and still let the service touch the database only
// in short sessions around the external call (CP.09 R9).
func ShortRunner(pool *pgxpool.Pool, user uuid.UUID) ticketsapplication.SessionRunner {
	return func(ctx context.Context, fn func(ctx context.Context) error) error {
		return tenancyadapters.ShortSession(ctx, pool, user, fn)
	}
}
