package domain

import (
	"strings"
	"testing"

	"github.com/google/uuid"
)

func copilotCtx() (CopilotContext, map[string]uuid.UUID) {
	ids := map[string]uuid.UUID{"m1": uuid.New(), "m2": uuid.New(), "m3": uuid.New(), "s1": uuid.New(), "t1": uuid.New()}
	return CopilotContext{
		Messages: map[string]CopilotMessage{"m1": {ID: ids["m1"], Inbound: true}, "m2": {ID: ids["m2"], Inbound: true}, "m3": {ID: ids["m3"], Inbound: false}},
		Subjects: map[string]uuid.UUID{"s1": ids["s1"]},
		Tickets:  map[string]CopilotTicket{"t1": {CaseID: ids["s1"], ExternalID: "4711"}},
	}, ids
}

func TestParseCopilotKeepsOnlyTheClosedSchemaAndRealHandles(t *testing.T) {
	ctx, ids := copilotCtx()
	raw := "```json\n" + `{"suggestions":[
	  {"type":"assign_message","subject":"s1","evidence":["m1"],"confidence":"high"},
	  {"type":"assign_message","subject":"s1","evidence":["m99"]},
	  {"type":"assign_message","subject":"s9","evidence":["m1"]},
	  {"type":"assign_message","subject":"s1","evidence":["` + uuid.NewString() + `"]},
	  {"type":"new_subject","title":"Internet lenta","evidence":["m2"]},
	  {"type":"new_subject","title":"x","evidence":["m2"]},
	  {"type":"reply_obligation","evidence":["m3"]},
	  {"type":"reply_obligation","evidence":["m2"],"subject":"s1"},
	  {"type":"subject_summary","subject":"s1","text":"Cliente sem acesso desde ontem","evidence":["m1","m2"]},
	  {"type":"case_comment_draft","subject":"s1","ticket":"t1","text":"Cliente confirmou o horario","evidence":["m2"]},
	  {"type":"case_comment_draft","subject":"s1","ticket":"t7","text":"x","evidence":["m2"]},
	  {"type":"open_ticket","title":"abrir","evidence":["m1"]},
	  {"type":"reply_draft","text":"ok","evidence":["m1"],"tool":"send_message"},
	  {"type":"reply_draft","text":"Olá, estamos verificando.","evidence":["m1"]}
	]}` + "\n```"
	got, st, err := ParseCopilot(raw, ctx)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[SuggestionKind]int{}
	for _, s := range got {
		kinds[s.Kind]++
	}
	want := map[SuggestionKind]int{KindAssignMessage: 1, KindNewSubject: 1, KindReplyObligation: 1, KindSubjectSummary: 1, KindCaseCommentDraft: 1, KindReplyDraft: 1}
	for k, n := range want {
		if kinds[k] != n {
			t.Errorf("%s = %d, want %d (all: %v, dropped %v)", k, kinds[k], n, kinds, st.Dropped)
		}
	}
	for reason, n := range map[string]int{"invalid_evidence": 2, "unknown_subject": 1, "bad_title": 1, "not_inbound": 1, "unknown_ticket": 1, "unknown_type": 1, "bad_schema": 1} {
		if st.Dropped[reason] != n {
			t.Errorf("dropped[%s] = %d, want %d (%v)", reason, st.Dropped[reason], n, st.Dropped)
		}
	}
	for _, s := range got {
		if s.Kind == KindAssignMessage && (s.CaseID == nil || *s.CaseID != ids["s1"] || s.Evidence[0] != ids["m1"]) {
			t.Errorf("handle not mapped back: %+v", s)
		}
		if s.Kind == KindCaseCommentDraft && s.ExternalTicketID != "4711" {
			t.Errorf("ticket not mapped back: %+v", s)
		}
	}
}

func TestParseCopilotLimitsAndDuplicates(t *testing.T) {
	ctx, _ := copilotCtx()
	var items []string
	for i := 0; i < 20; i++ {
		items = append(items, `{"type":"reply_draft","text":"texto `+strings.Repeat("a", i)+`","evidence":["m1"]}`)
	}
	got, st, err := ParseCopilot(`{"suggestions":[`+strings.Join(items, ",")+`]}`, ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 { // the same kind, subject and evidence is the same suggestion (the fingerprint ignores the wording)
		t.Fatalf("got %d suggestions, want 1 (dropped %v)", len(got), st.Dropped)
	}
	if _, _, err := ParseCopilot(`nada`, ctx); err == nil {
		t.Fatal("an answer without JSON must be an invalid output")
	}
	if _, _, err := ParseCopilot(`{"ops":[]}`, ctx); err == nil {
		t.Fatal("an answer without the suggestions list must be an invalid output")
	}
	if g, _, err := ParseCopilot(`{"suggestions":[{"type":"reply_draft","text":"a chave é AKIA`+strings.Repeat("A", 16)+`","evidence":["m1"]}]}`, ctx); err != nil || len(g) != 0 {
		t.Fatalf("a draft that carries a credential must be dropped: %v %v", g, err)
	}
}

func TestStateHashChangesWithAnyHumanDecision(t *testing.T) {
	c, m := uuid.New(), uuid.New()
	base := StateSnapshot{Cases: map[uuid.UUID]string{c: CaseState("open", 0, 2)}, Messages: map[uuid.UUID]string{m: MessageState(nil, nil)}}
	assign := Suggestion{Kind: KindAssignMessage, CaseID: &c, Evidence: []uuid.UUID{m}}
	h := base.HashFor(assign)
	for name, mut := range map[string]StateSnapshot{
		"case resolved":  {Cases: map[uuid.UUID]string{c: CaseState("resolved", 0, 2)}, Messages: base.Messages},
		"evidence added": {Cases: map[uuid.UUID]string{c: CaseState("open", 0, 3)}, Messages: base.Messages},
		"already linked": {Cases: base.Cases, Messages: map[uuid.UUID]string{m: MessageState([]string{c.String()}, nil)}},
		"case gone":      {Cases: map[uuid.UUID]string{}, Messages: base.Messages},
	} {
		if mut.HashFor(assign) == h {
			t.Errorf("%s did not change the hash of an assignment", name)
		}
	}
	if base.HashFor(assign) != h {
		t.Error("the hash is not deterministic")
	}
	// a reply obligation stands on the obligations of its message; a person closing it supersedes the suggestion
	oblSug := Suggestion{Kind: KindReplyObligation, Evidence: []uuid.UUID{m}}
	ho := base.HashFor(oblSug)
	for name, st := range map[string]string{"opened": MessageState(nil, []string{"open"}), "resolved": MessageState(nil, []string{"resolved"}), "dismissed": MessageState(nil, []string{"dismissed"})} {
		if (StateSnapshot{Messages: map[uuid.UUID]string{m: st}}).HashFor(oblSug) == ho {
			t.Errorf("an obligation %s did not change the hash", name)
		}
	}
	// ... but accepting one suggestion must not retire another about the same message: a new subject stands on the links only, an obligation on the obligations only
	newSubj := Suggestion{Kind: KindNewSubject, Title: "x", Evidence: []uuid.UUID{m}}
	withObl := StateSnapshot{Messages: map[uuid.UUID]string{m: MessageState(nil, []string{"open"})}}
	if withObl.HashFor(newSubj) != base.HashFor(newSubj) {
		t.Error("an obligation on the message retired a new-subject suggestion")
	}
	withLink := StateSnapshot{Messages: map[uuid.UUID]string{m: MessageState([]string{c.String()}, nil)}}
	if withLink.HashFor(oblSug) != ho {
		t.Error("a subject link retired a reply-obligation suggestion")
	}
	if withLink.HashFor(newSubj) == base.HashFor(newSubj) {
		t.Error("a message already tied to a subject must retire the new-subject suggestion")
	}
}
