package adapters

import (
	"encoding/json"
	"net/http"

	"github.com/omnira/omnira/internal/platform/opsmetrics"
)

// Transition of the Hub's legacy per-item inbox (docs/product/W5-W6-PARITY.md, "Transição segura do inbox legado").
//
// Two things, both reversible and neither touching a handler's own logic or authorization:
//   - usage: omnira_hub_legacy_inbox_requests_total{route}, one increment per request that reaches a legacy route (after authentication; the label is a
//     closed route name, never an id, tenant, hub or user);
//   - switch: OMNIRA_HUB_LEGACY_INBOX_ENABLED=false makes those routes answer 410 Gone with a JSON body that points at the Workspace.
//
// The list route also serves the Workspace's instance probe (which companies the person reaches, with full_context and the counters): that read is
// "list_probe", it is counted apart and NEVER switched off, or the Workspace would stop finding the person's operations.
var legacyInboxMetric = opsmetrics.NewCounter("omnira_hub_legacy_inbox_requests_total",
	"Requests to the Hub's legacy inbox routes (by route; list_probe is the Workspace's own instance probe and is never blocked)", "route",
	"list", "list_probe", "open", "claim", "reply", "channel", "attachment_upload", "attachment_remove", "transfer_candidates", "transfer", "events")

// WithLegacyInbox mirrors OMNIRA_HUB_LEGACY_INBOX_ENABLED. A handler that never calls it keeps the legacy routes on (the behaviour before this switch).
func (h *HTTPHandler) WithLegacyInbox(enabled bool) *HTTPHandler {
	h.legacyInboxOff = !enabled
	return h
}

// LegacyInboxEnabled reports the switch (advertised to the UI by ListMyHubs).
func (h *HTTPHandler) LegacyInboxEnabled() bool { return !h.legacyInboxOff }

// LegacyInbox wraps one legacy route: count it, and answer 410 when the switch is off. Mount it INSIDE the authentication middleware and OUTSIDE the
// request-transaction middleware (a 410 opens no database session).
func (h *HTTPHandler) LegacyInbox(route string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := route
		if route == "list" && isInstanceProbe(r) {
			name = "list_probe"
		}
		legacyInboxMetric.Inc(name)
		if h.legacyInboxOff && name != "list_probe" {
			writeLegacyInboxGone(w)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// isInstanceProbe recognises the Workspace's own reads of GET /hubs/{id}/inbox: the counters of each company (`include=company_counts`) and the
// one-row probe of the instances the person reaches (`limit=1`, no cursor, segment, search or company filter). The legacy page asks for 30 and `counts`.
func isInstanceProbe(r *http.Request) bool {
	q := r.URL.Query()
	if q.Get("include") == "company_counts" {
		return true
	}
	return q.Get("limit") == "1" && q.Get("cursor") == "" && q.Get("segment") == "" && q.Get("q") == "" && q.Get("companies") == "" && q.Get("include") == ""
}

func writeLegacyInboxGone(w http.ResponseWriter) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusGone)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":          "legacy_inbox_disabled",
		"message":        "O inbox legado do Hub foi desligado. Atenda pela tela Conversas (Workspace); se faltar acesso, peça ao administrador na tela de Acessos.",
		"workspace_path": "/inbox",
	})
}
