package adapters_test

// CP.09 R9 (class 3), the Copilot's executor. A confirmed proposal used to run the WHOLE ticket service, CRM included, inside one session of the person. It now
// hands the services their short-session doors: the intent is committed before the CRM is called, nothing is held while it answers, the result is recorded in a
// system session of the proposal's tenant (so a write that happened is recorded even if the person lost access meanwhile) and the outcome the proposal gets is
// what the attempt row says, never "refused" for something that was executed.
//
// Real PostgreSQL, a pool of 2 connections, the REAL services and stores, the R9 fixture CRM. The executor is driven directly (the service around it, which
// already detaches the execution from the client, is not part of this change).

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	accountsadapters "github.com/omnira/omnira/internal/accounts/adapters"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	channeladapters "github.com/omnira/omnira/internal/channels/adapters"
	channelcrypto "github.com/omnira/omnira/internal/channels/adapters/crypto"
	copilotadapters "github.com/omnira/omnira/internal/copilot/adapters"
	copilotapp "github.com/omnira/omnira/internal/copilot/application"
	copilotdomain "github.com/omnira/omnira/internal/copilot/domain"
	mediaadapters "github.com/omnira/omnira/internal/media/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
)

type r9cX struct {
	*r9Env
	exec *copilotadapters.Executor
}

func newR9cX(t *testing.T) *r9cX {
	t.Helper()
	e := newR9Env(t)
	w, p := e.w, e.small
	cipher, err := channelcrypto.NewAESGCM([]byte(erpCipherKey))
	w.must(err)
	resolver := ticketsadapters.NewK3GTicketingRuntimeResolver(p, channeladapters.NewPostgresChannelConnectionRepository(p), channeladapters.NewPostgresCredentialStore(p, cipher)).WithNet(w.testCRMNet())
	perms := channeladapters.NewPostgresPermissionChecker(p)
	authorizer := ticketsadapters.NewConversationAuthorizer(p)
	local := ticketsadapters.NewLocalTicketStore(p)
	store, err := mediaadapters.NewFileStore(t.TempDir())
	w.must(err)
	follow := ticketsapplication.NewAddExternalTicketFollowupService(perms, authorizer, ticketsadapters.NewNoteAttemptStore(p), ticketsadapters.NewFollowupFileStore(p),
		ticketsadapters.NewFollowupMedia(p, mediaadapters.NewReader(p, store)), local, resolver, auditadapters.NewPostgresAuditEventRepository(p))
	create := ticketsapplication.NewService(perms, authorizer, ticketsadapters.NewAttemptStore(p), local, resolver).WithAccounts(accountsadapters.NewTicketAccountResolver(p))
	x := copilotadapters.NewExecutor(p, local, create, e.status, follow).WithCompanyResolver(func(context.Context, uuid.UUID, uuid.UUID, string) (string, error) { return "co-1", nil })
	return &r9cX{r9Env: e, exec: x}
}

// who: a person and the context their request carries.
type r9cWho struct {
	r9Actor
	tc *tenancydomain.TenantContext
}

func (x *r9cX) member() r9cWho {
	a := x.r9Env.member()
	tc, err := tenancydomain.NewTenantContext(x.w.tenant["A"], a.user, tenancydomain.AccessSourceDirect)
	x.w.must(err)
	return r9cWho{a, tc}
}

func (x *r9cX) hubAgent() r9cWho {
	u := x.w.hubAgent("r9c-agent")
	g := x.w.grantReply(u, "A")
	x.w.grantKeys(g, x.keys...)
	tc, err := tenancydomain.NewHubServeTenantContext(x.w.tenant["A"], u, x.w.hub, x.w.contract["A"], g, x.keys, "r9c")
	x.w.must(err)
	return r9cWho{r9Actor{user: u, acting: "hub:" + x.w.hub.String(), name: "hub", revoke: func() { x.w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, g) }}, tc}
}

func (x *r9cX) whos() []func() r9cWho { return []func() r9cWho{x.member, x.hubAgent} }

type r9cKind struct {
	name    string
	kind    copilotdomain.ProposalKind
	crmCall string
	table   string
	payload func(ext string) map[string]any
	linked  bool
}

func r9cKinds() []r9cKind {
	return []r9cKind{
		{name: "followup", kind: copilotdomain.ProposalTicketFollowup, crmCall: "note", table: "ticket_external_note_attempts", linked: true,
			payload: func(ext string) map[string]any {
				return map[string]any{"external_ticket_id": ext, "text": "registro do copiloto", "private": true}
			}},
		{name: "status", kind: copilotdomain.ProposalTicketStatus, crmCall: "status", table: "ticket_external_status_attempts", linked: true,
			payload: func(ext string) map[string]any { return map[string]any{"external_ticket_id": ext, "status_code": "5"} }},
		{name: "new_ticket", kind: copilotdomain.ProposalNewTicket, crmCall: "create", table: "ticket_external_create_attempts",
			payload: func(string) map[string]any {
				return map[string]any{"subject": "Sem internet", "description": "Cliente sem conexao"}
			}},
	}
}

type r9cRun struct {
	done chan struct{}
	out  json.RawMessage
	o    copilotapp.Outcome
	err  error
}

func (x *r9cX) env(who r9cWho, conv uuid.UUID, k r9cKind, ext string) (copilotapp.ExecEnv, string) {
	id := uuid.New()
	pl, _ := json.Marshal(k.payload(ext))
	return copilotapp.ExecEnv{
		Env:      copilotapp.Env{TenantID: x.w.tenant["A"], UserID: who.user, ConversationID: conv, CompanyID: "co-1"},
		Proposal: copilotdomain.Proposal{ID: id, Kind: k.kind, Payload: pl},
	}, "copilot:" + id.String()
}

func (x *r9cX) run(who r9cWho, env copilotapp.ExecEnv) *r9cRun {
	r := &r9cRun{done: make(chan struct{})}
	ctx := tenancydomain.WithTenantContext(context.Background(), who.tc)
	go func() {
		defer close(r.done)
		r.out, r.o, r.err = x.exec.Execute(ctx, env)
	}()
	return r
}

func (x *r9cX) wait(r *r9cRun) {
	x.t.Helper()
	select {
	case <-r.done:
	case <-time.After(20 * time.Second):
		x.t.Fatal("the execution never finished")
	}
}

func (x *r9cX) state(k r9cKind, key string) string {
	return x.attemptState(r9Path{table: k.table}, key)
}

// Nothing is held while the CRM answers; the intent is committed before the call; the outcome is "done".
func TestR9CCopilotExecutorHoldsNothingWhileTheCRMAnswers(t *testing.T) {
	x := newR9cX(t)
	for _, k := range r9cKinds() {
		for _, mk := range x.whos() {
			who := mk()
			t.Run(k.name+"/"+who.name, func(t *testing.T) {
				ext := ""
				if k.linked {
					ext = x.ext()
				}
				conv := x.conv(who.user, ext)
				env, key := x.env(who, conv, k, ext)
				before := x.crm.n(k.crmCall)
				g := x.crm.hold(k.crmCall)
				r := x.run(who, env)
				g.waitEntered(t)
				x.nothingHeld("while the CRM answers (" + k.crmCall + ")")
				if got := x.state(k, key); got != "in_flight" {
					t.Errorf("attempt while the CRM is silent = %q, want in_flight (committed before the call)", got)
				}
				g.open()
				x.wait(r)
				if r.err != nil || r.o != copilotapp.OutcomeDone {
					t.Errorf("outcome = %q err=%v, want done", r.o, r.err)
				}
				if got := x.state(k, key); got != "confirmed_success" {
					t.Errorf("attempt after the answer = %q", got)
				}
				if x.crm.n(k.crmCall) != before+1 {
					t.Errorf("CRM %s calls = %d, want 1", k.crmCall, x.crm.n(k.crmCall)-before)
				}
				x.nothingHeld("after the answer")
				x.crm.release(k.crmCall)
			})
		}
	}
}

// The person loses access WHILE the CRM answers: the write happened, so the proposal is recorded as done (never "refused"), and the CRM was written once.
func TestR9CCopilotExecutorAPersonWhoLosesAccessWhileTheCRMAnswersStillGetsTheExecutedWriteRecorded(t *testing.T) {
	x := newR9cX(t)
	for _, k := range r9cKinds() {
		for _, mk := range x.whos() {
			who := mk()
			t.Run(k.name+"/"+who.name, func(t *testing.T) {
				ext := ""
				if k.linked {
					ext = x.ext()
				}
				conv := x.conv(who.user, ext)
				env, key := x.env(who, conv, k, ext)
				before := x.crm.n(k.crmCall)
				g := x.crm.hold(k.crmCall)
				r := x.run(who, env)
				g.waitEntered(t)
				who.revoke()
				g.open()
				x.wait(r)
				if got := x.state(k, key); got != "confirmed_success" {
					t.Errorf("the executed write was not recorded: attempt = %q", got)
				}
				if r.o != copilotapp.OutcomeDone || r.err != nil {
					t.Errorf("outcome = %q err=%v: an executed write must be reported as done, not refused", r.o, r.err)
				}
				if len(r.out) > 0 && (strings.Contains(string(r.out), x.crm.srv.URL) || strings.Contains(string(r.out), erpToken)) {
					t.Errorf("the result carries the CRM's address or credential: %s", r.out)
				}
				if x.crm.n(k.crmCall) != before+1 {
					t.Errorf("CRM %s calls = %d, want 1", k.crmCall, x.crm.n(k.crmCall)-before)
				}
				x.crm.release(k.crmCall)
			})
		}
	}
}

// An uncertain answer stays uncertain (and reconcilable), also when the person lost access meanwhile; nothing is sent twice.
func TestR9CCopilotExecutorAnUncertainWriteStaysUncertainAndIsNeverSentAgain(t *testing.T) {
	x := newR9cX(t)
	for _, k := range r9cKinds() {
		t.Run(k.name, func(t *testing.T) {
			who := x.member()
			ext := ""
			if k.linked {
				ext = x.ext()
			}
			conv := x.conv(who.user, ext)
			env, key := x.env(who, conv, k, ext)
			before := x.crm.n(k.crmCall)
			x.crm.mode(k.crmCall, "hangup")
			defer x.crm.mode(k.crmCall, "")
			r := x.run(who, env)
			x.wait(r)
			if r.o != copilotapp.OutcomeUncertain {
				t.Errorf("outcome = %q err=%v, want uncertain", r.o, r.err)
			}
			if got := x.state(k, key); got != "outcome_unknown" {
				t.Errorf("attempt = %q, want outcome_unknown", got)
			}
			x.crm.mode(k.crmCall, "")
			r2 := x.run(who, env) // the same proposal again: the same key
			x.wait(r2)
			if r2.o != copilotapp.OutcomeUncertain {
				t.Errorf("the same proposal again: %q err=%v, want uncertain", r2.o, r2.err)
			}
			if x.crm.n(k.crmCall) != before+1 {
				t.Errorf("CRM %s calls = %d, want exactly 1", k.crmCall, x.crm.n(k.crmCall)-before)
			}
			x.nothingHeld("after the uncertain write")
		})
	}
}

// The result cannot be written (the process dies after the CRM answered): the attempt stays in flight, the proposal is not "done", and the same proposal
// never writes to the CRM again.
func TestR9CCopilotExecutorAWriteWhoseResultWasNotRecordedIsNeverSentAgain(t *testing.T) {
	x := newR9cX(t)
	x.w.exec(`CREATE OR REPLACE FUNCTION r9c_xfail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'r9c: the process died before recording'; END $$`)
	for _, k := range r9cKinds() {
		t.Run(k.name, func(t *testing.T) {
			who := x.member()
			ext := ""
			if k.linked {
				ext = x.ext()
			}
			conv := x.conv(who.user, ext)
			env, key := x.env(who, conv, k, ext)
			before := x.crm.n(k.crmCall)
			x.w.exec(`CREATE TRIGGER r9c_xfail BEFORE UPDATE ON ` + k.table + ` FOR EACH ROW EXECUTE FUNCTION r9c_xfail()`)
			r := x.run(who, env)
			x.wait(r)
			x.w.exec(`DROP TRIGGER r9c_xfail ON ` + k.table)
			if r.o == copilotapp.OutcomeDone {
				t.Errorf("a result that could not be recorded was reported as done")
			}
			if got := x.state(k, key); got != "in_flight" {
				t.Fatalf("attempt after the failed record = %q, want in_flight (the intent survives)", got)
			}
			r2 := x.run(who, env)
			x.wait(r2)
			if r2.o == copilotapp.OutcomeDone {
				t.Errorf("the same proposal again was reported as done while the first result is unknown")
			}
			if x.crm.n(k.crmCall) != before+1 {
				t.Errorf("CRM %s calls = %d, want exactly 1 (never a blind retry)", k.crmCall, x.crm.n(k.crmCall)-before)
			}
		})
	}
}

// Tenant isolation: a proposal of tenant B executed by a person of tenant A reaches nothing.
func TestR9CCopilotExecutorAProposalOfAnotherTenantReachesNothing(t *testing.T) {
	x := newR9cX(t)
	who := x.member()
	k := r9cKinds()[1] // status
	conv := x.conv(who.user, x.ext())
	env, key := x.env(who, conv, k, x.ext())
	env.TenantID = x.w.tenant["B"]
	tc, err := tenancydomain.NewTenantContext(x.w.tenant["B"], who.user, tenancydomain.AccessSourceDirect)
	x.w.must(err)
	before := x.crm.n("status")
	r := x.run(r9cWho{who.r9Actor, tc}, env)
	x.wait(r)
	if r.o == copilotapp.OutcomeDone {
		t.Errorf("a person of tenant A executed a proposal of tenant B: %q", r.o)
	}
	if x.crm.n("status") != before {
		t.Error("the CRM was written for a proposal of another tenant")
	}
	if n := x.w.count(`SELECT count(*) FROM ticket_external_status_attempts WHERE idempotency_key = $1`, key); n != 0 {
		t.Errorf("%d attempt rows exist for the foreign proposal", n)
	}
}
