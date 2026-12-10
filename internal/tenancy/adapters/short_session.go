package adapters

import (
	"context"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// ShortSession opens one short database session for `user` and, when the request acts for a Hub (the TenantContext in ctx came from the delegated door), enters
// the SAME delegated context inside it before anything runs: lock_served_tenant validates hub, contract, grant and instance live, so every session opened after
// the request's own transaction was released is re-authorized, not trusted from the first one. A revoked grant ends the very next call (ErrServeDenied).
// For a member nothing changes. There is no other way into a tenant table for a delegate: no membership is created and RLS is never bypassed.
//
// It is the building block for handlers that must not keep a transaction open while they wait for the CRM, an AI provider or any other supplier (CP.09 R9):
// authorize and record intent in one short session, release the connection, make the external call, then persist and revalidate in new short sessions.
func ShortSession(ctx context.Context, pool *pgxpool.Pool, user uuid.UUID, fn func(ctx context.Context) error) error {
	tc, _ := tenancydomain.FromContext(ctx)
	return platformdb.WithTenantSession(ctx, pool, user, false, func(c context.Context) error {
		if tc != nil && tc.Source == tenancydomain.AccessSourceHubServe {
			if tc.HubID == nil || tc.ActorID != user {
				return ErrServeDenied
			}
			if _, err := EnterServing(c, pool, *tc.HubID, tc.TenantID, user); err != nil {
				return err
			}
		}
		return fn(c)
	})
}
