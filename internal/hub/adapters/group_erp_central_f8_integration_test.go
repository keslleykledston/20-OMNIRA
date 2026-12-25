package adapters_test

// Group-operations F8/B3 on the ERP central: crm_url per row of the company list (the same function the ticket detail uses), and subject_id + include_subject_evidence on the
// preview and the follow-up (the SERVER resolves the evidence messages; the preview lists them; the token binds them). Fixture ERP, real database.

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestF8ERPCentralCrmURLAndSubjectEvidence(t *testing.T) {
	f := newF6(t, "https://crm.cliente.example/")
	ana := f.tenantMember("A", "tenant_agent", "active")
	f.flag(true)
	f.erpTicket("50001", "co-1", 1)
	f.erpTicket("50002", "co-1", 1)
	tA := f.tenant["A"]
	caseB := f.demand("A", f.conv, "Assunto B")
	otherConv, otherCase := f.group("G-outra", &f.acme)

	if code, m, b := f.call(ana, "POST", f.base+"/subjects/"+caseB.String()+"/erp-ticket/link", `{"external_ticket_id":"50001"}`); code != 201 {
		t.Fatalf("link = %d %v %s", code, m, b)
	}

	t.Run("crm_url per row, only when the connector can build it", func(t *testing.T) {
		code, m, b := f.call(ana, "GET", f.base+"/erp/tickets?scope=company", "")
		if code != 200 || len(jitems(m)) < 2 {
			t.Fatalf("company list = %d %s", code, b)
		}
		for _, it := range jitems(m) {
			want := "https://crm.cliente.example/support/tickets/" + jstr(it, "external_id")
			if got := jstr(it, "crm_url"); got != want {
				t.Errorf("crm_url of %s = %q, want %q", jstr(it, "external_id"), got, want)
			}
		}
		// the group and subject scopes list OMNIRA's own rows: no connector is resolved there, no link is invented
		_, m, b = f.call(ana, "GET", f.base+"/erp/tickets?scope=group", "")
		for _, it := range jitems(m) {
			if jstr(it, "crm_url") != "" {
				t.Errorf("a local-scope row carries a crm_url: %s", b)
			}
		}
		// a company that never configured a web address: the field is null, never a guess
		g := newF6(t, "")
		anaG := g.tenantMember("A", "tenant_agent", "active")
		g.flag(true)
		g.erpTicket("50001", "co-1", 1)
		_, m, b = g.call(anaG, "GET", g.base+"/erp/tickets?scope=company", "")
		if len(jitems(m)) == 0 {
			t.Fatalf("no rows: %s", b)
		}
		for _, it := range jitems(m) {
			if v, present := it["crm_url"]; !present || v != nil {
				t.Errorf("without web_url crm_url must be null: %v", it)
			}
		}
	})

	m1, m2, m3 := f.textMessage(f.conv, "a internet caiu às 10h"), f.textMessage(f.conv, "voltou, mas lenta"), f.textMessage(f.conv, "de novo fora")
	foreign := f.textMessage(otherConv, "outro grupo")
	for _, m := range []uuid.UUID{m1, m2} {
		f.exec(`INSERT INTO service_case_message_links (tenant_id, service_case_id, message_id, relation) VALUES ($1,$2,$3,'evidence')`, tA, caseB, m)
	}
	body := func(extra map[string]any) string {
		m := map[string]any{"subject_id": caseB, "include_subject_evidence": true, "content": "Cliente relata queda às 10h; voltou lenta.", "private": true}
		for k, v := range extra {
			m[k] = v
		}
		b, _ := json.Marshal(m)
		return string(b)
	}
	messageIDs := func(m map[string]any) []string {
		var ids []string
		raw, _ := m["messages"].([]any)
		for _, x := range raw {
			ids = append(ids, jstr(x.(map[string]any), "message_id"))
		}
		return ids
	}

	var token string
	t.Run("the preview lists what the server resolved from the subject's evidence", func(t *testing.T) {
		code, m, b := f.call(ana, "POST", f.base+"/erp/preview", body(nil))
		if code != 200 || jstr(m, "confirmation_token") == "" || jstr(m, "destination", "service_case_id") != caseB.String() {
			t.Fatalf("preview = %d %s", code, b)
		}
		ids := messageIDs(m)
		if len(ids) != 2 || !(contains(ids, m1.String()) && contains(ids, m2.String())) {
			t.Fatalf("the preview must list the 2 evidence messages the server resolved, got %v", ids)
		}
		if strings.Contains(b, "a internet caiu") {
			t.Errorf("the preview shows the text of a message: %s", b)
		}
		token = jstr(m, "confirmation_token")
		// merged with the person's own selection, no duplicates: m1 twice counts once, m3 is added
		_, m, b = f.call(ana, "POST", f.base+"/erp/preview", body(map[string]any{"message_ids": []uuid.UUID{m3, m1}}))
		if ids := messageIDs(m); len(ids) != 3 {
			t.Errorf("merged selection = %v (%s)", ids, b)
		}
		// the same demand under both names must be the same demand
		if code, _, _ := f.call(ana, "POST", f.base+"/erp/preview", body(map[string]any{"service_case_id": otherCase})); code != 400 {
			t.Errorf("subject_id and service_case_id that differ = %d, want 400", code)
		}
		// a subject of ANOTHER conversation is not found, with or without evidence
		if code, _, _ := f.call(ana, "POST", f.base+"/erp/preview", body(map[string]any{"subject_id": otherCase})); code != 404 {
			t.Errorf("a subject of another conversation = %d, want 404", code)
		}
		// without the flag, nothing is resolved: the selection is the person's own (the existing behaviour)
		_, m, _ = f.call(ana, "POST", f.base+"/erp/preview", body(map[string]any{"include_subject_evidence": false}))
		if ids := messageIDs(m); len(ids) != 0 {
			t.Errorf("without include_subject_evidence the server added messages: %v", ids)
		}
		// a message of another group is never taken (the database refuses it as evidence of this demand)
		if _, err := f.owner.Exec(f.ctx, `INSERT INTO service_case_message_links (tenant_id, service_case_id, message_id, relation) VALUES ($1,$2,$3,'evidence')`, tA, caseB, foreign); err == nil {
			t.Error("a message of another conversation became evidence of this subject")
		}
	})

	t.Run("the follow-up sends what the preview showed, and refuses what changed since", func(t *testing.T) {
		notes := f.fu.nTimeline()
		// the evidence grows after the preview: the payload differs, the token is refused and nothing is written
		f.exec(`INSERT INTO service_case_message_links (tenant_id, service_case_id, message_id, relation) VALUES ($1,$2,$3,'evidence')`, tA, caseB, m3)
		code, m, b := f.call(ana, "POST", f.base+"/erp/followup", body(map[string]any{"confirmation_token": token, "idempotency_key": "f8-evi-0001"}))
		if code != 409 || jstr(m, "code") != "confirmation_mismatch" || f.fu.nTimeline() != notes {
			t.Fatalf("the evidence changed after the preview: %d %s (ERP writes %d -> %d)", code, b, notes, f.fu.nTimeline())
		}
		// preview again (now 3) and confirm: one write
		_, m, b = f.call(ana, "POST", f.base+"/erp/preview", body(nil))
		if ids := messageIDs(m); len(ids) != 3 {
			t.Fatalf("second preview = %v (%s)", ids, b)
		}
		code, _, b = f.call(ana, "POST", f.base+"/erp/followup", body(map[string]any{"confirmation_token": jstr(m, "confirmation_token"), "idempotency_key": "f8-evi-0002"}))
		if code != 200 || f.fu.nTimeline() != notes+1 {
			t.Fatalf("follow-up = %d %s (ERP writes %d -> %d)", code, b, notes, f.fu.nTimeline())
		}
	})
}

func contains(ss []string, s string) bool {
	for _, x := range ss {
		if x == s {
			return true
		}
	}
	return false
}
