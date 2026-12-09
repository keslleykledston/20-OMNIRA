package adapters

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/channels/ports"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// dirRepo answers only FindByTenant: the one call the directory makes (the embedded nil interface would panic on any other).
type dirRepo struct {
	ports.ChannelConnectionRepository
	conns []*domain.ChannelConnection
}

func (r dirRepo) FindByTenant(context.Context, uuid.UUID) ([]*domain.ChannelConnection, error) {
	return r.conns, nil
}

func directoryItems(t *testing.T, h *DirectoryHandler, tenant uuid.UUID) map[string]bool {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/channels", nil)
	req = req.WithContext(tenancydomain.WithTenantContext(req.Context(), &tenancydomain.TenantContext{TenantID: tenant, ActorID: uuid.New(), Source: tenancydomain.AccessSourceDirect}))
	rec := httptest.NewRecorder()
	h.List(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body.String())
	}
	var body struct {
		Items []struct {
			Provider    string `json:"provider"`
			CanSendText bool   `json:"can_send_text"`
		} `json:"items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, it := range body.Items {
		out[it.Provider] = it.CanSendText
	}
	return out
}

// A connection whose provider this server does not deliver through (its flag is off) stays listed, because its history is readable,
// but is not offered as a line to open a new conversation on.
func TestDirectoryOffersOnlyLinesTheServerDeliversThrough(t *testing.T) {
	tenant := uuid.New()
	mk := func(provider string) *domain.ChannelConnection {
		return &domain.ChannelConnection{ID: uuid.New(), TenantID: tenant, Channel: domain.ChannelWhatsApp, Provider: provider,
			Status: domain.ConnectionStatusActive, Capabilities: []domain.Capability{domain.CapabilityText}}
	}
	repo := dirRepo{conns: []*domain.ChannelConnection{mk(domain.ProviderWAHA), mk(domain.ProviderMetaCloud)}}

	got := directoryItems(t, NewDirectoryHandler(repo, nil), tenant)
	if !got[domain.ProviderWAHA] || !got[domain.ProviderMetaCloud] {
		t.Fatalf("without a readiness rule every active line is offered (the previous behaviour): %v", got)
	}

	onlyWAHA := func(p string) bool { return p == domain.ProviderWAHA }
	got = directoryItems(t, NewDirectoryHandler(repo, nil).WithDeliveryReady(onlyWAHA), tenant)
	if !got[domain.ProviderWAHA] {
		t.Fatalf("the WAHA line must still be offered: %v", got)
	}
	if v, listed := got[domain.ProviderMetaCloud]; !listed || v {
		t.Fatalf("the Meta line must stay listed but NOT be offered while its provider is off: %v", got)
	}
}
