//go:build integration

package adapters_test

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

// The Copilot "Chamados" tab (docs/product/COPILOT-WORKSPACE-API-CONTRACT.md §1) against real Postgres and a FIXTURE CRM: the company comes from the
// conversation, never from the request; tickets of another company are not found; a CRM that is down degrades to a state, never an error.
func TestCopilotTicketBrowserListsAndReadsOnlyTheConversationsCompany(t *testing.T) {
	w := newWorld(t)
	crm := newFakeK3G(t)
	api, _ := w.crmAPI(t)
	connERP := w.k3gFor(t, "A", crm)
	wa := w.channelConnection("A")
	group := w.waGroup("A", wa, "120363000000000077@g.us", "Acme - suporte", true)
	acme := w.account("A", "Acme Telecom")
	w.exec(`INSERT INTO account_external_links (tenant_id, account_id, provider, connection_id, external_company_id, source) VALUES ($1,$2,'k3g',$3,'co-1','directory_selection')`, w.tenant["A"], acme, connERP)
	w.exec(`UPDATE wa_groups SET account_id = $2 WHERE id = $1`, group, acme)
	conv := uuid.New()
	w.exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id) VALUES ($1,$2,$3,$4,'group','Acme - suporte',$5)`,
		conv, w.tenant["A"], group, wa, w.queue1["A"])
	member := w.tenantMember("A", "tenant_agent", "active")
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, conv, member)
	base := "/api/v1/tenants/" + w.tenant["A"].String() + "/conversations/" + conv.String() + "/crm/tickets"
	crm.set(func(f *fakeK3G) {
		f.status["29001"], f.company["29001"] = 2, "co-1"
		f.status["29002"], f.company["29002"] = 5, "co-1"
		f.status["29003"], f.company["29003"] = 4, "co-2" // another company's ticket
	})

	t.Run("active lists the open tickets of the conversation's company only", func(t *testing.T) {
		code, m, b := api.do("GET", base+"?scope=active", "", member, "")
		if code != 200 || m["state"] != "ok" || !strings.Contains(b, "29001") || strings.Contains(b, "29002") || strings.Contains(b, "29003") {
			t.Fatalf("active: %d %s", code, b)
		}
		if !strings.Contains(b, `"active":true`) || !strings.Contains(b, "Técnico Teste") {
			t.Fatalf("row fields: %s", b)
		}
	})
	t.Run("history lists the closed ones and marks them inactive", func(t *testing.T) {
		code, _, b := api.do("GET", base+"?scope=history", "", member, "")
		if code != 200 || !strings.Contains(b, "29002") || strings.Contains(b, "29001") || !strings.Contains(b, `"active":false`) {
			t.Fatalf("history: %d %s", code, b)
		}
	})
	t.Run("all asks the CRM without a status filter", func(t *testing.T) {
		code, _, b := api.do("GET", base+"?scope=all", "", member, "")
		if code != 200 || !strings.Contains(b, "29001") || !strings.Contains(b, "29002") {
			t.Fatalf("all: %d %s", code, b)
		}
	})
	t.Run("a company that is not the conversation's is refused, and an unknown scope is a 400", func(t *testing.T) {
		if code, _, b := api.do("GET", base+"?company_id=co-2", "", member, ""); code != 403 {
			t.Fatalf("other company: %d %s", code, b)
		}
		if code, _, b := api.do("GET", base+"?scope=bogus", "", member, ""); code != 400 {
			t.Fatalf("scope: %d %s", code, b)
		}
	})
	t.Run("the detail carries the description and the timeline with author, type, privacy and attachments", func(t *testing.T) {
		code, m, b := api.do("GET", base+"/29001", "", member, "")
		if code != 200 || m["state"] != "ok" || !strings.Contains(b, "descrição de 29001") || !strings.Contains(b, "ITILFollowup") || !strings.Contains(b, `"is_private":true`) || !strings.Contains(b, "print.png") {
			t.Fatalf("detail: %d %s", code, b)
		}
	})
	t.Run("another company's ticket and an unknown one are both not found", func(t *testing.T) {
		if code, _, b := api.do("GET", base+"/29003", "", member, ""); code != 404 {
			t.Fatalf("other company's ticket: %d %s", code, b)
		}
		if code, _, b := api.do("GET", base+"/99999", "", member, ""); code != 404 {
			t.Fatalf("unknown ticket: %d %s", code, b)
		}
	})
	t.Run("the CRM being down is a state, not an error, and the OMNIRA part still answers", func(t *testing.T) {
		crm.set(func(f *fakeK3G) { f.down = true })
		defer crm.set(func(f *fakeK3G) { f.down = false })
		code, m, b := api.do("GET", base+"?scope=active", "", member, "")
		if code != 200 || m["state"] != "crm_unavailable" || strings.Contains(b, "29001") {
			t.Fatalf("down: %d %s", code, b)
		}
	})
}
