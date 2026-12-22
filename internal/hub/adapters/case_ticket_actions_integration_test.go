package adapters_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
)

// caseTicketAPI adds the routes that write on an existing ticket (status, note, follow-up), wired as apps/api does, to those of crmAPI.
func (w *world) caseTicketAPI(t *testing.T) *crmAPI {
	t.Helper()
	base, resolver := w.crmAPI(t)
	perms := channeladapters.NewPostgresPermissionChecker(w.app)
	authorizer := ticketsadapters.NewConversationAuthorizer(w.app)
	local := ticketsadapters.NewLocalTicketStore(w.app)
	audit := auditadapters.NewPostgresAuditEventRepository(w.app)
	crm := inboxadapters.NewCRMHandlers(w.app)
	crm.SetUpdateExternalTicketStatusService(ticketsapplication.NewUpdateExternalTicketStatusService(perms, authorizer, ticketsadapters.NewStatusMutationAttemptStore(w.app), local, resolver))
	crm.SetAddTicketNoteService(ticketsapplication.NewAddExternalTicketNoteService(perms, authorizer, ticketsadapters.NewNoteAttemptStore(w.app), local, resolver, audit))
	crm.SetAddTicketFollowupService(ticketsapplication.NewAddExternalTicketFollowupService(perms, authorizer, ticketsadapters.NewNoteAttemptStore(w.app),
		ticketsadapters.NewFollowupFileStore(w.app), ticketsadapters.NewFollowupMedia(w.app, nil), local, resolver, audit)) // text only: no file is read here

	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
	session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
	const conv = "POST /api/v1/tenants/{tenant_id}/conversations/{conversation_id}"
	mux := http.NewServeMux()
	for path, handler := range map[string]http.HandlerFunc{"/ticket/status": crm.UpdateTicketStatus, "/ticket/note": crm.AddTicketNote, "/ticket/followup": crm.AddTicketFollowup} {
		inner := session(handler)
		mux.Handle(conv+path, tenancyadapters.Delegable("ticket.update", http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
				r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
			}
			inner.ServeHTTP(rw, r)
		})))
	}
	mux.Handle("/", base.h)
	return &crmAPI{w: w, h: mux}
}

// A conversation with several demands has one CRM ticket per demand (a group never has another kind). A status, a note or a follow-up names the demand and
// reaches ITS ticket only; a demand of another conversation or another tenant, and a revoked membership, reach nothing.
func TestWritesOnTheTicketOfADemand(t *testing.T) {
	w := newWorld(t)
	w.connect("A")
	w.connect("B")
	crm := newFakeK3G(t)
	api := w.caseTicketAPI(t)
	w.k3gFor(t, "A", crm)
	w.k3gFor(t, "B", crm)
	member, memberB := w.tenantMember("A", "tenant_agent", "active"), w.tenantMember("B", "tenant_agent", "active")
	convA, convA2, convB := w.conv["A"], w.conv["A2"], w.conv["B"]
	for conv, user := range map[uuid.UUID]uuid.UUID{convA: member, convA2: member, convB: memberB} {
		w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, conv, user)
	}
	url := func(tenantKey string, conv uuid.UUID) string {
		return "/api/v1/tenants/" + w.tenant[tenantKey].String() + "/conversations/" + conv.String() + "/ticket"
	}
	open := func(tenantKey string, conv, user uuid.UUID, title string) (kase uuid.UUID, external string) {
		t.Helper()
		kase = w.demand(tenantKey, conv, title)
		if code, _, b := api.do("POST", url(tenantKey, conv), caseBody("co-1", title, kase), user, "", "Idempotency-Key", "open-"+kase.String()); code != 201 {
			t.Fatalf("open %s: %d %s", title, code, b)
		}
		return kase, w.ownerOne(`SELECT external_ticket_id FROM tickets WHERE tenant_id = $1 AND service_case_id = $2`, w.tenant[tenantKey], kase)
	}
	case1, ext1 := open("A", convA, member, "Link caiu")
	case2, ext2 := open("A", convA, member, "Boleto")
	caseElse, _ := open("A", convA2, member, "Outra conversa")
	caseB, _ := open("B", convB, memberB, "Do tenant B")
	bare := w.demand("A", convA, "Sem chamado")

	// what the CRM holds: the status of every ticket and how many notes each got
	seen := func() (status map[string]int, notes map[string]int) {
		status, notes = map[string]int{}, map[string]int{}
		crm.set(func(f *fakeK3G) {
			for id, s := range f.status {
				status[id] = s
			}
			for _, n := range f.notes {
				notes[n["ticket"].(string)]++
			}
		})
		return status, notes
	}
	writes := []struct{ name, path, body string }{
		{"status", "/status", `{"target_status":"6"`},
		{"note", "/note", `{"content":"cliente ligou","private":true`},
		{"follow-up", "/followup", `{"content":"resumo da conversa","private":false`},
	}
	named := func(body string, kase uuid.UUID) string { return body + `,"service_case_id":"` + kase.String() + `"}` }

	t.Run("each write reaches the named demand's ticket and no other", func(t *testing.T) {
		for _, wr := range writes {
			code, m, b := api.do("POST", url("A", convA)+wr.path, named(wr.body, case2), member, "", "Idempotency-Key", "second-"+wr.name+"-01")
			if code != 200 {
				t.Fatalf("%s: %d %s", wr.name, code, b)
			}
			if wr.name != "follow-up" && m["external_ticket_id"] != ext2 {
				t.Errorf("%s answered for ticket %v, want %s", wr.name, m["external_ticket_id"], ext2)
			}
		}
		status, notes := seen()
		if status[ext2] != 6 || status[ext1] != 1 {
			t.Errorf("CRM statuses: named %d (want 6), other %d (want 1)", status[ext2], status[ext1])
		}
		if notes[ext2] != 2 || len(notes) != 1 {
			t.Errorf("CRM notes: %v, want 2 on %s only", notes, ext2)
		}
		if got := w.ownerOne(`SELECT string_agg(COALESCE(external_status,''), ',' ORDER BY external_ticket_id) FROM tickets WHERE tenant_id = $1 AND service_case_id IN ($2,$3)`, w.tenant["A"], case1, case2); got != "1,6" {
			t.Errorf("projections = %q, want 1,6", got)
		}
	})

	t.Run("the same key for the other demand is refused, not replayed", func(t *testing.T) {
		for _, wr := range writes {
			if code, _, b := api.do("POST", url("A", convA)+wr.path, named(wr.body, case1), member, "", "Idempotency-Key", "second-"+wr.name+"-01"); code != 422 && code != 409 {
				t.Errorf("%s: %d %s", wr.name, code, b)
			}
		}
	})

	statusBefore, notesBefore := seen()
	refused := func(t *testing.T, tenantKey string, conv, user, kase uuid.UUID, codes ...int) {
		t.Helper()
		for _, wr := range writes {
			code, _, b := api.do("POST", url(tenantKey, conv)+wr.path, named(wr.body, kase), user, "", "Idempotency-Key", "refused-"+uuid.NewString())
			ok := false
			for _, c := range codes {
				ok = ok || c == code
			}
			if !ok {
				t.Errorf("%s: %d %s, want %v", wr.name, code, b, codes)
			}
		}
	}
	t.Run("a demand of another conversation of the same tenant", func(t *testing.T) { refused(t, "A", convA, member, caseElse, 404) })
	t.Run("a demand without a ticket", func(t *testing.T) { refused(t, "A", convA, member, bare, 404) })
	t.Run("a demand of another tenant", func(t *testing.T) {
		refused(t, "A", convA, member, caseB, 404)
		refused(t, "B", convB, memberB, case1, 404)
	})
	t.Run("a member of A on B's path", func(t *testing.T) { refused(t, "B", convB, member, caseB, 403, 404) })
	t.Run("someone who does not hold the conversation", func(t *testing.T) {
		refused(t, "A", convA, w.tenantMember("A", "tenant_agent", "active"), case1, 403)
	})
	t.Run("a revoked membership", func(t *testing.T) {
		w.exec(`UPDATE memberships SET status = 'revoked' WHERE tenant_id = $1 AND user_id = $2`, w.tenant["A"], member)
		refused(t, "A", convA, member, case1, 403, 404)
	})
	status, notes := seen()
	for id, s := range statusBefore {
		if status[id] != s {
			t.Errorf("a refused write changed ticket %s: %d -> %d", id, s, status[id])
		}
	}
	for _, id := range []string{ext1, ext2} {
		if notes[id] != notesBefore[id] {
			t.Errorf("a refused write added a note to %s", id)
		}
	}
	if n := strings.Count(w.ownerOne(`SELECT COALESCE(string_agg(external_ticket_id, ','), '') FROM ticket_external_note_attempts WHERE tenant_id = $1`, w.tenant["A"]), ext1); n != 0 {
		t.Errorf("%d note attempts recorded for a ticket nobody was allowed to write on", n)
	}
}
