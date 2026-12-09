package connectors

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// FIXTURE: every test in this file talks to a local httptest server. The keys (id, eventId, content, isPrivate, attachments) are the ones registered live for
// GET /api/support/tickets/{id}/timeline (ticket 28180); the LIST WRAPPER and the attachment keys are NOT VERIFIED, so what is tested here is that the reader
// accepts the few shapes it knows and fails closed on everything else. Nothing here proves the real CRM, production or homologation, answers like this.

const fixtureTimelineItems = `[
 {"id":"ev-1","eventId":"ev-1","author":"x","date":"2026-12-09T14:30:00Z","type":"followup","content":"Primeiro registro","isPrivate":true,"attachments":[]},
 {"id":"ev-2","eventId":"ev-2","date":"2026-12-09T14:31:00Z","content":"Com arquivos","isPrivate":false,"attachments":[{"id":"att-9","name":"imagem-20261209-143012-1.png"},{"id":"att-10","name":"documento-20261209-143012-2.pdf"}]}
]`

func timelineConn(t *testing.T, body string, status int, gotPath *string, hits *atomic.Int32) *K3GTicketingConnector {
	t.Helper()
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		if hits != nil {
			hits.Add(1)
		}
		if gotPath != nil {
			*gotPath = r.Method + " " + r.URL.Path
		}
		if status != 0 {
			w.WriteHeader(status)
		}
		_, _ = w.Write([]byte(body))
	})
	return conn
}

func TestK3GGetTicketTimelineReadsTheThreeKnownWrappers(t *testing.T) {
	for name, body := range map[string]string{
		"root array":       fixtureTimelineItems,
		"items wrapper":    `{"items":` + fixtureTimelineItems + `}`,
		"timeline wrapper": `{"ok":true,"timeline":` + fixtureTimelineItems + `}`,
	} {
		t.Run(name, func(t *testing.T) {
			var path string
			var hits atomic.Int32
			tl, err := timelineConn(t, body, 0, &path, &hits).GetTicketTimeline(context.Background(), "28180")
			if err != nil {
				t.Fatal(err)
			}
			if path != "GET /api/support/tickets/28180/timeline" || hits.Load() != 1 {
				t.Fatalf("request = %q hits=%d (a read is one GET)", path, hits.Load())
			}
			if len(tl.Items) != 2 || tl.Truncated || tl.Skipped != 0 {
				t.Fatalf("timeline = %+v", tl)
			}
			a, b := tl.Items[0], tl.Items[1]
			if a.ID != "ev-1" || a.EventID != "ev-1" || !a.HasContent || a.Content != "Primeiro registro" || a.Private == nil || !*a.Private || !a.AttachmentsListed || len(a.Attachments) != 0 {
				t.Fatalf("item 0 = %+v", a)
			}
			if a.Date.IsZero() || !a.Date.Equal(time.Date(2026, 12, 9, 14, 30, 0, 0, time.UTC)) {
				t.Fatalf("date = %v", a.Date)
			}
			if b.Private == nil || *b.Private || len(b.Attachments) != 2 || b.Attachments[0].ID != "att-9" || b.Attachments[1].Name != "documento-20261209-143012-2.pdf" {
				t.Fatalf("item 1 = %+v", b)
			}
		})
	}
}

func TestK3GGetTicketTimelineEmptyIsEmptyNotAnError(t *testing.T) {
	for _, body := range []string{`[]`, `{"items":[]}`, `{"timeline":[]}`} {
		tl, err := timelineConn(t, body, 0, nil, nil).GetTicketTimeline(context.Background(), "1")
		if err != nil || len(tl.Items) != 0 || tl.Truncated {
			t.Fatalf("%s: tl=%+v err=%v", body, tl, err)
		}
	}
}

func TestK3GGetTicketTimelineAcceptsNumericIDsAndPlainAttachmentNames(t *testing.T) {
	body := `[{"id":77,"content":"x","isPrivate":false,"attachments":["a.png",{"name":"b.png"}]}]`
	tl, err := timelineConn(t, body, 0, nil, nil).GetTicketTimeline(context.Background(), "1")
	if err != nil || tl.Items[0].ID != "77" || tl.Items[0].Attachments[0].Name != "a.png" || tl.Items[0].Attachments[1].Name != "b.png" || tl.Items[0].Attachments[1].ID != "" {
		t.Fatalf("tl=%+v err=%v", tl, err)
	}
}

func TestK3GGetTicketTimelineReadsTheAttachmentsOwnEventIDWhenItIsThere(t *testing.T) {
	body := `[{"id":"fu-1","content":"x","isPrivate":false,"attachments":[{"id":"att-1","name":"a.png","eventId":"fu-1"},{"id":"att-2","name":"b.png"},{"id":"att-3","name":"c.png","eventId":7}]}]`
	tl, err := timelineConn(t, body, 0, nil, nil).GetTicketTimeline(context.Background(), "1")
	if err != nil {
		t.Fatal(err)
	}
	at := tl.Items[0].Attachments
	if at[0].EventID != "fu-1" || at[1].EventID != "" || at[2].EventID != "7" {
		t.Fatalf("attachments = %+v", at)
	}
}

func TestK3GGetTicketTimelineUnexpectedFormatFailsClosed(t *testing.T) {
	cases := map[string]string{
		"not json":               `<html>oops</html>`,
		"empty body":             ``,
		"object without a list":  `{"ok":true,"data":[{"id":"1"}]}`,
		"both wrappers":          `{"items":[{"id":"1"}],"timeline":[{"id":"1"}]}`,
		"list is not an array":   `{"items":{"id":"1"}}`,
		"scalar":                 `42`,
		"entry is not an object": `["ev-1"]`,
		"no entry has an id":     `[{"content":"a"},{"content":"b"}]`,
		"id too long":            `[{"id":"` + strings.Repeat("x", 129) + `"}]`,
		"truncated json":         `[{"id":"1"},`,
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			tl, err := timelineConn(t, body, 0, nil, nil).GetTicketTimeline(context.Background(), "1")
			if TicketingErrorCodeOf(err) != TicketingUnexpectedFormat || tl != nil {
				t.Fatalf("tl=%+v err=%v, want UNEXPECTED_FORMAT and nothing", tl, err)
			}
		})
	}
}

func TestK3GGetTicketTimelineCountsEntriesWithoutAnID(t *testing.T) {
	tl, err := timelineConn(t, `[{"id":"a","content":"x"},{"content":"no id"}]`, 0, nil, nil).GetTicketTimeline(context.Background(), "1")
	if err != nil || len(tl.Items) != 1 || tl.Skipped != 1 {
		t.Fatalf("tl=%+v err=%v", tl, err)
	}
}

func TestK3GGetTicketTimelineMissingKeysAreNotInvented(t *testing.T) {
	tl, err := timelineConn(t, `[{"id":"a"},{"id":"b","content":5,"isPrivate":"yes","attachments":{"x":1}}]`, 0, nil, nil).GetTicketTimeline(context.Background(), "1")
	if err != nil {
		t.Fatal(err)
	}
	for _, it := range tl.Items {
		if it.HasContent || it.Private != nil || it.AttachmentsListed || len(it.Attachments) != 0 || !it.Date.IsZero() {
			t.Fatalf("item = %+v: a missing or mistyped key must stay unknown", it)
		}
	}
}

func TestK3GGetTicketTimelineSaysWhenThereIsMore(t *testing.T) {
	for name, body := range map[string]string{
		"nextCursor": `{"items":[{"id":"a"}],"nextCursor":"abc"}`,
		"hasMore":    `{"items":[{"id":"a"}],"hasMore":true}`,
		"total":      `{"items":[{"id":"a"}],"total":5}`,
	} {
		tl, err := timelineConn(t, body, 0, nil, nil).GetTicketTimeline(context.Background(), "1")
		if err != nil || !tl.Truncated {
			t.Fatalf("%s: tl=%+v err=%v, want truncated", name, tl, err)
		}
	}
	tl, _ := timelineConn(t, `{"items":[{"id":"a"}],"nextCursor":null,"hasMore":false,"total":1}`, 0, nil, nil).GetTicketTimeline(context.Background(), "1")
	if tl == nil || tl.Truncated {
		t.Fatalf("no hint means not truncated: %+v", tl)
	}
}

func TestK3GGetTicketTimelineHugeAnswerIsRefusedNotCut(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`[`)
	for sb.Len() < k3gTimelineMaxBytes+1024 {
		sb.WriteString(`{"id":"x","content":"` + strings.Repeat("a", 4096) + `"},`)
	}
	sb.WriteString(`{"id":"y"}]`)
	tl, err := timelineConn(t, sb.String(), 0, nil, nil).GetTicketTimeline(context.Background(), "1")
	if TicketingErrorCodeOf(err) != TicketingUnexpectedFormat || tl != nil {
		t.Fatalf("tl=%v err=%v, want UNEXPECTED_FORMAT (never a cut list)", tl, err)
	}
}

func TestK3GGetTicketTimelineTooManyEntriesIsRefused(t *testing.T) {
	var sb strings.Builder
	sb.WriteString(`[`)
	for i := 0; i <= k3gTimelineMaxItems; i++ {
		if i > 0 {
			sb.WriteString(",")
		}
		sb.WriteString(`{"id":"e"}`)
	}
	sb.WriteString(`]`)
	if _, err := timelineConn(t, sb.String(), 0, nil, nil).GetTicketTimeline(context.Background(), "1"); TicketingErrorCodeOf(err) != TicketingUnexpectedFormat {
		t.Fatalf("err = %v", err)
	}
}

func TestK3GGetTicketTimelineErrorsAreClassifiedAsReads(t *testing.T) {
	for status, want := range map[int]TicketingErrorCode{
		http.StatusInternalServerError: TicketingProviderUnavailable, // a failed READ is "unavailable", never "write outcome unknown"
		http.StatusBadGateway:          TicketingProviderUnavailable,
		http.StatusTooManyRequests:     TicketingProviderUnavailable,
		http.StatusNotFound:            TicketingNotFound,
		http.StatusUnauthorized:        TicketingUnauthorized,
		http.StatusForbidden:           TicketingUnauthorized,
	} {
		var hits atomic.Int32
		_, err := timelineConn(t, `{"error":"x"}`, status, nil, &hits).GetTicketTimeline(context.Background(), "1")
		if got := TicketingErrorCodeOf(err); got != want || hits.Load() != 1 {
			t.Fatalf("status %d: code=%q hits=%d, want %q and one request", status, got, hits.Load(), want)
		}
	}
}

func TestK3GGetTicketTimelineTimeoutIsUnavailableAndNotRepeated(t *testing.T) {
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
	if _, err = conn.GetTicketTimeline(context.Background(), "1"); TicketingErrorCodeOf(err) != TicketingProviderUnavailable || hits.Load() != 1 {
		t.Fatalf("err=%v hits=%d", err, hits.Load())
	}
}

func TestK3GGetTicketTimelineRefusesABadIDBeforeAnyRequest(t *testing.T) {
	var hits atomic.Int32
	conn := timelineConn(t, `[]`, 0, nil, &hits)
	for _, id := range []string{"", "1/../2", "a b"} {
		if _, err := conn.GetTicketTimeline(context.Background(), id); TicketingErrorCodeOf(err) != TicketingValidationError {
			t.Fatalf("id %q: err = %v", id, err)
		}
	}
	if hits.Load() != 0 {
		t.Fatalf("%d requests for invalid input", hits.Load())
	}
}
