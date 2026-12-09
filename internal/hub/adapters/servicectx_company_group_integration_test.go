package adapters_test

// "Empresa do atendimento" for a Hub agent in a WhatsApp GROUP attendance (owner decision 2026-12, security fix): changing the company of a group's
// session needs the effective authority over the group itself (group.read in the grant AND the contract's ceiling, inside the contract's queues) AND a
// company the agent can see inside the instance it serves. Without the group the change is refused (the attendance is not even there), never read as
// "no restriction". A group with a company keeps it on the session; a DEMAND (case) of the group may carry another authorized company, audited, and
// wa_groups.account_id and the session never move.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	servicectxadapters "github.com/omnira/omnira/internal/servicectx/adapters"
	servicectxdomain "github.com/omnira/omnira/internal/servicectx/domain"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

var errNoDelegatedContext = errors.New("the delegated context was refused")

func TestAHubAgentChangesTheCompanyOfAGroupAttendanceOnlyWithTheGroupAuthority(t *testing.T) {
	g := newGroupConvWorld(t)
	g.queueScope("A", g.queue1["A"])
	keys := append(append([]string{}, groupKeys...), "contact.read")
	g.ceiling("A", keys...)
	person := g.hubAgent("g-company")
	grant := g.grant(person, "A")
	g.grantKeys(grant, keys...)
	accA, accA2, accB := g.account("A", "Empresa do grupo"), g.account("A", "Outra empresa de A"), g.account("B", "Empresa de B")
	svc, _, _ := servicectxadapters.Build(g.app, servicectxadapters.Options{})
	a := g.tenant["A"]
	delegated := func(fn func(ctx context.Context) error) error {
		var out error
		g.inSession(person, func(ctx context.Context, q platformdb.Querier) {
			if !g.enter(ctx, q, person, "A") {
				out = errNoDelegatedContext // a revoked grant or a ceiling that no longer serves the instance never gets in
				return
			}
			tc := &tenancydomain.TenantContext{TenantID: a, ActorID: person, Source: tenancydomain.AccessSourceHubServe, HubID: &g.hub}
			out = fn(tenancydomain.WithTenantContext(ctx, tc))
		})
		return out
	}
	version := func() int {
		var v int
		if err := g.owner.QueryRow(g.ctx, `SELECT version FROM service_sessions WHERE id = $1`, g.session).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	patch := func(in servicectxdomain.PatchInput) error {
		v := version()
		return delegated(func(ctx context.Context) error {
			_, err := svc.Patch(ctx, g.session, in, v)
			return err
		})
	}
	openCase := func(title string, customer uuid.UUID) error {
		return delegated(func(ctx context.Context) error {
			_, err := svc.OpenCase(ctx, servicectxdomain.CaseOpenInput{Title: title, SessionID: &g.session, CustomerID: &customer})
			return err
		})
	}
	sessionCompany := func() string {
		return g.ownerOne(`SELECT coalesce(customer_id::text,'') FROM service_sessions WHERE id = $1`, g.session)
	}
	groupCompany := func() string {
		return g.ownerOne(`SELECT coalesce(account_id::text,'') FROM wa_groups WHERE id = $1`, g.group)
	}

	// a group with no company: any company of THIS instance, for the session only; never another instance's
	if err := patch(servicectxdomain.PatchInput{CustomerID: &accB}); !errors.Is(err, servicectxdomain.ErrInvalid) {
		t.Fatalf("a company of another instance: want ErrInvalid, got %v", err)
	}
	if err := patch(servicectxdomain.PatchInput{CustomerID: &accA}); err != nil || sessionCompany() != accA.String() {
		t.Fatalf("a company of its own instance on an unlinked group: %v (session %q)", err, sessionCompany())
	}
	if groupCompany() != "" {
		t.Fatalf("the group's own link moved: %q", groupCompany())
	}

	// the group has a company: the session keeps it; a demand may carry another authorized one; the group row never moves
	g.exec(`UPDATE wa_groups SET account_id = $2 WHERE id = $1`, g.group, accA)
	if err := patch(servicectxdomain.PatchInput{CustomerID: &accA2}); !errors.Is(err, servicectxdomain.ErrInvalid) {
		t.Fatalf("another company on a linked group's session: want ErrInvalid, got %v", err)
	}
	if err := patch(servicectxdomain.PatchInput{ClearCustomer: true}); !errors.Is(err, servicectxdomain.ErrInvalid) {
		t.Fatalf("clearing a linked group's company: want ErrInvalid, got %v", err)
	}
	if err := openCase("Demanda de outra empresa", accB); !errors.Is(err, servicectxdomain.ErrInvalid) {
		t.Fatalf("a demand with a company of another instance: want ErrInvalid, got %v", err)
	}
	if err := openCase("Demanda de outra empresa", accA2); err != nil {
		t.Fatalf("a demand with another company of the instance: %v", err)
	}
	if n := g.count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND actor_id = $2 AND action = 'service_case.opened'
		AND metadata->>'outside_group_company' = 'true' AND metadata->>'customer_id_from' = $3 AND metadata->>'customer_id_to' = $4`, a, person, accA.String(), accA2.String()); n != 1 {
		t.Fatalf("the demand is audited with from/to and the flag: %d", n)
	}
	if sessionCompany() != accA.String() || groupCompany() != accA.String() {
		t.Fatalf("session %q group %q: the group's company moved", sessionCompany(), groupCompany())
	}

	// without the key that reads companies the agent cannot name one
	g.grantKeys(grant, groupKeys...)
	if err := openCase("Sem contact.read", accA2); !errors.Is(err, servicectxdomain.ErrInvalid) {
		t.Fatalf("without contact.read: want ErrInvalid, got %v", err)
	}

	// without group.read the attendance is not there: nothing is decided for the delegate, nothing changes
	g.grantKeys(grant, "conversation.read", "service.read", "service.create", "service.update", "contact.read")
	before := g.count(`SELECT count(*) FROM service_cases WHERE origin_session_id = $1`, g.session)
	v := version()
	for name, in := range map[string]servicectxdomain.PatchInput{"another company": {CustomerID: &accA2}, "the group's company": {CustomerID: &accA}, "clear": {ClearCustomer: true}} {
		if err := patch(in); !errors.Is(err, servicectxdomain.ErrNotFound) && !errors.Is(err, servicectxdomain.ErrForbidden) {
			t.Errorf("without group.read, %s: want ErrNotFound/ErrForbidden, got %v", name, err)
		}
	}
	if err := openCase("Sem group.read", accA2); !errors.Is(err, servicectxdomain.ErrNotFound) && !errors.Is(err, servicectxdomain.ErrForbidden) {
		t.Errorf("without group.read, a demand: want ErrNotFound/ErrForbidden, got %v", err)
	}
	if version() != v || sessionCompany() != accA.String() || g.count(`SELECT count(*) FROM service_cases WHERE origin_session_id = $1`, g.session) != before {
		t.Fatal("something changed without group.read")
	}

	// a ceiling that no longer delegates group.read: the grant claiming it changes nothing
	g.grantKeys(grant, keys...)
	g.ceiling("A", "conversation.read", "service.read", "service.create", "service.update", "contact.read")
	if err := patch(servicectxdomain.PatchInput{CustomerID: &accA}); err == nil {
		t.Fatal("a ceiling without group.read still let the agent decide the company")
	}

	// a revoked grant: refused, and the session keeps the last company
	g.ceiling("A", keys...)
	g.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, grant)
	if err := patch(servicectxdomain.PatchInput{CustomerID: &accA}); err == nil {
		t.Fatal("a revoked grant changed the company")
	}
	if err := openCase("Revogada", accA2); err == nil {
		t.Fatal("a revoked grant opened a demand")
	}
	if sessionCompany() != accA.String() || version() != v {
		t.Fatal("the session changed after revocation")
	}
}

// A Hub agent may also pick a company outside the contact's permanent links, but only one of the instance it serves, explicitly and audited with
// outside_contact_links; the contact's links stay identical.
func TestAHubAgentMayPickACompanyOutsideTheContactsLinksInsideItsInstance(t *testing.T) {
	s := newSvcWorld(t)
	accA, accA2, accB := s.account("A", "Empresa A"), s.account("A", "Empresa A2"), s.account("B", "Empresa B")
	reader := s.agentWith(append([]string{"contact.read"}, serviceKeys...)...)
	contact := s.ownerOne(`SELECT contact_id::text FROM conversations WHERE id = $1`, s.conv["A"])
	s.exec(`INSERT INTO contact_account_links (tenant_id, contact_id, account_id, relationship_type, source, is_primary) VALUES ($1,$2,$3,'other','manual',true)`, s.tenant["A"], contact, accA)
	linksBefore := s.ownerOne(`SELECT coalesce(json_agg(l)::text,'') FROM contact_account_links l`)

	r := s.call(reader, "A", true, "POST", "/service-sessions", fmt.Sprintf(`{"conversation_id":"%s"}`, s.conv["A"]))
	if r.code != http.StatusCreated || r.body["customer_id"] != accA.String() {
		t.Fatalf("open: %d %v", r.code, r.body)
	}
	id := r.body["id"].(string)
	p := s.call(reader, "A", true, "PATCH", "/service-sessions/"+id, fmt.Sprintf(`{"customer_id":"%s"}`, accA2), "If-Match", `"1"`)
	if p.code != http.StatusOK || p.body["customer_id"] != accA2.String() {
		t.Fatalf("a company of the instance outside the contact's links: %d %v", p.code, p.body)
	}
	if n := s.count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND actor_id = $2 AND resource_id = $3 AND action = 'service_session.classified'
		AND metadata->>'outside_contact_links' = 'true' AND metadata->>'customer_id_from' = $4 AND metadata->>'customer_id_to' = $5`, s.tenant["A"], reader, id, accA.String(), accA2.String()); n != 1 {
		t.Fatalf("the audit row with from/to and the flag: %d", n)
	}
	if p := s.call(reader, "A", true, "PATCH", "/service-sessions/"+id, fmt.Sprintf(`{"customer_id":"%s"}`, accB), "If-Match", `"2"`); p.code != http.StatusBadRequest {
		t.Fatalf("a company of another instance: %d %v", p.code, p.body)
	}
	if after := s.ownerOne(`SELECT coalesce(json_agg(l)::text,'') FROM contact_account_links l`); after != linksBefore {
		t.Fatal("the contact's links changed")
	}
}
