package connectors

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// FIXTURE: every test in this file talks to a local httptest server that imitates the contract the CRM team sent
// (POST /api/support/tickets/{id}/timeline). Nothing here proves the real CRM, production or homologation, behaves like this.

const fixtureNoteOK = `{"ok":true,"followup":{"id":"02e66b20-1f4e-4e47-83f9-b166a59c727d","eventId":"02e66b20-1f4e-4e47-83f9-b166a59c727d","content":"x","attachments":[],"source":"crm"},"source":"crm"}`

func TestK3GAddTicketNoteSendsExactContractAndReadsFollowup(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotCT string
	var gotBody map[string]any
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath, gotAuth, gotCT = r.Method, r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		_, _ = w.Write([]byte(fixtureNoteOK))
	})
	for _, private := range []bool{false, true} {
		res, err := conn.AddTicketNote(context.Background(), "27470", "  Cliente confirmou o horário.  ", private)
		if err != nil {
			t.Fatalf("AddTicketNote(private=%v): %v", private, err)
		}
		if res.FollowupID != "02e66b20-1f4e-4e47-83f9-b166a59c727d" || res.ExternalTicketID != "27470" {
			t.Fatalf("result = %+v", res)
		}
		if gotMethod != http.MethodPost || gotPath != "/api/support/tickets/27470/timeline" {
			t.Fatalf("request = %s %s", gotMethod, gotPath)
		}
		if gotAuth != "Bearer test-token-do-not-log" || gotCT != "application/json" {
			t.Fatalf("headers: auth=%q content-type=%q", gotAuth, gotCT)
		}
		if len(gotBody) != 2 || gotBody["content"] != "Cliente confirmou o horário." || gotBody["isPrivate"] != private {
			t.Fatalf("body = %v, want exactly {content, isPrivate=%v}", gotBody, private)
		}
	}
}

func TestK3GAddTicketNoteFollowupIDFallsBackToEventID(t *testing.T) {
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"followup":{"eventId":"ev-1"},"source":"crm"}`))
	})
	res, err := conn.AddTicketNote(context.Background(), "1", "oi", false)
	if err != nil || res.FollowupID != "ev-1" {
		t.Fatalf("res=%+v err=%v", res, err)
	}
}

func TestK3GAddTicketNoteRejectsBadInputBeforeAnyRequest(t *testing.T) {
	var called atomic.Int32
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) { called.Add(1); _, _ = w.Write([]byte(fixtureNoteOK)) })
	cases := map[string]struct{ id, content string }{
		"empty":            {"1", ""},
		"blank":            {"1", " \n\t "},
		"too long":         {"1", strings.Repeat("a", K3GNoteMaxRunes+1)},
		"control char":     {"1", "a\x00b"},
		"invalid utf8":     {"1", "a\xffb"},
		"no ticket id":     {"", "oi"},
		"ticket id escape": {"1/../2", "oi"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := conn.AddTicketNote(context.Background(), c.id, c.content, false)
			if TicketingErrorCodeOf(err) != TicketingValidationError {
				t.Fatalf("err = %v, want VALIDATION_ERROR", err)
			}
		})
	}
	if n := called.Load(); n != 0 {
		t.Fatalf("provider called %d times for invalid input", n)
	}
	// the limit is inclusive: exactly K3GNoteMaxRunes accepted (multi-byte runes count as one)
	if _, err := conn.AddTicketNote(context.Background(), "1", strings.Repeat("ã", K3GNoteMaxRunes), false); err != nil {
		t.Fatalf("a note of exactly the limit was refused: %v", err)
	}
}

func TestK3GAddTicketNoteErrorClassification(t *testing.T) {
	cases := []struct {
		status int
		body   string
		want   TicketingErrorCode
	}{
		{http.StatusUnauthorized, `{"error":"unauthorized"}`, TicketingUnauthorized},
		{http.StatusForbidden, `{"error":"forbidden"}`, TicketingUnauthorized},
		{http.StatusNotFound, `{"error":"not found"}`, TicketingNotFound},
		{http.StatusBadRequest, `{"error":"bad"}`, TicketingValidationError},
		{http.StatusUnprocessableEntity, `{"error":"bad"}`, TicketingValidationError},
		{http.StatusTooManyRequests, `{}`, TicketingWriteOutcomeUnknown},
		{http.StatusInternalServerError, `{"error":"boom"}`, TicketingWriteOutcomeUnknown},
		{http.StatusBadGateway, `<html>`, TicketingWriteOutcomeUnknown},
	}
	for _, c := range cases {
		var hits atomic.Int32
		conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			w.WriteHeader(c.status)
			_, _ = w.Write([]byte(c.body))
		})
		_, err := conn.AddTicketNote(context.Background(), "1", "oi", false)
		if got := TicketingErrorCodeOf(err); got != c.want {
			t.Errorf("status %d: code = %q, want %q", c.status, got, c.want)
		}
		if hits.Load() != 1 {
			t.Errorf("status %d: %d requests, want exactly 1 (a note is never retried)", c.status, hits.Load())
		}
	}
}

func TestK3GAddTicketNoteUnexpectedBodyIsUncertain(t *testing.T) {
	for name, body := range map[string]string{
		"not json":      `<html>ok</html>`,
		"ok false":      `{"ok":false}`,
		"no followup":   `{"ok":true}`,
		"empty id":      `{"ok":true,"followup":{"id":"  "}}`,
		"empty object":  `{}`,
		"empty answer":  ``,
		"long id":       `{"ok":true,"followup":{"id":"` + strings.Repeat("a", 200) + `"}}`,
		"ok as string":  `{"ok":"true","followup":{"id":"x"}}`,
		"followup list": `{"ok":true,"followup":[{"id":"x"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(body)) })
			_, err := conn.AddTicketNote(context.Background(), "1", "oi", false)
			if got := TicketingErrorCodeOf(err); got != TicketingWriteOutcomeUnknown {
				t.Fatalf("code = %q, want WRITE_OUTCOME_UNKNOWN (a note that may have been written is never reported as failed or as sent)", got)
			}
		})
	}
}

func TestK3GAddTicketNoteTimeoutIsUncertainAndNotRepeated(t *testing.T) {
	var hits atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(server.Close)
	conn, err := NewK3GTicketingConnector(K3GTicketingConfig{BaseURL: server.URL, Token: "t", Client: testCRMClient, Timeout: 80 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.AddTicketNote(context.Background(), "1", "oi", false)
	if got := TicketingErrorCodeOf(err); got != TicketingWriteOutcomeUnknown {
		t.Fatalf("timeout code = %q, want WRITE_OUTCOME_UNKNOWN", got)
	}
	if hits.Load() != 1 {
		t.Fatalf("%d requests, want exactly 1", hits.Load())
	}
}

func TestK3GAddTicketNoteTransportFailureAfterSendIsUncertain(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hj, _ := w.(http.Hijacker)
		c, _, _ := hj.Hijack()
		_ = c.Close()
	}))
	t.Cleanup(server.Close)
	conn, err := NewK3GTicketingConnector(K3GTicketingConfig{BaseURL: server.URL, Token: "t", Client: testCRMClient})
	if err != nil {
		t.Fatal(err)
	}
	_, err = conn.AddTicketNote(context.Background(), "1", "oi", false)
	if got := TicketingErrorCodeOf(err); got != TicketingWriteOutcomeUnknown {
		t.Fatalf("code = %q, want WRITE_OUTCOME_UNKNOWN", got)
	}
}

// A redirect is refused: the note (and the token) never go to the target. The answer is not a success and is not "definitively not written" either.
func TestK3GAddTicketNoteRefusesRedirectAndNeverSendsTokenOrNoteToTarget(t *testing.T) {
	var sinkHits atomic.Int32
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sinkHits.Add(1) }))
	t.Cleanup(sink.Close)
	redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, sink.URL+r.URL.Path, http.StatusTemporaryRedirect) // 307 would keep method and body if followed
	}))
	t.Cleanup(redirector.Close)
	net := CRMNet{AllowHTTP: true, AnyPort: true, Private: map[string][]string{"tenant-a": {"127.0.0.1/32"}}}
	client, err := net.Client("tenant-a", 0)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := NewK3GTicketingConnector(K3GTicketingConfig{BaseURL: redirector.URL, Token: "secret", Client: client})
	if err != nil {
		t.Fatal(err)
	}
	res, err := conn.AddTicketNote(context.Background(), "1", "oi", false)
	if err == nil || res != nil {
		t.Fatalf("a redirect answer was taken as a sent note: %+v", res)
	}
	if sinkHits.Load() != 0 {
		t.Fatalf("the redirect was followed %d times", sinkHits.Load())
	}
	// also with a permissive client handed in: the connector forces redirects off
	conn2, _ := NewK3GTicketingConnector(K3GTicketingConfig{BaseURL: redirector.URL, Token: "secret", Client: &http.Client{}})
	if _, err := conn2.AddTicketNote(context.Background(), "1", "oi", false); err == nil || sinkHits.Load() != 0 {
		t.Fatalf("permissive client followed the redirect (hits=%d err=%v)", sinkHits.Load(), err)
	}
}

func TestK3GAddTicketNoteNeverLeaksTokenOrNoteInError(t *testing.T) {
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"boom"}`))
	})
	_, err := conn.AddTicketNote(context.Background(), "1", "texto secreto da nota", false)
	if err == nil {
		t.Fatal("expected error")
	}
	if s := err.Error(); strings.Contains(s, "test-token-do-not-log") || strings.Contains(s, "texto secreto") {
		t.Fatalf("error leaks token or note: %q", s)
	}
}

func TestValidateTicketNote(t *testing.T) {
	got, err := ValidateTicketNote("  linha 1\nlinha 2\ttab  ")
	if err != nil || got != "linha 1\nlinha 2\ttab" {
		t.Fatalf("got %q err=%v", got, err)
	}
}
