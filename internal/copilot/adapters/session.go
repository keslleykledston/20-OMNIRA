package adapters

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
)

// inSession is the Copilot's name for tenancyadapters.ShortSession (one short, re-authorized session per database touch; see there).
func inSession(ctx context.Context, pool *pgxpool.Pool, user uuid.UUID, fn func(ctx context.Context) error) error {
	return tenancyadapters.ShortSession(ctx, pool, user, fn)
}
