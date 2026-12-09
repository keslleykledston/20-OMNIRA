package adapters_test

// "Conferir no CRM" (automatic): an uncertain follow-up or file is settled by READING the CRM ticket's timeline, on a real PostgreSQL, with the application's own
// role, the REAL handler, service and stores, and a FIXTURE CRM that holds what it accepted and answers GET .../timeline from it. The shape of that answer
// (wrapper, attachment keys) is the fixture's own guess: NOT VERIFIED against the real CRM (docs/ops/K3G-CRM-HOMOLOGATION.md). Nothing here proves the real CRM,
// production or homologation, answers like the fixture.

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
)

type fuReadFile struct {
	Result      string `json:"result"`
	Match       string `json:"match"`
	CandidateID string `json:"candidate_id"`
}

type fuRead struct {
	Result, Reason string
	Candidates     int
	CandidateID    string
	Files          []fuReadFile
}

func parseRead(t *testing.T, body string) fuRead {
	t.Helper()
	var raw struct {
		Read *struct {
			Result     string `json:"result"`
			Reason     string `json:"reason"`
			Candidates int    `json:"candidates"`
			Candidate  *struct {
				ID string `json:"id"`
			} `json:"candidate"`
			Files []fuReadFile `json:"files"`
		} `json:"read"`
	}
	if err := json.Unmarshal([]byte(body), &raw); err != nil || raw.Read == nil {
		t.Fatalf("no read in the answer: %s", body)
	}
	r := fuRead{Result: raw.Read.Result, Reason: raw.Read.Reason, Candidates: raw.Read.Candidates, Files: raw.Read.Files}
	if raw.Read.Candidate != nil {
		r.CandidateID = raw.Read.Candidate.ID
	}
	return r
}

func TestFollowupReadReconcileThroughTheRealHandler(t *testing.T) {
	w := newWorld(t)
	crm := newFollowupCRM(t)
	root := t.TempDir()
	h := w.followupAPI(t, root)
	w.connect("A")
	w.erpFor(t, "A", &fakeERP{srv: crm.srv})
	convA := w.conv["A"]
	tenantA := w.tenant["A"].String()
	urlA := "/api/v1/tenants/" + tenantA + "/conversations/" + convA.String() + "/ticket/followup"
	w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject) VALUES ($1, $2, 'open', '')`, w.tenant["A"], convA)
	w.exec(`UPDATE tickets SET provider = 'k3g', external_ticket_id = '28180', external_status = '1', external_status_label = 'Novo', sync_status = 'synced', last_synced_at = now() WHERE conversation_id = $1`, convA)
	holder := w.tenantMember("A", "tenant_agent", "active")
	w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convA, holder)
	post := func(text string, atts []uuid.UUID) string {
		b, _ := json.Marshal(map[string]any{"content": text, "private": true, "attachment_ids": atts})
		return string(b)
	}
	auto := func(attempt string) (int, string) {
		return w.followupDo(h, "POST", urlA+"/"+attempt+"/reconcile", `{"decision":"auto"}`, holder, "")
	}
	const secretText = "TEXTO-SECRETO-DA-CONFERENCIA-321"
	m1, _ := w.mediaMessage(t, root, "A", convA, "clean", "image/png", fileBytes("a", 300), false)
	m2, _ := w.mediaMessage(t, root, "A", convA, "clean", "image/png", fileBytes("b", 500), false)
	row := func(attempt, cols string) string {
		return w.ownerOne(`SELECT `+cols+` FROM ticket_external_note_attempts WHERE id = $1`, attempt)
	}

	t.Run("C: the CRM kept the follow-up but the answer was lost: UNCERTAIN, then 'Conferir' finds it ONCE but only as PROBABLE (nothing adopted, nothing sent); a person confirms it explicitly; the files go only on request, to that follow-up", func(t *testing.T) {
		crm.set("lost", "ok")
		defer crm.set("ok", "ok")
		code, b := w.followupDo(h, "POST", urlA, post(secretText, []uuid.UUID{m1}), holder, "", "Idempotency-Key", "fu-read-c-0001")
		v := parseFU(t, b)
		if code != 409 || v.Code != "NOTE_OUTCOME_UNCERTAIN" || v.FollowupID != "" || states(v) != "rejected" {
			t.Fatalf("set-up: %d %s", code, b)
		}
		tl, up, stored := crm.nTimeline(), crm.nUploads(), crm.nStored()
		crm.set("ok", "ok")
		code, b = auto(v.AttemptID)
		r := parseRead(t, b)
		got := parseFU(t, b)
		cand := crm.storedID(stored - 1)
		if code != 200 || r.Result != "probable_match" || r.Reason != "CONTENT_FINGERPRINT_MATCH" || r.Candidates != 1 || r.CandidateID != cand || got.Outcome != "uncertain" || got.FollowupID != "" {
			t.Fatalf("read: %d %s", code, b)
		}
		if !strings.Contains(b, `"pending_reconciliation"`) || !strings.Contains(b, `"candidate_chars"`) {
			t.Errorf("the answer lacks the pending reconciliation: %s", b)
		}
		if crm.nTimeline() != tl || crm.nUploads() != up || crm.nReads() != 1 {
			t.Fatalf("a reconciliation reads and never sends: follow-ups +%d uploads +%d reads %d", crm.nTimeline()-tl, crm.nUploads()-up, crm.nReads())
		}
		if row(v.AttemptID, `state || ':' || coalesce(external_followup_id,'-') || ':' || coalesce(manual_resolution,'-')`) != "outcome_unknown:-:-" {
			t.Errorf("a probable match changed the attempt: %s", row(v.AttemptID, `row_to_json(ticket_external_note_attempts)::text`))
		}
		if strings.Contains(b, secretText) || strings.Contains(b, erpToken) || strings.Contains(b, crm.srv.URL) {
			t.Errorf("the answer leaks the text, the credential or the address: %s", b)
		}
		// the reload says the same ("Pendente de reconciliação")
		if code, b := w.followupDo(h, "GET", urlA+"/"+v.AttemptID, "", holder, ""); code != 200 || !strings.Contains(b, `"pending_reconciliation"`) || !strings.Contains(b, cand) {
			t.Errorf("get: %d %s", code, b)
		}
		// a candidate other than the recorded one is refused, and nothing is recorded
		if code, b := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/reconcile", `{"scope":"followup","decision":"candidate","candidate_id":"other-id"}`, holder, ""); code != 409 || !strings.Contains(b, "CANDIDATE_NOT_CURRENT") {
			t.Errorf("wrong candidate: %d %s", code, b)
		}
		// the explicit decision of the person: who and when are recorded
		code, b = w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/reconcile", fmt.Sprintf(`{"scope":"followup","decision":"candidate","candidate_id":"%s"}`, cand), holder, "")
		got = parseFU(t, b)
		if code != 200 || got.Outcome != "sent" || got.FollowupID != cand || got.ManualResolution != "exists" {
			t.Fatalf("confirm: %d %s", code, b)
		}
		if row(v.AttemptID, `state || ':' || external_followup_id || ':' || coalesce(failure_code,'') || ':' || manual_resolution || ':' || resolved_by_user_id::text`) != "confirmed_success:"+cand+":MANUAL_CANDIDATE:exists:"+holder.String() {
			t.Errorf("attempt = %s", row(v.AttemptID, `row_to_json(ticket_external_note_attempts)::text`))
		}
		if w.count(`SELECT count(*) FROM ticket_external_followup_reads WHERE attempt_id = $1 AND file_id IS NULL AND candidate_id = $2 AND confirmed_by_user_id = $3 AND confirmed_at IS NOT NULL`, v.AttemptID, cand, holder) != 1 {
			t.Error("the confirmation (who, when, which item) was not recorded on the read row")
		}
		if crm.nTimeline() != tl || crm.nUploads() != up {
			t.Fatalf("confirming sends nothing: follow-ups +%d uploads +%d", crm.nTimeline()-tl, crm.nUploads()-up)
		}
		// the file was never sent (there was no id): rejected NOT_SENT. Only an explicit request sends it, to THE confirmed follow-up
		if states(got) != "rejected" || got.Files[0].FailureCode != "NOT_SENT" {
			t.Fatalf("files: %s", b)
		}
		code, b = w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/retry-files", fmt.Sprintf(`{"file_ids":["%s"]}`, got.Files[0].ID), holder, "")
		if code != 200 || states(parseFU(t, b)) != "confirmed" || crm.lastUpload().followupID != cand || crm.nTimeline() != tl {
			t.Errorf("explicit retry: %d %s", code, b)
		}
		// the audit has the verdict and ids, never the text; the confirmation names who (the event's actor) and the item
		meta := w.ownerOne(`SELECT metadata::text FROM audit_events WHERE tenant_id = $1 AND action = 'ticket.followup_read_checked' AND resource_id = $2`, w.tenant["A"], v.AttemptID)
		if strings.Contains(meta, secretText) || !strings.Contains(meta, `"probable_match"`) || !strings.Contains(meta, "28180") || !strings.Contains(meta, cand) {
			t.Errorf("audit = %s", meta)
		}
		meta = w.ownerOne(`SELECT metadata::text || ':' || actor_id::text FROM audit_events WHERE tenant_id = $1 AND action = 'ticket.followup_resolved' AND resource_id = $2`, w.tenant["A"], v.AttemptID)
		if strings.Contains(meta, secretText) || !strings.Contains(meta, "by_candidate") || !strings.Contains(meta, cand) || !strings.HasSuffix(meta, holder.String()) {
			t.Errorf("confirmation audit = %s", meta)
		}
		// a second click: nothing is waiting any more, and the CRM is not even read
		reads := crm.nReads()
		if code, b := auto(v.AttemptID); code != 409 || !strings.Contains(b, "NOTHING_TO_RESOLVE") || crm.nReads() != reads {
			t.Errorf("second click: %d %s (reads %d -> %d)", code, b, reads, crm.nReads())
		}
	})

	t.Run("C: nothing in the CRM fits: NOT FOUND is only a hint, nothing is recorded, the person still decides, and only a new key sends again", func(t *testing.T) {
		crm.set("500", "ok")
		code, b := w.followupDo(h, "POST", urlA, post("texto que nunca chegou", nil), holder, "", "Idempotency-Key", "fu-read-c-0002")
		crm.set("ok", "ok")
		v := parseFU(t, b)
		if code != 409 || v.Code != "NOTE_OUTCOME_UNCERTAIN" {
			t.Fatalf("set-up: %d %s", code, b)
		}
		tl := crm.nTimeline()
		code, b = auto(v.AttemptID)
		if r := parseRead(t, b); code != 200 || r.Result != "not_found" || r.Candidates != 0 || parseFU(t, b).Outcome != "uncertain" || parseFU(t, b).ManualResolution != "" {
			t.Fatalf("not found: %d %s", code, b)
		}
		if row(v.AttemptID, `state || ':' || coalesce(external_followup_id,'-') || ':' || coalesce(manual_resolution,'-')`) != "outcome_unknown:-:-" || crm.nTimeline() != tl {
			t.Error("a hint changed the attempt or sent something")
		}
		if code, b := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/reconcile", `{"scope":"followup","decision":"missing"}`, holder, ""); code != 200 || parseFU(t, b).ManualResolution != "missing" {
			t.Errorf("the manual decision after a read: %d %s", code, b)
		}
	})

	t.Run("C: the read fails, the shape is unknown or the list is cut: nothing is concluded, the manual door stays open", func(t *testing.T) {
		crm.set("lost", "ok")
		code, b := w.followupDo(h, "POST", urlA, post("texto da leitura que falha", nil), holder, "", "Idempotency-Key", "fu-read-c-0003")
		crm.set("ok", "ok")
		v := parseFU(t, b)
		if code != 409 {
			t.Fatalf("set-up: %d %s", code, b)
		}
		for mode, reason := range map[string]string{"500": "PROVIDER_UNAVAILABLE", "badbody": "UNEXPECTED_FORMAT", "cut": "TRUNCATED"} {
			crm.setRead(mode)
			code, b := auto(v.AttemptID)
			r := parseRead(t, b)
			if code != 200 || (r.Result != "unreadable" && r.Result != "ambiguous") || r.Reason != reason || parseFU(t, b).Outcome != "uncertain" {
				t.Errorf("mode %s: %d %s", mode, code, b)
			}
			if strings.Contains(b, "boom") {
				t.Errorf("the provider's words leaked: %s", b)
			}
		}
		crm.setRead("ok")
		if row(v.AttemptID, `state`) != "outcome_unknown" {
			t.Error("an unreadable CRM changed the attempt")
		}
		if code, _ := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/reconcile", `{"scope":"followup","decision":"exists"}`, holder, ""); code != 200 {
			t.Errorf("manual decision: %d", code)
		}
	})

	t.Run("C: the same text was kept twice: AMBIGUOUS, no id is adopted, for either attempt", func(t *testing.T) {
		crm.set("lost", "ok")
		_, b1 := w.followupDo(h, "POST", urlA, post("texto repetido", nil), holder, "", "Idempotency-Key", "fu-read-c-0004")
		_, b2 := w.followupDo(h, "POST", urlA, post("texto repetido", nil), holder, "", "Idempotency-Key", "fu-read-c-0005")
		crm.set("ok", "ok")
		v1, v2 := parseFU(t, b1), parseFU(t, b2)
		if v1.AttemptID == "" || v2.AttemptID == "" || v1.AttemptID == v2.AttemptID {
			t.Fatalf("set-up: %s / %s", b1, b2)
		}
		for _, id := range []string{v1.AttemptID, v2.AttemptID} {
			code, b := auto(id)
			if r := parseRead(t, b); code != 200 || r.Result != "ambiguous" || r.Reason != "SEVERAL_CANDIDATES" || r.Candidates != 2 || row(id, `state`) != "outcome_unknown" {
				t.Errorf("attempt %s: %d %s", id, code, b)
			}
		}
	})

	t.Run("D: the upload reached the CRM but the answer was lost: 'Conferir' finds the files by NAME and says PROBABLE (nothing confirmed, nothing sent); a person confirms; a file that is not there stays uncertain until the person says so, and only then is it sent on request", func(t *testing.T) {
		crm.set("ok", "drop")
		code, b := w.followupDo(h, "POST", urlA, post("cenário D lido", []uuid.UUID{m1, m2}), holder, "", "Idempotency-Key", "fu-read-d-0001")
		crm.set("ok", "ok")
		v := parseFU(t, b)
		if code != 200 || states(v) != "uncertain,uncertain" {
			t.Fatalf("set-up: %d %s", code, b)
		}
		tl, up := crm.nTimeline(), crm.nUploads()
		code, b = auto(v.AttemptID)
		r, got := parseRead(t, b), parseFU(t, b)
		if code != 200 || r.Result != "probable_match" || states(got) != "uncertain,uncertain" || len(r.Files) != 2 || r.Files[0].Match != "name" || r.Files[0].Result != "probable_match" || r.Files[0].CandidateID == "" || r.Files[1].CandidateID == "" {
			t.Fatalf("D: %d %s", code, b)
		}
		if crm.nTimeline() != tl || crm.nUploads() != up {
			t.Fatalf("a reconciliation never sends: follow-ups +%d uploads +%d", crm.nTimeline()-tl, crm.nUploads()-up)
		}
		if w.count(`SELECT count(*) FROM ticket_external_followup_files WHERE attempt_id = $1 AND state = 'uncertain' AND external_attachment_id IS NULL AND manual_resolution IS NULL`, v.AttemptID) != 2 {
			t.Error("a name match changed a file")
		}
		if w.count(`SELECT count(*) FROM ticket_external_followup_reads WHERE attempt_id = $1 AND file_id IS NOT NULL AND verdict = 'probable_match' AND candidate_id IS NOT NULL`, v.AttemptID) != 2 {
			t.Error("the readings were not recorded")
		}
		// an attachment id that was not the candidate is refused; the right ones are recorded with who confirmed
		if code, b := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/reconcile", fmt.Sprintf(`{"scope":"files","decision":"candidate","file_candidates":{"%s":"att-nope"}}`, got.Files[0].ID), holder, ""); code != 409 || !strings.Contains(b, "CANDIDATE_NOT_CURRENT") {
			t.Errorf("wrong candidate: %d %s", code, b)
		}
		code, b = w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/reconcile", fmt.Sprintf(`{"scope":"files","decision":"candidate","file_candidates":{"%s":"%s","%s":"%s"}}`,
			got.Files[0].ID, r.Files[0].CandidateID, got.Files[1].ID, r.Files[1].CandidateID), holder, "")
		if code != 200 || states(parseFU(t, b)) != "confirmed,confirmed" {
			t.Fatalf("confirm: %d %s", code, b)
		}
		if w.count(`SELECT count(*) FROM ticket_external_followup_files WHERE attempt_id = $1 AND state = 'confirmed' AND external_attachment_id LIKE 'att-%' AND manual_resolution = 'exists' AND resolved_by_user_id = $2 AND resolved_at IS NOT NULL`, v.AttemptID, holder) != 2 {
			t.Error("the CRM's attachment ids, who and when were not kept")
		}
		if w.count(`SELECT count(*) FROM ticket_external_followup_reads WHERE attempt_id = $1 AND file_id IS NOT NULL AND confirmed_by_user_id = $2 AND confirmed_at IS NOT NULL`, v.AttemptID, holder) != 2 {
			t.Error("the confirmation was not stamped on the read rows")
		}
		if crm.nTimeline() != tl || crm.nUploads() != up {
			t.Fatalf("confirming sends nothing: follow-ups +%d uploads +%d", crm.nTimeline()-tl, crm.nUploads()-up)
		}

		// the upload never reached the CRM: the files are NOT FOUND, and STAY uncertain (a hint is not a decision); the person says "missing", then asks to send again (same follow-up)
		crm.set("ok", "dropearly")
		code, b = w.followupDo(h, "POST", urlA, post("cenário D vazio", []uuid.UUID{m1, m2}), holder, "", "Idempotency-Key", "fu-read-d-0002")
		crm.set("ok", "ok")
		v = parseFU(t, b)
		if code != 200 || states(v) != "uncertain,uncertain" {
			t.Fatalf("set-up 2: %d %s", code, b)
		}
		up = crm.nUploads()
		code, b = auto(v.AttemptID)
		got = parseFU(t, b)
		if r := parseRead(t, b); code != 200 || r.Result != "not_found" || states(got) != "uncertain,uncertain" || crm.nUploads() != up {
			t.Fatalf("D not found: %d %s (uploads +%d)", code, b, crm.nUploads()-up)
		}
		if code, b := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/retry-files", fmt.Sprintf(`{"file_ids":["%s"]}`, got.Files[1].ID), holder, ""); code != 409 || !strings.Contains(b, "FILE_NOT_RETRYABLE") || crm.nUploads() != up {
			t.Fatalf("an uncertain file must not be sent: %d %s", code, b)
		}
		if code, b := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/reconcile", fmt.Sprintf(`{"scope":"files","decision":"missing","file_ids":["%s"]}`, got.Files[1].ID), holder, ""); code != 200 || parseFU(t, b).Files[1].State != "rejected" {
			t.Fatalf("manual missing: %d %s", code, b)
		}
		code, b = w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/retry-files", fmt.Sprintf(`{"file_ids":["%s"]}`, got.Files[1].ID), holder, "")
		if code != 200 || states(parseFU(t, b)) != "uncertain,confirmed" || crm.nUploads() != up+1 || crm.lastUpload().followupID != v.FollowupID || len(crm.lastUpload().files) != 1 {
			t.Errorf("explicit retry of ONE file: %d %s", code, b)
		}
	})

	t.Run("D: the follow-up's entry does not list its files, or the CRM does not answer: the files stay uncertain", func(t *testing.T) {
		crm.set("ok", "drop")
		code, b := w.followupDo(h, "POST", urlA, post("cenário D oculto", []uuid.UUID{m1}), holder, "", "Idempotency-Key", "fu-read-d-0003")
		crm.set("ok", "ok")
		v := parseFU(t, b)
		if code != 200 || states(v) != "uncertain" {
			t.Fatalf("set-up: %d %s", code, b)
		}
		for mode, reason := range map[string]string{"hidden": "ATTACHMENTS_NOT_LISTED", "500": "PROVIDER_UNAVAILABLE"} {
			crm.setRead(mode)
			code, b := auto(v.AttemptID)
			if r := parseRead(t, b); code != 200 || r.Reason != reason || states(parseFU(t, b)) != "uncertain" {
				t.Errorf("mode %s: %d %s", mode, code, b)
			}
		}
		crm.setRead("ok")
	})

	t.Run("tenant B and non-holders: refused, and the CRM is not read", func(t *testing.T) {
		crm.set("lost", "ok")
		_, b := w.followupDo(h, "POST", urlA, post("texto para o tenant B", nil), holder, "", "Idempotency-Key", "fu-read-b-0001")
		crm.set("ok", "ok")
		v := parseFU(t, b)
		reads := crm.nReads()
		outsider := w.tenantMember("B", "tenant_agent", "active")
		if code, _ := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/reconcile", `{"decision":"auto"}`, outsider, ""); code != 403 && code != 404 {
			t.Errorf("tenant B member on A's URL: %d", code)
		}
		urlB := "/api/v1/tenants/" + w.tenant["B"].String() + "/conversations/" + w.conv["B"].String() + "/ticket/followup/" + v.AttemptID + "/reconcile"
		if code, _ := w.followupDo(h, "POST", urlB, `{"decision":"auto"}`, outsider, ""); code != 403 && code != 404 && code != 409 {
			t.Errorf("A's attempt through B's own conversation: %d", code)
		}
		colleague := w.tenantMember("A", "tenant_agent", "active") // does not hold the conversation
		if code, _ := w.followupDo(h, "POST", urlA+"/"+v.AttemptID+"/reconcile", `{"decision":"auto"}`, colleague, ""); code != 403 {
			t.Errorf("colleague who does not hold the conversation: %d", code)
		}
		if crm.nReads() != reads || row(v.AttemptID, `state`) != "outcome_unknown" {
			t.Errorf("a refused request read the CRM (%d -> %d) or changed the attempt", reads, crm.nReads())
		}
	})

	t.Run("no row, audit or answer carries the text", func(t *testing.T) {
		if n := w.count(`SELECT count(*) FROM audit_events WHERE action = 'ticket.followup_read_checked' AND metadata::text LIKE '%'||$1||'%'`, secretText); n != 0 {
			t.Errorf("%d audit rows carry the text", n)
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE action = 'ticket.followup_read_checked'`) < 3 {
			t.Error("the readings were not audited")
		}
	})
}
