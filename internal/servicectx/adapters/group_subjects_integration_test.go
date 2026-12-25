package adapters_test

// Group-operations F5 (ADR-0062 "Demandas no grupo", P06) on a real PostgreSQL, runtime role, RLS enforced: the occurrence (service case) is the subject of a WhatsApp
// group. Messages are evidence N:N, each subject has its own responsible, state and history, resolving one never closes another, the group, the session or the conversation,
// a reply obligation links only its own conversation's occurrence, and the SLA of a demand counts from its origin message on the calendar of its queue.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	grouptriageadapters "github.com/omnira/omnira/internal/grouptriage/adapters"
	grouptriageapplication "github.com/omnira/omnira/internal/grouptriage/application"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/servicectx/domain"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
)

type f5 struct {
	*stack
	mux   *http.ServeMux
	clock time.Time
}

func newF5(t *testing.T) *f5 {
	t.Helper()
	f := &f5{stack: newStack(t), clock: time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)}
	audit := auditadapters.NewPostgresAuditEventRepository(f.env.App)
	store := grouptriageadapters.NewStore(f.env.App)
	subjects := grouptriageadapters.NewSubjectsHandler(grouptriageapplication.NewSubjectService(store, audit).WithClock(func() time.Time { return f.clock }).
		WithCaseOpener(grouptriageadapters.NewCaseOpener(f.svc)))
	triage := grouptriageadapters.NewHandler(grouptriageapplication.NewService(store, audit))
	wrap := func(fn http.HandlerFunc) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			user, uerr := uuid.Parse(r.Header.Get("X-Test-User"))
			tenant, terr := uuid.Parse(r.PathValue("tenant_id"))
			if uerr != nil || terr != nil {
				fn(w, r)
				return
			}
			_ = platformdb.WithTenantSession(r.Context(), f.env.App, user, false, func(sc context.Context) error {
				tc, _ := tenancydomain.NewTenantContext(tenant, user, tenancydomain.AccessSourceDirect)
				fn(w, r.WithContext(tenancydomain.WithTenantContext(sc, tc)))
				return nil
			})
		})
	}
	const c = "/api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}"
	f.mux = http.NewServeMux()
	f.mux.Handle("GET "+c+"/subjects", wrap(subjects.List))
	f.mux.Handle("POST "+c+"/subjects", wrap(subjects.Create))
	f.mux.Handle("GET "+c+"/subjects/{case_id}", wrap(subjects.Get))
	f.mux.Handle("GET "+c+"/subjects/{case_id}/evidence", wrap(subjects.Evidence))
	f.mux.Handle("POST "+c+"/subjects/{case_id}/evidence", wrap(subjects.AddEvidence))
	f.mux.Handle("DELETE "+c+"/subjects/{case_id}/evidence/{message_id}", wrap(subjects.RemoveEvidence))
	f.mux.Handle("GET "+c+"/messages/{message_id}/subjects", wrap(subjects.OfMessage))
	f.mux.Handle("POST "+c+"/reply-obligations", wrap(triage.Create))
	f.mux.Handle("GET "+c+"/reply-obligations", wrap(triage.List))
	f.mux.Handle("PATCH "+c+"/reply-obligations/{obligation_id}", wrap(triage.Update))
	return f
}

func (f *f5) flags(tenant uuid.UUID, on bool, keys ...string) {
	for _, k := range keys {
		f.exec(`INSERT INTO tenant_entitlements(tenant_id,capability,enabled) VALUES($1,$2,$3) ON CONFLICT (tenant_id,capability) DO UPDATE SET enabled=EXCLUDED.enabled`, tenant, k, on)
	}
}

const (
	flagSubjects    = "group_case_subjects"
	flagObligations = "group_reply_obligations"
)

// do runs one request as `user` on `tenant`'s conversation `conv` (path is what follows the conversation).
func (f *f5) do(user, tenant, conv uuid.UUID, method, path string, body any) (int, []byte) {
	f.t.Helper()
	var raw []byte
	switch b := body.(type) {
	case nil:
	case string:
		raw = []byte(b)
	default:
		raw, _ = json.Marshal(b)
	}
	req := httptest.NewRequest(method, fmt.Sprintf("/api/v1/tenants/%s/inbox/conversations/%s%s", tenant, conv, path), bytes.NewReader(raw))
	req.Header.Set("X-Test-User", user.String())
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.mux.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

type f5Subject struct {
	ID              string  `json:"id"`
	Status          string  `json:"status"`
	Title           string  `json:"title"`
	Classification  *string `json:"classification"`
	AssignedAgentID *string `json:"assigned_agent_id"`
	ReopenCount     int     `json:"reopen_count"`
	Version         int     `json:"version"`
	EvidenceCount   int     `json:"evidence_count"`
	OpenObl         int     `json:"open_reply_obligations"`
	SLA             struct {
		State  string  `json:"state"`
		Reason string  `json:"reason"`
		Due    *string `json:"sla_due_at"`
		Risk   *string `json:"sla_risk_at"`
		Origin *string `json:"sla_origin_at"`
		Source string  `json:"sla_origin_source"`
	} `json:"sla"`
}

func (f *f5) subjects(user, tenant, conv uuid.UUID, query string) map[string]f5Subject {
	f.t.Helper()
	code, body := f.do(user, tenant, conv, "GET", "/subjects"+query, nil)
	if code != 200 {
		f.t.Fatalf("list subjects = %d %s", code, body)
	}
	var page struct {
		Items []f5Subject `json:"items"`
	}
	if err := json.Unmarshal(body, &page); err != nil {
		f.t.Fatal(err)
	}
	out := map[string]f5Subject{}
	for _, it := range page.Items {
		out[it.ID] = it
	}
	return out
}

func (f *f5) evidence(user, conv, caseID, msg uuid.UUID, relation string) (int, []byte) {
	return f.do(user, f.env.TenantA, conv, "POST", "/subjects/"+caseID.String()+"/evidence", map[string]any{"message_id": msg, "relation": relation})
}

// msg writes a customer message of the group at a precise instant.
func (f *f5) msg(conv uuid.UUID, at time.Time) uuid.UUID { return f.message(conv, "inbound", at, nil) }

func (f *f5) obligation(user, conv, origin uuid.UUID, caseID *uuid.UUID) (int, map[string]any) {
	body := map[string]any{"origin_message_id": origin}
	if caseID != nil {
		body["service_case_id"] = caseID
	}
	code, raw := f.do(user, f.env.TenantA, conv, "POST", "/reply-obligations", body)
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return code, out
}

func (f *f5) queue(name string) uuid.UUID {
	id := uuid.New()
	f.exec(`INSERT INTO queues (id, tenant_id, name, mode, is_default) VALUES ($1,$2,$3,'manual',false)`, id, f.env.TenantA, name)
	return id
}

func (f *f5) policy(scope string, queue *uuid.UUID, seconds int, counting string) {
	f.exec(`INSERT INTO sla_policies (tenant_id, scope_kind, queue_id, demand_seconds, risk_percent, counting) VALUES ($1,$2,$3,$4,80,$5)`, f.env.TenantA, scope, queue, seconds, counting)
}

// businessCalendar: Monday to Friday 09:00-18:00 UTC, attached to the queue.
func (f *f5) businessCalendar(queue uuid.UUID) {
	cal := uuid.New()
	weekly := `[`
	for i, d := range []string{"mon", "tue", "wed", "thu", "fri"} {
		if i > 0 {
			weekly += ","
		}
		weekly += `{"day":"` + d + `","intervals":[{"start":"09:00","end":"18:00"}]}`
	}
	weekly += `]`
	f.exec(`INSERT INTO calendars(id,tenant_id,name,timezone,kind,weekly) VALUES($1,$2,'Comercial','UTC','business',$3::jsonb)`, cal, f.env.TenantA, weekly)
	f.exec(`UPDATE queues SET calendar_id=$2 WHERE id=$1`, queue, cal)
}

func (f *f5) assignCase(user, id uuid.UUID, team, agent *uuid.UUID, version int) (c *domain.Case, err error) {
	err = f.try(user, f.env.TenantA, func(ctx context.Context) (e error) {
		c, e = f.svc.AssignCase(ctx, id, team, agent, version)
		return
	})
	return c, err
}

func (f *f5) patchCase(user, id uuid.UUID, in domain.CasePatchInput, version int) (c *domain.Case, err error) {
	err = f.try(user, f.env.TenantA, func(ctx context.Context) (e error) {
		c, e = f.svc.PatchCase(ctx, id, in, version)
		return
	})
	return c, err
}

func parse(t *testing.T, s *string) time.Time {
	t.Helper()
	if s == nil {
		t.Fatal("a time is missing")
	}
	v, err := time.Parse(time.RFC3339Nano, *s)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// Scenario 3 of the package: G1 receives requests A and B interleaved.
func TestF5_InterleavedSubjectsKeepTheirOwnLife(t *testing.T) {
	f := newF5(t)
	f.flags(f.env.TenantA, true, flagSubjects, flagObligations)
	acc := f.customer("Cliente do grupo")
	conv := f.groupConversation(f.agent, &acc)
	sess := f.mustOpen(f.agent, conv)
	base := time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC)
	a1, b1 := f.msg(conv, base), f.msg(conv, base.Add(1*time.Minute))
	a2, b2 := f.msg(conv, base.Add(2*time.Minute)), f.msg(conv, base.Add(3*time.Minute))
	reply := f.message(conv, "outbound", base.Add(4*time.Minute), &f.agent)

	// two occurrences of the one group attendance, different people in charge; no ticket anywhere
	caseA := f.mustCase(f.admin, "A: link da filial caiu", &sess.ID)
	caseB := f.mustCase(f.admin, "B: trocar senha do Wi-Fi", &sess.ID)
	var err error
	if caseA, err = f.assignCase(f.admin, caseA.ID, nil, &f.agent, caseA.Version); err != nil {
		t.Fatal(err)
	}
	if caseB, err = f.assignCase(f.admin, caseB.ID, nil, &f.admin, caseB.Version); err != nil {
		t.Fatal(err)
	}

	// the evidence is interleaved; one message (a2) sustains BOTH subjects
	for _, e := range []struct {
		c   uuid.UUID
		m   uuid.UUID
		rel string
	}{{caseA.ID, a1, "origin"}, {caseB.ID, b1, "origin"}, {caseA.ID, a2, "evidence"}, {caseB.ID, b2, "evidence"}, {caseB.ID, a2, "evidence"}, {caseA.ID, reply, "reply"}} {
		if code, body := f.evidence(f.agent, conv, e.c, e.m, e.rel); code != 201 {
			t.Fatalf("add evidence %s/%s = %d %s", e.c, e.m, code, body)
		}
	}
	got := f.subjects(f.agent, f.env.TenantA, conv, "")
	if len(got) != 2 || got[caseA.ID.String()].EvidenceCount != 3 || got[caseB.ID.String()].EvidenceCount != 3 {
		t.Fatalf("two subjects with three pieces of evidence each: %+v", got)
	}
	if got[caseA.ID.String()].AssignedAgentID == nil || *got[caseA.ID.String()].AssignedAgentID != f.agent.String() ||
		got[caseB.ID.String()].AssignedAgentID == nil || *got[caseB.ID.String()].AssignedAgentID != f.admin.String() {
		t.Fatalf("each subject has its own responsible: %+v", got)
	}
	code, body := f.do(f.agent, f.env.TenantA, conv, "GET", "/messages/"+a2.String()+"/subjects", nil)
	var ofMsg struct {
		Items []f5Subject `json:"items"`
	}
	_ = json.Unmarshal(body, &ofMsg)
	if code != 200 || len(ofMsg.Items) != 2 {
		t.Fatalf("a message with two subjects: %d %s", code, body)
	}
	if code, body := f.do(f.agent, f.env.TenantA, conv, "GET", "/messages/"+b1.String()+"/subjects", nil); code != 200 || bytes.Count(body, []byte(`"case_number"`)) != 1 {
		t.Fatalf("B's origin sustains only B: %d %s", code, body)
	}
	// the same link twice is the same link (200), and the list of one subject answers its messages oldest first
	if code, _ := f.evidence(f.agent, conv, caseA.ID, a2, "evidence"); code != 200 {
		t.Fatalf("idempotent add = %d", code)
	}
	if code, body := f.do(f.agent, f.env.TenantA, conv, "GET", "/subjects/"+caseA.ID.String()+"/evidence", nil); code != 200 || bytes.Count(body, []byte(`"message_id"`)) != 3 {
		t.Fatalf("evidence of A: %d %s", code, body)
	}

	// an occurrence without a ticket; the local ticket of B (the demand's own, 000233) is the only one, and A and the group have none
	if n := f.count(`SELECT count(*) FROM tickets WHERE tenant_id=$1 AND conversation_id=$2`, f.env.TenantA, conv); n != 0 {
		t.Fatalf("subjects created tickets: %d", n)
	}
	if err := f.try(f.agent, f.env.TenantA, func(ctx context.Context) error {
		_, err := ticketsadapters.NewLocalTicketStore(f.env.App).EnsureCaseTicket(ctx, conv, caseB.ID, "B: trocar senha")
		return err
	}); err != nil {
		t.Fatalf("link B's local ticket: %v", err)
	}
	if n := f.count(`SELECT count(*) FROM tickets WHERE service_case_id=$1`, caseB.ID); n != 1 {
		t.Fatal("B has its ticket")
	}
	if n := f.count(`SELECT count(*) FROM tickets WHERE service_case_id=$1`, caseA.ID); n != 0 {
		t.Fatal("A has none and needs none")
	}

	// reply obligations tied to each occurrence of THIS conversation
	if code, o := f.obligation(f.agent, conv, a1, &caseA.ID); code != 201 {
		t.Fatalf("obligation on A: %d %v", code, o)
	}
	if code, o := f.obligation(f.agent, conv, b1, &caseB.ID); code != 201 {
		t.Fatalf("obligation on B: %d %v", code, o)
	}

	// resolve A WITHOUT asking for the obligations: nothing else moves
	caseA = f.getCase(caseA.ID)
	resolved, err := f.setCaseStatus(f.admin, caseA.ID, domain.CaseStatusInput{To: domain.CaseResolved, Resolution: "link religado"}, caseA.Version)
	if err != nil || resolved.ObligationsResolved != 0 {
		t.Fatalf("resolve A: %+v %v", resolved, err)
	}
	if n := f.count(`SELECT count(*) FROM group_reply_obligations WHERE service_case_id=$1 AND status='open'`, caseA.ID); n != 1 {
		t.Fatalf("A's obligation stays open when the command did not ask: %d", n)
	}
	if st := f.getCase(caseB.ID).Status; st != domain.CaseOpen {
		t.Fatalf("resolving A moved B: %s", st)
	}
	if n := f.count(`SELECT count(*) FROM service_sessions WHERE id=$1 AND status='open'`, sess.ID); n != 1 {
		t.Fatal("the group's session was closed by resolving a subject")
	}
	if n := f.count(`SELECT count(*) FROM conversations WHERE id=$1 AND status='open'`, conv); n != 1 {
		t.Fatal("the group conversation was closed by resolving a subject")
	}
	if n := f.count(`SELECT count(*) FROM group_reply_obligations WHERE service_case_id=$1 AND status='open'`, caseB.ID); n != 1 {
		t.Fatal("B's obligation moved")
	}
	list := f.subjects(f.agent, f.env.TenantA, conv, "?status=all")
	if list[caseA.ID.String()].Status != "resolved" || list[caseB.ID.String()].Status != "open" || list[caseA.ID.String()].OpenObl != 1 {
		t.Fatalf("the list says: %+v", list)
	}
	if w := f.subjects(f.agent, f.env.TenantA, conv, "?status=working"); len(w) != 1 {
		t.Fatalf("working shows B only: %+v", w)
	}

	// explicit RESUMPTION of A: a reason, the count and the history stay
	reopened, err := f.setCaseStatus(f.admin, caseA.ID, domain.CaseStatusInput{To: domain.CaseInvestigating, Reason: "o cliente voltou a reclamar"}, resolved.Version)
	if err != nil || reopened.ReopenCount != 1 || reopened.Status != domain.CaseInvestigating {
		t.Fatalf("reopen A: %+v %v", reopened, err)
	}
	if _, err := f.setCaseStatus(f.admin, caseA.ID, domain.CaseStatusInput{To: domain.CaseResolved, Resolution: "x"}, reopened.Version-1); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale version: want ErrConflict, got %v", err)
	}
	var transitions []string
	rows, err := f.env.Seed.Query(context.Background(), `SELECT event_type || ':' || COALESCE(payload->>'from','') || '>' || COALESCE(payload->>'to','') || ':' || COALESCE(note,'')
		FROM context_events WHERE case_id=$1 AND event_type='service_case.status_changed' ORDER BY occurred_at, id`, caseA.ID)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var l string
		_ = rows.Scan(&l)
		transitions = append(transitions, l)
	}
	rows.Close()
	if len(transitions) != 2 || transitions[0] != "service_case.status_changed:open>resolved:" || transitions[1] != "service_case.status_changed:resolved>investigating:o cliente voltou a reclamar" {
		t.Fatalf("history of A (who/when are the event's actor and instant): %v", transitions)
	}
	// the history of the responsible: from -> to by id
	var agentTo, agentFrom *string
	if err := f.env.Seed.QueryRow(context.Background(), `SELECT payload->>'agent_to', payload->>'agent_from' FROM context_events WHERE case_id=$1 AND event_type='service_case.assigned' ORDER BY occurred_at DESC LIMIT 1`, caseA.ID).Scan(&agentTo, &agentFrom); err != nil || agentTo == nil || *agentTo != f.agent.String() || agentFrom != nil {
		t.Fatalf("assignment history: %v %v %v", agentTo, agentFrom, err)
	}
	// change the responsible: the event says from -> to
	again, err := f.assignCase(f.admin, caseA.ID, nil, &f.admin, reopened.Version)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.env.Seed.QueryRow(context.Background(), `SELECT payload->>'agent_to', payload->>'agent_from' FROM context_events WHERE case_id=$1 AND event_type='service_case.assigned' ORDER BY occurred_at DESC, id DESC LIMIT 1`, caseA.ID).Scan(&agentTo, &agentFrom); err != nil || agentTo == nil || *agentTo != f.admin.String() || agentFrom == nil || *agentFrom != f.agent.String() {
		t.Fatalf("assignment from/to: %v %v %v", agentTo, agentFrom, err)
	}

	// resolve A again, now ASKING for its obligations: only A's close
	res2, err := f.setCaseStatus(f.admin, caseA.ID, domain.CaseStatusInput{To: domain.CaseResolved, Resolution: "definitivo", ResolveObligations: true}, again.Version)
	if err != nil || res2.ObligationsResolved != 1 {
		t.Fatalf("resolve A with obligations: %+v %v", res2, err)
	}
	if n := f.count(`SELECT count(*) FROM group_reply_obligations WHERE service_case_id=$1 AND status='resolved'`, caseA.ID); n != 1 {
		t.Fatal("A's obligation resolved")
	}
	if n := f.count(`SELECT count(*) FROM group_reply_obligations WHERE service_case_id=$1 AND status='open'`, caseB.ID); n != 1 {
		t.Fatal("B's obligation must stay open")
	}
	// the option only goes with resolving
	if _, err := f.setCaseStatus(f.admin, caseB.ID, domain.CaseStatusInput{To: domain.CaseWaiting, ResolveObligations: true}, f.getCase(caseB.ID).Version); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("resolve_obligations without resolving: want ErrInvalid, got %v", err)
	}

	// informative classification: no ticket, no state change
	caseC := f.mustCase(f.admin, "C: aviso de manutenção", &sess.ID)
	info := "informative"
	c2, err := f.patchCase(f.admin, caseC.ID, domain.CasePatchInput{Classification: &info}, caseC.Version)
	if err != nil || c2.Classification == nil || *c2.Classification != "informative" || c2.Status != domain.CaseOpen {
		t.Fatalf("classify C: %+v %v", c2, err)
	}
	bad := "urgente"
	if _, err := f.patchCase(f.admin, caseC.ID, domain.CasePatchInput{Classification: &bad}, c2.Version); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("an unknown classification: want ErrInvalid, got %v", err)
	}
	clear := ""
	if c3, err := f.patchCase(f.admin, caseC.ID, domain.CasePatchInput{Classification: &clear}, c2.Version); err != nil || c3.Classification != nil {
		t.Fatalf("clear: %+v %v", c3, err)
	}
	if n := f.count(`SELECT count(*) FROM tickets WHERE service_case_id=$1`, caseC.ID); n != 0 {
		t.Fatal("classifying created a ticket")
	}
}

// A reply obligation links only an occurrence / topic of ITS OWN conversation (the F3 caveat), by the database as well as the API; and an occurrence of another
// conversation of the same company cannot be a subject of this one.
func TestF5_ObligationLinksMustBelongToTheSameConversation(t *testing.T) {
	f := newF5(t)
	f.flags(f.env.TenantA, true, flagSubjects, flagObligations)
	g1, g2 := f.groupConversation(f.agent, nil), f.groupConversation(f.agent, nil)
	s1, s2 := f.mustOpen(f.agent, g1), f.mustOpen(f.agent, g2)
	c1, c2 := f.mustCase(f.admin, "do G1", &s1.ID), f.mustCase(f.admin, "do G2", &s2.ID)
	m1, m2 := f.msg(g1, time.Now().Add(-time.Hour)), f.msg(g2, time.Now().Add(-time.Hour))

	if code, _ := f.obligation(f.agent, g1, m1, &c2.ID); code != 422 {
		t.Fatalf("an occurrence of another conversation on the obligation: want 422, got %d", code)
	}
	code, o := f.obligation(f.agent, g1, m1, &c1.ID)
	if code != 201 {
		t.Fatalf("its own occurrence: %d %v", code, o)
	}
	// re-link by PATCH to the foreign one: refused, nothing changes; then by SQL (the database alone)
	id := o["id"].(string)
	if code, _ := f.do(f.agent, f.env.TenantA, g1, "PATCH", "/reply-obligations/"+id, map[string]any{"version": 1, "service_case_id": c2.ID}); code != 422 {
		t.Fatalf("PATCH to a foreign occurrence: want 422, got %d", code)
	}
	if n := f.count(`SELECT count(*) FROM group_reply_obligations WHERE id=$1 AND service_case_id=$2`, id, c1.ID); n != 1 {
		t.Fatal("the link moved")
	}
	err := f.try(f.agent, f.env.TenantA, func(ctx context.Context) error {
		_, e := platformdb.QuerierFromContext(ctx, nil).Exec(ctx, `UPDATE group_reply_obligations SET service_case_id=$2 WHERE id=$1`, id, c2.ID)
		return e
	})
	if err == nil {
		t.Fatal("the database accepted an occurrence of another conversation")
	}
	// topics: born in the conversation, or linked to it
	tOwn, tOther, tLinked := uuid.New(), uuid.New(), uuid.New()
	for _, tp := range []struct {
		id   uuid.UUID
		conv uuid.UUID
	}{{tOwn, g1}, {tOther, g2}, {tLinked, g2}} {
		f.exec(`INSERT INTO topic_threads(id,tenant_id,origin_conversation_id,title,source) VALUES($1,$2,$3,'tópico','manual')`, tp.id, f.env.TenantA, tp.conv)
	}
	f.exec(`INSERT INTO topic_conversation_links(tenant_id, topic_thread_id, conversation_id, relation) VALUES($1,$2,$3,'related')`, f.env.TenantA, tLinked, g1)
	version := 1
	for _, c := range []struct {
		topic uuid.UUID
		want  int
	}{{tOwn, 200}, {tOther, 422}, {tLinked, 200}} {
		code, _ := f.do(f.agent, f.env.TenantA, g1, "PATCH", "/reply-obligations/"+id, map[string]any{"version": version, "topic_thread_id": c.topic})
		if code != c.want {
			t.Fatalf("topic %s: want %d, got %d", c.topic, c.want, code)
		}
		if code == 200 {
			version++
		}
	}

	// as a subject of G1, the occurrence of G2 is not found, and a message of G2 is not evidence for G1's occurrence
	if code, _ := f.evidence(f.agent, g1, c2.ID, m1, "evidence"); code != 404 {
		t.Fatalf("G2's occurrence on G1's route: want 404, got %d", code)
	}
	if code, _ := f.evidence(f.agent, g1, c1.ID, m2, "evidence"); code != 422 {
		t.Fatalf("G2's message as evidence of G1's occurrence: want 422, got %d", code)
	}
	if n := f.count(`SELECT count(*) FROM service_case_message_links`); n != 0 {
		t.Fatalf("nothing may have been written: %d", n)
	}
}

func TestF5_EvidenceGuards(t *testing.T) {
	f := newF5(t)
	f.flags(f.env.TenantA, true, flagSubjects)
	conv := f.groupConversation(f.agent, nil)
	sess := f.mustOpen(f.agent, conv)
	cs := f.mustCase(f.admin, "demanda", &sess.ID)
	base := time.Now().Add(-2 * time.Hour)
	m1, m2 := f.msg(conv, base), f.msg(conv, base.Add(time.Minute))
	private, _ := f.conversation()
	foreign := f.msg(private, base)
	note := uuid.New()
	f.exec(`INSERT INTO messages(id,tenant_id,conversation_id,direction,body,status,private,sent_by_user_id,created_at,updated_at,provider_message_id)
	        VALUES($1,$2,$3,'outbound','nota interna','noted',true,$4,$5,$5,$6)`, note, f.env.TenantA, conv, f.agent, base, note.String())

	if code, b := f.evidence(f.agent, conv, cs.ID, foreign, "evidence"); code != 422 {
		t.Fatalf("a message of another conversation: want 422, got %d %s", code, b)
	}
	if code, b := f.evidence(f.agent, conv, cs.ID, note, "evidence"); code != 422 {
		t.Fatalf("a private note: want 422, got %d %s", code, b)
	}
	if code, b := f.evidence(f.agent, conv, cs.ID, uuid.New(), "evidence"); code != 422 {
		t.Fatalf("an unknown message: want 422, got %d %s", code, b)
	}
	if code, b := f.evidence(f.agent, conv, cs.ID, m1, "banana"); code != 422 && code != 400 {
		t.Fatalf("an unknown relation: want 4xx, got %d %s", code, b)
	}
	if code, b := f.do(f.agent, f.env.TenantA, conv, "POST", "/subjects/"+cs.ID.String()+"/evidence", `{"message_id":"`+m1.String()+`","tenant_id":"`+uuid.NewString()+`"}`); code != 400 {
		t.Fatalf("a smuggled tenant_id: want 400, got %d %s", code, b)
	}
	// the one origin
	if code, _ := f.evidence(f.agent, conv, cs.ID, m1, "origin"); code != 201 {
		t.Fatal("origin")
	}
	if code, _ := f.evidence(f.agent, conv, cs.ID, m2, "origin"); code != 409 {
		t.Fatalf("a second origin: want 409, got %d", code)
	}
	if code, _ := f.do(f.agent, f.env.TenantA, conv, "DELETE", "/subjects/"+cs.ID.String()+"/evidence/"+m1.String(), nil); code != 409 {
		t.Fatalf("removing the origin: want 409, got %d", code)
	}
	if code, _ := f.evidence(f.agent, conv, cs.ID, m2, "evidence"); code != 201 {
		t.Fatal("evidence")
	}
	if code, _ := f.do(f.agent, f.env.TenantA, conv, "DELETE", "/subjects/"+cs.ID.String()+"/evidence/"+m2.String(), nil); code != 204 {
		t.Fatalf("remove evidence: %d", code)
	}
	if code, _ := f.do(f.agent, f.env.TenantA, conv, "DELETE", "/subjects/"+cs.ID.String()+"/evidence/"+m2.String(), nil); code != 404 {
		t.Fatalf("remove again: want 404, got %d", code)
	}
	// a final occurrence is not edited
	res, err := f.setCaseStatus(f.admin, cs.ID, domain.CaseStatusInput{To: domain.CaseResolved, Resolution: "ok"}, f.getCase(cs.ID).Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.setCaseStatus(f.admin, cs.ID, domain.CaseStatusInput{To: domain.CaseClosed}, res.Version); err != nil {
		t.Fatal(err)
	}
	if code, _ := f.evidence(f.agent, conv, cs.ID, m2, "evidence"); code != 409 {
		t.Fatalf("evidence on a closed occurrence: want 409, got %d", code)
	}
	// not a group
	plain, _ := f.conversation()
	if code, _ := f.do(f.agent, f.env.TenantA, plain, "GET", "/subjects", nil); code != 409 {
		t.Fatalf("subjects of a private conversation: want 409, got %d", code)
	}
	// audit and counter: the person, ids only
	if n := f.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action IN ('group.case_evidence_added','group.case_evidence_removed') AND actor_id=$2 AND metadata ? 'message_id'`, f.env.TenantA, f.agent); n != 3 {
		t.Fatalf("audit rows for 2 adds and 1 remove: %d", n)
	}
	if grouptriageapplication.SubjectCommands("evidence_add") < 2 || grouptriageapplication.SubjectCommands("evidence_remove") < 1 {
		t.Fatal("the command counters did not move")
	}
}

// Both companies, a revoked member, a member without group.read or service.update, and the switch OFF: reads and writes.
func TestF5_IsolationPermissionsAndTheSwitch(t *testing.T) {
	f := newF5(t)
	conv := f.groupConversation(f.agent, nil)
	sess := f.mustOpen(f.agent, conv)
	cs := f.mustCase(f.admin, "demanda", &sess.ID)
	m := f.msg(conv, time.Now().Add(-time.Hour))
	other := f.msg(conv, time.Now().Add(-30*time.Minute))
	before := f.getCase(cs.ID)

	// switch OFF (the default): every route is 403, nothing is written, and the occurrence answers as before
	for _, r := range []struct{ method, path string }{{"GET", "/subjects"}, {"GET", "/subjects/" + cs.ID.String()}, {"GET", "/subjects/" + cs.ID.String() + "/evidence"},
		{"POST", "/subjects/" + cs.ID.String() + "/evidence"}, {"DELETE", "/subjects/" + cs.ID.String() + "/evidence/" + m.String()}, {"GET", "/messages/" + m.String() + "/subjects"}} {
		if code, _ := f.do(f.agent, f.env.TenantA, conv, r.method, r.path, map[string]any{"message_id": m}); code != 403 {
			t.Fatalf("%s %s with the switch OFF: want 403, got %d", r.method, r.path, code)
		}
	}
	if err := f.try(f.agent, f.env.TenantA, func(ctx context.Context) error { // not even the database writes without the switch
		_, e := platformdb.QuerierFromContext(ctx, nil).Exec(ctx, `INSERT INTO service_case_message_links(tenant_id,service_case_id,message_id) VALUES($1,$2,$3)`, f.env.TenantA, cs.ID, m)
		return e
	}); err == nil {
		t.Fatal("the database wrote evidence with the switch OFF")
	}
	cls := "informative"
	if _, err := f.patchCase(f.admin, cs.ID, domain.CasePatchInput{Classification: &cls}, before.Version); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("classification with the switch OFF: want ErrInvalid, got %v", err)
	}
	if _, err := f.setCaseStatus(f.admin, cs.ID, domain.CaseStatusInput{To: domain.CaseResolved, Resolution: "x", ResolveObligations: true}, before.Version); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("resolve_obligations with the switch OFF: want ErrInvalid, got %v", err)
	}
	if after := f.getCase(cs.ID); after.Version != before.Version || after.Classification != nil || after.Status != domain.CaseOpen {
		t.Fatalf("the refused commands changed the case: %+v", after)
	}
	// ... and the resolve WITHOUT the new option still works exactly as before
	if res, err := f.setCaseStatus(f.admin, cs.ID, domain.CaseStatusInput{To: domain.CaseResolved, Resolution: "ok"}, before.Version); err != nil || res.ObligationsResolved != 0 {
		t.Fatalf("plain resolve with the switch OFF: %+v %v", res, err)
	}
	cs2 := f.mustCase(f.admin, "outra", &sess.ID)

	f.flags(f.env.TenantA, true, flagSubjects)
	if code, b := f.evidence(f.agent, conv, cs2.ID, m, "evidence"); code != 201 {
		t.Fatalf("with the switch ON: %d %s", code, b)
	}

	// tenant B: the company's switch is its own. B's user on A's group, by A's path or B's, reads and writes nothing (403 as a non-member, 404 as a member of B)
	f.flags(f.env.TenantB, true, flagSubjects)
	for _, tenant := range []uuid.UUID{f.env.TenantA, f.env.TenantB} {
		for _, r := range []struct{ method, path string }{{"GET", "/subjects"}, {"GET", "/subjects/" + cs2.ID.String()}, {"GET", "/subjects/" + cs2.ID.String() + "/evidence"},
			{"POST", "/subjects/" + cs2.ID.String() + "/evidence"}, {"DELETE", "/subjects/" + cs2.ID.String() + "/evidence/" + m.String()}, {"GET", "/messages/" + m.String() + "/subjects"}} {
			code, body := f.do(f.env.UserB, tenant, conv, r.method, r.path, map[string]any{"message_id": other})
			if code != 403 && code != 404 {
				t.Fatalf("tenant B user on tenant %s: %s %s = %d %s", tenant, r.method, r.path, code, body)
			}
			if tenant == f.env.TenantB && code != 404 {
				t.Fatalf("a member of B on A's group through B's path: want 404, got %d", code)
			}
		}
	}
	if n := f.count(`SELECT count(*) FROM service_case_message_links WHERE message_id=$1`, other); n != 0 {
		t.Fatal("tenant B wrote evidence")
	}

	// a revoked membership, a member without group.read, a member without service.update
	revoked := f.systemAgent()
	f.exec(`UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, f.env.TenantA, revoked)
	if code, _ := f.do(revoked, f.env.TenantA, conv, "GET", "/subjects", nil); code != 403 && code != 404 {
		t.Fatalf("revoked read: %d", code)
	}
	if code, _ := f.evidence(revoked, conv, cs2.ID, other, "evidence"); code != 403 && code != 404 {
		t.Fatalf("revoked write: %d", code)
	}
	noGroups := f.noGroupsMember()
	if code, _ := f.do(noGroups, f.env.TenantA, conv, "GET", "/subjects", nil); code != 404 {
		t.Fatalf("no group.read, read: want 404, got %d", code)
	}
	if code, _ := f.evidence(noGroups, conv, cs2.ID, other, "evidence"); code != 404 {
		t.Fatalf("no group.read, write: want 404, got %d", code)
	}
	noUpdate := f.memberWith("service.read", "conversation.read", "group.read")
	if code, _ := f.do(noUpdate, f.env.TenantA, conv, "GET", "/subjects", nil); code != 200 {
		t.Fatalf("service.read + group.read can read: %d", code)
	}
	if code, _ := f.evidence(noUpdate, conv, cs2.ID, other, "evidence"); code != 403 {
		t.Fatalf("no service.update: want 403, got %d", code)
	}
	if code, _ := f.do(noUpdate, f.env.TenantA, conv, "DELETE", "/subjects/"+cs2.ID.String()+"/evidence/"+m.String(), nil); code != 403 {
		t.Fatalf("no service.update, remove: want 403, got %d", code)
	}
	if n := f.count(`SELECT count(*) FROM service_case_message_links WHERE service_case_id=$1`, cs2.ID); n != 1 {
		t.Fatalf("only the legitimate link stands: %d", n)
	}
}

// The SLA of a demand: from the ORIGIN message, on the calendar of the demand's queue, with the clock under control; no policy, no SLA.
func TestF5_DemandSLACountsFromTheOriginOnTheQueueCalendar(t *testing.T) {
	f := newF5(t)
	f.flags(f.env.TenantA, true, flagSubjects)
	conv := f.groupConversation(f.agent, nil)
	sess := f.mustOpen(f.agent, conv)
	qMain, qFast := f.queue("Suporte"), f.queue("Plantão")
	f.exec(`UPDATE conversations SET queue_id=$2 WHERE id=$1`, conv, qMain)
	f.businessCalendar(qMain)

	friday := time.Date(2026, 12, 25, 17, 0, 0, 0, time.UTC)   // Friday 17:00, one business hour left
	saturday := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC) // out of hours
	mkCase := func(title string, origin *time.Time) *domain.Case {
		cs := f.mustCase(f.admin, title, &sess.ID)
		if origin != nil {
			if code, b := f.evidence(f.agent, conv, cs.ID, f.msg(conv, *origin), "origin"); code != 201 {
				t.Fatalf("origin of %s: %d %s", title, code, b)
			}
		}
		return cs
	}
	onFriday, afterHours := mkCase("sexta 17h", &friday), mkCase("sábado 10h", &saturday)
	noOrigin := mkCase("sem mensagem de origem", nil)
	view := func() map[string]f5Subject { return f.subjects(f.agent, f.env.TenantA, conv, "?status=all") }

	// no policy at all: no SLA, never an invented one
	for id, s := range view() {
		if s.SLA.State != "none" || s.SLA.Reason != "no_policy" || s.SLA.Due != nil {
			t.Fatalf("%s without a policy: %+v", id, s.SLA)
		}
	}

	// the company's target: 4 business hours (risk at 80%); business counting uses the queue's calendar
	f.policy("tenant", nil, 4*3600, "business")
	f.clock = friday.Add(30 * time.Minute) // Friday 17:30
	v := view()
	fri := v[onFriday.ID.String()].SLA
	// 1h on Friday + 3h on Monday = Monday 12:00; risk (3.2h) = Monday 11:12
	if fri.State != "ok" || fri.Source != "message" || !parse(t, fri.Origin).Equal(friday) || !parse(t, fri.Due).Equal(time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)) ||
		!parse(t, fri.Risk).Equal(time.Date(2026, 12, 28, 11, 12, 0, 0, time.UTC)) {
		t.Fatalf("Friday 17:00 origin: %+v", fri)
	}
	// out of hours: the clock starts Monday 09:00 -> due 13:00 (NOT Saturday 14:00)
	if sat := v[afterHours.ID.String()].SLA; !parse(t, sat.Due).Equal(time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)) || sat.State != "ok" {
		t.Fatalf("Saturday origin: %+v", sat)
	}
	// the demand without an origin message counts from its opening
	opened := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	f.noTriggers(`UPDATE service_cases SET opened_at=$2 WHERE id=$1`, noOrigin.ID, opened)
	if no := view()[noOrigin.ID.String()].SLA; no.Source != "opened_at" || !parse(t, no.Due).Equal(time.Date(2026, 12, 21, 13, 0, 0, 0, time.UTC)) {
		t.Fatalf("no origin message: %+v", no)
	}
	// the clock moves: risk, then breach (strictly after the due instant)
	for _, step := range []struct {
		at   time.Time
		want string
	}{{time.Date(2026, 12, 28, 11, 11, 0, 0, time.UTC), "ok"}, {time.Date(2026, 12, 28, 11, 12, 0, 0, time.UTC), "at_risk"},
		{time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC), "at_risk"}, {time.Date(2026, 12, 28, 12, 1, 0, 0, time.UTC), "breached"}} {
		f.clock = step.at
		if got := view()[onFriday.ID.String()].SLA.State; got != step.want {
			t.Fatalf("at %s: want %s, got %s", step.at, step.want, got)
		}
	}
	// the Saturday demand was still in time while Friday's was not
	f.clock = time.Date(2026, 12, 28, 12, 30, 0, 0, time.UTC)
	if got := view()[afterHours.ID.String()].SLA.State; got != "at_risk" {
		t.Fatalf("Saturday demand at Monday 12:30 (due 13:00, risk 12:12): %s", got)
	}
	// a resolved demand is judged by WHEN it was resolved, not by the clock
	res, err := f.setCaseStatus(f.admin, onFriday.ID, domain.CaseStatusInput{To: domain.CaseResolved, Resolution: "feito"}, f.getCase(onFriday.ID).Version)
	if err != nil {
		t.Fatal(err)
	}
	f.noTriggers(`UPDATE service_cases SET resolved_at=$2 WHERE id=$1`, res.ID, time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC))
	if got := view()[onFriday.ID.String()].SLA.State; got != "ok" {
		t.Fatalf("resolved in time: %s", got)
	}
	f.noTriggers(`UPDATE service_cases SET resolved_at=$2 WHERE id=$1`, res.ID, time.Date(2026, 12, 29, 10, 0, 0, 0, time.UTC))
	if got := view()[onFriday.ID.String()].SLA.State; got != "breached" {
		t.Fatalf("resolved late: %s", got)
	}

	// the most specific policy wins (queue over tenant) and wall counting needs no calendar: the demand assigned to the "Plantão" queue has 2h wall
	f.policy("queue", &qFast, 2*3600, "wall")
	fast := mkCase("plantão", &saturday)
	if _, err := f.assignCase(f.admin, fast.ID, &qFast, nil, fast.Version); err != nil {
		t.Fatal(err)
	}
	f.clock = saturday.Add(100 * time.Minute) // 11:40: 2h wall = 12:00, risk at 80% = 11:36
	if s := view()[fast.ID.String()].SLA; s.State != "at_risk" || !parse(t, s.Due).Equal(saturday.Add(2*time.Hour)) || !parse(t, s.Risk).Equal(saturday.Add(96*time.Minute)) {
		t.Fatalf("queue policy over the tenant's: %+v", s)
	}
	// a cancelled demand has no target
	canc := mkCase("cancelada", &saturday)
	if _, err := f.setCaseStatus(f.admin, canc.ID, domain.CaseStatusInput{To: domain.CaseCancelled, Reason: "engano"}, canc.Version); err != nil {
		t.Fatal(err)
	}
	if s := view()[canc.ID.String()].SLA; s.State != "none" || s.Reason != "cancelled" {
		t.Fatalf("cancelled: %+v", s)
	}
	// the SLA of a company that switched the feature off is not computed (the route refuses)
	f.flags(f.env.TenantA, false, flagSubjects)
	if code, _ := f.do(f.agent, f.env.TenantA, conv, "GET", "/subjects", nil); code != 403 {
		t.Fatalf("OFF: %d", code)
	}
	// no worker was created for this phase: the data and the calculation only
	if n := f.count(`SELECT count(*) FROM conversation_sla`); n != 0 {
		t.Fatalf("the conversation SLA clocks are not touched by the demand SLA: %d", n)
	}
}

// Concurrent edits of the same occurrence never lose one: the second writer holding the stale version is told (409), and what stands is the first writer's edit.
func TestF5_ConcurrentEditsOfASubjectDoNotLoseAnUpdate(t *testing.T) {
	f := newF5(t)
	f.flags(f.env.TenantA, true, flagSubjects)
	conv := f.groupConversation(f.agent, nil)
	sess := f.mustOpen(f.agent, conv)
	cs := f.mustCase(f.admin, "demanda", &sess.ID)
	for round := 0; round < 3; round++ {
		cur := f.getCase(cs.ID)
		var wg sync.WaitGroup
		errs := make([]error, 2)
		for i, cl := range []string{"informative", "duplicate"} {
			wg.Add(1)
			go func(i int, cl string) {
				defer wg.Done()
				errs[i] = f.try(f.admin, f.env.TenantA, func(ctx context.Context) error {
					_, e := f.svc.PatchCase(ctx, cs.ID, domain.CasePatchInput{Classification: &cl}, cur.Version)
					return e
				})
			}(i, cl)
		}
		wg.Wait()
		wins, conflicts := 0, 0
		for _, e := range errs {
			switch {
			case e == nil:
				wins++
			case errors.Is(e, domain.ErrConflict):
				conflicts++
			default:
				t.Fatalf("round %d: unexpected %v", round, e)
			}
		}
		if wins != 1 || conflicts != 1 {
			t.Fatalf("round %d: one winner and one conflict, got %v", round, errs)
		}
		after := f.getCase(cs.ID)
		if after.Version != cur.Version+1 || after.Classification == nil {
			t.Fatalf("round %d: exactly one edit stands: %+v", round, after)
		}
		winner := "informative"
		if errs[1] == nil {
			winner = "duplicate"
		}
		if *after.Classification != winner {
			t.Fatalf("round %d: the winner's edit is what stands (%s vs %s)", round, *after.Classification, winner)
		}
		// the loser reads again and retries on the new version
		cl := "no_action"
		if _, err := f.patchCase(f.admin, cs.ID, domain.CasePatchInput{Classification: &cl}, after.Version); err != nil {
			t.Fatalf("round %d: retry: %v", round, err)
		}
	}
	// a stale If-Match on every other edit of the occurrence, resolve included
	stale := f.getCase(cs.ID).Version - 1
	if _, err := f.setCaseStatus(f.admin, cs.ID, domain.CaseStatusInput{To: domain.CaseResolved, Resolution: "x", ResolveObligations: true}, stale); !errors.Is(err, domain.ErrConflict) {
		t.Fatalf("stale resolve: want ErrConflict, got %v", err)
	}
	if _, err := f.setCaseStatus(f.admin, cs.ID, domain.CaseStatusInput{To: domain.CaseResolved, Resolution: "x"}, 0); !errors.Is(err, domain.ErrPreconditionNeeded) {
		t.Fatalf("no version: want ErrPreconditionNeeded, got %v", err)
	}
}
