package adapters_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/omnira/omnira/internal/servicectx/domain"
	"github.com/omnira/omnira/internal/servicectx/ports"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

func TestGroupCasesDirectScopeAndIdempotency(t *testing.T) {
	s := newStack(t)
	mkgroup := func(tenant uuid.UUID) uuid.UUID {
		conn, group := uuid.New(), uuid.New()
		s.exec(`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status,capabilities) VALUES($1,$2,'whatsapp','waha','unofficial',$3,'active','["text"]')`, conn, tenant, conn.String())
		s.exec(`INSERT INTO wa_groups(id,tenant_id,channel_connection_id,provider_group_id,name,enabled) VALUES($1,$2,$3,$4,'Grupo',true)`, group, tenant, conn, "123456789@g.us")
		return group
	}
	g, other := mkgroup(s.env.TenantA), mkgroup(s.env.TenantB)
	g2 := mkgroup(s.env.TenantA)
	in := domain.CaseOpenInput{Title: "Falha no acesso", GroupID: &g, IdempotencyKey: "group-case-0001"}
	first, err := s.openCase(s.admin, in)
	if err != nil {
		t.Fatal(err)
	}
	replay, err := s.openCase(s.admin, in)
	if err != nil || !replay.Replay || replay.Case.ID != first.Case.ID {
		t.Fatalf("replay=%+v err=%v", replay, err)
	}
	in.GroupID = &g2
	if _, err = s.openCase(s.admin, in); !errors.Is(err, domain.ErrIdempotencyMismatch) {
		t.Fatalf("idempotency changed group: %v", err)
	}
	in.GroupID = &other
	if _, err = s.openCase(s.admin, in); err == nil {
		t.Fatal("cross-tenant group accepted")
	}
	in.GroupID = &g
	in.IdempotencyKey = "group-case-0002"
	if _, err = s.openCase(s.limited, in); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("missing group.read: %v", err)
	}
	const insertCase = `INSERT INTO service_cases (tenant_id, case_number, case_sequence, title, created_by_user_id, origin_group_id)
		VALUES ($1, 'TEST-99999', 99999, 'Caso por SQL', $2, $3)`
	err = s.try(s.limited, s.env.TenantA, func(ctx context.Context) error {
		return execInSession(ctx, insertCase, s.env.TenantA, s.limited, g)
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("SQL insert without group.read must be denied by RLS: %v", err)
	}
	err = s.try(s.admin, s.env.TenantA, func(ctx context.Context) error {
		return execInSession(ctx, insertCase, s.env.TenantA, s.admin, other)
	})
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" || pgErr.ConstraintName != "service_cases_origin_group_fk" {
		t.Fatalf("SQL insert with cross-tenant group must be denied by the FK: %v", err)
	}
	if _, err = s.openCase(s.observer, in); !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("missing service.create: %v", err)
	}
	if _, err = s.openCase(s.admin, in); err != nil {
		t.Fatal(err)
	}
	var cases []domain.Case
	if err := s.try(s.admin, s.env.TenantA, func(ctx context.Context) error {
		var e error
		cases, _, e = s.svc.ListCases(ctx, ports.CaseFilter{GroupID: &g})
		return e
	}); err != nil {
		t.Fatal(err)
	}
	if len(cases) != 2 {
		t.Fatalf("group case count=%d", len(cases))
	}
	conv, _ := s.conversation()
	sess := s.mustOpen(s.admin, conv)
	err = s.try(s.admin, s.env.TenantA, func(ctx context.Context) error {
		_, e := s.svc.LinkSessionToCase(ctx, first.Case.ID, sess.ID)
		return e
	})
	if err == nil {
		t.Fatal("group case accepted a session link")
	}
	err = s.try(s.admin, s.env.TenantA, func(ctx context.Context) error {
		return execInSession(ctx, `INSERT INTO service_case_sessions (tenant_id, case_id, session_id, relation, linked_by_user_id)
			VALUES ($1, $2, $3, 'reference', $4)`, s.env.TenantA, first.Case.ID, sess.ID, s.admin)
	})
	if !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("SQL session link to group case must be denied: %v", err)
	}
	bad := domain.CaseOpenInput{Title: "ambiguous", GroupID: &g, SessionID: &sess.ID}
	if _, err = s.openCase(s.admin, bad); err == nil {
		t.Fatal("group and session accepted together")
	}
	nilID := uuid.Nil
	bad.GroupID, bad.SessionID = &nilID, nil
	if _, err = s.openCase(s.admin, bad); err == nil {
		t.Fatal("nil group accepted")
	}
	// Even with a valid direct database session, a delegated context cannot create a group case.
	err = s.try(s.admin, s.env.TenantA, func(ctx context.Context) error {
		tc, e := tenancydomain.FromContext(ctx)
		if e != nil {
			return e
		}
		copyTC := *tc
		copyTC.Source = tenancydomain.AccessSourceHubServe
		_, e = s.svc.OpenCase(tenancydomain.WithTenantContext(ctx, &copyTC), in)
		return e
	})
	if !errors.Is(err, domain.ErrForbidden) {
		t.Fatalf("hub group origin must fail closed: %v", err)
	}
}
