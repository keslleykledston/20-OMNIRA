package application_test

// Homologation recipient guard (OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST): when set, a send to any address outside the list is refused
// in ChannelService — the single exit every send path goes through — before the provider is called. Empty = unchanged behavior.

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/channels/application"
	"github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/channels/ports"
)

const (
	testGroup = "120363000000000077@g.us"
	testPhone = "+5511988880001"
)

func TestParseRecipientAllowlist(t *testing.T) {
	if a, err := application.ParseRecipientAllowlist("   "); err != nil || a != nil {
		t.Fatalf("blank list must mean no guard: %v %v", a, err)
	}
	a, err := application.ParseRecipientAllowlist(" 120363000000000077@G.US, +5511988880001;5511988880002@c.us\t12345678901234@lid ")
	if err != nil {
		t.Fatal(err)
	}
	if a.Len() != 4 {
		t.Fatalf("entries=%d, want 4", a.Len())
	}
	for _, bad := range []string{"120363000000000077@g.us\n+5511988880009", "+5511988880001\r", "abc", "+0", "123@g.us@x", "120363000000000077@broadcast", "+55 11 98888 0001"} {
		if _, err := application.ParseRecipientAllowlist(bad); err == nil {
			t.Fatalf("%q must be rejected", bad)
		}
	}
}

func TestRecipientAllowlistAllows(t *testing.T) {
	a, err := application.ParseRecipientAllowlist(testGroup + "," + testPhone + ",5511988880002@s.whatsapp.net")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name         string
		toE164, chat string
		want         bool
	}{
		{"group by chat id", "", testGroup, true},
		{"other group", "", "120363000000000078@g.us", false},
		{"phone", testPhone, "", true},
		{"phone as c.us chat id", testPhone, "5511988880001@c.us", true},
		{"phone listed as s.whatsapp.net matches E.164", "+5511988880002", "", true},
		{"listed phone but chat id is a lid not listed", testPhone, "999999999999@lid", false},
		{"other phone", "+5511988889999", "", false},
		{"nothing to address", "", "", false},
		{"malformed chat id", "", "junk", false},
	}
	for _, c := range cases {
		if got := a.Allows(c.toE164, c.chat); got != c.want {
			t.Errorf("%s: Allows(%q,%q)=%v want %v", c.name, c.toE164, c.chat, got, c.want)
		}
	}
}

type guardProvider struct {
	fakeProvider
	calls int
}

func (g *guardProvider) SendText(ctx context.Context, c domain.ChannelConnection, m domain.OutboundTextMessage) (*domain.SendResult, error) {
	g.calls++
	return &domain.SendResult{ProviderMessageID: "p", State: domain.DeliveryStateSent}, nil
}
func (g *guardProvider) SendMedia(ctx context.Context, c domain.ChannelConnection, m domain.OutboundMediaMessage) (*domain.SendResult, error) {
	g.calls++
	return &domain.SendResult{ProviderMessageID: "p", State: domain.DeliveryStateSent}, nil
}
func (g *guardProvider) SendTemplate(ctx context.Context, c domain.ChannelConnection, m domain.OutboundTemplateMessage) (*domain.SendResult, error) {
	g.calls++
	return &domain.SendResult{ProviderMessageID: "p", State: domain.DeliveryStateSent}, nil
}
func (g *guardProvider) SendInteractive(ctx context.Context, c domain.ChannelConnection, m domain.OutboundInteractiveMessage) (*domain.SendResult, error) {
	g.calls++
	return &domain.SendResult{ProviderMessageID: "p", State: domain.DeliveryStateSent}, nil
}

func guardedService(t *testing.T, list string) (*application.ChannelService, *guardProvider, uuid.UUID) {
	t.Helper()
	repo := newFakeConnRepo()
	registry := application.NewMapProviderRegistry()
	p := &guardProvider{fakeProvider: fakeProvider{name: "fake", kind: domain.ProviderKindUnofficial, configured: true}}
	registry.Register("fake", p)
	conn := &domain.ChannelConnection{ID: uuid.New(), TenantID: uuid.New(), Provider: "fake", ProviderKind: domain.ProviderKindUnofficial, Status: domain.ConnectionStatusActive}
	_ = repo.Store(context.Background(), conn)
	svc := application.NewChannelService(repo, registry)
	if list != "" {
		a, err := application.ParseRecipientAllowlist(list)
		if err != nil {
			t.Fatal(err)
		}
		svc = svc.WithRecipientAllowlist(a)
	}
	return svc, p, conn.ID
}

func TestGuardRefusesEveryOperationOutsideTheListBeforeTheProvider(t *testing.T) {
	ctx := context.Background()
	svc, p, conn := guardedService(t, testGroup)
	outsider := "+5511977770000"
	sends := map[string]func() error{
		"text": func() error {
			_, err := svc.SendText(ctx, conn, domain.OutboundTextMessage{ToE164: outsider, Text: "x", IdempotencyKey: "k"})
			return err
		},
		"text other group": func() error {
			_, err := svc.SendText(ctx, conn, domain.OutboundTextMessage{ProviderChatID: "120363000000000099@g.us", Text: "x", IdempotencyKey: "k"})
			return err
		},
		"media": func() error {
			_, err := svc.SendMedia(ctx, conn, domain.OutboundMediaMessage{ToE164: outsider, Kind: domain.MediaKindImage})
			return err
		},
		"template": func() error {
			_, err := svc.SendTemplate(ctx, conn, domain.OutboundTemplateMessage{ToE164: outsider, TemplateName: "t"})
			return err
		},
		"interactive": func() error {
			_, err := svc.SendInteractive(ctx, conn, domain.OutboundInteractiveMessage{ToE164: outsider, Body: "b"})
			return err
		},
	}
	for name, send := range sends {
		if err := send(); !errors.Is(err, ports.ErrRecipientNotAllowed) {
			t.Errorf("%s: err=%v, want ErrRecipientNotAllowed", name, err)
		}
	}
	if p.calls != 0 {
		t.Fatalf("provider called %d times for refused recipients", p.calls)
	}
	if _, err := svc.SendText(ctx, conn, domain.OutboundTextMessage{ProviderChatID: testGroup, Text: "x", IdempotencyKey: "k"}); err != nil {
		t.Fatalf("listed group refused: %v", err)
	}
	if _, err := svc.SendMedia(ctx, conn, domain.OutboundMediaMessage{ProviderChatID: testGroup, Kind: domain.MediaKindImage}); err != nil {
		t.Fatalf("listed group media refused: %v", err)
	}
	if p.calls != 2 {
		t.Fatalf("provider calls=%d, want 2", p.calls)
	}
}

func TestNoListKeepsCurrentBehavior(t *testing.T) {
	svc, p, conn := guardedService(t, "")
	if _, err := svc.SendText(context.Background(), conn, domain.OutboundTextMessage{ToE164: "+5511977770000", Text: "x", IdempotencyKey: "k"}); err != nil {
		t.Fatal(err)
	}
	if p.calls != 1 {
		t.Fatalf("calls=%d", p.calls)
	}
}
