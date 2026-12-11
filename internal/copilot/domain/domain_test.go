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

func TestResolveCitationsStripsAMarkerWhoseKindIsAToolName(t *testing.T) {
	out, cited, invalid := ResolveCitations("A cliente levantou quatro assuntos [[ref:get_recent_messages:12]] e [[ref:get_recent_messages:c8859d06-c138-45e6-a299-53d8cf57e166]].", map[string]Source{})
	if len(cited) != 0 || invalid != 2 || strings.Contains(out, "[[") {
		t.Fatalf("cited=%v invalid=%d out=%q", cited, invalid, out)
	}
}

func TestStripCitationMarkersCleansAReplyDraft(t *testing.T) {
	got := StripCitationMarkers("Já estamos verificando a instabilidade [[ref:message:e6750cb3-5ea2-4e75-8cb7-bcf1ba5b4c94]]. Sobre o boleto [[ref:ticket:900002]] , confirmamos.")
	if strings.Contains(got, "[[") || strings.Contains(got, "  ") || !strings.Contains(got, "instabilidade.") {
		t.Fatalf("got %q", got)
	}
	if StripCitationMarkers("sem marcador") != "sem marcador" {
		t.Fatal("changed a clean text")
	}
}

func TestFixOpticalPowerComparisonsCorrectsOnlyAWrongDirection(t *testing.T) {
	for in, want := range map[string]string{
		"O técnico encontrou potência de sinal de -31 dBm (acima do limite de -27 dBm) na OS.":     "O técnico encontrou potência de sinal de -31 dBm (abaixo do limite de -27 dBm) na OS.",
		"Rx -31,2 dBm, abaixo do limite de alarme de -27 dBm":                                      "Rx -31,2 dBm, abaixo do limite de alarme de -27 dBm", // already right
		"Rx -24,8 dBm, abaixo do limite de -27 dBm":                                                "Rx -24,8 dBm, acima do limite de -27 dBm",            // -24.8 is above -27
		"Potência de -27 dBm acima do limite de -27 dBm":                                           "Potência de -27 dBm acima do limite de -27 dBm",      // equal: untouched
		"sem números: acima do limite":                                                             "sem números: acima do limite",
		"Antes -31 dBm e agora -25 dBm, acima do limite de -27 dBm":                                "Antes -31 dBm e agora -25 dBm, acima do limite de -27 dBm",                                // another measurement in between: untouched (Codex)
		"Antes -31 dBm e agora -25 dBm, a primeira ficou abaixo do limite de -27 dBm":              "Antes -31 dBm e agora -25 dBm, a primeira ficou abaixo do limite de -27 dBm",              // ambiguous: untouched (Codex r2)
		"Antes -31 dBm na porta 1.2 e agora -25 dBm, a primeira ficou abaixo do limite de -27 dBm": "Antes -31 dBm na porta 1.2 e agora -25 dBm, a primeira ficou abaixo do limite de -27 dBm", // a decimal point is not a sentence end (Codex r3)
		"Rx −31,2 dBm, acima do limite de −27 dBm":                                                 "Rx −31,2 dBm, abaixo do limite de −27 dBm",                                                // Unicode minus, as the PDF writes it
	} {
		if got := FixOpticalPowerComparisons(in); got != want {
			t.Fatalf("%q\n got  %q\n want %q", in, got, want)
		}
	}
}

func TestMalformedCitationMarkersNeverSurvive(t *testing.T) {
	long := strings.Repeat("a", 900)
	in := "Um [[ref:message:abc/def]] dois [[ref:ticket:]] três [[ref:message:" + long + "]] quatro [[ref:ticket:1]] cinco [[ref:message:com\nquebra]] seis [[ref:ticket:x]y]] sete [[ref:aberto sem fim."
	out, cited, invalid := ResolveCitations(in, map[string]Source{"ticket:1": {Kind: SourceTicket, Ref: "1", Label: "Chamado #1", Trust: TrustProven}})
	if strings.Contains(out, "[[") || len(cited) != 1 || invalid != 6 {
		t.Fatalf("out=%q cited=%d invalid=%d", out, len(cited), invalid)
	}
	if got := StripCitationMarkers(in); strings.Contains(got, "[[") {
		t.Fatalf("StripCitationMarkers left a marker: %q", got)
	}
}

func TestOpenMarkersAreCountedAndKeepTheTextBetween(t *testing.T) {
	out, cited, invalid := ResolveCitations("A [[ref:ticket:999 segue o texto B [[ref:ticket:1]] fim.", map[string]Source{"ticket:1": {Kind: SourceTicket, Ref: "1", Label: "Chamado #1", Trust: TrustProven}})
	if strings.Contains(out, "[[") || invalid != 1 || len(cited) != 1 || !strings.Contains(out, "segue o texto B") {
		t.Fatalf("out=%q invalid=%d cited=%d", out, invalid, len(cited))
	}
}

func TestMarkersFormedByTheRemovalAreRemovedToo(t *testing.T) {
	consulted := map[string]Source{"ticket:1": {Kind: SourceTicket, Ref: "1", Label: "Chamado #1", Trust: TrustProven}}
	in := "x [[re[[ref:x]]f:ticket:1]] y [[[[ref:a]]ref:ticket:1]] z [[re([[ref:x]])f:ticket:1]] w"
	out, cited, invalid := ResolveCitations(in, consulted)
	if strings.Contains(out, "[[") || len(cited) != 0 || invalid < 3 {
		t.Fatalf("out=%q cited=%d invalid=%d", out, len(cited), invalid)
	}
	if got := StripCitationMarkers(in); strings.Contains(got, "[[") {
		t.Fatalf("StripCitationMarkers left a joined marker: %q", got)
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

func TestFailureCodesRoundTripAndOnlyTheClosedSetIsAccepted(t *testing.T) {
	for code := range FailureCodes {
		stored := EncodeFailure(code, "texto do motivo")
		gotCode, gotMsg := SplitFailure(stored)
		if gotCode != code || gotMsg != "texto do motivo" {
			t.Errorf("%s: round trip gave (%q, %q) from %q", code, gotCode, gotMsg, stored)
		}
	}
	// an unknown code is stored as "failed": the screen only ever sees the closed set
	if c, _ := SplitFailure(EncodeFailure("<script>", "x")); c != "failed" {
		t.Errorf("unknown code stored as %q", c)
	}
	// text without a known prefix (rows written before CP.09, or a prefix nobody defined) is plain text
	if c, m := SplitFailure("[nada] o CRM recusou"); c != "" || m != "[nada] o CRM recusou" {
		t.Errorf("unknown prefix read as (%q, %q)", c, m)
	}
	if c, m := SplitFailure("o CRM recusou"); c != "" || m != "o CRM recusou" {
		t.Errorf("legacy text read as (%q, %q)", c, m)
	}
	// the column holds 300 characters: a long reason is clipped, never rejected
	if got := EncodeFailure("failed", strings.Repeat("é", 500)); len([]rune(got)) > 300 {
		t.Errorf("encoded failure has %d characters", len([]rune(got)))
	}
}

func TestBlocksFollowAClosedSchemaAndAreBounded(t *testing.T) {
	good := TicketBlock("123", "Link caiu", "Em atendimento", "Empresa A")
	if !ValidBlock(good) {
		t.Fatalf("a ticket block must be valid: %v", good)
	}
	list := TicketListBlock([]Block{good, good})
	if !ValidBlock(list) {
		t.Fatalf("a list block must be valid: %v", list)
	}
	if !ValidBlock(MediaAnalysisBlock("m1", "audio", "o cliente diz que o link caiu")) || !ValidBlock(MediaAnalysisBlock("m1", "weird", "x")) {
		t.Fatal("a media analysis block must be valid (an unknown kind falls back to document)")
	}
	for name, bad := range map[string]Block{
		"unknown type":   {"type": "html", "html": "<b>x</b>"},
		"no type":        {"title": "x"},
		"ticket w/o id":  {"type": "ticket", "title": "x", "number": "1", "status_label": "s"},
		"huge title":     {"type": "ticket", "external_id": "1", "number": "1", "title": strings.Repeat("x", 500), "status_label": "s"},
		"list of junk":   {"type": "ticket_list", "items": []any{"not a map"}},
		"summary (text)": {"type": "summary", "text": "model wrote it"}, // reserved: not produced by the server
	} {
		if ValidBlock(bad) {
			t.Errorf("%s must be rejected: %v", name, bad)
		}
	}
	many := make([]Block, 0, 40)
	for i := 0; i < 40; i++ {
		many = append(many, good)
	}
	many = append(many, Block{"type": "html"})
	if got := CleanBlocks(many); len(got) != MaxBlocks {
		t.Errorf("CleanBlocks kept %d, want %d", len(got), MaxBlocks)
	}
	if got := CleanBlocks(nil); got == nil || len(got) != 0 {
		t.Error("CleanBlocks never returns nil")
	}
}
