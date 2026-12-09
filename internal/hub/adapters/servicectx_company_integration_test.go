package adapters_test

// "Empresa do atendimento" for a Hub agent (P0): the agent chooses the company of an attendance only among the companies of the instance it holds a live
// grant for, with the key that lets it read companies (contact.read); a company of another instance is simply not there, a revoked grant changes nothing,
// and choosing a company touches the session only (the contact's links and the cases already opened keep their own company).

import (
	"fmt"
	"net/http"
	"testing"
)

func TestAHubAgentChoosesTheCompanyOnlyInsideItsInstance(t *testing.T) {
	s := newSvcWorld(t)
	accA, accA2, accB := s.account("A", "Empresa A"), s.account("A", "Empresa A2"), s.account("B", "Empresa B")
	reader := s.agentWith(append([]string{"contact.read"}, serviceKeys...)...)
	blind := s.agentWith(serviceKeys...) // may edit the attendance but holds no key to read companies

	r := s.call(reader, "A", true, "POST", "/service-sessions", fmt.Sprintf(`{"conversation_id":"%s"}`, s.conv["A"]))
	if r.code != http.StatusCreated {
		t.Fatalf("open: %d %v", r.code, r.body)
	}
	id := r.body["id"].(string)
	linksBefore := s.ownerOne(`SELECT coalesce(json_agg(l)::text,'') FROM contact_account_links l`)

	// a company of ANOTHER instance does not exist for this delegate
	if p := s.call(reader, "A", true, "PATCH", "/service-sessions/"+id, fmt.Sprintf(`{"customer_id":"%s"}`, accB), "If-Match", `"1"`); p.code != http.StatusBadRequest {
		t.Fatalf("a company of another instance: %d %v", p.code, p.body)
	}
	// without the key that reads companies the delegate cannot even name one
	if p := s.call(blind, "A", true, "PATCH", "/service-sessions/"+id, fmt.Sprintf(`{"customer_id":"%s"}`, accA), "If-Match", `"1"`); p.code != http.StatusBadRequest {
		t.Fatalf("a delegate that cannot read companies: %d %v", p.code, p.body)
	}
	if n := s.count(`SELECT count(*) FROM service_sessions WHERE id = $1 AND customer_id IS NOT NULL`, id); n != 0 {
		t.Fatal("a refused choice changed the session")
	}

	// a company of its own instance is accepted; the change is signed by the agent with before and after
	p := s.call(reader, "A", true, "PATCH", "/service-sessions/"+id, fmt.Sprintf(`{"customer_id":"%s"}`, accA), "If-Match", `"1"`)
	if p.code != http.StatusOK || p.body["customer_id"] != accA.String() {
		t.Fatalf("own instance: %d %v", p.code, p.body)
	}
	p = s.call(reader, "A", true, "PATCH", "/service-sessions/"+id, fmt.Sprintf(`{"customer_id":"%s"}`, accA2), "If-Match", `"2"`)
	if p.code != http.StatusOK || p.body["customer_id"] != accA2.String() {
		t.Fatalf("correction: %d %v", p.code, p.body)
	}
	var from, to, actor string
	if err := s.owner.QueryRow(s.ctx, `SELECT payload->>'customer_id_from', payload->>'customer_id', actor_id::text FROM context_events
		WHERE tenant_id=$1 AND session_id=$2 AND event_type='service_session.classified' ORDER BY occurred_at DESC, id DESC LIMIT 1`, s.tenant["A"], id).Scan(&from, &to, &actor); err != nil {
		t.Fatal(err)
	}
	if from != accA.String() || to != accA2.String() || actor != reader.String() {
		t.Fatalf("event: %s -> %s by %s", from, to, actor)
	}
	if after := s.ownerOne(`SELECT coalesce(json_agg(l)::text,'') FROM contact_account_links l`); after != linksBefore {
		t.Fatal("choosing a company changed the contact's links")
	}

	// the grant is revoked: the very next choice is refused and the session keeps the last company
	s.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE user_id = $1`, reader)
	if p := s.call(reader, "A", true, "PATCH", "/service-sessions/"+id, fmt.Sprintf(`{"customer_id":"%s"}`, accA), "If-Match", `"3"`); p.code == http.StatusOK {
		t.Fatalf("a revoked grant changed the company: %d", p.code)
	}
	if got := s.ownerOne(`SELECT customer_id::text FROM service_sessions WHERE id = $1`, id); got != accA2.String() {
		t.Fatalf("after revocation the session company is %s, want %s", got, accA2)
	}
}
