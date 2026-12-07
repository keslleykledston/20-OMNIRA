package adapters

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/testhelpers"
)

// ADR-0061 adversarial RLS tests: Tenant A/B cross-access, revoked membership, and the two app-level
// invariants (one primary link per group, removal is soft and never touches the underlying group).

var communitiesSeq atomic.Int64

func nextCommunitiesPhone() string {
	return fmt.Sprintf("+5511%09d", communitiesSeq.Add(1)+time.Now().Unix()%100000)
}

// nextCommunitiesProviderGroupID matches wa_groups_provider_id_format (digits only, 5-20, then "@g.us").
func nextCommunitiesProviderGroupID() string {
	return fmt.Sprintf("%015d@g.us", communitiesSeq.Add(1)+time.Now().Unix()%100000)
}

func communitiesSeedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	dbURL, _ := testhelpers.RequireIntegrationDatabase(t)
	return openCommunitiesPool(t, dbURL)
}

func communitiesAppPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	_, dbURL := testhelpers.RequireIntegrationDatabase(t)
	return openCommunitiesPool(t, dbURL)
}

func openCommunitiesPool(t *testing.T, dbURL string) *pgxpool.Pool {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

// communityFixture is one tenant with an active member, a channel connection, a wa_group, a 1:1
// conversation and a customer account — the minimum needed to exercise every new table.
type communityFixture struct {
	tenantID       uuid.UUID
	userID         uuid.UUID
	groupID        uuid.UUID
	conversationID uuid.UUID
	accountID      uuid.UUID
}

func seedCommunityFixture(t *testing.T, pool *pgxpool.Pool, membershipStatus string) communityFixture {
	t.Helper()
	ctx := context.Background()
	f := communityFixture{
		tenantID:       uuid.New(),
		userID:         uuid.New(),
		groupID:        uuid.New(),
		conversationID: uuid.New(),
		accountID:      uuid.New(),
	}

	if _, err := pool.Exec(ctx,
		`INSERT INTO tenants (id, legal_name, isolation_profile, status) VALUES ($1,$2,'shared_strong_isolation','active')`,
		f.tenantID, "communities-"+f.tenantID.String()[:8]); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO users (id, external_subject, email, status) VALUES ($1,$2,$3,'active')`,
		f.userID, f.userID.String(), f.userID.String()+"@example.com"); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	var roleID uuid.UUID
	if err := pool.QueryRow(ctx,
		`SELECT id FROM roles WHERE key='tenant_admin' AND tenant_id IS NULL LIMIT 1`).Scan(&roleID); err != nil {
		t.Fatalf("seed role: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO memberships (id, tenant_id, user_id, role_id, status) VALUES ($1,$2,$3,$4,$5)`,
		uuid.New(), f.tenantID, f.userID, roleID, membershipStatus); err != nil {
		t.Fatalf("seed membership: %v", err)
	}

	connID := uuid.New()
	if _, err := pool.Exec(ctx,
		`INSERT INTO channel_connections (id, tenant_id, channel, provider, provider_kind, external_number_id, status, capabilities)
		 VALUES ($1,$2,'whatsapp','waha','unofficial',$3,'active','["text"]')`,
		connID, f.tenantID, "comm-"+f.tenantID.String()[:8]); err != nil {
		t.Fatalf("seed channel connection: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO wa_groups (id, tenant_id, channel_connection_id, provider_group_id, name, enabled)
		 VALUES ($1,$2,$3,$4,'Fixture group', true)`,
		f.groupID, f.tenantID, connID, nextCommunitiesProviderGroupID()); err != nil {
		t.Fatalf("seed wa_group: %v", err)
	}

	contactID := uuid.New()
	if _, err := pool.Exec(ctx,
		`INSERT INTO contacts (id, tenant_id, display_name, phone_e164) VALUES ($1,$2,'Contact',$3)`,
		contactID, f.tenantID, nextCommunitiesPhone()); err != nil {
		t.Fatalf("seed contact: %v", err)
	}
	if _, err := pool.Exec(ctx,
		`INSERT INTO conversations (id, tenant_id, contact_id, status) VALUES ($1,$2,$3,'open')`,
		f.conversationID, f.tenantID, contactID); err != nil {
		t.Fatalf("seed conversation: %v", err)
	}

	if _, err := pool.Exec(ctx,
		`INSERT INTO customer_accounts (id, tenant_id, name) VALUES ($1,$2,'Fixture account')`,
		f.accountID, f.tenantID); err != nil {
		t.Fatalf("seed customer account: %v", err)
	}

	t.Cleanup(func() {
		bg := context.Background()
		_, _ = pool.Exec(bg, `DELETE FROM tenants WHERE id=$1`, f.tenantID)
		_, _ = pool.Exec(bg, `DELETE FROM users WHERE id=$1`, f.userID)
	})
	return f
}

func communitiesAsTenant(t *testing.T, pool *pgxpool.Pool, f communityFixture, fn func(ctx context.Context) error) error {
	t.Helper()
	return platformdb.WithTenantSession(context.Background(), pool, f.userID, false, func(sessionCtx context.Context) error {
		tc, err := tenancydomain.NewTenantContext(f.tenantID, f.userID, tenancydomain.AccessSourceDirect)
		if err != nil {
			return err
		}
		return fn(tenancydomain.WithTenantContext(sessionCtx, tc))
	})
}

func seedCommunity(t *testing.T, pool *pgxpool.Pool, f communityFixture) uuid.UUID {
	t.Helper()
	id := uuid.New()
	if _, err := pool.Exec(context.Background(),
		`INSERT INTO operational_communities (id, tenant_id, name, created_by, updated_by) VALUES ($1,$2,'Fixture community',$3,$3)`,
		id, f.tenantID, f.userID); err != nil {
		t.Fatalf("seed community: %v", err)
	}
	return id
}

// --- Tenant isolation: operational_communities ---

func TestOperationalCommunitiesReadIsScopedToTheSessionTenant(t *testing.T) {
	seed, app := communitiesSeedPool(t), communitiesAppPool(t)
	a := seedCommunityFixture(t, seed, "active")
	b := seedCommunityFixture(t, seed, "active")
	communityA := seedCommunity(t, seed, a)
	communityB := seedCommunity(t, seed, b)

	if err := communitiesAsTenant(t, app, a, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, app)
		var own int
		if err := q.QueryRow(ctx, `SELECT count(*) FROM operational_communities WHERE id=$1`, communityA).Scan(&own); err != nil {
			return err
		}
		if own != 1 {
			t.Fatalf("tenant A should see its own community, got %d rows", own)
		}
		// Knowing tenant B's id must be exactly as useless as a random UUID — no enumeration oracle.
		var foreign int
		if err := q.QueryRow(ctx, `SELECT count(*) FROM operational_communities WHERE id=$1`, communityB).Scan(&foreign); err != nil {
			return err
		}
		if foreign != 0 {
			t.Fatalf("tenant A read %d rows of tenant B's community", foreign)
		}
		return nil
	}); err != nil {
		t.Fatalf("tenant A session: %v", err)
	}
}

// Inserting a community under another tenant's id must be rejected by RLS's WITH CHECK, not silently
// re-owned.
func TestOperationalCommunitiesInsertUnderForeignTenantIsRejected(t *testing.T) {
	seed, app := communitiesSeedPool(t), communitiesAppPool(t)
	a := seedCommunityFixture(t, seed, "active")
	b := seedCommunityFixture(t, seed, "active")

	err := communitiesAsTenant(t, app, a, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, app)
		_, execErr := q.Exec(ctx,
			`INSERT INTO operational_communities (id, tenant_id, name, created_by, updated_by) VALUES ($1,$2,'Hostile',$3,$3)`,
			uuid.New(), b.tenantID, a.userID)
		return execErr
	})
	if err == nil {
		t.Fatal("tenant A inserted a community owned by tenant B")
	}
}

// Updating a community id that belongs to another tenant must affect zero rows, even though the id is a
// real, existing UUID.
func TestOperationalCommunitiesUpdateOfForeignRowIsIneffective(t *testing.T) {
	seed, app := communitiesSeedPool(t), communitiesAppPool(t)
	a := seedCommunityFixture(t, seed, "active")
	b := seedCommunityFixture(t, seed, "active")
	foreignID := seedCommunity(t, seed, b)

	if err := communitiesAsTenant(t, app, a, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, app)
		_, execErr := q.Exec(ctx, `UPDATE operational_communities SET name='Renamed by A' WHERE id=$1`, foreignID)
		return execErr
	}); err != nil {
		t.Fatalf("update attempt errored unexpectedly: %v", err)
	}

	var name string
	if err := seed.QueryRow(context.Background(), `SELECT name FROM operational_communities WHERE id=$1`, foreignID).Scan(&name); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if name != "Fixture community" {
		t.Fatalf("tenant A mutated tenant B's community: name=%q", name)
	}
}

func TestOperationalCommunitiesRevokedMembershipLosesAccess(t *testing.T) {
	seed, app := communitiesSeedPool(t), communitiesAppPool(t)
	f := seedCommunityFixture(t, seed, "revoked")
	seedCommunity(t, seed, f)

	if err := communitiesAsTenant(t, app, f, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, app)
		var n int
		if err := q.QueryRow(ctx, `SELECT count(*) FROM operational_communities WHERE tenant_id=$1`, f.tenantID).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("revoked membership still read %d communities", n)
		}
		return nil
	}); err != nil {
		t.Fatalf("revoked session: %v", err)
	}
}

func TestOperationalCommunitiesDeleteIsDeniedToRuntimeRole(t *testing.T) {
	seed, app := communitiesSeedPool(t), communitiesAppPool(t)
	f := seedCommunityFixture(t, seed, "active")
	id := seedCommunity(t, seed, f)

	err := communitiesAsTenant(t, app, f, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, app)
		_, execErr := q.Exec(ctx, `DELETE FROM operational_communities WHERE id=$1`, id)
		return execErr
	})
	if err == nil {
		t.Fatal("runtime role was allowed to DELETE a community (archive-only table)")
	}

	var alive bool
	if err := seed.QueryRow(context.Background(), `SELECT EXISTS(SELECT 1 FROM operational_communities WHERE id=$1)`, id).Scan(&alive); err != nil {
		t.Fatalf("read back: %v", err)
	}
	if !alive {
		t.Fatal("community was deleted despite the denial")
	}
}

// --- community_item_links: cross-tenant FK defense and app-level invariants ---

// Linking a community to ANOTHER tenant's group must fail at the composite FK, even from inside a valid
// session for the community's own (correct) tenant — the FK target's tenant_id simply never matches.
func TestCommunityItemLinkToForeignGroupIsRejected(t *testing.T) {
	seed, app := communitiesSeedPool(t), communitiesAppPool(t)
	a := seedCommunityFixture(t, seed, "active")
	b := seedCommunityFixture(t, seed, "active")
	communityA := seedCommunity(t, seed, a)

	err := communitiesAsTenant(t, app, a, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, app)
		_, execErr := q.Exec(ctx,
			`INSERT INTO community_item_links (id, tenant_id, community_id, group_id, classification, origin, created_by)
			 VALUES ($1,$2,$3,$4,'primary','manual',$5)`,
			uuid.New(), a.tenantID, communityA, b.groupID, a.userID)
		return execErr
	})
	if err == nil {
		t.Fatal("tenant A linked its community to tenant B's group")
	}
}

func TestCommunityItemLinkOnlyOnePrimaryPerGroup(t *testing.T) {
	seed, app := communitiesSeedPool(t), communitiesAppPool(t)
	a := seedCommunityFixture(t, seed, "active")
	communityOne := seedCommunity(t, seed, a)
	communityTwo := seedCommunity(t, seed, a)

	err := communitiesAsTenant(t, app, a, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, app)
		if _, err := q.Exec(ctx,
			`INSERT INTO community_item_links (id, tenant_id, community_id, group_id, classification, origin, created_by)
			 VALUES ($1,$2,$3,$4,'primary','manual',$5)`,
			uuid.New(), a.tenantID, communityOne, a.groupID, a.userID); err != nil {
			return err
		}
		_, err := q.Exec(ctx,
			`INSERT INTO community_item_links (id, tenant_id, community_id, group_id, classification, origin, created_by)
			 VALUES ($1,$2,$3,$4,'primary','manual',$5)`,
			uuid.New(), a.tenantID, communityTwo, a.groupID, a.userID)
		return err
	})
	if err == nil {
		t.Fatal("a second primary community link for the same group was accepted")
	}
}

// Removing a link is soft; the underlying group must survive untouched, and a physical DELETE of the link
// row itself must stay denied to the runtime role (history is a record, same policy as wa_group_proposals).
func TestCommunityItemLinkRemovalIsSoftAndNeverTouchesTheGroup(t *testing.T) {
	seed, app := communitiesSeedPool(t), communitiesAppPool(t)
	a := seedCommunityFixture(t, seed, "active")
	community := seedCommunity(t, seed, a)
	linkID := uuid.New()
	if _, err := seed.Exec(context.Background(),
		`INSERT INTO community_item_links (id, tenant_id, community_id, group_id, classification, origin, created_by)
		 VALUES ($1,$2,$3,$4,'primary','manual',$5)`,
		linkID, a.tenantID, community, a.groupID, a.userID); err != nil {
		t.Fatalf("seed link: %v", err)
	}

	if err := communitiesAsTenant(t, app, a, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, app)
		_, err := q.Exec(ctx,
			`UPDATE community_item_links SET status='removed', removed_by=$1, removed_at=now() WHERE id=$2`,
			a.userID, linkID)
		return err
	}); err != nil {
		t.Fatalf("soft removal: %v", err)
	}

	var groupAlive bool
	if err := seed.QueryRow(context.Background(), `SELECT EXISTS(SELECT 1 FROM wa_groups WHERE id=$1)`, a.groupID).Scan(&groupAlive); err != nil {
		t.Fatalf("read back group: %v", err)
	}
	if !groupAlive {
		t.Fatal("removing the community link deleted the underlying group")
	}

	err := communitiesAsTenant(t, app, a, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, app)
		_, execErr := q.Exec(ctx, `DELETE FROM community_item_links WHERE id=$1`, linkID)
		return execErr
	})
	if err == nil {
		t.Fatal("runtime role was allowed to DELETE a community item link")
	}
}

// --- community_user_preferences: per-user, not just per-tenant ---

// Two members of the SAME tenant must not see each other's preferences — this table's RLS predicate is
// narrower than plain tenant isolation.
func TestCommunityUserPreferencesAreScopedToTheOwningUser(t *testing.T) {
	seed, app := communitiesSeedPool(t), communitiesAppPool(t)
	a := seedCommunityFixture(t, seed, "active")
	community := seedCommunity(t, seed, a)

	secondUser := uuid.New()
	if _, err := seed.Exec(context.Background(),
		`INSERT INTO users (id, external_subject, email, status) VALUES ($1,$2,$3,'active')`,
		secondUser, secondUser.String(), secondUser.String()+"@example.com"); err != nil {
		t.Fatalf("seed second user: %v", err)
	}
	var roleID uuid.UUID
	if err := seed.QueryRow(context.Background(), `SELECT id FROM roles WHERE key='tenant_admin' AND tenant_id IS NULL LIMIT 1`).Scan(&roleID); err != nil {
		t.Fatalf("seed role: %v", err)
	}
	if _, err := seed.Exec(context.Background(),
		`INSERT INTO memberships (id, tenant_id, user_id, role_id, status) VALUES ($1,$2,$3,$4,'active')`,
		uuid.New(), a.tenantID, secondUser, roleID); err != nil {
		t.Fatalf("seed second membership: %v", err)
	}
	t.Cleanup(func() { _, _ = seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, secondUser) })

	if _, err := seed.Exec(context.Background(),
		`INSERT INTO community_user_preferences (id, tenant_id, user_id, community_id, is_favorite) VALUES ($1,$2,$3,$4,true)`,
		uuid.New(), a.tenantID, secondUser, community); err != nil {
		t.Fatalf("seed second user's preference: %v", err)
	}

	if err := communitiesAsTenant(t, app, a, func(ctx context.Context) error {
		q := platformdb.QuerierFromContext(ctx, app)
		var n int
		if err := q.QueryRow(ctx, `SELECT count(*) FROM community_user_preferences WHERE tenant_id=$1 AND community_id=$2`,
			a.tenantID, community).Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Fatalf("user A read %d preference rows belonging to user B in the same tenant", n)
		}
		return nil
	}); err != nil {
		t.Fatalf("tenant A, user A session: %v", err)
	}
}

// --- schema hardening: every new table has RLS and FORCE RLS, and the runtime role cannot bypass it ---

func TestOperationalCommunitiesTablesEnforceRLS(t *testing.T) {
	app := communitiesAppPool(t)
	ctx := context.Background()

	tables := []string{
		"operational_communities",
		"community_item_links",
		"community_classification_rules",
		"community_classification_suggestions",
		"community_user_preferences",
	}
	for _, table := range tables {
		var rls, force bool
		if err := app.QueryRow(ctx,
			`SELECT relrowsecurity, relforcerowsecurity FROM pg_class WHERE relname=$1`, table).Scan(&rls, &force); err != nil {
			t.Fatalf("inspect table %s: %v", table, err)
		}
		if !rls || !force {
			t.Fatalf("%s must have RLS and FORCE RLS, got rls=%v force=%v", table, rls, force)
		}
	}

	var isSuper, bypassRLS bool
	if err := app.QueryRow(ctx, `SELECT rolsuper, rolbypassrls FROM pg_roles WHERE rolname = current_user`).Scan(&isSuper, &bypassRLS); err != nil {
		t.Fatalf("inspect runtime role: %v", err)
	}
	if isSuper || bypassRLS {
		t.Fatalf("runtime role must be NOSUPERUSER/NOBYPASSRLS, got super=%v bypassrls=%v", isSuper, bypassRLS)
	}
}
