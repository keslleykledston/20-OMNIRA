package adapters

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	inboxapp "github.com/omnira/omnira/internal/inbox/application"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/testhelpers"
)

// slowCRM is a CRM whose contact creation takes a while and which then finds what it created by phone.
type slowCRM struct {
	mu      sync.Mutex
	created map[string]string
	creates int
}

func (c *slowCRM) FindCustomerByPhone(_ context.Context, phone, _ string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.created[phone], nil
}

func (c *slowCRM) CreateContact(_ context.Context, _, phone, _ string) (string, error) {
	time.Sleep(300 * time.Millisecond) // the window in which a second message of the same new contact arrives
	c.mu.Lock()
	defer c.mu.Unlock()
	c.creates++
	id := uuid.NewString()
	c.created[phone] = id
	return id, nil
}

// Two messages of a brand-new contact arriving at the same time create ONE contact in the CRM: the contact upsert
// (INSERT .. ON CONFLICT DO UPDATE) makes the second ingestion wait for the first to commit, and it then finds the
// open conversation instead of opening (and syncing) another.
func TestSimultaneousFirstMessagesCreateOneCRMContact(t *testing.T) {
	seedURL, appURL := testhelpers.RequireIntegrationDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	seed, err := pgxpool.New(ctx, seedURL)
	if err != nil {
		t.Fatal(err)
	}
	defer seed.Close()
	app, err := pgxpool.New(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	var roleID uuid.UUID
	if err := seed.QueryRow(ctx, `SELECT id FROM roles WHERE key='tenant_admin' AND tenant_id IS NULL LIMIT 1`).Scan(&roleID); err != nil {
		t.Fatal(err)
	}
	tenant, user, connectionID := uuid.New(), uuid.New(), uuid.New()
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO users(id,external_subject,email,status) VALUES($1,$2,$3,'active')`, []any{user, user, user.String() + "@invalid"}},
		{`INSERT INTO tenants(id,legal_name,status) VALUES($1,$2,'active')`, []any{tenant, tenant.String()}},
		{`INSERT INTO memberships(tenant_id,user_id,role_id,status) VALUES($1,$2,$3,'active')`, []any{tenant, user, roleID}},
		{`INSERT INTO queues(id,tenant_id,name,mode,is_default) VALUES($1,$2,'Default','round_robin',true)`, []any{uuid.New(), tenant}},
		{`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status) VALUES($1,$2,'whatsapp','waha','unofficial',$3,'active')`, []any{connectionID, tenant, connectionID.String()}},
	} {
		if _, err := seed.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = seed.Exec(context.Background(), `DELETE FROM tenants WHERE id=$1`, tenant)
		_, _ = seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, user)
	})

	crm := &slowCRM{created: map[string]string{}}
	store := NewPostgresInboundStore(app)
	svc := inboxapp.NewInboundService(store, store, store, TicketStore{store}).WithCRM(crm, uuid.NewString()).WithCRMAutoCreate(true)
	connection := channeldomain.ChannelConnection{ID: connectionID, TenantID: tenant}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			in := channeldomain.InboundMessage{ConnectionID: connectionID.String(), ProviderMessageID: fmt.Sprintf("p-%d", i), FromE164: "+5511988887777", Text: "oi"}
			errs <- platformdb.WithTenantSession(ctx, app, user, false, func(sc context.Context) error {
				tc, e := tenancydomain.NewTenantContext(tenant, user, tenancydomain.AccessSourceDirect)
				if e != nil {
					return e
				}
				_, e = svc.Ingest(tenancydomain.WithTenantContext(sc, tc), connection, in)
				return e
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		if e != nil {
			t.Fatalf("ingest: %v", e)
		}
	}
	if crm.creates != 1 {
		t.Fatalf("CRM contacts created: %d, want 1", crm.creates)
	}
	var conversations, messages int
	if err := seed.QueryRow(ctx, `SELECT count(*) FROM conversations WHERE tenant_id=$1`, tenant).Scan(&conversations); err != nil {
		t.Fatal(err)
	}
	if err := seed.QueryRow(ctx, `SELECT count(*) FROM messages WHERE tenant_id=$1`, tenant).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if conversations != 1 || messages != 2 {
		t.Fatalf("conversations=%d messages=%d, want 1 and 2", conversations, messages)
	}
}
