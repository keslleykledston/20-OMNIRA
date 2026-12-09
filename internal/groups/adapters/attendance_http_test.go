package adapters

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// ---- unit (no database): the flag and the caller come before anything else

func TestOpenAttendanceFlagOffIsNotFoundBeforeAnythingElse(t *testing.T) {
	h := NewHandler(nil, nil, nil) // no pool: with the flag off nothing may touch the database
	tc, _ := tenancydomain.NewTenantContext(uuid.New(), uuid.New(), tenancydomain.AccessSourceDirect)
	req := httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{}`)).WithContext(tenancydomain.WithTenantContext(context.Background(), tc))
	req.SetPathValue("group_id", uuid.NewString())
	rec := httptest.NewRecorder()
	h.OpenAttendance(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("flag off: %d, want 404", rec.Code)
	}
}

func TestOpenAttendanceWithoutTenantContextIsUnauthorized(t *testing.T) {
	h := NewHandler(nil, nil, nil).WithConversations(true)
	rec := httptest.NewRecorder()
	h.OpenAttendance(rec, httptest.NewRequest(http.MethodPost, "/x", strings.NewReader(`{}`)))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("no tenant context: %d, want 401", rec.Code)
	}
}

// ---- real Postgres, runtime role under RLS

func TestOpenGroupAttendanceIsIdempotentPermissionedAndTenantScoped(t *testing.T) {
	e := newEnv(t)
	tenantA, connA := e.tenant()
	tenantB, connB := e.tenant()
	t.Cleanup(func() {
		for _, tid := range []uuid.UUID{tenantA, tenantB} {
			_, _ = e.seed.Exec(context.Background(), `DELETE FROM conversations WHERE tenant_id=$1`, tid)
			_, _ = e.seed.Exec(context.Background(), `DELETE FROM queues WHERE tenant_id=$1`, tid)
		}
	})
	g := e.group(tenantA, connA, jid1, "Grupo NOC", true)
	off := e.group(tenantA, connA, jid2, "Desligado", false)
	gB := e.group(tenantB, connB, jid1, "Do B", true)
	queueA, queueB := uuid.New(), uuid.New()
	e.exec(`INSERT INTO queues (id, tenant_id, name) VALUES ($1,$2,'Suporte'), ($3,$4,'Do B')`, queueA, tenantA, queueB, tenantB)
	supervisor := e.member(tenantA, "tenant_supervisor", "active") // group.read + group.manage
	agent := e.member(tenantA, "tenant_agent", "active")           // group.read only (000214): opening an attendance needs group.manage
	revoked := e.member(tenantA, "tenant_supervisor", "revoked")

	on := NewHandler(e.app, auditadapters.NewPostgresAuditEventRepository(e.app), &fakeDir{}).WithConversations(true)
	open := func(h *Handler, user uuid.UUID, group uuid.UUID, body string) (int, map[string]any) {
		t.Helper()
		rec := call(t, e.app, tenantA, user, http.MethodPost, "/api/v1/tenants/x/groups/x/attendance", body, map[string]string{"group_id": group.String()}, h.OpenAttendance)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}

	if code, _ := open(NewHandler(e.app, nil, &fakeDir{}), supervisor, g, `{}`); code != http.StatusNotFound {
		t.Fatalf("flag off: %d", code)
	}
	if n := e.count(`SELECT count(*) FROM conversations WHERE tenant_id=$1`, tenantA); n != 0 {
		t.Fatalf("flag off created %d conversations", n)
	}
	for name, u := range map[string]uuid.UUID{"agent without group.manage": agent, "revoked supervisor": revoked} {
		if code, _ := open(on, u, g, `{}`); code != http.StatusForbidden {
			t.Errorf("%s: %d, want 403", name, code)
		}
	}

	if code, _ := open(on, supervisor, g, `{}{"queue_id":"x"}`); code != http.StatusBadRequest {
		t.Fatalf("trailing JSON accepted: %d", code)
	}
	code, first := open(on, supervisor, g, fmt.Sprintf(`{"queue_id":"%s"}`, queueA))
	if code != http.StatusCreated || first["created"] != true || first["title"] != "Grupo NOC" || first["queue_id"] != queueA.String() || first["group_id"] != g.String() {
		t.Fatalf("first open: %d %v", code, first)
	}
	code, again := open(on, supervisor, g, `{}`)
	if code != http.StatusOK || again["created"] != false || again["conversation_id"] != first["conversation_id"] || again["queue_id"] != queueA.String() {
		t.Fatalf("idempotent: %d %v (first %v)", code, again, first)
	}
	conv := first["conversation_id"].(string)
	if n := e.count(`SELECT count(*) FROM conversations WHERE tenant_id=$1 AND wa_group_id=$2`, tenantA, g); n != 1 {
		t.Fatalf("one conversation per group, got %d", n)
	}
	var kind, mode string
	var contact, internal *uuid.UUID
	if err := e.seed.QueryRow(e.ctx, `SELECT conversation_kind, automation_mode, contact_id, internal_user_id FROM conversations WHERE id=$1`, conv).Scan(&kind, &mode, &contact, &internal); err != nil {
		t.Fatal(err)
	}
	if kind != "group" || mode != "none" || contact != nil || internal != nil {
		t.Fatalf("shape: kind=%s mode=%s contact=%v internal=%v", kind, mode, contact, internal)
	}
	// nothing written to the conversation, nothing queued for it (no routing, flow or delivery job), one audit line
	if n := e.count(`SELECT count(*) FROM messages WHERE conversation_id=$1`, conv); n != 0 {
		t.Fatalf("messages written: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM outbox_events WHERE tenant_id=$1 AND aggregate_id=$2`, tenantA, conv); n != 0 {
		t.Fatalf("jobs queued for the conversation: %d", n)
	}
	if n := e.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='group.attendance_opened' AND resource_id=$2`, tenantA, g); n != 1 {
		t.Fatalf("one audit line for the one creation, got %d", n)
	}

	// the group itself now says attendances exist here and which conversation is open (the screen's "Abrir atendimento")
	listed := call(t, e.app, tenantA, supervisor, http.MethodGet, "/api/v1/tenants/x/groups", "", nil, on.List)
	var page struct {
		Items []struct {
			ID                  string  `json:"id"`
			AttendanceAvailable bool    `json:"attendance_available"`
			OpenConversationID  *string `json:"open_conversation_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(listed.Body.Bytes(), &page); err != nil {
		t.Fatalf("list: %v %s", err, listed.Body.String())
	}
	found := false
	for _, it := range page.Items {
		if it.ID == g.String() {
			found = true
			if !it.AttendanceAvailable || it.OpenConversationID == nil || *it.OpenConversationID != conv {
				t.Errorf("group DTO: available=%v open=%v want %s", it.AttendanceAvailable, it.OpenConversationID, conv)
			}
		}
	}
	if !found {
		t.Fatalf("group not listed: %s", listed.Body.String())
	}

	if code, _ := open(on, supervisor, gB, `{}`); code != http.StatusNotFound {
		t.Fatalf("tenant B's group through tenant A: %d, want 404", code)
	}
	if code, _ := open(on, supervisor, uuid.New(), `{}`); code != http.StatusNotFound {
		t.Fatalf("unknown group: %d", code)
	}
	if code, _ := open(on, supervisor, off, `{}`); code != http.StatusConflict {
		t.Fatalf("group with reading off: %d, want 409", code)
	}
	g3 := e.group(tenantA, connA, jid3, "Outro", true)
	if code, _ := open(on, supervisor, g3, fmt.Sprintf(`{"queue_id":"%s"}`, queueB)); code != http.StatusUnprocessableEntity {
		t.Fatalf("queue of tenant B: %d, want 422", code)
	}
	if code, _ := open(on, supervisor, g3, `{"queue_id":"x","extra":1}`); code != http.StatusBadRequest {
		t.Fatalf("bad body: %d", code)
	}
	if n := e.count(`SELECT count(*) FROM conversations WHERE tenant_id=$1 AND wa_group_id=$2`, tenantA, g3); n != 0 {
		t.Fatalf("refused calls created %d conversations", n)
	}
	if n := e.count(`SELECT count(*) FROM conversations WHERE tenant_id=$1`, tenantB); n != 0 {
		t.Fatalf("tenant B untouched, got %d conversations", n)
	}
	// after it closes, a new attendance is a new conversation
	e.exec(`UPDATE conversations SET status='closed', closed_at=now() WHERE id=$1`, conv)
	code, next := open(on, supervisor, g, `{}`)
	if code != http.StatusCreated || next["conversation_id"] == conv {
		t.Fatalf("after closing: %d %v", code, next)
	}
}
