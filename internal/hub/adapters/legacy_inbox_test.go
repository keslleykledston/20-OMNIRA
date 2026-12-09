package adapters

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/omnira/omnira/internal/platform/opsmetrics"
)

func legacyCall(h *HTTPHandler, route, target string) (*httptest.ResponseRecorder, *bool) {
	reached := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true; w.WriteHeader(http.StatusOK) })
	rec := httptest.NewRecorder()
	h.LegacyInbox(route, next).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec, &reached
}

func metricLine(route string) string {
	for _, l := range strings.Split(opsmetrics.Render(), "\n") {
		if strings.HasPrefix(l, `omnira_hub_legacy_inbox_requests_total{route="`+route+`"}`) {
			return l
		}
	}
	return ""
}

func TestLegacyInboxOnPassesThroughAndCounts(t *testing.T) {
	h := &HTTPHandler{} // zero value = switch on: today's behaviour
	rec, reached := legacyCall(h, "claim", "/api/v1/hubs/x/inbox/y/claim")
	if !*reached || rec.Code != http.StatusOK {
		t.Fatalf("switch on must reach the handler untouched, got %d reached=%v", rec.Code, *reached)
	}
	if got := metricLine("claim"); got != `omnira_hub_legacy_inbox_requests_total{route="claim"} 1` {
		t.Fatalf("usage not counted: %q", got)
	}
	if !h.LegacyInboxEnabled() {
		t.Fatal("zero value must advertise the legacy inbox as enabled")
	}
}

func TestLegacyInboxOffAnswers410WithJSONAndNeverReachesTheHandler(t *testing.T) {
	h := (&HTTPHandler{}).WithLegacyInbox(false)
	for _, route := range []string{"list", "open", "claim", "reply", "channel", "attachment_upload", "attachment_remove", "transfer_candidates", "transfer", "events"} {
		rec, reached := legacyCall(h, route, "/api/v1/hubs/x/inbox?limit=30&include=counts")
		if *reached || rec.Code != http.StatusGone {
			t.Fatalf("%s: want 410 and no handler, got %d reached=%v", route, rec.Code, *reached)
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != "legacy_inbox_disabled" || body["workspace_path"] != "/inbox" || body["message"] == "" {
			t.Fatalf("%s: body not the documented JSON: %q (%v)", route, rec.Body.String(), err)
		}
		if rec.Header().Get("Content-Type") != "application/json" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: headers %v", route, rec.Header())
		}
		if metricLine(route) == "" || strings.HasSuffix(metricLine(route), " 0") {
			t.Fatalf("%s: a blocked request is still usage and must be counted: %q", route, metricLine(route))
		}
	}
	if h.LegacyInboxEnabled() {
		t.Fatal("must advertise disabled")
	}
}

func TestLegacyInboxOffKeepsTheWorkspaceInstanceProbe(t *testing.T) {
	h := (&HTTPHandler{}).WithLegacyInbox(false)
	for _, target := range []string{
		"/api/v1/hubs/x/inbox?limit=1",
		"/api/v1/hubs/x/inbox?limit=1&include=company_counts",
		"/api/v1/hubs/x/inbox?limit=30&include=company_counts",
	} {
		rec, reached := legacyCall(h, "list", target)
		if !*reached || rec.Code != http.StatusOK {
			t.Fatalf("%s: the Workspace probe must keep working, got %d", target, rec.Code)
		}
	}
	if !strings.Contains(metricLine("list_probe"), "} 3") {
		t.Fatalf("probe not counted apart: %q", metricLine("list_probe"))
	}
	// the legacy page's own read (30 rows, counts) is blocked
	for _, target := range []string{"/api/v1/hubs/x/inbox?limit=30&include=counts", "/api/v1/hubs/x/inbox?limit=1&q=ana", "/api/v1/hubs/x/inbox?limit=1&cursor=abc", "/api/v1/hubs/x/inbox"} {
		if rec, reached := legacyCall(h, "list", target); *reached || rec.Code != http.StatusGone {
			t.Fatalf("%s must be 410, got %d", target, rec.Code)
		}
	}
}

func TestLegacyInboxLabelsAreAClosedSet(t *testing.T) {
	h := &HTTPHandler{}
	legacyCall(h, "a-hub-id-from-a-request", "/x")
	if strings.Contains(opsmetrics.Render(), "a-hub-id") {
		t.Fatal("a label value outside the closed set reached /metrics")
	}
}
