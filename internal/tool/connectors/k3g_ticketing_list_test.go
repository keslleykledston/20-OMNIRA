package connectors

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
)

// FIXTURE, not the real K3G: GET /api/support/tickets with the filters PRODUCT.6-C1 confirmed real against the live CRM (companyId, status 1-6,
// page/pageSize -> page/pageSize/total/totalPages; ADR-0013 "Contrato de leitura adicional"). The name of the ARRAY key ("tickets") and the item's
// "name" field were NOT captured by that discovery: they follow the CRM's own pattern ({companies:[...]}, {users:[...]}, {ticket:{...}}) and are
// marked NOT VERIFIED in docs/architecture/K3G-CRM-INTEGRATION.md. The adapter fails CLOSED when the key is absent (never "no tickets").
func k3gListFixture(t *testing.T, byStatus map[string][]map[string]any, calls *[]string, mu *sync.Mutex) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/support/tickets" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		mu.Lock()
		*calls = append(*calls, r.URL.RawQuery)
		mu.Unlock()
		items := byStatus[r.URL.Query().Get("status")]
		if items == nil {
			items = []map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"tickets": items, "page": 1, "pageSize": 50, "total": len(items), "totalPages": 1,
			"scope": "all", "visibility": "all", "source": "crm"})
	}
}

func TestK3GListOpenTicketsAsksEachOpenStatusOfTheCompanyOnly(t *testing.T) {
	var calls []string
	var mu sync.Mutex
	conn, _ := newTestK3GTicketingConnector(t, k3gListFixture(t, map[string][]map[string]any{
		"1": {{"id": 28180, "statusId": 1, "status": "1", "statusLabel": "Novo", "name": "Sem conexão"}},
		"4": {{"id": 9115, "statusId": 4, "status": "4", "statusLabel": "Pendente"}},
	}, &calls, &mu))

	page, err := conn.ListTickets(context.Background(), TicketListFilter{CustomerExternalID: "co-1", OpenOnly: true})
	if err != nil {
		t.Fatalf("ListTickets: %v", err)
	}
	sort.Strings(calls)
	want := []string{"companyId=co-1&page=1&pageSize=50&status=1", "companyId=co-1&page=1&pageSize=50&status=2",
		"companyId=co-1&page=1&pageSize=50&status=3", "companyId=co-1&page=1&pageSize=50&status=4"}
	if strings.Join(calls, "|") != strings.Join(want, "|") {
		t.Fatalf("queries = %v, want %v (only the four OPEN codes of the official vocabulary, always scoped by companyId)", calls, want)
	}
	if len(page.Tickets) != 2 || page.Truncated {
		t.Fatalf("page = %+v, want 2 tickets, not truncated", page)
	}
	got := map[string]ExternalTicket{}
	for _, tk := range page.Tickets {
		got[tk.ExternalID] = tk
	}
	if got["28180"].ExternalStatus != "1" || got["28180"].ExternalStatusLabel != "Novo" || got["28180"].Title != "Sem conexão" {
		t.Fatalf("ticket 28180 = %+v", got["28180"])
	}
	if got["9115"].ExternalStatus != "4" || got["9115"].Title != "" {
		t.Fatalf("ticket 9115 = %+v", got["9115"])
	}
}

func TestK3GListTicketsNeverListsWithoutACompany(t *testing.T) {
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("no request may reach the CRM without a company filter (it would list every customer's tickets)")
	})
	_, err := conn.ListTickets(context.Background(), TicketListFilter{CustomerExternalID: "  "})
	if TicketingErrorCodeOf(err) != TicketingValidationError {
		t.Fatalf("err = %v, want VALIDATION_ERROR", err)
	}
}

// An answer without the list key is an UNKNOWN shape, never "the company has no tickets".
func TestK3GListTicketsFailsClosedOnAnUnknownShape(t *testing.T) {
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []any{}, "page": 1, "total": 0})
	})
	_, err := conn.ListTickets(context.Background(), TicketListFilter{CustomerExternalID: "co-1"})
	if TicketingErrorCodeOf(err) != TicketingUnknownProviderError {
		t.Fatalf("err = %v, want UNKNOWN_PROVIDER_ERROR", err)
	}
}

func TestK3GListTicketsReportsTruncationAndOutage(t *testing.T) {
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"tickets": []any{map[string]any{"id": 1, "status": "2"}}, "page": 1, "pageSize": 50, "total": 120, "totalPages": 3})
	})
	page, err := conn.ListTickets(context.Background(), TicketListFilter{CustomerExternalID: "co-1"})
	if err != nil || !page.Truncated || page.Total != 120 {
		t.Fatalf("page=%+v err=%v, want truncated with total 120", page, err)
	}

	down, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusBadGateway) })
	if _, err := down.ListTickets(context.Background(), TicketListFilter{CustomerExternalID: "co-1"}); TicketingErrorCodeOf(err) != TicketingProviderUnavailable {
		t.Fatalf("err = %v, want PROVIDER_UNAVAILABLE (a read: safe, never outcome-unknown)", err)
	}
}

func TestK3GTicketingImplementsTheListCapability(t *testing.T) {
	var _ TicketLister = (*K3GTicketingConnector)(nil)
}
