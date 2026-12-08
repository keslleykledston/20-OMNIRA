package meta_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/channels/meta"
)

const inboundBody = `{"entry":[{"changes":[{"value":{
 "metadata":{"phone_number_id":"pn1"},
 "messages":[
  {"from":"5511999990000","id":"wamid.1","timestamp":"1700000000","type":"text","text":{"body":"oi"}},
  {"from":"5511999990000","id":"wamid.2","timestamp":"1700000001","type":"image","image":{"id":"m1","mime_type":"image/jpeg"}},
  {"from":"5511999990000","id":"wamid.3","timestamp":"1700000002","type":"reaction"}],
 "statuses":[
  {"id":"wamid.out","status":"failed","timestamp":"1700000003","errors":[{"code":131047,"title":"window"}]},
  {"id":"wamid.out","status":"delivered","timestamp":"1700000004"},
  {"id":"wamid.out","status":"weird","timestamp":"1700000005"}]}}]}]}`

func TestParseEvents(t *testing.T) {
	conn := domain.ChannelConnection{ID: uuid.New()}
	evs, err := meta.ParseEvents(conn, []byte(inboundBody))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 4 { // reaction and unknown status skipped
		t.Fatalf("events=%d, want 4", len(evs))
	}
	if m := evs[0].Message; m.ProviderMessageID != "wamid.1" || m.Text != "oi" || m.FromE164 != "+5511999990000" || m.Timestamp.Unix() != 1700000000 {
		t.Fatalf("text msg: %+v", m)
	}
	if m := evs[1].Message; m.Media == nil || m.Media.Kind != domain.MediaKindImage || m.Media.MediaRef != "m1" {
		t.Fatalf("media msg: %+v", m)
	}
	if s := evs[2].Status; s.State != domain.DeliveryStateFailed || !strings.Contains(s.Reason, "131047") || evs[2].Key != "wamid.out:failed" {
		t.Fatalf("failed status: %+v key=%s", s, evs[2].Key)
	}
	if evs[3].Key != "wamid.out:delivered" {
		t.Fatalf("status keys must be per-state, got %s", evs[3].Key)
	}
}

func TestParseEventsMalformed(t *testing.T) {
	if _, err := meta.ParseEvents(domain.ChannelConnection{}, []byte("{")); err == nil {
		t.Fatal("want error")
	}
}

type fakeIntake struct {
	seen   map[string]bool
	err    error
	tenant uuid.UUID
}

func (f *fakeIntake) ProcessWebhook(_ context.Context, c domain.ChannelConnection, key, _, _ string, _ *domain.InboundMessage, _ *domain.DeliveryStatusUpdate) (bool, error) {
	if f.err != nil {
		return false, f.err
	}
	f.tenant = c.TenantID
	dup := f.seen[key]
	f.seen[key] = true
	return dup, nil
}

type fakeSecrets struct{ secret string }

func (f fakeSecrets) AppSecret(context.Context, *domain.ChannelConnection) (string, error) {
	return f.secret, nil
}
func (f fakeSecrets) CheckVerifyToken(_ context.Context, t string) (bool, error) {
	return t == "omn-good", nil
}

func post(h http.Handler, body string) int {
	req := httptest.NewRequest(http.MethodPost, "/webhooks/v1/whatsapp/meta", strings.NewReader(body))
	req.Header.Set("X-Hub-Signature-256", signature([]byte(body), "secret"))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code
}

func TestHandlerIntakeUsesConnectionTenantAndDedupes(t *testing.T) {
	tenant := uuid.New()
	conn := &domain.ChannelConnection{ID: uuid.New(), TenantID: tenant, Provider: domain.ProviderMetaCloud, ProviderKind: domain.ProviderKindOfficial, Status: domain.ConnectionStatusActive}
	intake := &fakeIntake{seen: map[string]bool{}}
	h := meta.Handler{Secrets: fakeSecrets{secret: "secret"}, Resolver: &resolver{conn: conn}, Intake: intake}
	if code := post(h, inboundBody); code != 200 {
		t.Fatalf("code=%d", code)
	}
	if intake.tenant != tenant {
		t.Fatal("intake must receive resolved connection (tenant from connection, never payload)")
	}
	if len(intake.seen) != 4 {
		t.Fatalf("keys=%v", intake.seen)
	}
	if code := post(h, inboundBody); code != 200 { // redelivery
		t.Fatalf("redelivery code=%d", code)
	}
}

func TestHandlerIntakeFailureReturns503(t *testing.T) {
	conn := &domain.ChannelConnection{ID: uuid.New(), TenantID: uuid.New(), Provider: domain.ProviderMetaCloud, ProviderKind: domain.ProviderKindOfficial, Status: domain.ConnectionStatusActive}
	h := meta.Handler{Secrets: fakeSecrets{secret: "secret"}, Resolver: &resolver{conn: conn}, Intake: &fakeIntake{err: context.DeadlineExceeded}}
	if code := post(h, inboundBody); code != http.StatusServiceUnavailable {
		t.Fatalf("code=%d", code)
	}
}

func TestHandlerRejectsUnsignedBeforeIntake(t *testing.T) {
	intake := &fakeIntake{seen: map[string]bool{}}
	h := meta.Handler{Secrets: fakeSecrets{secret: "secret"}, Resolver: &resolver{conn: &domain.ChannelConnection{}}, Intake: intake}
	req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(inboundBody))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != 401 || len(intake.seen) != 0 {
		t.Fatalf("code=%d seen=%v", rec.Code, intake.seen)
	}
}

func TestParseEventsKeepsTheRepliedMessageAndTheSenderID(t *testing.T) {
	body := `{"entry":[{"changes":[{"value":{"messages":[
	  {"from":"5511999990000","id":"wamid.r1","timestamp":"1700000000","type":"text","text":{"body":"sim"},"context":{"from":"5511888880000","id":"wamid.ORIGINAL"}},
	  {"from":"5511999990000","id":"wamid.r2","timestamp":"1700000001","type":"text","text":{"body":"não"}},
	  {"from":"5511999990000","id":"wamid.r3","timestamp":"1700000002","type":"text","text":{"body":"x"},"context":{"id":"<b>bad id</b>"}}
	]}}]}]}`
	evs, err := meta.ParseEvents(domain.ChannelConnection{ID: uuid.New()}, []byte(body))
	if err != nil || len(evs) != 3 {
		t.Fatalf("events = %d %v", len(evs), err)
	}
	if m := evs[0].Message; m.ReplyToExternalID != "wamid.ORIGINAL" || m.ParticipantID != "5511999990000" {
		t.Fatalf("reply message = %+v", m)
	}
	if m := evs[1].Message; m.ReplyToExternalID != "" || m.ParticipantID != "5511999990000" {
		t.Fatalf("plain message = %+v", m)
	}
	if m := evs[2].Message; m.ReplyToExternalID != "" {
		t.Fatalf("a malformed context id must be dropped, got %q", m.ReplyToExternalID)
	}
}

// A Cloud API group message (Groups API: messages[].group_id) is never ingested as a 1:1 chat with the participant.
func TestParseEventsSkipsGroupMessages(t *testing.T) {
	body := `{"entry":[{"changes":[{"value":{"metadata":{"phone_number_id":"pn1"},"messages":[
	 {"from":"16505551234","group_id":"HBgLMTY1MDM4","id":"wamid.g1","timestamp":"1744344496","type":"text","text":{"body":"oi grupo"}},
	 {"from":"16505551234","id":"wamid.p1","timestamp":"1744344497","type":"text","text":{"body":"oi privado"}}]}}]}]}`
	evs, err := meta.ParseEvents(domain.ChannelConnection{ID: uuid.New()}, []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Message == nil || evs[0].Message.ProviderMessageID != "wamid.p1" {
		t.Fatalf("want only the private message, got %+v", evs)
	}
}

// Audit "Perdas silenciosas": every customer message type either becomes a visible message (location, contacts, anything
// unknown as a placeholder) or is deliberately not a message (a reaction, the "request_welcome" opening event) — never a
// silent `continue`. Fixture: Meta's documented payload examples (testdata/inbound_special_types.json).
func TestParseEventsSpecialTypesAreVisibleNeverSilentlyDropped(t *testing.T) {
	body, err := os.ReadFile("testdata/inbound_special_types.json")
	if err != nil {
		t.Fatal(err)
	}
	evs, err := meta.ParseEvents(domain.ChannelConnection{ID: uuid.New()}, body)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*domain.InboundMessage{}
	for _, ev := range evs {
		if ev.Message != nil {
			got[ev.Message.ProviderMessageID] = ev.Message
		}
	}
	if len(got) != 5 {
		t.Fatalf("want 5 messages (location, contacts, unsupported, future type, empty interactive), got %d: %v", len(got), keys(got))
	}
	loc := got["wamid.loc"]
	if loc == nil || loc.ContentKind != domain.ContentLocation || loc.Media != nil ||
		!strings.Contains(loc.Text, "Solomon R. Guggenheim Museum") || !strings.Contains(loc.Text, "1071 5th Ave") ||
		!strings.Contains(loc.Text, "40.782910,-73.959076") || !strings.Contains(loc.Text, "https://www.google.com/maps/search/?api=1&query=40.782910%2C-73.959076") {
		t.Fatalf("location: %+v", loc)
	}
	cts := got["wamid.cts"]
	if cts == nil || cts.ContentKind != domain.ContentContact || !strings.Contains(cts.Text, "Barbara J. Johnson") ||
		!strings.Contains(cts.Text, "Telefone: +1 (940) 555-1234") || !strings.Contains(cts.Text, "Telefone: +1 (650) 555-1234") {
		t.Fatalf("contacts: %+v", cts)
	}
	for _, id := range []string{"wamid.uns", "wamid.new", "wamid.nfm"} {
		m := got[id]
		if m == nil || m.ContentKind != domain.ContentUnsupported || m.Text != domain.UnsupportedText || m.FromE164 != "+16505551234" {
			t.Fatalf("%s must become the unsupported placeholder: %+v", id, m)
		}
	}
	if got["wamid.rx"] != nil || got["wamid.welcome"] != nil {
		t.Fatal("a reaction / request_welcome must not become a message")
	}
}

func keys(m map[string]*domain.InboundMessage) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// An unexpected shape in location/contacts never fails the whole batch (Meta would retry it): that message becomes the
// placeholder and the others go on.
func TestParseEventsUnexpectedSpecialShapesFallBackToThePlaceholder(t *testing.T) {
	body := `{"entry":[{"changes":[{"value":{"metadata":{"phone_number_id":"pn1"},"messages":[
	 {"from":"16505551234","id":"wamid.a","timestamp":"1","type":"location","location":"x"},
	 {"from":"16505551234","id":"wamid.b","timestamp":"2","type":"contacts","contacts":{"a":1}},
	 {"from":"16505551234","id":"wamid.c","timestamp":"3","type":"text","text":{"body":"oi"},"location":7}]}}]}]}`
	evs, err := meta.ParseEvents(domain.ChannelConnection{ID: uuid.New()}, []byte(body))
	if err != nil || len(evs) != 3 {
		t.Fatalf("events=%d err=%v", len(evs), err)
	}
	if evs[0].Message.ContentKind != domain.ContentUnsupported || evs[1].Message.ContentKind != domain.ContentUnsupported || evs[2].Message.Text != "oi" {
		t.Fatalf("%+v %+v %+v", evs[0].Message, evs[1].Message, evs[2].Message)
	}
}
