package adapters_test

// ADR-0061 "Demandas no grupo" on a real PostgreSQL (runtime role, RLS enforced): an agent attending a WhatsApp GROUP conversation registers,
// tracks and concludes several demands by hand, as service tasks and cases under ONE service session of the group's conversation. No ticket is
// created, nothing is sent to the group, and only who may read groups in the company (group.read on the own membership, no Hub) reaches any of it.

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"testing"

	"github.com/google/uuid"
	attendancedomain "github.com/omnira/omnira/internal/attendance/domain"
	"github.com/omnira/omnira/internal/servicectx/adapters"
	"github.com/omnira/omnira/internal/servicectx/application"
	"github.com/omnira/omnira/internal/servicectx/domain"
	"github.com/omnira/omnira/internal/servicectx/ports"
)

// groupConversation seeds an enabled WAHA group of tenant A, linked to account (when given), with an open conversation held by holder.
func (s *stack) groupConversation(holder uuid.UUID, account *uuid.UUID) uuid.UUID {
	s.t.Helper()
	conn, group, conv := uuid.New(), uuid.New(), uuid.New()
	s.exec(`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status,capabilities)
	        VALUES($1,$2,'whatsapp','waha','unofficial',$3,'active','["text"]')`, conn, s.env.TenantA, conn.String())
	s.exec(`INSERT INTO wa_groups(id,tenant_id,channel_connection_id,provider_group_id,name,enabled,account_id) VALUES($1,$2,$3,$4,'Grupo NOC',true,$5)`,
		group, s.env.TenantA, conn, fmt.Sprintf("120363%012d@g.us", rand.Int63n(1e12)), account)
	s.exec(`INSERT INTO conversations(id,tenant_id,wa_group_id,channel_connection_id,conversation_kind,title,assigned_to_user_id) VALUES($1,$2,$3,$4,'group','Grupo NOC',$5)`,
		conv, s.env.TenantA, group, conn, holder)
	return conv
}

// noGroupsMember is a custom role of tenant A with every key of the system tenant_agent except group.* (the agent holds group.read since 000211).
func (s *stack) noGroupsMember() uuid.UUID {
	s.t.Helper()
	role, u := uuid.New(), uuid.New()
	s.exec(`INSERT INTO roles(id,tenant_id,key,name) VALUES($1,$2,$3,'Agente sem grupos')`, role, s.env.TenantA, "agent-no-groups-"+role.String()[:8])
	s.exec(`INSERT INTO role_permissions(role_id,permission_key) SELECT $1, rp.permission_key FROM role_permissions rp JOIN roles r ON r.id=rp.role_id
	        WHERE r.tenant_id IS NULL AND r.key='tenant_agent' AND rp.permission_key NOT LIKE 'group.%'`, role)
	s.exec(`INSERT INTO users(id, external_subject, email, status) VALUES($1,$2,$3,'active')`, u, u, u.String()+"@invalid")
	s.exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) VALUES($1,$2,$3,'active')`, s.env.TenantA, u, role)
	s.t.Cleanup(func() { _, _ = s.env.Seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, u) })
	return u
}

// systemAgent adds another member of tenant A with the stock tenant_agent role.
func (s *stack) systemAgent() uuid.UUID {
	s.t.Helper()
	u := uuid.New()
	s.exec(`INSERT INTO users(id, external_subject, email, status) VALUES($1,$2,$3,'active')`, u, u, u.String()+"@invalid")
	s.exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) SELECT $1,$2,id,'active' FROM roles WHERE key='tenant_agent' AND tenant_id IS NULL`, s.env.TenantA, u)
	s.t.Cleanup(func() { _, _ = s.env.Seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, u) })
	return u
}

func (s *stack) customer(name string) uuid.UUID {
	s.t.Helper()
	id := uuid.New()
	s.exec(`INSERT INTO customer_accounts(id,tenant_id,name) VALUES($1,$2,$3)`, id, s.env.TenantA, name)
	return id
}

func (s *stack) tasksOf(user, tenant uuid.UUID, session uuid.UUID) (out []domain.Task, err error) {
	err = s.try(user, tenant, func(ctx context.Context) (e error) {
		out, _, e = s.svc.ListTasks(ctx, ports.TaskFilter{SessionID: &session})
		return
	})
	return out, err
}

func TestAnAgentTracksSeveralDemandsInAGroupConversation(t *testing.T) {
	s := newStack(t)
	s.announce() // the company's protocol notice is ON: a group must still be told nothing
	acc := s.customer("Cliente do grupo")
	conv := s.groupConversation(s.agent, &acc)

	// the agent (tenant_agent: group.read since 000211) opens the group's attendance, with a key
	key := "open-" + uuid.NewString()
	res, err := s.open(s.agent, domain.OpenInput{ConversationID: &conv, IdempotencyKey: key})
	if err != nil || !res.Created || res.Session == nil {
		t.Fatalf("open on a group: %+v %v", res, err)
	}
	sess := res.Session
	if sess.ContactID != nil || sess.CustomerID == nil || *sess.CustomerID != acc || sess.ConversationID == nil || *sess.ConversationID != conv {
		t.Fatalf("the group's session names no contact and the group's linked customer: %+v", sess)
	}
	// the same key again: the same session (replay); the same key with another request: refused, as for a private conversation
	if again, err := s.open(s.agent, domain.OpenInput{ConversationID: &conv, IdempotencyKey: key}); err != nil || !again.Replay || again.Session.ID != sess.ID {
		t.Fatalf("replay: %+v %v", again, err)
	}
	other := s.customer("Outro")
	if _, err := s.open(s.agent, domain.OpenInput{ConversationID: &conv, CustomerID: &other, IdempotencyKey: key}); !errors.Is(err, domain.ErrIdempotencyMismatch) {
		t.Fatalf("same key, other request: want ErrIdempotencyMismatch, got %v", err)
	}
	// opening without a key returns the one that stands
	if again, err := s.open(s.agent, domain.OpenInput{ConversationID: &conv}); err != nil || again.Created || again.Session.ID != sess.ID {
		t.Fatalf("one session per group attendance: %+v %v", again, err)
	}

	// three demands, one of them with a key that is replayed
	tkey := "task-" + uuid.NewString()
	first, err := s.createTask(s.agent, domain.TaskOpenInput{Title: "Link da filial caiu", SessionID: &sess.ID, IdempotencyKey: tkey})
	if err != nil || !first.Created || first.Task.ContactID != nil {
		t.Fatalf("task 1: %+v %v", first, err)
	}
	if again, err := s.createTask(s.agent, domain.TaskOpenInput{Title: "Link da filial caiu", SessionID: &sess.ID, IdempotencyKey: tkey}); err != nil || !again.Replay || again.Task.ID != first.Task.ID {
		t.Fatalf("task replay: %+v %v", again, err)
	}
	if _, err := s.createTask(s.agent, domain.TaskOpenInput{Title: "Outra coisa", SessionID: &sess.ID, IdempotencyKey: tkey}); !errors.Is(err, domain.ErrIdempotencyMismatch) {
		t.Fatalf("task key reused: want ErrIdempotencyMismatch, got %v", err)
	}
	second := s.mustTask(s.agent, "Trocar senha do Wi-Fi", &sess.ID, nil)
	third := s.mustTask(s.agent, "Enviar segunda via do boleto", &sess.ID, nil)
	// a group demand never names a contact (it would surface in that contact's history)
	_, contact := s.conversation()
	if _, err := s.createTask(s.agent, domain.TaskOpenInput{Title: "x", SessionID: &sess.ID, ContactID: &contact}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("a contact on a group task: want ErrInvalid, got %v", err)
	}

	// conclude one: the others stay open
	if done, err := s.act(s.agent, second.ID, application.TaskComplete, "", second.Version); err != nil || done.Status != domain.TaskDone {
		t.Fatalf("complete: %+v %v", done, err)
	}
	tasks, err := s.tasksOf(s.agent, s.env.TenantA, sess.ID)
	if err != nil || len(tasks) != 3 {
		t.Fatalf("the agent lists the three demands: %d %v", len(tasks), err)
	}
	status := map[uuid.UUID]domain.TaskStatus{}
	for _, tk := range tasks {
		status[tk.ID] = tk.Status
	}
	if status[first.Task.ID] != domain.TaskOpen || status[second.ID] != domain.TaskDone || status[third.ID] != domain.TaskOpen {
		t.Fatalf("statuses: %+v", status)
	}

	// a case from the group's session inherits the group's customer
	cs := s.mustCase(s.agent, "Instabilidade recorrente na filial", &sess.ID)
	if cs.CustomerID == nil || *cs.CustomerID != acc {
		t.Fatalf("the case inherits the group's customer: %+v", cs)
	}

	// tenant B: nothing, read or write
	if _, err := s.tasksOf(s.env.UserB, s.env.TenantB, sess.ID); err != nil {
		t.Fatalf("tenant B list: %v", err)
	} else if got, _ := s.tasksOf(s.env.UserB, s.env.TenantB, sess.ID); len(got) != 0 {
		t.Fatalf("tenant B sees %d group tasks", len(got))
	}
	errB := s.try(s.env.UserB, s.env.TenantB, func(ctx context.Context) error {
		_, err := s.svc.Open(ctx, domain.OpenInput{ConversationID: &conv})
		return err
	})
	if !errors.Is(errB, domain.ErrNotFound) {
		t.Fatalf("tenant B opening A's group: want ErrNotFound, got %v", errB)
	}
	errB = s.try(s.env.UserB, s.env.TenantB, func(ctx context.Context) error {
		_, err := s.svc.CreateTask(ctx, domain.TaskOpenInput{Title: "invasão", SessionID: &sess.ID})
		return err
	})
	if !errors.Is(errB, domain.ErrNotFound) {
		t.Fatalf("tenant B adding a task to A's group session: want ErrNotFound, got %v", errB)
	}
	errB = s.try(s.env.UserB, s.env.TenantB, func(ctx context.Context) error {
		_, err := s.svc.ActTask(ctx, third.ID, application.TaskComplete, "", third.Version)
		return err
	})
	if !errors.Is(errB, domain.ErrNotFound) {
		t.Fatalf("tenant B completing A's group task: want ErrNotFound, got %v", errB)
	}

	// a member whose role has no group.read: the same answer as an unknown id, read or write
	noGroups := s.noGroupsMember()
	if _, err := s.open(noGroups, domain.OpenInput{ConversationID: &conv}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("no group.read, open: want ErrNotFound, got %v", err)
	}
	if got, err := s.tasksOf(noGroups, s.env.TenantA, sess.ID); err != nil || len(got) != 0 {
		t.Fatalf("no group.read sees %d group tasks (%v)", len(got), err)
	}
	if _, err := s.createTask(noGroups, domain.TaskOpenInput{Title: "x", SessionID: &sess.ID}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("no group.read, task: want ErrNotFound, got %v", err)
	}
	if _, err := s.act(noGroups, third.ID, application.TaskComplete, "", third.Version); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("no group.read, complete: want ErrNotFound, got %v", err)
	}
	if _, err := s.openCase(noGroups, domain.CaseOpenInput{Title: "x", SessionID: &sess.ID}); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("no group.read, case: want ErrNotFound, got %v", err)
	}
	errRead := s.try(noGroups, s.env.TenantA, func(ctx context.Context) error {
		_, err := s.svc.GetCase(ctx, cs.ID)
		return err
	})
	if !errors.Is(errRead, domain.ErrNotFound) {
		t.Fatalf("no group.read, the group's case: want ErrNotFound, got %v", errRead)
	}

	// a revoked membership: refused like any revoked member
	revoked := s.systemAgent()
	s.exec(`UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, s.env.TenantA, revoked)
	if _, err := s.createTask(revoked, domain.TaskOpenInput{Title: "x", SessionID: &sess.ID}); err == nil {
		t.Fatal("a revoked member added a group task")
	}
	if got, _ := s.tasksOf(revoked, s.env.TenantA, sess.ID); len(got) != 0 {
		t.Fatalf("a revoked member sees %d group tasks", len(got))
	}

	// the system (a flow, a worker) never opens a group's attendance
	conv2 := s.groupConversation(s.agent, nil)
	if err := s.trySystem(s.env.TenantA, func(ctx context.Context) error {
		_, err := s.svc.Open(ctx, domain.OpenInput{ConversationID: &conv2, Source: domain.SourceFlow})
		return err
	}); !errors.Is(err, domain.ErrNotACustomerChat) {
		t.Fatalf("system open on a group: want ErrNotACustomerChat, got %v", err)
	}

	// nothing was ever written to the group, and no ticket was created
	if n := s.count(`SELECT count(*) FROM messages WHERE conversation_id IN ($1,$2) AND direction='outbound'`, conv, conv2); n != 0 {
		t.Fatalf("outbound written to a group: %d", n)
	}
	if n := s.count(`SELECT count(*) FROM tickets WHERE conversation_id IN ($1,$2)`, conv, conv2); n != 0 {
		t.Fatalf("tickets created for a group: %d", n)
	}
	if n := s.count(`SELECT count(*) FROM service_sessions WHERE conversation_id=$1`, conv); n != 1 {
		t.Fatalf("one session: %d", n)
	}
	if n := s.count(`SELECT count(*) FROM service_sessions WHERE conversation_id=$1`, conv2); n != 0 {
		t.Fatalf("the refused system open left a session: %d", n)
	}
	if n := s.count(`SELECT count(*) FROM service_tasks WHERE session_id=$1`, sess.ID); n != 3 {
		t.Fatalf("three tasks, nothing from the refused callers: %d", n)
	}
}

// Finalizing the group's conversation does to its session, tasks and case exactly what it does for a private conversation: the session closes (source
// finalize), the tasks and the case stay as they are. And the group still gets no message.
func TestFinalizingAGroupClosesItsSessionLikeAPrivateConversation(t *testing.T) {
	s := newStack(t)
	notice := s.announce()
	att := s.attendance(true).WithSessionNotice(adapters.FinalizeNotice(s.env.App, notice, s.svc))

	type outcome struct {
		session        string
		closedSource   string
		openTasks      int
		completedTasks int
		openCases      int
	}
	run := func(conv uuid.UUID) outcome {
		t.Helper()
		sess := s.mustOpen(s.agent, conv)
		a := s.mustTask(s.agent, "um", &sess.ID, nil)
		s.mustTask(s.agent, "dois", &sess.ID, nil)
		if _, err := s.act(s.agent, a.ID, application.TaskComplete, "", a.Version); err != nil {
			t.Fatal(err)
		}
		s.mustCase(s.agent, "caso", &sess.ID)
		if err := s.finalize(att, s.agent, conv, attendancedomain.ReasonResolved); err != nil {
			t.Fatalf("finalize: %v", err)
		}
		var o outcome
		rows := s.sessionsOf(conv)
		if len(rows) != 1 {
			t.Fatalf("sessions: %+v", rows)
		}
		o.session, o.closedSource = rows[0].status, rows[0].closedSource
		o.openTasks = s.count(`SELECT count(*) FROM service_tasks WHERE session_id=$1 AND status='open'`, sess.ID)
		o.completedTasks = s.count(`SELECT count(*) FROM service_tasks WHERE session_id=$1 AND status='done'`, sess.ID)
		o.openCases = s.count(`SELECT count(*) FROM service_cases WHERE origin_session_id=$1 AND status='open'`, sess.ID)
		return o
	}
	private, _ := s.conversation()
	s.assign(private, s.agent)
	want := run(private)
	group := s.groupConversation(s.agent, nil)
	if got := run(group); got != want {
		t.Fatalf("group finalize %+v differs from private finalize %+v", got, want)
	}
	if want.session != "closed" || want.closedSource != "finalize" {
		t.Fatalf("private finalize: %+v", want)
	}
	if n := s.count(`SELECT count(*) FROM conversations WHERE id=$1 AND status='closed'`, group); n != 1 {
		t.Fatal("the group conversation is closed")
	}
	if n := s.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND direction='outbound'`, group); n != 0 {
		t.Fatalf("finalizing told the group something: %d", n)
	}

	// a group attendance nobody opened a protocol for gets one when it ends, like a private one (and still no message)
	bare := s.groupConversation(s.agent, nil)
	if err := s.finalize(att, s.agent, bare, attendancedomain.ReasonResolved); err != nil {
		t.Fatal(err)
	}
	if rows := s.sessionsOf(bare); len(rows) != 1 || rows[0].status != "closed" || rows[0].openedSource != "finalize" || rows[0].closedSource != "finalize" {
		t.Fatalf("informational protocol of a group: %+v", rows)
	}
	if n := s.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND direction='outbound'`, bare); n != 0 {
		t.Fatalf("finalizing told the group something: %d", n)
	}
	// a session on a closed group conversation cannot be opened
	if _, err := s.open(s.agent, domain.OpenInput{ConversationID: &bare}); !errors.Is(err, domain.ErrConversationClosed) {
		t.Fatalf("open on a finalized group: want ErrConversationClosed, got %v", err)
	}
}

// The notice machinery itself: even asked directly (the company's switch ON, a person's own context), the opening and closing notices write nothing to a
// group, because Sender.Send answers "no channel" for a group conversation (ADR-0061 G2b: only the composer writes to a group).
func TestTheProtocolNoticeIsNeverSentToAGroup(t *testing.T) {
	s := newStack(t)
	n := s.announce()
	conv := s.groupConversation(s.agent, nil)
	sess := s.mustOpen(s.agent, conv)
	for _, closed := range []bool{false, true} {
		err := s.try(s.agent, s.env.TenantA, func(ctx context.Context) error {
			a := ports.Announcement{TenantID: s.env.TenantA, ConversationID: conv, SessionID: sess.ID, Protocol: sess.Protocol, Actor: s.agent, Mode: ports.AnnounceMember}
			if closed {
				return n.Closed(ctx, a)
			}
			return n.Opened(ctx, a)
		})
		if err != nil {
			t.Fatalf("notice (closed=%v) on a group is a silent no-send, got %v", closed, err)
		}
	}
	if c := s.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND direction='outbound'`, conv); c != 0 {
		t.Fatalf("a notice reached the group: %d", c)
	}
	if c := s.count(`SELECT count(*) FROM outbox_events WHERE tenant_id=$1 AND payload::text LIKE '%' || $2 || '%'`, s.env.TenantA, conv.String()); c != 0 {
		t.Fatalf("a send job was queued for the group: %d", c)
	}
}

// Codex MEDIUMs on the group demands: the company an administrator linked to the group is the authority for the group's session and its
// cases (a request may repeat it, never replace it), and a task named only by a group's CASE refuses a contact like one named by its session.
func TestGroupDemandsKeepTheGroupsCompanyAndNameNoContact(t *testing.T) {
	s := newStack(t)
	acc := s.customer("Cliente do grupo")
	other := s.customer("Outro cliente")
	conv := s.groupConversation(s.agent, &acc)

	if _, err := s.open(s.agent, domain.OpenInput{ConversationID: &conv, CustomerID: &other}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("another company on a linked group's session: want ErrInvalid, got %v", err)
	}
	res, err := s.open(s.agent, domain.OpenInput{ConversationID: &conv, CustomerID: &acc})
	if err != nil || !res.Created || res.Session.CustomerID == nil || *res.Session.CustomerID != acc {
		t.Fatalf("repeating the linked company: %+v %v", res, err)
	}
	sess := res.Session
	// owner decision 2026-12: a demand of the group may carry another authorized company (audited); the group's session keeps its own
	if oc, err := s.openCase(s.agent, domain.CaseOpenInput{Title: "Outra empresa", SessionID: &sess.ID, CustomerID: &other}); err != nil || oc.Case.CustomerID == nil || *oc.Case.CustomerID != other {
		t.Fatalf("another authorized company on a group's case: %+v %v", oc, err)
	}
	cs := s.mustCase(s.agent, "Instabilidade", &sess.ID)

	_, contact := s.conversation()
	if _, err := s.createTask(s.agent, domain.TaskOpenInput{Title: "só pelo caso", CaseID: &cs.ID, ContactID: &contact}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("a contact on a task named only by a group's case: want ErrInvalid, got %v", err)
	}
	if tk, err := s.createTask(s.agent, domain.TaskOpenInput{Title: "só pelo caso", CaseID: &cs.ID}); err != nil || tk.Task.ContactID != nil {
		t.Fatalf("a task of the group's case without a contact: %+v %v", tk, err)
	}

	// a group without a linked company takes a named customer, like a private conversation
	free := s.groupConversation(s.agent, nil)
	if res, err := s.open(s.agent, domain.OpenInput{ConversationID: &free, CustomerID: &other}); err != nil || res.Session.CustomerID == nil || *res.Session.CustomerID != other {
		t.Fatalf("an unlinked group with a named customer: %+v %v", res, err)
	}
}
