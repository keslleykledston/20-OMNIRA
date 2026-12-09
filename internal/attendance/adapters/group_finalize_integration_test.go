package adapters_test

// GROUPCONV.2 (ADR-0062 G2, migration 000213): a WhatsApp group's conversation has no contact but is an attendance. Finalizing it closes it, keeps
// the closure record (contact NULL) and the audit, sends nothing to the group (no farewell, no protocol notice) and writes no contact memory.
// Only who may read groups reaches it: an agent without group.read gets the same 404 as an unknown id, tenant B too.

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/attendance/application"
	"github.com/omnira/omnira/internal/attendance/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// groupConversation seeds an enabled group of tenant A with an open conversation (and one copied inbound message), held by holder when given.
func (s *stack) groupConversation(holder *uuid.UUID) (conv, group uuid.UUID) {
	s.t.Helper()
	conn, group, conv := uuid.New(), uuid.New(), uuid.New()
	s.exec(`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status,capabilities)
	        VALUES($1,$2,'whatsapp','waha','unofficial',$3,'active','["text"]')`, conn, s.env.TenantA, conn.String())
	s.exec(`INSERT INTO wa_groups(id,tenant_id,channel_connection_id,provider_group_id,name,enabled) VALUES($1,$2,$3,$4,'Grupo NOC',true)`,
		group, s.env.TenantA, conn, fmt.Sprintf("120363%012d@g.us", rand.Int63n(1e12)))
	s.exec(`INSERT INTO conversations(id,tenant_id,wa_group_id,channel_connection_id,conversation_kind,title,assigned_to_user_id) VALUES($1,$2,$3,$4,'group','Grupo NOC',$5)`,
		conv, s.env.TenantA, group, conn, holder)
	s.exec(`INSERT INTO messages(tenant_id,conversation_id,channel_connection_id,direction,body,provider_message_id,status) VALUES($1,$2,$3,'inbound','caiu o link',$4,'received')`,
		s.env.TenantA, conv, conn, "g-"+conv.String())
	return conv, group
}

func (s *stack) supervisor(tenant uuid.UUID) uuid.UUID {
	s.t.Helper()
	u := uuid.New()
	s.exec(`INSERT INTO users(id, external_subject, email, status) VALUES($1,$2,$3,'active')`, u, u, u.String()+"@invalid")
	s.exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) SELECT $1,$2,id,'active' FROM roles WHERE key='tenant_supervisor' AND tenant_id IS NULL`, tenant, u)
	s.t.Cleanup(func() { _, _ = s.env.Seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, u) })
	return u
}

// memberWithoutGroups (ADR-0062 "Agentes"): the system tenant_agent holds group.read since migration 000214, so "who may not read groups" is a
// tenant custom role with the plain agent's keys minus every group.* key.
func (s *stack) memberWithoutGroups(tenant uuid.UUID) uuid.UUID {
	s.t.Helper()
	role, u := uuid.New(), uuid.New()
	s.exec(`INSERT INTO roles(id,tenant_id,key,name) VALUES($1,$2,$3,'Agente sem grupos')`, role, tenant, "agent-no-groups-"+role.String())
	s.exec(`INSERT INTO role_permissions(role_id,permission_key) SELECT $1, rp.permission_key FROM role_permissions rp JOIN roles r ON r.id=rp.role_id
	        WHERE r.tenant_id IS NULL AND r.key='tenant_agent' AND rp.permission_key NOT LIKE 'group.%'`, role)
	s.exec(`INSERT INTO users(id, external_subject, email, status) VALUES($1,$2,$3,'active')`, u, u, u.String()+"@invalid")
	s.exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) VALUES($1,$2,$3,'active')`, tenant, u, role)
	s.t.Cleanup(func() {
		_, _ = s.env.Seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, u)
		_, _ = s.env.Seed.Exec(context.Background(), `DELETE FROM roles WHERE id=$1`, role)
	})
	return u
}

func TestFinalizeAGroupConversation(t *testing.T) {
	s := newStack(t)
	s.withNotice() // the production notice wiring is installed: it must still send nothing to a group
	supervisor := s.supervisor(s.env.TenantA)
	conv, _ := s.groupConversation(&supervisor)

	finalize := func(user uuid.UUID, tenant uuid.UUID, in domain.FinalizeInput) (res application.FinalizeResult, err error) {
		s.as(user, tenant, func(ctx context.Context) { res, err = s.svc.Finalize(ctx, in) })
		return
	}

	// who may not read groups: the same answer as an unknown conversation, and nothing changes
	noGroups := s.memberWithoutGroups(s.env.TenantA)
	if _, err := finalize(noGroups, s.env.TenantA, finalizeInput(conv)); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("member without group.read: want ErrNotFound, got %v", err)
	}
	// the plain agent (group.read since 000214) sees it, but it is held by someone else: the same refusal as a private conversation
	if _, err := finalize(s.agent, s.env.TenantA, finalizeInput(conv)); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("agent, conversation held by another: want ErrForbidden, got %v", err)
	}
	if _, err := finalize(s.env.UserB, s.env.TenantB, finalizeInput(conv)); !errors.Is(err, domain.ErrNotFound) {
		t.Fatalf("tenant B: want ErrNotFound, got %v", err)
	}

	// follow-ups need a contact: refused, nothing closed
	withItems := finalizeInput(conv)
	withItems.FollowUps = []domain.FollowUpInput{{Kind: domain.KindPending, Text: "voltar ao grupo amanhã"}}
	if _, err := finalize(supervisor, s.env.TenantA, withItems); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("follow-ups on a group: want ErrInvalid, got %v", err)
	}
	if n := s.count(`SELECT count(*) FROM conversations WHERE id=$1 AND status='open'`, conv); n != 1 {
		t.Fatal("a refused finalize closed the conversation")
	}

	in := finalizeInput(conv)
	in.Farewell = "Atendimento encerrado!" // asked for, but a group is never written to in this slice
	res, err := finalize(supervisor, s.env.TenantA, in)
	if err != nil || !res.Changed || res.Closure == nil || res.Closure.ContactID != uuid.Nil || res.Farewell != domain.FarewellUnavailable {
		t.Fatalf("finalize: %+v err=%v", res, err)
	}
	if n := s.count(`SELECT count(*) FROM conversations WHERE id=$1 AND status='closed' AND closed_at IS NOT NULL`, conv); n != 1 {
		t.Fatal("not closed")
	}
	if n := s.count(`SELECT count(*) FROM conversation_closures WHERE conversation_id=$1 AND contact_id IS NULL AND summary<>''`, conv); n != 1 {
		t.Fatal("closure record missing")
	}
	if n := s.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND direction='outbound'`, conv); n != 0 {
		t.Fatalf("outbound written to a group: %d", n)
	}
	if n := s.count(`SELECT count(*) FROM follow_up_items WHERE conversation_id=$1`, conv); n != 0 {
		t.Fatalf("contact memory written: %d", n)
	}
	if n := s.count(`SELECT count(*) FROM audit_events WHERE tenant_id=$1 AND action='conversation.closed' AND resource_id=$2`, s.env.TenantA, conv); n != 1 {
		t.Fatalf("audit: %d", n)
	}

	// idempotent replay returns the same closure (read back through the contact-less row)
	again, err := finalize(supervisor, s.env.TenantA, finalizeInput(conv))
	if err != nil || again.Changed || again.Closure == nil || again.Closure.ID != res.Closure.ID || again.Closure.ContactID != uuid.Nil {
		t.Fatalf("replay: %+v err=%v", again, err)
	}

	// the contact-less closure carries the group's summary: guarded like the group conversation
	noGroupsSees, agentSees, supervisorSees := -1, -1, -1
	s.env.AsUser(t, s.env.TenantA, noGroups, func(ctx context.Context) {
		noGroupsSees = s.countIn(ctx, `SELECT count(*) FROM conversation_closures WHERE conversation_id=$1`, conv)
	})
	s.env.AsUser(t, s.env.TenantA, s.agent, func(ctx context.Context) {
		agentSees = s.countIn(ctx, `SELECT count(*) FROM conversation_closures WHERE conversation_id=$1`, conv)
	})
	s.env.AsUser(t, s.env.TenantA, supervisor, func(ctx context.Context) {
		supervisorSees = s.countIn(ctx, `SELECT count(*) FROM conversation_closures WHERE conversation_id=$1`, conv)
	})
	if noGroupsSees != 0 || agentSees != 1 || supervisorSees != 1 {
		t.Fatalf("group closure visible to no-groups=%d agent=%d supervisor=%d", noGroupsSees, agentSees, supervisorSees)
	}

	// the plain agent finalizes a group conversation they hold, like a private one
	held, _ := s.groupConversation(&s.agent)
	if res, err := finalize(s.agent, s.env.TenantA, finalizeInput(held)); err != nil || !res.Changed || res.Closure == nil {
		t.Fatalf("agent finalizing their group conversation: %+v err=%v", res, err)
	}

	// a contact-less closure for a NON-group conversation is refused by the database
	plain, _ := s.conversation(nil)
	if _, err := s.env.Seed.Exec(context.Background(), `INSERT INTO conversation_closures(tenant_id,conversation_id,contact_id,source,reason) VALUES($1,$2,NULL,'system','other')`,
		s.env.TenantA, plain); err == nil || !strings.Contains(err.Error(), "names a contact exactly when") {
		t.Fatalf("a contact-less closure of an ordinary conversation must be refused by the kind trigger: %v", err)
	}

	// every other finalize path still refuses a group conversation
	conv2, _ := s.groupConversation(nil)
	s.env.AsSystem(t, s.env.TenantA, func(ctx context.Context) {
		if _, err := s.svc.FinalizeBySystem(ctx, conv2, "sweeper"); err == nil {
			t.Fatal("system finalize of a group was accepted")
		}
	})
	if n := s.count(`SELECT count(*) FROM conversations WHERE id=$1 AND status='open'`, conv2); n != 1 {
		t.Fatal("a refused system finalize closed the group conversation")
	}
}

func (s *stack) countIn(ctx context.Context, sql string, args ...any) (n int) {
	s.t.Helper()
	if err := platformdb.QuerierFromContext(ctx, s.env.App).QueryRow(ctx, sql, args...).Scan(&n); err != nil {
		s.t.Fatal(err)
	}
	return n
}
