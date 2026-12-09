package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestResolveCitationsDropsWhatWasNeverConsulted(t *testing.T) {
	consulted := map[string]Source{"ticket:28677": {Kind: SourceTicket, Ref: "28677", Label: "Chamado #28677", Trust: TrustProven}}
	out, cited, invalid := ResolveCitations("Há o chamado [[ref:ticket:28677]] e outro [[ref:ticket:99999]] [[ref:message:abc]].", consulted)
	if len(cited) != 1 || cited[0].Ref != "28677" || invalid != 2 {
		t.Fatalf("cited=%v invalid=%d", cited, invalid)
	}
	if strings.Contains(out, "[[") {
		t.Fatalf("markers left in %q", out)
	}
}

func TestHashBindsContentAndIgnoresKeyOrder(t *testing.T) {
	a, _ := Hash(ProposalInternalNote, "co-1", "", json.RawMessage(`{"text":"x"}`))
	b, _ := Hash(ProposalInternalNote, "co-1", "", json.RawMessage(`{ "text" : "x" }`))
	c, _ := Hash(ProposalInternalNote, "co-2", "", json.RawMessage(`{"text":"x"}`))
	d, _ := Hash(ProposalInternalNote, "co-1", "", json.RawMessage(`{"text":"y"}`))
	if a != b || a == c || a == d || len(a) != 64 {
		t.Fatalf("hashes: %s %s %s %s", a, b, c, d)
	}
}

func TestValidatePayloadIsStrict(t *testing.T) {
	ok := map[ProposalKind]string{
		ProposalReplyDraft:     `{"text":"Olá"}`,
		ProposalTicketFollowup: `{"external_ticket_id":"28677","text":"ok","private":true}`,
		ProposalTicketStatus:   `{"external_ticket_id":"28677","status_code":"5"}`,
		ProposalNewTicket:      `{"subject":"Link","description":"caiu"}`,
	}
	for k, p := range ok {
		if err := ValidatePayload(k, json.RawMessage(p)); err != nil {
			t.Errorf("%s: %v", k, err)
		}
	}
	bad := map[ProposalKind][]string{
		ProposalTicketStatus:   {`{"external_ticket_id":"28677","status_code":"9"}`, `{"external_ticket_id":"../x","status_code":"1"}`, `{"external_ticket_id":"1"}`},
		ProposalTicketFollowup: {`{"external_ticket_id":"1","text":"x"}`, `{"external_ticket_id":"1","text":"x","private":"yes"}`},
		ProposalReplyDraft:     {`{"text":""}`, `{"text":"a","company_id":"co-9"}`, `not json`},
		ProposalNewTicket:      {`{"subject":"x"}`},
	}
	for k, ps := range bad {
		for _, p := range ps {
			if err := ValidatePayload(k, json.RawMessage(p)); err == nil {
				t.Errorf("%s accepted %s", k, p)
			}
		}
	}
	if ValidatePayload("rm_rf", json.RawMessage(`{}`)) == nil {
		t.Error("unknown kind accepted")
	}
}

func TestResolveCitationsLeavesNoOrphanPunctuation(t *testing.T) {
	consulted := map[string]Source{"ticket:1": {Kind: "ticket", Ref: "1"}}
	got, cited, _ := ResolveCitations("verificar o chamado [[ref:ticket:1]] , [[ref:ticket:9]] . O ativo é ([[ref:ticket:1]]) ok [[ref:ticket:1]] .", consulted)
	if strings.Contains(got, " ,") || strings.Contains(got, " .") || strings.Contains(got, "()") || strings.Contains(got, ", .") || strings.Contains(got, "  ") {
		t.Fatalf("orphan punctuation left: %q", got)
	}
	if len(cited) != 1 {
		t.Fatalf("cited %v", cited)
	}
}
