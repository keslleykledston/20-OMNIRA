package adapters_test

// Group-operations F8/B1 on a real PostgreSQL, runtime role, RLS enforced: a SUBJECT of a group is opened WITHOUT a service session (the lifecycle policy of F1 refuses sessions in
// a group): the occurrence is tied directly to the group conversation, and everything that already worked for an occurrence of a group (evidence, obligation, ticket of the
// demand, the lists of F5, the group guards) works with it. Permissions service.create + group.read, flag group_case_subjects, Idempotency-Key, audit, atomic.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
)

func (f *f5) create(user, tenant, conv uuid.UUID, key string, body any) (int, []byte) {
	f.t.Helper()
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/api/v1/tenants/%s/inbox/conversations/%s/subjects", tenant, conv), bytes.NewReader(raw))
	req.Header.Set("X-Test-User", user.String())
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

func TestF8_ASubjectOfAGroupWithoutASession(t *testing.T) {
	f := newF5(t)
	// the F5 tests count the evidence table of the whole database ("nothing may have been written"): leave nothing of ours behind, whatever the order of the tests
	t.Cleanup(func() {
		_, _ = f.env.Seed.Exec(context.Background(), `DELETE FROM service_case_message_links WHERE tenant_id = $1`, f.env.TenantA)
	})
	f.flags(f.env.TenantA, true, flagSubjects, flagObligations, "group_lifecycle_policy")
	acc := f.customer("Cliente do grupo")
	conv := f.groupConversation(f.agent, &acc)
	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	m1, m2 := f.msg(conv, base), f.msg(conv, base.Add(time.Minute))
	other := f.groupConversation(f.agent, nil)
	foreign := f.msg(other, base)

	key := "subj-" + uuid.NewString()
	code, body := f.create(f.agent, f.env.TenantA, conv, key, map[string]any{"title": "A: link da filial caiu", "origin_message_id": m1, "evidence_message_ids": []uuid.UUID{m2}})
	var sub f5Subject
	if code != 201 || json.Unmarshal(body, &sub) != nil || sub.ID == "" || sub.EvidenceCount != 2 || sub.Status != "open" {
		t.Fatalf("create = %d %s", code, body)
	}
	caseID := uuid.MustParse(sub.ID)
	var origin *uuid.UUID
	var tied *uuid.UUID
	var customer *uuid.UUID
	if err := f.env.Seed.QueryRow(context.Background(), `SELECT origin_session_id, conversation_id, customer_id FROM service_cases WHERE id=$1`, caseID).Scan(&origin, &tied, &customer); err != nil {
		t.Fatal(err)
	}
	if origin != nil || tied == nil || *tied != conv || customer == nil || *customer != acc {
		t.Fatalf("the case is tied to the conversation, no session, and inherits the group's company: origin=%v conv=%v customer=%v", origin, tied, customer)
	}
	if n := f.count(`SELECT count(*) FROM service_sessions WHERE conversation_id=$1`, conv); n != 0 {
		t.Fatalf("a service session was created for the group: %d", n)
	}
	if n := f.count(`SELECT count(*) FROM service_case_message_links WHERE service_case_id=$1 AND relation='origin' AND message_id=$2`, caseID, m1); n != 1 {
		t.Fatal("the origin evidence")
	}
	if n := f.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='group.subject_created' AND actor_id=$2`, f.env.TenantA, f.agent); n != 1 {
		t.Fatalf("audit events: %d", n)
	}
	// the F5 lists recognise it
	if got := f.subjects(f.agent, f.env.TenantA, conv, ""); len(got) != 1 || got[sub.ID].EvidenceCount != 2 {
		t.Fatalf("the list of subjects: %+v", got)
	}
	if got := f.subjects(f.agent, f.env.TenantA, other, ""); len(got) != 0 {
		t.Fatalf("the subject leaked into another group: %+v", got)
	}

	// idempotency: the same key and body is the same subject (200), nothing new; the same key with another body is refused
	code, body = f.create(f.agent, f.env.TenantA, conv, key, map[string]any{"title": "A: link da filial caiu", "origin_message_id": m1, "evidence_message_ids": []uuid.UUID{m2}})
	var again f5Subject
	if code != 200 || json.Unmarshal(body, &again) != nil || again.ID != sub.ID {
		t.Fatalf("replay = %d %s", code, body)
	}
	if n := f.count(`SELECT count(*) FROM service_cases WHERE tenant_id=$1 AND conversation_id=$2`, f.env.TenantA, conv); n != 1 {
		t.Fatalf("a replay created another case: %d", n)
	}
	if code, _ := f.create(f.agent, f.env.TenantA, conv, key, map[string]any{"title": "outro assunto"}); code != 422 {
		t.Fatalf("the same key with another body = %d, want 422", code)
	}

	// what already worked for an occurrence keeps working with this one: more evidence, an obligation, the ticket of the demand
	if code, body := f.evidence(f.agent, conv, caseID, f.msg(conv, base.Add(2*time.Minute)), "evidence"); code != 201 {
		t.Fatalf("evidence on the new subject = %d %s", code, body)
	}
	if code, o := f.obligation(f.agent, conv, m1, &caseID); code != 201 {
		t.Fatalf("obligation tied to the new subject = %d %v", code, o)
	}
	if err := f.try(f.agent, f.env.TenantA, func(ctx context.Context) error {
		_, err := ticketsadapters.NewLocalTicketStore(f.env.App).EnsureCaseTicket(ctx, conv, caseID, "A: link da filial caiu")
		return err
	}); err != nil {
		t.Fatalf("the demand's own ticket (000233) on a subject with no session: %v", err)
	}
	if n := f.count(`SELECT count(*) FROM tickets WHERE service_case_id=$1`, caseID); n != 1 {
		t.Fatal("the ticket of the occurrence")
	}
	// the occurrence of ANOTHER group cannot be used here (the guards recognise the direct tie)
	if code, _ := f.evidence(f.agent, other, caseID, foreign, "evidence"); code != 404 {
		t.Fatalf("evidence of another conversation on this subject = %d, want 404", code)
	}

	t.Run("a refused message leaves nothing behind", func(t *testing.T) {
		before := f.count(`SELECT count(*) FROM service_cases WHERE tenant_id=$1`, f.env.TenantA)
		code, _ := f.create(f.agent, f.env.TenantA, conv, "", map[string]any{"title": "B: sem evidência válida", "origin_message_id": foreign})
		if code < 400 {
			t.Fatalf("a message of another conversation as origin = %d", code)
		}
		if n := f.count(`SELECT count(*) FROM service_cases WHERE tenant_id=$1`, f.env.TenantA); n != before {
			t.Fatalf("a case was left behind: %d -> %d", before, n)
		}
		for _, bad := range []map[string]any{{"title": ""}, {"title": "a\nb"}, {"title": "ok", "origin_message_id": uuid.Nil}, {"title": "ok", "unknown": 1}} {
			if code, _ := f.create(f.agent, f.env.TenantA, conv, "", bad); code != 422 && code != 400 {
				t.Fatalf("invalid body %v = %d", bad, code)
			}
		}
	})

	t.Run("permissions, scope and the switch", func(t *testing.T) {
		before := f.count(`SELECT count(*) FROM service_cases WHERE tenant_id=$1`, f.env.TenantA)
		// no service.create (observer), no group.read (a role without group.*), another company
		if code, _ := f.create(f.observer, f.env.TenantA, conv, "", map[string]any{"title": "sem permissão"}); code != 403 {
			t.Fatalf("observer = %d, want 403", code)
		}
		noGroups := f.noGroupsMember()
		if code, _ := f.create(noGroups, f.env.TenantA, conv, "", map[string]any{"title": "sem grupo"}); code < 400 || code == 500 {
			t.Fatalf("a member without group.read = %d", code)
		}
		if code, _ := f.create(f.env.UserB, f.env.TenantB, conv, "", map[string]any{"title": "cruzado"}); code < 400 || code == 500 {
			t.Fatalf("tenant B writing in A's conversation = %d", code)
		}
		if code, _ := f.create(f.env.UserB, f.env.TenantA, conv, "", map[string]any{"title": "não membro"}); code < 400 || code == 500 {
			t.Fatalf("a non-member of A = %d", code)
		}
		// service.create alone creates a subject without evidence; with evidence service.update is asked too (the limited role holds both, but no group.read)
		f.flags(f.env.TenantA, false, flagSubjects)
		if code, _ := f.create(f.agent, f.env.TenantA, conv, "", map[string]any{"title": "flag desligada"}); code != 403 {
			t.Fatalf("switch off = %d, want 403", code)
		}
		f.flags(f.env.TenantA, true, flagSubjects)
		if n := f.count(`SELECT count(*) FROM service_cases WHERE tenant_id=$1`, f.env.TenantA); n != before {
			t.Fatalf("cases changed from %d to %d while nobody had the right", before, n)
		}
		// a conversation that is not a group's: 409, no case
		conv1, _ := f.conversation()
		if code, _ := f.create(f.agent, f.env.TenantA, conv1, "", map[string]any{"title": "individual"}); code != 409 {
			t.Fatalf("an individual conversation = %d, want 409", code)
		}
	})

	t.Run("a member without group.read cannot see the subject either", func(t *testing.T) {
		noGroups := f.noGroupsMember()
		var seen int
		f.as(noGroups, f.env.TenantA, func(ctx context.Context) {
			if err := platformdb.QuerierFromContext(ctx, f.env.App).QueryRow(ctx, `SELECT count(*) FROM service_cases WHERE id=$1`, caseID).Scan(&seen); err != nil {
				t.Fatal(err)
			}
		})
		if seen != 0 {
			t.Fatal("the direct tie hid nothing: a member without group.read read the subject of a group")
		}
		var admin int
		f.as(f.admin, f.env.TenantA, func(ctx context.Context) {
			_ = platformdb.QuerierFromContext(ctx, f.env.App).QueryRow(ctx, `SELECT count(*) FROM service_cases WHERE id=$1`, caseID).Scan(&admin)
		})
		if admin != 1 {
			t.Fatal("a member with group.read must see it")
		}
	})
}
