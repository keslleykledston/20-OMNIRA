package application

import (
	"context"
	"errors"
	"sort"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// pollStore emulates the due query of 000230: tickets not backing off, ordered by next attempt (NULL first), at most limit.
type pollStore struct {
	mu      sync.Mutex
	tenant  map[uuid.UUID]uuid.UUID
	ext     map[uuid.UUID]string
	status  map[uuid.UUID]string
	nextAt  map[uuid.UUID]time.Time
	order   []uuid.UUID
	touched map[uuid.UUID]int
	now     time.Time
}

func newPollStore() *pollStore {
	return &pollStore{tenant: map[uuid.UUID]uuid.UUID{}, ext: map[uuid.UUID]string{}, status: map[uuid.UUID]string{}, nextAt: map[uuid.UUID]time.Time{},
		touched: map[uuid.UUID]int{}, now: time.Now().UTC()}
}

func (s *pollStore) add(tenant uuid.UUID, ext string) uuid.UUID {
	id := uuid.New()
	s.tenant[id], s.ext[id], s.status[id] = tenant, ext, "1"
	s.order = append(s.order, id)
	return id
}

func (s *pollStore) DueLinkedTickets(ctx context.Context, closed []string, minAge time.Duration, limit int) ([]ports.DueLinkedTicket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids []uuid.UUID
	for _, id := range s.order {
		if at, ok := s.nextAt[id]; !ok || !at.After(s.now) {
			ids = append(ids, id)
		}
	}
	sort.SliceStable(ids, func(i, j int) bool { return s.nextAt[ids[i]].Before(s.nextAt[ids[j]]) })
	if len(ids) > limit {
		ids = ids[:limit]
	}
	out := make([]ports.DueLinkedTicket, 0, len(ids))
	for _, id := range ids {
		out = append(out, ports.DueLinkedTicket{TenantID: s.tenant[id], TicketID: id})
	}
	return out, nil
}
func (s *pollStore) GetLinkedTicket(ctx context.Context, id uuid.UUID) (*domain.Ticket, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	p, e, st := "fake", s.ext[id], s.status[id]
	return &domain.Ticket{ID: id, Provider: &p, ExternalTicketID: &e, ExternalStatus: &st}, nil
}
func (s *pollStore) TouchSynced(ctx context.Context, id uuid.UUID, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.touched[id]++
	delete(s.nextAt, id)
	return nil
}
func (s *pollStore) MarkPollFailed(ctx context.Context, id uuid.UUID, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.nextAt[id] = s.now.Add(time.Hour)
	return nil
}
func (s *pollStore) BackOffTickets(ctx context.Context, tenantID uuid.UUID, ids []uuid.UUID, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range ids {
		if s.tenant[id] == tenantID {
			s.nextAt[id] = s.now.Add(time.Hour)
		}
	}
	return nil
}
func (s *pollStore) EnrichExternalProjection(ctx context.Context, id uuid.UUID, provider, ext, status, label string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status[id] = status
	return nil
}
func (s *pollStore) RecordExternalStatusChange(ctx context.Context, t *domain.Ticket, to, label, source string, at time.Time) error {
	return nil
}

type pollConnector struct{ fakeTicketing }

func (c *pollConnector) GetTicket(ctx context.Context, id string) (*connectors.ExternalTicket, error) {
	return &connectors.ExternalTicket{ExternalID: id, ExternalStatus: "5", ExternalStatusLabel: "Resolvido"}, nil
}

// Codex review round 2 (MEDIUM): a tenant whose session cannot be opened backs off like any failure, so its tickets never take every batch and the
// other tenant is read.
func TestPollerATenantWhoseSessionFailsDoesNotStarveAnother(t *testing.T) {
	store := newPollStore()
	broken, healthy := uuid.New(), uuid.New()
	for i := 0; i < 5; i++ {
		store.add(broken, "b")
	}
	good := store.add(healthy, "g")
	resolver := &fakeRuntimeResolver{ticketing: &pollConnector{}}
	p := NewStatusPoller(store, resolver,
		func(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) },
		func(ctx context.Context, tenant uuid.UUID, fn func(context.Context) error) error {
			if tenant == broken {
				return errors.New("could not open the tenant session")
			}
			return fn(ctx)
		})
	p.MinAge, p.Batch = 0, 5
	for i := 0; i < 3; i++ {
		p.Tick(context.Background())
	}
	if store.status[good] != "5" {
		t.Fatalf("the healthy tenant's ticket was never read behind a tenant whose session fails")
	}
}
