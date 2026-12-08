package delivery_test

// Homologation recipient guard on real Postgres (omnira_app, RLS): the delivery worker + the REAL ChannelService (Postgres connection
// repository) with OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST holding only the test group. A person's message to another group and a reply to
// a contact off the list end `failed` / recipient_not_allowlisted without the provider being called; the listed group goes out.

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channelapp "github.com/omnira/omnira/internal/channels/application"
	"github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/channels/ports"
	"github.com/omnira/omnira/internal/platform/sessionctx"
	"github.com/omnira/omnira/internal/testhelpers"
	"github.com/omnira/omnira/internal/worker/delivery"
)

type countingProvider struct {
	calls int
	chats []string
}

func (p *countingProvider) Metadata() ports.ProviderMetadata {
	return ports.ProviderMetadata{Name: domain.ProviderWAHA, Kind: domain.ProviderKindUnofficial}
}
func (p *countingProvider) IsConfigured(context.Context, domain.ChannelConnection) bool { return true }
func (p *countingProvider) CheckHealth(context.Context, domain.ChannelConnection) (ports.HealthStatus, error) {
	return ports.HealthStatus{Reachable: true}, nil
}
func (p *countingProvider) VerifyWebhook(context.Context, domain.ChannelConnection, ports.WebhookVerificationRequest) error {
	return nil
}
func (p *countingProvider) ParseInbound(context.Context, domain.ChannelConnection, []byte) (*domain.InboundMessage, error) {
	return nil, ports.ErrCapabilityNotSupported
}
func (p *countingProvider) SendText(_ context.Context, _ domain.ChannelConnection, m domain.OutboundTextMessage) (*domain.SendResult, error) {
	p.calls++
	p.chats = append(p.chats, m.ProviderChatID+m.ToE164)
	return &domain.SendResult{ProviderMessageID: "true_" + m.ProviderChatID + "_" + m.IdempotencyKey, State: domain.DeliveryStateSent}, nil
}
func (p *countingProvider) SendMedia(context.Context, domain.ChannelConnection, domain.OutboundMediaMessage) (*domain.SendResult, error) {
	p.calls++
	return nil, ports.ErrCapabilityNotSupported
}
func (p *countingProvider) SendTemplate(context.Context, domain.ChannelConnection, domain.OutboundTemplateMessage) (*domain.SendResult, error) {
	p.calls++
	return nil, ports.ErrCapabilityNotSupported
}
func (p *countingProvider) NewMessageID(context.Context, domain.ChannelConnection) (string, error) {
	return "RES" + uuid.NewString()[:8], nil
}
func (p *countingProvider) DownloadMedia(context.Context, domain.ChannelConnection, domain.InboundMedia) (*domain.MediaContent, error) {
	return nil, ports.ErrCapabilityNotSupported
}
func (p *countingProvider) HandleDeliveryStatus(context.Context, domain.ChannelConnection, []byte) (*domain.DeliveryStatusUpdate, error) {
	return nil, ports.ErrCapabilityNotSupported
}

func TestPostgresRecipientAllowlistRefusesBeforeTheProvider(t *testing.T) {
	seedURL, appURL := testhelpers.RequireIntegrationDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	seed, err := pgxpool.New(ctx, seedURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(seed.Close)
	app, err := pgxpool.New(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	sys := func(c context.Context, sql string, args ...any) {
		t.Helper()
		tx, err := seed.Begin(c)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(c)
		if err := sessionctx.Set(c, tx, uuid.Nil, true); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(c, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		if err := tx.Commit(c); err != nil {
			t.Fatal(err)
		}
	}
	tenant, conn, user := uuid.New(), uuid.New(), uuid.New()
	listedGroup, otherGroup, contact := uuid.New(), uuid.New(), uuid.New()
	convListed, convOther, convContact := uuid.New(), uuid.New(), uuid.New()
	sys(ctx, `INSERT INTO tenants(id,legal_name,status) VALUES($1,$2,'active')`, tenant, "RG "+tenant.String())
	t.Cleanup(func() { sys(context.Background(), `DELETE FROM tenants WHERE id=$1`, tenant) })
	sys(ctx, `INSERT INTO users (id, external_subject, email, display_name, status) VALUES ($1,$2,$3,'p','active')`, user, user.String(), user.String()+"@example.com")
	t.Cleanup(func() { sys(context.Background(), `DELETE FROM users WHERE id=$1`, user) })
	sys(ctx, `INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status,capabilities) VALUES($1,$2,'whatsapp','waha','unofficial',$3,'active','["text"]')`, conn, tenant, conn.String())
	sys(ctx, `INSERT INTO wa_groups (id, tenant_id, channel_connection_id, provider_group_id, name, enabled) VALUES ($1,$2,$3,'120363000000000077@g.us','Teste',true)`, listedGroup, tenant, conn)
	sys(ctx, `INSERT INTO wa_groups (id, tenant_id, channel_connection_id, provider_group_id, name, enabled) VALUES ($1,$2,$3,'120363000000000078@g.us','Outro',true)`, otherGroup, tenant, conn)
	sys(ctx, `INSERT INTO contacts(id,tenant_id,display_name,phone_e164) VALUES($1,$2,'C','+5511999990042')`, contact, tenant)
	sys(ctx, `INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title) VALUES ($1,$2,$3,$4,'group','Teste')`, convListed, tenant, listedGroup, conn)
	sys(ctx, `INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title) VALUES ($1,$2,$3,$4,'group','Outro')`, convOther, tenant, otherGroup, conn)
	sys(ctx, `INSERT INTO conversations(id,tenant_id,contact_id,channel_connection_id,status) VALUES($1,$2,$3,$4,'open')`, convContact, tenant, contact, conn)
	queue := func(conv uuid.UUID) uuid.UUID {
		id := uuid.New()
		sys(ctx, `INSERT INTO messages(id,tenant_id,conversation_id,channel_connection_id,direction,message_type,body,status,sent_by_user_id)
		          SELECT $1,tenant_id,id,channel_connection_id,'outbound','text','oi','queued',$3 FROM conversations WHERE id=$2`, id, conv, user)
		return id
	}
	row := func(id uuid.UUID) (status, reason string) {
		t.Helper()
		tx, err := seed.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if err := sessionctx.Set(ctx, tx, uuid.Nil, true); err != nil {
			t.Fatal(err)
		}
		var r *string
		if err := tx.QueryRow(ctx, `SELECT status, failure_reason FROM messages WHERE id=$1`, id).Scan(&status, &r); err != nil {
			t.Fatal(err)
		}
		if r != nil {
			reason = *r
		}
		return
	}

	provider := &countingProvider{}
	registry := channelapp.NewMapProviderRegistry()
	registry.Register(domain.ProviderWAHA, provider)
	allow, err := channelapp.ParseRecipientAllowlist("120363000000000077@g.us")
	if err != nil {
		t.Fatal(err)
	}
	svc := channelapp.NewChannelService(channeladapters.NewPostgresChannelConnectionRepository(app), registry).WithRecipientAllowlist(allow)
	h, err := delivery.NewHandler(delivery.NewPostgresOutboundStore(app), svc, 3)
	if err != nil {
		t.Fatal(err)
	}
	job := func(id uuid.UUID) []byte {
		raw, _ := json.Marshal(map[string]any{"aggregate_id": id.String(), "tenant_id": tenant.String()})
		return raw
	}

	for name, conv := range map[string]uuid.UUID{"other group": convOther, "contact off the list": convContact} {
		m := queue(conv)
		if err := h.Handle(ctx, job(m), 1); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if s, r := row(m); s != "failed" || r != "recipient_not_allowlisted" {
			t.Fatalf("%s: status=%s reason=%q", name, s, r)
		}
	}
	if provider.calls != 0 {
		t.Fatalf("provider called %d times for refused recipients", provider.calls)
	}
	m := queue(convListed)
	if err := h.Handle(ctx, job(m), 1); err != nil {
		t.Fatal(err)
	}
	if s, r := row(m); s != "sent" || r != "" {
		t.Fatalf("listed group: status=%s reason=%q", s, r)
	}
	if provider.calls != 1 || provider.chats[0] != "120363000000000077@g.us" {
		t.Fatalf("provider calls=%d chats=%v", provider.calls, provider.chats)
	}
}
