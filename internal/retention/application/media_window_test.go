package application

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/retention/domain"
)

// Owner decision (CP.02): the media window follows the policy only when the organization saved it explicitly; one rule feeds the screen and the simulation.

type memStore struct {
	policy     domain.Policy
	configured bool
	cutoffs    domain.Cutoffs
	report     json.RawMessage
}

func (m *memStore) GetPolicy(context.Context, uuid.UUID) (domain.Policy, bool, error) {
	if !m.configured {
		return domain.Defaults(), false, nil
	}
	return m.policy, true, nil
}
func (m *memStore) UpsertPolicy(_ context.Context, _, _ uuid.UUID, p domain.Policy) error {
	m.policy, m.configured = p, true
	return nil
}
func (m *memStore) Report(_ context.Context, _ uuid.UUID, c domain.Cutoffs) (json.RawMessage, error) {
	m.cutoffs = c
	return json.RawMessage(`{"media_files":{"past_retention":0}}`), nil
}
func (m *memStore) PurgeCopilot(context.Context, uuid.UUID, time.Time, int) (json.RawMessage, error) {
	return nil, errors.New("not used")
}
func (m *memStore) SaveRun(_ context.Context, _, _ uuid.UUID, kind, status string, p domain.Policy, rep json.RawMessage) (Run, error) {
	m.report = rep
	return Run{ID: uuid.New(), Kind: kind, Status: status, Report: rep}, nil
}
func (m *memStore) ListRuns(context.Context, uuid.UUID, int) ([]Run, error) { return nil, nil }
func (m *memStore) CreateHold(context.Context, uuid.UUID, uuid.UUID, string, *uuid.UUID, string) (Hold, error) {
	return Hold{}, nil
}
func (m *memStore) ReleaseHold(context.Context, uuid.UUID, uuid.UUID, uuid.UUID) (Hold, error) {
	return Hold{}, nil
}
func (m *memStore) ListHolds(context.Context, uuid.UUID, bool) ([]Hold, error) { return nil, nil }

type noAudit struct{}

func (noAudit) Event(context.Context, uuid.UUID, uuid.UUID, string, map[string]any) {}

func intp(v int) *int    { return &v }
func boolp(v bool) *bool { return &v }

func TestEffectiveMediaIsTheLegacyWindowUnlessKeyOnAndExplicit(t *testing.T) {
	for _, c := range []struct {
		name     string
		key      bool
		explicit bool
		days     int
		want     int
		source   string
	}{
		{"key off, nothing saved", false, false, 180, 60, domain.MediaSourceLegacy},
		{"key off, explicit is ignored", false, true, 365, 60, domain.MediaSourceLegacy},
		{"key on, default stored but not explicit", true, false, 180, 60, domain.MediaSourceLegacy},
		{"key on, explicit 180 (K3G)", true, true, 180, 180, domain.MediaSourcePolicy},
		{"key on, explicit 30", true, true, 30, 30, domain.MediaSourcePolicy},
	} {
		p := domain.Defaults()
		p.MediaDays, p.MediaDaysExplicit = c.days, c.explicit
		got, source, _ := domain.EffectiveMedia(c.key, p, domain.LegacyMediaDays)
		if got != c.want || source != c.source {
			t.Errorf("%s: got %d/%s, want %d/%s", c.name, got, source, c.want, c.source)
		}
	}
}

func TestUpdateMarksTheMediaPeriodExplicitOnlyWhenTheAdministratorSetsIt(t *testing.T) {
	ctx, tenant, actor := context.Background(), uuid.New(), uuid.New()
	st := &memStore{}
	svc := NewService(st, noAudit{}, false).WithMediaSweep(true, 0)

	v, err := svc.Update(ctx, tenant, actor, PolicyPatch{CopilotPrivateDays: intp(60)})
	if err != nil || v.Policy.MediaDays != 180 || v.Policy.MediaDaysExplicit || v.MediaSweep.Source != domain.MediaSourceLegacy || v.MediaSweep.EffectiveDays != 60 {
		t.Fatalf("saving another field must not make the default 180 explicit: %+v err=%v", v.MediaSweep, err)
	}
	v, err = svc.Update(ctx, tenant, actor, PolicyPatch{MediaDays: intp(180)})
	if err != nil || !v.Policy.MediaDaysExplicit || v.MediaSweep.Source != domain.MediaSourcePolicy || v.MediaSweep.EffectiveDays != 180 {
		t.Fatalf("an explicit 180 is the organization's own period: %+v err=%v", v.MediaSweep, err)
	}
	v, err = svc.Update(ctx, tenant, actor, PolicyPatch{MediaDaysExplicit: boolp(false)})
	if err != nil || v.Policy.MediaDaysExplicit || v.Policy.MediaDays != 180 || v.MediaSweep.EffectiveDays != 60 {
		t.Fatalf("inheriting again keeps the stored number but uses the default: %+v err=%v", v.MediaSweep, err)
	}
	if _, err := svc.Update(ctx, tenant, actor, PolicyPatch{MediaDays: intp(90), MediaDaysExplicit: boolp(false)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a number together with explicit=false is contradictory: %v", err)
	}
	if _, err := svc.Update(ctx, tenant, actor, PolicyPatch{MediaDays: intp(3)}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("out of range: %v", err)
	}
}

func TestSimulationCountsWithTheWindowTheSweepApplies(t *testing.T) {
	ctx, tenant, actor := context.Background(), uuid.New(), uuid.New()
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name     string
		key      bool
		explicit bool
		days     int
		want     int
	}{
		{"key on, not explicit: 60, not the displayed 180", true, false, 180, 60},
		{"key off: 60", false, true, 365, 60},
		{"key on, explicit 365", true, true, 365, 365},
	} {
		st := &memStore{configured: true, policy: domain.Defaults()}
		st.policy.MediaDays, st.policy.MediaDaysExplicit = c.days, c.explicit
		svc := NewService(st, noAudit{}, false).WithMediaSweep(c.key, 0)
		svc.now = func() time.Time { return now }
		if _, err := svc.Simulate(ctx, tenant, actor); err != nil {
			t.Fatal(err)
		}
		if want := now.Add(-time.Duration(c.want) * 24 * time.Hour); !st.cutoffs.Media.Equal(want) {
			t.Errorf("%s: media cutoff %s, want %s", c.name, st.cutoffs.Media, want)
		}
		var rep struct {
			MediaSweep MediaSweep `json:"media_sweep"`
		}
		if err := json.Unmarshal(st.report, &rep); err != nil || rep.MediaSweep.EffectiveDays != c.want {
			t.Errorf("%s: the stored report must record the window used: %s (%v)", c.name, st.report, err)
		}
	}
}
