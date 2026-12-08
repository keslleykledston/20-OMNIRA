package adapters_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/servicectx/application"
	"github.com/omnira/omnira/internal/servicectx/domain"
)

// memberWith adds a member of company A whose role holds exactly the keys.
func (s *stack) memberWith(keys ...string) uuid.UUID {
	s.t.Helper()
	role, user := uuid.New(), uuid.New()
	s.exec(`INSERT INTO roles(id, tenant_id, key, name) VALUES($1,$2,$3,'custom')`, role, s.env.TenantA, "custom-"+role.String()[:8])
	for _, k := range keys {
		s.exec(`INSERT INTO role_permissions(role_id, permission_key) VALUES($1,$2)`, role, k)
	}
	s.exec(`INSERT INTO users(id, external_subject, email, status) VALUES($1,$2,$3,'active')`, user, user.String(), user.String()+"@invalid")
	s.exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) VALUES($1,$2,$3,'active')`, s.env.TenantA, user, role)
	s.t.Cleanup(func() { _, _ = s.env.Seed.Exec(context.Background(), `DELETE FROM users WHERE id=$1`, user) })
	return user
}

// ---- what the ERP answers is checked against what was asked ---------------------------------------------------------------------------------

func TestAnAnswerThatIsNotTheRecordAskedForIsNeverTrusted(t *testing.T) {
	s := newStack(t)
	integ := s.integration(s.env.TenantA)
	conv, _ := s.conversation()
	sess := s.mustOpen(s.admin, conv)
	s.erpOrder("6600", "Aberta", domain.StatusOpen, time.Now().UTC())
	rec, err := s.link(s.admin, domain.LinkInput{IntegrationID: integ, ExternalType: "service_order", ExternalID: "6600", SessionID: &sess.ID})
	if err != nil {
		t.Fatal(err)
	}
	s.gw.WrongAnswer = true // an adapter that answers with another object than the one asked for
	// linking, refreshing
	if _, err := s.link(s.admin, domain.LinkInput{IntegrationID: integ, ExternalType: "service_order", ExternalID: "6601", SessionID: &sess.ID}); !errors.Is(err, domain.ErrInvalid) {
		t.Fatalf("link: %v", err)
	}
	var refreshed *domain.ExternalRecord
	if err := s.try(s.admin, s.env.TenantA, func(ctx context.Context) (e error) {
		refreshed, e = s.svc.RefreshExternalRecord(ctx, rec.Record.ID)
		return
	}); err != nil {
		t.Fatal(err)
	}
	if refreshed.SyncState != domain.SyncError || refreshed.StatusClass != domain.StatusOpen {
		t.Fatalf("a refresh answered with another record marks the sync as an error and changes nothing else: %+v", refreshed)
	}
	// the adapter is always resolved by the company AND the integration
	s.gw.WrongAnswer = false
	found := false
	for _, pair := range s.gw.ResolvedFor {
		if pair[0] != s.env.TenantA {
			t.Errorf("the resolver was asked for another company: %v", pair)
		}
		if pair[1] == integ {
			found = true
		}
	}
	if !found {
		t.Fatal("the resolver was never asked for this integration")
	}
}

// ---- snapshots are ordered by the provider's time ------------------------------------------------------------------------------------------------

func TestSnapshotsWithoutATimeOrWithTheSameTimeNeverRollBackOrChurn(t *testing.T) {
	s := newStack(t)
	integ := s.integration(s.env.TenantA)
	conv, _ := s.conversation()
	sess := s.mustOpen(s.admin, conv)
	t0 := time.Now().UTC().Add(-time.Hour)
	s.erpOrder("5500", "Concluída", domain.StatusDone, t0)
	rec, err := s.link(s.admin, domain.LinkInput{IntegrationID: integ, ExternalType: "service_order", ExternalID: "5500", SessionID: &sess.ID})
	if err != nil {
		t.Fatal(err)
	}
	apply := func(delivery string, snap domain.Snapshot) application.UpdateResult {
		var res application.UpdateResult
		var err error
		s.env.AsSystem(t, s.env.TenantA, func(ctx context.Context) {
			res, err = s.svc.ApplyExternalUpdate(ctx, application.ExternalUpdate{IntegrationID: integ, DeliveryID: delivery, Snapshot: snap})
		})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	get := func() *domain.ExternalRecord {
		var x *domain.ExternalRecord
		s.as(s.admin, s.env.TenantA, func(ctx context.Context) { x, _ = s.svc.GetExternalRecord(ctx, rec.Record.ID) })
		return x
	}
	v0 := get().Version
	// no provider time at all: cannot be placed, never overwrites a record that has one
	if r := apply("delivery-notime-1", domain.Snapshot{ExternalType: "service_order", ExternalID: "5500", ExternalStatus: "Aberta", StatusClass: domain.StatusOpen}); r.Applied {
		t.Fatalf("a snapshot with no time was applied: %+v", r)
	}
	if x := get(); x.StatusClass != domain.StatusDone || x.Version != v0 {
		t.Fatalf("unchanged: %+v", x)
	}
	// the same time and the same content: nothing happens (no churn of the version)
	same := domain.Snapshot{ExternalType: "service_order", ExternalID: "5500", ExternalStatus: "Concluída", StatusClass: domain.StatusDone, UpdatedAt: &t0}
	if r := apply("delivery-same-001", same); r.Applied {
		t.Fatalf("the same snapshot again changed the record: %+v", r)
	}
	if x := get(); x.Version != v0 {
		t.Fatalf("no version churn: %d -> %d", v0, x.Version)
	}
	// the same time but a different content: the ERP corrected itself within the instant, and the correction wins
	fixed := same
	fixed.ExternalStatus, fixed.StatusClass = "Cancelada", domain.StatusCancelled
	if r := apply("delivery-fixed-01", fixed); !r.Applied {
		t.Fatalf("a correction at the same instant: %+v", r)
	}
	if x := get(); x.StatusClass != domain.StatusCancelled {
		t.Fatalf("corrected: %+v", x)
	}
	// a record that never had a provider time accepts the first snapshot, with or without one
	s.erpOrder("5501", "Aberta", domain.StatusOpen, t0)
	r2, err := s.link(s.admin, domain.LinkInput{IntegrationID: integ, ExternalType: "service_order", ExternalID: "5501", SessionID: &sess.ID})
	if err != nil {
		t.Fatal(err)
	}
	s.noTriggers(`UPDATE external_records SET source_updated_at = NULL WHERE id=$1`, r2.Record.ID)
	if r := apply("delivery-first-01", domain.Snapshot{ExternalType: "service_order", ExternalID: "5501", ExternalStatus: "Em andamento", StatusClass: domain.StatusInProgress}); !r.Applied {
		t.Fatalf("a record with no provider time yet takes the first snapshot: %+v", r)
	}
}

// ---- the reconciler never races the call it is reconciling ------------------------------------------------------------------------------------------

// ---- a failing outcome write leaves a request that reconciliation can settle; the same key in parallel calls the ERP once -------------------------------

// ---- Codex phase 5 ----------------------------------------------------------------------------------------------------------------------------------
