package adapters

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
)

// The error semantics of the external API that need no database (the ones that do are in h10_errors_integration_test.go).

// A 429 or a 503 that a command answers (upload_rate, scanner_unavailable, an unexpected failure) always says when to come back: Retry-After in whole seconds.
func TestExternalProblemsThatAskToWaitCarryRetryAfter(t *testing.T) {
	h := &WriteHandler{}
	for name, tc := range map[string]struct {
		err    error
		status int
		code   string
	}{
		"upload rate":         {refuse(http.StatusTooManyRequests, "upload_rate", "Too many uploads", "Wait a moment and try again.", nil), 429, "upload_rate"},
		"scanner unavailable": {refuse(http.StatusServiceUnavailable, "scanner_unavailable", "Antivirus unavailable", "The file was not accepted: try again later.", nil), 503, "scanner_unavailable"},
		"unexpected failure":  {errors.New("pq: could not connect to server: connection refused (10.0.0.5:5432)"), 503, "unavailable"},
		"receipt race":        {errReceiptRace, 409, "request_in_progress"},
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/v1/external/conversations/x/messages", nil)
			h.fail(rec, req, tc.err)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d", rec.Code, tc.status)
			}
			secs, err := strconv.Atoi(rec.Header().Get("Retry-After"))
			if err != nil || secs < 1 || secs > 60 {
				t.Errorf("Retry-After = %q, want whole seconds between 1 and 60", rec.Header().Get("Retry-After"))
			}
			var doc Problem
			if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
				t.Fatal(err)
			}
			if doc.Code != tc.code || doc.Status != tc.status || rec.Header().Get("Content-Type") != "application/problem+json" {
				t.Errorf("problem = %+v (%s)", doc, rec.Header().Get("Content-Type"))
			}
			// no internals: the cause of an unexpected failure (host, port, driver text) is never in the document
			if strings.Contains(rec.Body.String(), "10.0.0.5") || strings.Contains(rec.Body.String(), "pq:") {
				t.Errorf("the body leaks the cause: %s", rec.Body.String())
			}
		})
	}
}

// A refusal that is not about waiting does not invent a Retry-After.
func TestExternalProblemsThatDoNotAskToWaitHaveNoRetryAfter(t *testing.T) {
	rec := httptest.NewRecorder()
	(&WriteHandler{}).fail(rec, httptest.NewRequest(http.MethodPost, "/x", nil), refuse(http.StatusConflict, "held_by_other", "Held by someone else", "Another holder has the conversation.", nil))
	if got := rec.Header().Get("Retry-After"); got != "" {
		t.Errorf("Retry-After = %q on a 409 held_by_other", got)
	}
}
