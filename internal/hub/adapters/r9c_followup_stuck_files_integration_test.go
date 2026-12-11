package adapters_test

// CP.09 R9 follow-up (Codex HIGH): a process that dies AFTER the follow-up text was confirmed (committed) and BEFORE the files were marked as being sent
// (BeginSend) leaves the files "pending" with send_count 0 on a confirmed_success attempt. Nothing was sent. They must not stay stuck: once the attempt is
// older than the in-flight threshold, the retry (the person's "reenviar") accepts them, re-authorizes the agent, and sends them once. A young one (a legitimate
// send may be between the two commits) is never touched, and a file that is already marked as being sent is never begun again by anyone.

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	ticketsports "github.com/omnira/omnira/internal/tickets/ports"
)

// interrupted sends the follow-up with every update of the file rows failing (what a dead process looks like to the database: the text is confirmed and kept, the
// files are neither marked nor settled) and returns the scenario with its attempt id and file id.
func (c *r9cFU) interrupted(a r9Actor) (s r9cScn, aid, fid string) {
	notesBefore, uploadsBefore := c.crm.n("note"), c.crm.n("upload")
	c.w.exec(`CREATE OR REPLACE FUNCTION r9c_stuckfail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'r9c: the process died before BeginSend'; END $$`)
	s = c.scenario(a, 1)
	c.w.exec(`CREATE TRIGGER r9c_stuckfail BEFORE UPDATE ON ticket_external_followup_files FOR EACH ROW EXECUTE FUNCTION r9c_stuckfail()`)
	c.do(a, s.url, s.body, s.key)
	c.w.exec(`DROP TRIGGER r9c_stuckfail ON ticket_external_followup_files`)
	if st, _ := c.attemptRow(s.key); st != "confirmed_success" {
		c.t.Fatalf("attempt after the interruption = %q, want confirmed_success", st)
	}
	if got := c.fileStates(s.key); got != "pending:0" {
		c.t.Fatalf("files after the interruption = %q, want pending:0", got)
	}
	if c.crm.n("note") != notesBefore+1 || c.crm.n("upload") != uploadsBefore {
		c.t.Fatalf("CRM got %d texts and %d uploads, want 1 and 0 more", c.crm.n("note")-notesBefore, c.crm.n("upload")-uploadsBefore)
	}
	aid = c.attemptID(s.key)
	fid = c.w.ownerOne(`SELECT id::text FROM ticket_external_followup_files WHERE attempt_id = $1`, aid)
	return
}

func (c *r9cFU) ageAttempt(aid string) {
	c.w.exec(`UPDATE ticket_external_note_attempts SET updated_at = now() - interval '11 minutes' WHERE id = $1`, aid)
}

// Interruption between the text and BeginSend: young -> untouched and not retryable; old -> the retry sends the file once; again -> refused, still one upload.
func TestR9CFollowupFilesStuckBeforeBeginSendAreSentOnceByTheRetry(t *testing.T) {
	c := newR9cFU(t)
	a := c.member()
	s, aid, fid := c.interrupted(a)
	rt := c.url(s.conv) + "/" + aid + "/retry-files"
	body := `{"file_ids":["` + fid + `"]}`

	if code, b := c.do(a, rt, body, c.key()); code != 409 || !strings.Contains(b, "FILE_NOT_RETRYABLE") {
		t.Errorf("retry of a young stuck file (a send may be running): %d %s, want 409 FILE_NOT_RETRYABLE", code, b)
	}
	if got := c.fileStates(s.key); got != "pending:0" || c.crm.n("upload") != 0 {
		t.Fatalf("a young file was touched: %q, uploads %d", got, c.crm.n("upload"))
	}

	c.ageAttempt(aid)
	code, b := c.do(a, rt, body, c.key())
	if code != 200 || !strings.Contains(b, `"state":"confirmed"`) {
		t.Fatalf("retry of the stuck file after the threshold: %d %s, want 200 with the file confirmed", code, b)
	}
	if got := c.fileStates(s.key); got != "confirmed:1" {
		t.Errorf("file after the retry = %q, want confirmed:1", got)
	}
	if c.crm.n("upload") != 1 || c.crm.n("note") != 1 {
		t.Errorf("CRM got %d texts and %d uploads, want 1 and 1", c.crm.n("note"), c.crm.n("upload"))
	}
	if code, b := c.do(a, rt, body, c.key()); code != 409 || !strings.Contains(b, "FILE_NOT_RETRYABLE") {
		t.Errorf("second retry of a sent file: %d %s, want 409", code, b)
	}
	if c.crm.n("upload") != 1 {
		t.Errorf("uploads = %d after the second retry, want 1", c.crm.n("upload"))
	}
	c.nothingHeld("after the recovery")
}

// A recovery already uploading (held by the CRM) makes a second request for the same file refuse: one upload only.
func TestR9CFollowupFilesStuckTwoRetriesUploadOnce(t *testing.T) {
	c := newR9cFU(t)
	a := c.member()
	s, aid, fid := c.interrupted(a)
	c.ageAttempt(aid)
	rt := c.url(s.conv) + "/" + aid + "/retry-files"
	body := `{"file_ids":["` + fid + `"]}`

	g := c.crm.hold("upload")
	first := c.start(context.Background(), a, rt, body, c.key())
	g.waitEntered(t)
	c.nothingHeld("while the CRM holds the recovered upload")
	if got := c.fileStates(s.key); got != "pending:1" {
		t.Errorf("file while the recovery is held = %q, want pending:1", got)
	}
	if code, b := c.do(a, rt, body, c.key()); code != 409 || !strings.Contains(b, "FILE_NOT_RETRYABLE") {
		t.Errorf("second request while the first is uploading: %d %s, want 409 FILE_NOT_RETRYABLE", code, b)
	}
	g.open()
	if code, b := first.wait(t); code != 200 || !strings.Contains(b, `"state":"confirmed"`) {
		t.Fatalf("first retry: %d %s", code, b)
	}
	c.crm.release("upload")
	if c.crm.n("upload") != 1 {
		t.Errorf("uploads = %d, want exactly 1", c.crm.n("upload"))
	}
}

// BeginSend is conditional on the state AND the count: a legitimate first send (from pending) never takes a file that another request already marked.
func TestR9CFollowupBeginSendNeverTakesAFileAlreadyMarked(t *testing.T) {
	c := newR9cFU(t)
	a := c.member()
	_, aid, fid := c.interrupted(a)
	attempt, file := uuid.MustParse(aid), uuid.MustParse(fid)
	store := ticketsadapters.NewFollowupFileStore(c.w.app)
	begin := func() int {
		var n int
		c.w.must(platformdb.WithSystemTenantSession(c.w.ctx, c.w.app, c.w.tenant["A"], func(ctx context.Context) error {
			got, err := store.BeginSend(ctx, attempt, []uuid.UUID{file}, []ticketsdomain.FileState{ticketsdomain.FilePending})
			n = len(got)
			return err
		}))
		return n
	}
	if n := begin(); n != 1 {
		t.Fatalf("first begin took %d files, want 1", n)
	}
	if n := begin(); n != 0 {
		t.Errorf("second begin took %d files, want 0 (already marked as being sent: only the reconciliation may decide)", n)
	}
	if got := c.w.ownerOne(`SELECT send_count::text FROM ticket_external_followup_files WHERE id = $1`, fid); got != "1" {
		t.Errorf("send_count = %s, want 1", got)
	}
}

// An agent who lost access gets no data and nothing is sent; the stuck record is kept as it was. Another tenant's agent does not find the attempt.
func TestR9CFollowupFilesStuckRetryByAnAgentWithoutAccessOrOfAnotherTenant(t *testing.T) {
	c := newR9cFU(t)
	for _, mk := range c.actors() {
		a := mk()
		t.Run(a.name, func(t *testing.T) {
			uploadsBefore := c.crm.n("upload")
			s, aid, fid := c.interrupted(a)
			c.ageAttempt(aid)
			a.revoke()
			code, b := c.do(a, c.url(s.conv)+"/"+aid+"/retry-files", `{"file_ids":["`+fid+`"]}`, c.key())
			if (code != 403 && code != 404) || !c.noData(b) {
				t.Errorf("retry after losing access: %d %s, want 403/404 and no data", code, b)
			}
			if got := c.fileStates(s.key); got != "pending:0" {
				t.Errorf("the stuck record was lost or changed: %q", got)
			}
			if c.crm.n("upload") != uploadsBefore {
				t.Errorf("an agent without access reached the CRM")
			}
		})
	}
	// tenant B
	a := c.member()
	_, aid, fid := c.interrupted(a)
	c.ageAttempt(aid)
	bUser := c.w.tenantMember("B", "tenant_agent", "active")
	tidB := c.w.tenant["B"]
	contact := uuid.New()
	c.w.exec(`INSERT INTO contacts (id, tenant_id, display_name, phone_e164) VALUES ($1, $2, 'Cliente B', '+5511999990002')`, contact, tidB)
	qb := c.w.queue1["B"]
	convB := c.w.conversation(tidB, contact, &qb)
	c.w.exec(`INSERT INTO tickets (tenant_id, conversation_id, status, subject, provider, external_ticket_id, external_status, external_status_label, sync_status, last_synced_at)
		VALUES ($1, $2, 'open', '', 'k3g', $3, '1', 'Novo', 'synced', now())`, tidB, convB, c.ext())
	c.w.exec(`UPDATE conversations SET assigned_to_user_id = $2 WHERE id = $1`, convB, bUser)
	urlB := "/api/v1/tenants/" + tidB.String() + "/conversations/" + convB.String() + "/ticket/followup/" + aid
	if code, b := c.do(r9Actor{user: bUser}, urlB+"/retry-files", `{"file_ids":["`+fid+`"]}`, c.key()); code != 404 || !strings.Contains(b, "ATTEMPT_NOT_FOUND") {
		t.Errorf("tenant B retry of tenant A's stuck file: %d %s, want 404 ATTEMPT_NOT_FOUND", code, b)
	}
	if got := c.w.ownerOne(`SELECT state || ':' || send_count::text FROM ticket_external_followup_files WHERE id = $1`, fid); got != "pending:0" {
		t.Errorf("tenant A's file after tenant B's try = %q", got)
	}
}

// afterListGate holds the FIRST List call (by the retry's preparation) once it has returned: the retry has read the file as pending/0 and has not yet touched it.
type afterListGate struct {
	ticketsports.FollowupFileStore
	armed   atomic.Bool
	entered chan struct{}
	release chan struct{}
}

func (g *afterListGate) List(ctx context.Context, attemptID uuid.UUID) ([]ticketsdomain.FollowupFile, error) {
	out, err := g.FollowupFileStore.List(ctx, attemptID)
	if g.armed.CompareAndSwap(true, false) {
		g.entered <- struct{}{}
		<-g.release
	}
	return out, err
}

// Codex HIGH (second round): the retry reads the file as pending/send_count 0, and BEFORE it settles it the ORIGINAL (suspended) send commits its BeginSend. The
// recovery used to settle by state only and turned a file that is being uploaded into rejected NOT_SENT; the retry then marked it again and uploaded it twice.
// The recovery is now one UPDATE conditional on send_count = 0: it loses the race, touches nothing, and the retry refuses with 409.
func TestR9CFollowupRecoveryLosesTheRaceToABeginSendAndNeverUploadsTwice(t *testing.T) {
	c := newR9cFU(t)
	a := c.member()
	s, aid, fid := c.interrupted(a)
	c.ageAttempt(aid)
	gate := &afterListGate{FollowupFileStore: ticketsadapters.NewFollowupFileStore(c.small), entered: make(chan struct{}, 1), release: make(chan struct{})}
	c.h = c.apiWith(gate)
	rt := c.url(s.conv) + "/" + aid + "/retry-files"

	gate.armed.Store(true)
	retry := c.start(context.Background(), a, rt, `{"file_ids":["`+fid+`"]}`, c.key())
	select {
	case <-gate.entered:
	case <-time.After(20 * time.Second):
		t.Fatal("the retry never read the files")
	}
	// the original send commits its BeginSend now (what it does, in its own short session, before it uploads)
	store := ticketsadapters.NewFollowupFileStore(c.w.app)
	var begun int
	c.w.must(platformdb.WithSystemTenantSession(c.w.ctx, c.w.app, c.w.tenant["A"], func(ctx context.Context) error {
		got, err := store.BeginSend(ctx, uuid.MustParse(aid), []uuid.UUID{uuid.MustParse(fid)}, []ticketsdomain.FileState{ticketsdomain.FilePending})
		begun = len(got)
		return err
	}))
	if begun != 1 {
		t.Fatalf("setup: the original's BeginSend took %d files, want 1", begun)
	}
	close(gate.release)

	if code, b := retry.wait(t); code != 409 || !strings.Contains(b, "FILE_NOT_RETRYABLE") {
		t.Errorf("retry that lost the race: %d %s, want 409 FILE_NOT_RETRYABLE", code, b)
	}
	if got := c.fileStates(s.key); got != "pending:1" {
		t.Errorf("file after the lost race = %q, want pending:1 (still the original's, being sent)", got)
	}
	if c.crm.n("upload") != 0 {
		t.Errorf("the retry uploaded %d times, want 0 (the original owns the file)", c.crm.n("upload"))
	}
	c.nothingHeld("after the lost race")
}
