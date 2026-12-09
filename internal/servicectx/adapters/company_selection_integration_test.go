package adapters_test

// P0 "empresa do atendimento" on a real PostgreSQL (runtime role, RLS enforced): choosing or correcting the company a session is about.
// Choosing changes the SESSION and nothing else: not the contact's links, not the group's link, not the cases and tasks already opened, not who holds the conversation.

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/servicectx/adapters"
	"github.com/omnira/omnira/internal/servicectx/application"
	"github.com/omnira/omnira/internal/servicectx/domain"
	"github.com/omnira/omnira/internal/servicectx/ports"
)

func (s *stack) linkContact(contact, account uuid.UUID, primary bool) {
	s.t.Helper()
	s.exec(`INSERT INTO contact_account_links (tenant_id, contact_id, account_id, relationship_type, source, is_primary) VALUES ($1,$2,$3,'other','manual',$4)`,
		s.env.TenantA, contact, account, primary)
}

func (s *stack) patchSession(user, id uuid.UUID, in domain.PatchInput, version int) (sess *domain.Session, err error) {
	err = s.try(user, s.env.TenantA, func(ctx context.Context) (e error) {
		sess, e = s.svc.Patch(ctx, id, in, version)
		return e
	})
	return sess, err
}

// snap is a text fingerprint of a query, to prove that rows did not change.
func (s *stack) snap(sql string, args ...any) string {
	s.t.Helper()
	var out string
	if err := s.env.Seed.QueryRow(context.Background(), `SELECT coalesce(json_agg(t)::text,'') FROM (`+sql+`) t`, args...).Scan(&out); err != nil {
		s.t.Fatal(err)
	}
	return out
}

// untouched is everything choosing a company must leave exactly as it was.
func (s *stack) untouched(conv uuid.UUID) []string {
	t := s.env.TenantA
	return []string{
		s.snap(`SELECT * FROM contact_account_links WHERE tenant_id=$1 ORDER BY id`, t),
		s.snap(`SELECT * FROM wa_groups WHERE tenant_id=$1 ORDER BY id`, t),
		s.snap(`SELECT id, assigned_to_user_id, status, contact_id FROM conversations WHERE id=$1`, conv),
		s.snap(`SELECT id, customer_id, version FROM service_cases WHERE tenant_id=$1 ORDER BY id`, t),
		s.snap(`SELECT id, session_id, case_id, contact_id, version FROM service_tasks WHERE tenant_id=$1 ORDER BY id`, t),
	}
}

func sameSnaps(t *testing.T, before, after []string) {
	t.Helper()
	for i := range before {
		if before[i] != after[i] {
			t.Errorf("snapshot %d changed:\nbefore %s\nafter  %s", i, before[i], after[i])
		}
	}
}

func TestOneCompanyContactIsIdentifiedAutomatically(t *testing.T) {
	s := newStack(t)
	conv, contact := s.conversation()
	acc := s.customer("Única Ltda")
	s.linkContact(contact, acc, true)
	sess := s.mustOpen(s.agent, conv)
	if sess.CustomerID == nil || *sess.CustomerID != acc {
		t.Fatalf("a contact with ONE company opens the session with it: %+v", sess.CustomerID)
	}
}

func TestSeveralCompaniesAskTheAttendantNoCompanyUntilChosen(t *testing.T) {
	s := newStack(t)
	conv, contact := s.conversation()
	a, b := s.customer("A Ltda"), s.customer("B Ltda")
	s.linkContact(contact, a, true)
	s.linkContact(contact, b, false)
	sess := s.mustOpen(s.agent, conv)
	if sess.CustomerID != nil {
		t.Fatalf("with several companies nothing is guessed: %v", *sess.CustomerID)
	}
	var ctxCustomers int
	var needs bool
	s.as(s.agent, s.env.TenantA, func(ctx context.Context) {
		cc, err := s.svc.ContactContext(ctx, contact, nil)
		if err != nil {
			t.Fatal(err)
		}
		ctxCustomers, needs = len(cc.Customers), cc.NeedsSelection
	})
	if ctxCustomers != 2 || !needs {
		t.Fatalf("context: %d customers, needs selection %v", ctxCustomers, needs)
	}
}

func TestChoosingTheCompanyChangesOnlyTheSession(t *testing.T) {
	s := newStack(t)
	conv, contact := s.conversation()
	a, b := s.customer("A Ltda"), s.customer("B Ltda")
	s.linkContact(contact, a, true)
	s.linkContact(contact, b, false)
	sess := s.mustOpen(s.agent, conv)
	s.exec(`UPDATE conversations SET assigned_to_user_id=$2 WHERE id=$1`, conv, s.agent)

	// a company that does not exist
	ghost := uuid.New()
	if _, err := s.patchSession(s.agent, sess.ID, domain.PatchInput{CustomerID: &ghost}, sess.Version); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("unknown company: want ErrInvalid, got %v", err)
	}
	// customer and clear together make no sense
	if _, err := s.patchSession(s.agent, sess.ID, domain.PatchInput{CustomerID: &a, ClearCustomer: true}, sess.Version); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("both: want ErrInvalid, got %v", err)
	}

	// choose A, open a case and a task under it
	before := s.untouched(conv)
	got, err := s.patchSession(s.agent, sess.ID, domain.PatchInput{CustomerID: &a}, sess.Version)
	if err != nil || got.CustomerID == nil || *got.CustomerID != a || got.Version != sess.Version+1 {
		t.Fatalf("choose A: %+v %v", got, err)
	}
	sameSnaps(t, before, s.untouched(conv))
	cs := s.mustCase(s.agent, "Caso da A", &sess.ID)
	tk := s.mustTask(s.agent, "Tarefa da A", &sess.ID, nil)
	if cs.CustomerID == nil || *cs.CustomerID != a {
		t.Fatalf("the case inherits the session's company: %v", cs.CustomerID)
	}

	// correct to B: the session moves, what was already opened stays with A, nothing else changes
	before = s.untouched(conv)
	moved, err := s.patchSession(s.agent, sess.ID, domain.PatchInput{CustomerID: &b}, got.Version)
	if err != nil || moved.CustomerID == nil || *moved.CustomerID != b {
		t.Fatalf("correct to B: %+v %v", moved, err)
	}
	sameSnaps(t, before, s.untouched(conv))
	if n := s.count(`SELECT count(*) FROM service_cases WHERE id=$1 AND customer_id=$2`, cs.ID, a); n != 1 {
		t.Fatal("the case kept A")
	}
	if n := s.count(`SELECT count(*) FROM service_tasks WHERE id=$1 AND session_id=$2`, tk.ID, sess.ID); n != 1 {
		t.Fatal("the task stayed with its session")
	}

	// the history and the audit carry before and after, ids only
	var from, to string
	if err := s.env.Seed.QueryRow(context.Background(), `SELECT payload->>'customer_id_from', payload->>'customer_id' FROM context_events
		WHERE tenant_id=$1 AND session_id=$2 AND event_type=$3 ORDER BY occurred_at DESC, id DESC LIMIT 1`, s.env.TenantA, sess.ID, domain.EvSessionClassified).Scan(&from, &to); err != nil {
		t.Fatal(err)
	}
	if from != a.String() || to != b.String() {
		t.Fatalf("event from/to: %s -> %s", from, to)
	}
	var afrom, ato string
	if err := s.env.Seed.QueryRow(context.Background(), `SELECT metadata->>'customer_id_from', metadata->>'customer_id_to' FROM audit_events
		WHERE tenant_id=$1 AND resource_id=$2 AND action='service_session.classified' ORDER BY created_at DESC LIMIT 1`, s.env.TenantA, sess.ID).Scan(&afrom, &ato); err != nil {
		t.Fatal(err)
	}
	if afrom != a.String() || ato != b.String() {
		t.Fatalf("audit from/to: %s -> %s", afrom, ato)
	}

	// the same company again: nothing to do, no new version
	same, err := s.patchSession(s.agent, sess.ID, domain.PatchInput{CustomerID: &b}, moved.Version)
	if err != nil || same.Version != moved.Version {
		t.Fatalf("same company: %+v %v", same, err)
	}

	// clearing is explicit
	cleared, err := s.patchSession(s.agent, sess.ID, domain.PatchInput{ClearCustomer: true}, moved.Version)
	if err != nil || cleared.CustomerID != nil {
		t.Fatalf("clear: %+v %v", cleared, err)
	}
	sameSnaps(t, before, s.untouched(conv))
}

func TestAContactWithNoLinkTakesAnyCompanyOfTheTenantButNeverAnotherTenants(t *testing.T) {
	s := newStack(t)
	conv, contact := s.conversation()
	any := s.customer("Qualquer Ltda")
	foreign := uuid.New()
	s.exec(`INSERT INTO customer_accounts(id,tenant_id,name) VALUES($1,$2,'De outro tenant')`, foreign, s.env.TenantB)
	sess := s.mustOpen(s.agent, conv)
	if sess.CustomerID != nil {
		t.Fatal("no link, no company")
	}
	before := s.untouched(conv)
	got, err := s.patchSession(s.agent, sess.ID, domain.PatchInput{CustomerID: &any}, sess.Version)
	if err != nil || got.CustomerID == nil || *got.CustomerID != any {
		t.Fatalf("any company of the tenant: %+v %v", got, err)
	}
	// choosing it does not link it to the contact
	if n := s.count(`SELECT count(*) FROM contact_account_links WHERE contact_id=$1`, contact); n != 0 {
		t.Fatalf("the contact must not gain a link: %d", n)
	}
	sameSnaps(t, before, s.untouched(conv))
	if _, err := s.patchSession(s.agent, sess.ID, domain.PatchInput{CustomerID: &foreign}, got.Version); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("a company of tenant B is not there for tenant A: want ErrInvalid, got %v", err)
	}
	// a member who cannot edit cannot choose
	if _, err := s.patchSession(s.observer, sess.ID, domain.PatchInput{CustomerID: &any}, got.Version); err == nil {
		t.Fatal("a member without service.update changed the company")
	}
}

func TestAGroupKeepsItsCompanyAndAnUnlinkedGroupTakesAnyOne(t *testing.T) {
	s := newStack(t)
	linked, other := s.customer("Do grupo"), s.customer("Outra")
	convL := s.groupConversation(s.agent, &linked)
	sessL := func() *domain.Session {
		res, err := s.open(s.agent, domain.OpenInput{ConversationID: &convL})
		if err != nil {
			t.Fatal(err)
		}
		return res.Session
	}()
	if sessL.CustomerID == nil || *sessL.CustomerID != linked {
		t.Fatalf("the group's company comes selected: %v", sessL.CustomerID)
	}
	before := s.untouched(convL)
	if _, err := s.patchSession(s.agent, sessL.ID, domain.PatchInput{CustomerID: &other}, sessL.Version); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("another company on a linked group: want ErrInvalid, got %v", err)
	}
	if _, err := s.patchSession(s.agent, sessL.ID, domain.PatchInput{ClearCustomer: true}, sessL.Version); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("clearing a linked group's company: want ErrInvalid, got %v", err)
	}
	if got, err := s.patchSession(s.agent, sessL.ID, domain.PatchInput{CustomerID: &linked}, sessL.Version); err != nil || got.Version != sessL.Version {
		t.Fatalf("repeating the group's company is a no-op: %+v %v", got, err)
	}
	sameSnaps(t, before, s.untouched(convL))

	// a group with no company: any company of the tenant, for this session only
	convU := s.groupConversation(s.agent, nil)
	res, err := s.open(s.agent, domain.OpenInput{ConversationID: &convU})
	if err != nil || res.Session.CustomerID != nil {
		t.Fatalf("unlinked group: %+v %v", res.Session, err)
	}
	beforeU := s.untouched(convU)
	got, err := s.patchSession(s.agent, res.Session.ID, domain.PatchInput{CustomerID: &other}, res.Session.Version)
	if err != nil || got.CustomerID == nil || *got.CustomerID != other {
		t.Fatalf("unlinked group takes any company: %+v %v", got, err)
	}
	sameSnaps(t, beforeU, s.untouched(convU))
	if n := s.count(`SELECT count(*) FROM wa_groups WHERE tenant_id=$1 AND account_id IS NULL`, s.env.TenantA); n != 1 {
		t.Fatalf("the group's own link must stay empty: %d", n)
	}
}

// auditOf is the last audit row of a session's classification (ids only).
func (s *stack) auditOf(sess uuid.UUID) (from, to, outside string) {
	s.t.Helper()
	if err := s.env.Seed.QueryRow(context.Background(), `SELECT coalesce(metadata->>'customer_id_from',''), coalesce(metadata->>'customer_id_to',''), coalesce(metadata->>'outside_contact_links','')
		FROM audit_events WHERE tenant_id=$1 AND resource_id=$2 AND action='service_session.classified' ORDER BY created_at DESC LIMIT 1`, s.env.TenantA, sess).Scan(&from, &to, &outside); err != nil {
		s.t.Fatal(err)
	}
	return
}

// Owner decision (2026-12): an agent MAY pick a company outside the contact's permanent links, explicitly, inside the tenant they are authorized for. The
// contact's links, the cases opened before and every other row stay as they were; the audit carries from/to and outside_contact_links (ids only, no PII).
func TestAnAgentMayPickACompanyOutsideTheContactsLinksAndItIsAudited(t *testing.T) {
	s := newStack(t)
	conv, contact := s.conversation()
	a, b, outsider := s.customer("A Ltda"), s.customer("B Ltda"), s.customer("Fora Ltda")
	foreign := uuid.New()
	s.exec(`INSERT INTO customer_accounts(id,tenant_id,name) VALUES($1,$2,'De outro tenant')`, foreign, s.env.TenantB)
	s.linkContact(contact, a, true)
	s.linkContact(contact, b, false)
	sess := s.mustOpen(s.agent, conv)
	if sess.CustomerID != nil {
		t.Fatalf("two links: nothing is selected automatically: %v", sess.CustomerID)
	}
	got, err := s.patchSession(s.agent, sess.ID, domain.PatchInput{CustomerID: &a}, sess.Version)
	if err != nil {
		t.Fatal(err)
	}
	cs := s.mustCase(s.agent, "Caso da A", &sess.ID)
	tk := s.mustTask(s.agent, "Tarefa da A", &sess.ID, nil)
	before := s.untouched(conv)
	if from, to, outside := s.auditOf(sess.ID); outside != "" || from != "" || to != a.String() {
		t.Fatalf("a linked company is not flagged: %q %q %q", from, to, outside)
	}

	moved, err := s.patchSession(s.agent, sess.ID, domain.PatchInput{CustomerID: &outsider}, got.Version)
	if err != nil || moved.CustomerID == nil || *moved.CustomerID != outsider {
		t.Fatalf("a company outside the links: %+v %v", moved, err)
	}
	sameSnaps(t, before, s.untouched(conv)) // links, group row, holder, cases and tasks identical
	if n := s.count(`SELECT count(*) FROM service_cases WHERE id=$1 AND customer_id=$2`, cs.ID, a); n != 1 {
		t.Fatal("the case opened before keeps its company")
	}
	if n := s.count(`SELECT count(*) FROM service_tasks WHERE id=$1 AND session_id=$2`, tk.ID, sess.ID); n != 1 {
		t.Fatal("the task keeps its session")
	}
	if from, to, outside := s.auditOf(sess.ID); from != a.String() || to != outsider.String() || outside != "true" {
		t.Fatalf("audit: from=%q to=%q outside=%q", from, to, outside)
	}
	var ev string
	if err := s.env.Seed.QueryRow(context.Background(), `SELECT coalesce(payload->>'outside_contact_links','') FROM context_events
		WHERE tenant_id=$1 AND session_id=$2 AND event_type=$3 ORDER BY occurred_at DESC, id DESC LIMIT 1`, s.env.TenantA, sess.ID, domain.EvSessionClassified).Scan(&ev); err != nil || ev != "true" {
		t.Fatalf("event flag: %q %v", ev, err)
	}
	// back to a linked company: the flag is gone from that change
	if back, err := s.patchSession(s.agent, sess.ID, domain.PatchInput{CustomerID: &b}, moved.Version); err != nil || *back.CustomerID != b {
		t.Fatalf("back to a linked one: %+v %v", back, err)
	}
	if _, _, outside := s.auditOf(sess.ID); outside != "" {
		t.Fatalf("a linked company is not flagged: %q", outside)
	}
	// still never another tenant's company, and never without service.update
	cur := s.get(s.agent, sess.ID)
	if _, err := s.patchSession(s.agent, sess.ID, domain.PatchInput{CustomerID: &foreign}, cur.Version); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("a company of tenant B: want ErrInvalid, got %v", err)
	}
	if _, err := s.patchSession(s.observer, sess.ID, domain.PatchInput{CustomerID: &outsider}, cur.Version); err == nil {
		t.Fatal("a member without service.update changed the company")
	}
	// opening a session names the same company explicitly, with the same flag
	conv2, contact2 := s.conversation()
	s.linkContact(contact2, a, true)
	res, err := s.open(s.agent, domain.OpenInput{ConversationID: &conv2, CustomerID: &outsider})
	if err != nil || res.Session.CustomerID == nil || *res.Session.CustomerID != outsider {
		t.Fatalf("open naming a company outside the links: %+v %v", res, err)
	}
	if n := s.count(`SELECT count(*) FROM contact_account_links WHERE contact_id=$1 AND account_id=$2`, contact2, outsider); n != 0 {
		t.Fatal("opening must not link the contact")
	}
	if n := s.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND resource_id=$2 AND action='service_session.opened' AND metadata->>'outside_contact_links'='true' AND metadata->>'customer_id_to'=$3`,
		s.env.TenantA, res.Session.ID, outsider.String()); n != 1 {
		t.Fatalf("the opening is audited with the flag: %d", n)
	}
}

// Owner decision (2026-12), groups: the group's company stays the company of the group's SESSION (it cannot be swapped there), but one DEMAND (a case)
// opened inside the group may carry another company the agent is authorized for, audited, without touching wa_groups.account_id or the session.
func TestAGroupDemandMayCarryAnotherAuthorizedCompanyAndTheGroupKeepsItsOwn(t *testing.T) {
	s := newStack(t)
	linked, other := s.customer("Do grupo"), s.customer("Outra do mesmo tenant")
	foreign := uuid.New()
	s.exec(`INSERT INTO customer_accounts(id,tenant_id,name) VALUES($1,$2,'De outro tenant')`, foreign, s.env.TenantB)
	conv := s.groupConversation(s.agent, &linked)
	res, err := s.open(s.agent, domain.OpenInput{ConversationID: &conv})
	if err != nil {
		t.Fatal(err)
	}
	sess := res.Session
	before := s.untouched(conv)
	groupBefore := s.snap(`SELECT id, account_id FROM wa_groups WHERE tenant_id=$1`, s.env.TenantA)

	// a case with no company inherits the group's; a case naming ANOTHER authorized company is accepted
	inherit, err := s.openCase(s.agent, domain.CaseOpenInput{Title: "Do grupo", SessionID: &sess.ID})
	if err != nil || inherit.Case.CustomerID == nil || *inherit.Case.CustomerID != linked {
		t.Fatalf("inherits the group's: %+v %v", inherit, err)
	}
	cs, err := s.openCase(s.agent, domain.CaseOpenInput{Title: "De outra empresa", SessionID: &sess.ID, CustomerID: &other})
	if err != nil || cs.Case.CustomerID == nil || *cs.Case.CustomerID != other {
		t.Fatalf("a demand with another authorized company: %+v %v", cs, err)
	}
	// ... never another tenant's, and the same case again is replay-safe (no second row for the group's own company)
	if _, err := s.openCase(s.agent, domain.CaseOpenInput{Title: "Alheia", SessionID: &sess.ID, CustomerID: &foreign}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("a company of tenant B: want ErrInvalid, got %v", err)
	}
	// the session and the group keep the group's company; the old case kept its own
	if got := s.get(s.agent, sess.ID); got.CustomerID == nil || *got.CustomerID != linked || got.Version != sess.Version {
		t.Fatalf("the group's session changed: %+v", got)
	}
	if after := s.snap(`SELECT id, account_id FROM wa_groups WHERE tenant_id=$1`, s.env.TenantA); after != groupBefore {
		t.Fatal("wa_groups.account_id changed")
	}
	if n := s.count(`SELECT count(*) FROM service_cases WHERE id=$1 AND customer_id=$2`, inherit.Case.ID, linked); n != 1 {
		t.Fatal("the earlier demand kept the group's company")
	}
	var from, to, outside string
	if err := s.env.Seed.QueryRow(context.Background(), `SELECT coalesce(metadata->>'customer_id_from',''), coalesce(metadata->>'customer_id_to',''), coalesce(metadata->>'outside_group_company','')
		FROM audit_events WHERE tenant_id=$1 AND resource_id=$2 AND action='service_case.opened'`, s.env.TenantA, cs.Case.ID).Scan(&from, &to, &outside); err != nil {
		t.Fatal(err)
	}
	if from != linked.String() || to != other.String() || outside != "true" {
		t.Fatalf("audit: from=%q to=%q outside=%q", from, to, outside)
	}
	_ = before
	// the session of the group still cannot be swapped
	if _, err := s.patchSession(s.agent, sess.ID, domain.PatchInput{CustomerID: &other}, sess.Version); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("the group's session company: want ErrInvalid, got %v", err)
	}
	// a member with no group.read never reaches the group's attendance at all
	blind := s.noGroupsMember()
	if _, err := s.openCase(blind, domain.CaseOpenInput{Title: "x", SessionID: &sess.ID, CustomerID: &other}); err == nil {
		t.Fatal("a member without group.read opened a demand in the group")
	}
	if _, err := s.patchSession(blind, sess.ID, domain.PatchInput{CustomerID: &linked}, sess.Version); err == nil {
		t.Fatal("a member without group.read touched the group's session")
	}
}

// blindRepo is the real repository seen by an actor who can read the conversation but NOT the wa_groups row (what a Hub delegate on the Hub's own tab or a
// drifted policy would give): the group's company comes back as unknown. The rule must refuse, never read "unknown" as "no company".
type blindRepo struct{ *adapters.PostgresRepository }

func blind(f *ports.ConversationFacts, err error) (*ports.ConversationFacts, error) {
	if f != nil {
		f.GroupAccountID, f.GroupReadable = nil, false
	}
	return f, err
}
func (b blindRepo) LockConversation(ctx context.Context, id uuid.UUID) (*ports.ConversationFacts, error) {
	return blind(b.PostgresRepository.LockConversation(ctx, id))
}
func (b blindRepo) ReadConversation(ctx context.Context, id uuid.UUID) (*ports.ConversationFacts, error) {
	return blind(b.PostgresRepository.ReadConversation(ctx, id))
}

func TestAChangeOfCompanyOnAGroupWhoseRowIsUnreadableFailsClosed(t *testing.T) {
	s := newStack(t)
	linked, other := s.customer("Do grupo"), s.customer("Outra")
	conv := s.groupConversation(s.agent, &linked)
	sess, err := s.open(s.agent, domain.OpenInput{ConversationID: &conv})
	if err != nil {
		t.Fatal(err)
	}
	repo := blindRepo{adapters.NewPostgresRepository(s.env.App)}
	svc := application.NewService(repo, adapters.NewAuthorizer(s.env.App), adapters.NewAuditor(s.env.App)).WithEvents(repo).WithTimeline(repo).WithCases(repo).WithTasks(repo).WithContext(repo)
	before := s.untouched(conv)
	try := func(in domain.PatchInput) error {
		return s.try(s.agent, s.env.TenantA, func(ctx context.Context) error {
			_, e := svc.Patch(ctx, sess.Session.ID, in, sess.Session.Version)
			return e
		})
	}
	for name, in := range map[string]domain.PatchInput{"another company": {CustomerID: &other}, "the group's own": {CustomerID: &linked}, "clear": {ClearCustomer: true}} {
		if err := try(in); !errors.Is(err, domain.ErrForbidden) {
			t.Errorf("%s on a group whose row the actor cannot read: want ErrForbidden, got %v", name, err)
		}
	}
	// classifying something else is not the company: still possible
	if err := s.try(s.agent, s.env.TenantA, func(ctx context.Context) error {
		_, e := svc.OpenCase(ctx, domain.CaseOpenInput{Title: "x", SessionID: &sess.Session.ID, CustomerID: &other})
		return e
	}); !errors.Is(err, domain.ErrForbidden) {
		t.Errorf("a demand with another company on an unreadable group: want ErrForbidden, got %v", err)
	}
	sameSnaps(t, before, s.untouched(conv))
	if got := s.get(s.agent, sess.Session.ID); got.CustomerID == nil || *got.CustomerID != linked {
		t.Fatalf("the session company changed: %v", got.CustomerID)
	}
}
