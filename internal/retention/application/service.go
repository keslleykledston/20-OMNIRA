package application

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/retention/domain"
)

var (
	ErrInvalid          = errors.New("retention: invalid value")
	ErrExecuteDisabled  = errors.New("retention: erasure is not enabled on this server")
	ErrNotEnforced      = errors.New("retention: enforcement is not enabled for this tenant")
	ErrNotConfirmed     = errors.New("retention: the request does not carry the explicit confirmation")
	ErrHoldNotFound     = errors.New("retention: hold not found")
	ErrHoldExists       = errors.New("retention: an active hold already covers this scope")
	ErrConversationHeld = errors.New("retention: conversation not found")
)

// ConfirmWord is what the administrator must send to erase: a click that cannot be made by accident or replayed from a stale page.
const ConfirmWord = "ERASE_COPILOT_PRIVATE_MEMORY"

type Hold struct {
	ID             uuid.UUID  `json:"id"`
	Scope          string     `json:"scope"`
	ConversationID *uuid.UUID `json:"conversation_id,omitempty"`
	Reason         string     `json:"reason"`
	CreatedBy      *uuid.UUID `json:"created_by,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	ReleasedAt     *time.Time `json:"released_at,omitempty"`
}

type Run struct {
	ID        uuid.UUID       `json:"id"`
	Kind      string          `json:"kind"`
	Status    string          `json:"status"`
	Policy    json.RawMessage `json:"policy"`
	Report    json.RawMessage `json:"report"`
	CreatedAt time.Time       `json:"created_at"`
}

// Store is the persistence port. Every call runs in the administrator's own tenant session (RLS), so a tenant never reads or changes another's.
type Store interface {
	GetPolicy(ctx context.Context, tenant uuid.UUID) (p domain.Policy, configured bool, err error)
	UpsertPolicy(ctx context.Context, tenant, actor uuid.UUID, p domain.Policy) error
	Report(ctx context.Context, tenant uuid.UUID, c domain.Cutoffs) (json.RawMessage, error)
	PurgeCopilot(ctx context.Context, tenant uuid.UUID, cutoff time.Time, batch int) (json.RawMessage, error)
	SaveRun(ctx context.Context, tenant, actor uuid.UUID, kind, status string, p domain.Policy, report json.RawMessage) (Run, error)
	ListRuns(ctx context.Context, tenant uuid.UUID, limit int) ([]Run, error)
	CreateHold(ctx context.Context, tenant, actor uuid.UUID, scope string, conversation *uuid.UUID, reason string) (Hold, error)
	ReleaseHold(ctx context.Context, tenant, actor, id uuid.UUID) (Hold, error)
	ListHolds(ctx context.Context, tenant uuid.UUID, activeOnly bool) ([]Hold, error)
}

// Auditor records an administrative event (counts and ids only, never content).
type Auditor interface {
	Event(ctx context.Context, tenant, actor uuid.UUID, action string, meta map[string]any)
}

type Service struct {
	store           Store
	audit           Auditor
	executeEnabled  bool // OMNIRA_RETENTION_EXECUTE_ENABLED: the server's own switch, off by default and never turned on by a tenant
	mediaFromPolicy bool // OMNIRA_RETENTION_MEDIA_FROM_POLICY: whether the media file sweeps take their window from the policy
	legacyMediaDays int  // the fixed window those sweeps use otherwise
	now             func() time.Time
}

// WithMediaSweep tells the screen which window the existing media file sweeps really use (so it never promises behaviour that does not exist).
func (s *Service) WithMediaSweep(fromPolicy bool, legacyDays int) *Service {
	s.mediaFromPolicy = fromPolicy
	if legacyDays > 0 {
		s.legacyMediaDays = legacyDays
	}
	return s
}

func NewService(store Store, audit Auditor, executeEnabled bool) *Service {
	return &Service{store: store, audit: audit, executeEnabled: executeEnabled, legacyMediaDays: domain.LegacyMediaDays, now: time.Now}
}

// View is what the administrator sees: the effective policy, whether the tenant ever saved one, the categories and the two switches.
type View struct {
	Policy        domain.Policy     `json:"policy"`
	Configured    bool              `json:"configured"`
	Defaults      domain.Policy     `json:"defaults"`
	Categories    []domain.Category `json:"categories"`
	ServerErasure bool              `json:"server_erasure_enabled"`
	// MediaSweep: what the existing, automatic media file sweeps really do for THIS organization today.
	MediaSweep MediaSweep `json:"media_sweep"`
	Notice     string     `json:"notice"`
}

// MediaSweep is the effective media window and where it comes from (domain.EffectiveMedia, the single rule shared with the simulation).
type MediaSweep struct {
	Source        string `json:"source"`                   // legacy_60d | policy
	EffectiveDays int    `json:"effective_days"`           // the window the sweeps apply to this organization
	AudioDays     int    `json:"audio_days"`               // an audio file that was transcribed
	AudioNoText   int    `json:"audio_untranscribed_days"` // an audio file without a finished transcript
	Why           string `json:"why"`                      // server_switch_off | no_explicit_media_days | explicit_policy
	LegacyDays    int    `json:"legacy_days"`              // the fixed window used when the policy does not apply
	FromPolicyKey bool   `json:"from_policy_enabled"`      // OMNIRA_RETENTION_MEDIA_FROM_POLICY: this server lets the sweeps read the policy
	Explicit      bool   `json:"policy_explicit"`          // the organization saved media_days on purpose
	PolicyDays    int    `json:"policy_media_days"`        // the saved (or displayed default) media_days; applies only when source = policy
}

func (s *Service) mediaSweep(p domain.Policy) MediaSweep {
	days, source, why := domain.EffectiveMedia(s.mediaFromPolicy, p, s.legacyMediaDays)
	audio, noText := domain.EffectiveAudio(days, source)
	return MediaSweep{Source: source, EffectiveDays: days, AudioDays: audio, AudioNoText: noText, Why: why, LegacyDays: s.legacyMediaDays, FromPolicyKey: s.mediaFromPolicy, Explicit: p.MediaDaysExplicit, PolicyDays: p.MediaDays}
}

const Notice = "Valores iniciais de produto, sujeitos à aprovação da política de privacidade e dos contratos aplicáveis. Esta configuração não declara conformidade com a LGPD."

func (s *Service) Get(ctx context.Context, tenant uuid.UUID) (View, error) {
	p, configured, err := s.store.GetPolicy(ctx, tenant)
	if err != nil {
		return View{}, err
	}
	cats := domain.Categories()
	for i := range cats {
		if cats[i].Key == "media_files" {
			cats[i] = domain.MediaFilesCategory(s.mediaFromPolicy, s.legacyMediaDays, p)
		}
	}
	return View{Policy: p, Configured: configured, Defaults: domain.Defaults(), Categories: cats, ServerErasure: s.executeEnabled, MediaSweep: s.mediaSweep(p), Notice: Notice}, nil
}

// PolicyPatch: only the fields present change.
type PolicyPatch struct {
	MessagesDays *int `json:"messages_days"`
	MediaDays    *int `json:"media_days"`
	// MediaDaysExplicit: true makes the saved media_days the organization's own period (the sweep may follow it); false returns to the inherited default
	// (legacy window). Sending media_days alone also makes it explicit. Sending media_days with explicit=false is contradictory (422).
	MediaDaysExplicit  *bool `json:"media_days_explicit"`
	CopilotPrivateDays *int  `json:"copilot_private_days"`
	SummariesDays      *int  `json:"summaries_days"`
	MediaAnalysisDays  *int  `json:"media_analysis_days"`
	AICacheHours       *int  `json:"ai_cache_hours"`
	AuditDays          *int  `json:"audit_days"`
	EnforcementEnabled *bool `json:"enforcement_enabled"`
}

func (s *Service) Update(ctx context.Context, tenant, actor uuid.UUID, patch PolicyPatch) (View, error) {
	before, _, err := s.store.GetPolicy(ctx, tenant)
	if err != nil {
		return View{}, err
	}
	after := before
	set := func(dst *int, v *int) {
		if v != nil {
			*dst = *v
		}
	}
	set(&after.MessagesDays, patch.MessagesDays)
	set(&after.MediaDays, patch.MediaDays)
	switch {
	case patch.MediaDaysExplicit != nil && !*patch.MediaDaysExplicit && patch.MediaDays != nil:
		return View{}, errors.Join(ErrInvalid, errors.New("media_days with media_days_explicit=false is contradictory"))
	case patch.MediaDaysExplicit != nil:
		after.MediaDaysExplicit = *patch.MediaDaysExplicit
	case patch.MediaDays != nil:
		after.MediaDaysExplicit = true
	}
	set(&after.CopilotPrivateDays, patch.CopilotPrivateDays)
	set(&after.SummariesDays, patch.SummariesDays)
	set(&after.MediaAnalysisDays, patch.MediaAnalysisDays)
	set(&after.AICacheHours, patch.AICacheHours)
	set(&after.AuditDays, patch.AuditDays)
	if patch.EnforcementEnabled != nil {
		after.EnforcementEnabled = *patch.EnforcementEnabled
	}
	if err := after.Validate(); err != nil {
		return View{}, errors.Join(ErrInvalid, err)
	}
	if err := s.store.UpsertPolicy(ctx, tenant, actor, after); err != nil {
		return View{}, err
	}
	s.audit.Event(ctx, tenant, actor, "retention.policy_updated", map[string]any{"before": before, "after": after})
	return s.Get(ctx, tenant)
}

// Simulate counts what is past retention. It deletes nothing, in any category, and records the run.
func (s *Service) Simulate(ctx context.Context, tenant, actor uuid.UUID) (Run, error) {
	p, _, err := s.store.GetPolicy(ctx, tenant)
	if err != nil {
		return Run{}, err
	}
	now := s.now()
	cuts := p.Cutoffs(now)
	// The media line counts what the SWEEP would erase, so it uses the window the sweep really applies (one rule, domain.EffectiveMedia), not the displayed policy value.
	sweep := s.mediaSweep(p)
	cuts.MediaOwn = sweep.Source == domain.MediaSourcePolicy
	cuts.Media = now.Add(-time.Duration(sweep.EffectiveDays) * 24 * time.Hour)
	rep, err := s.store.Report(ctx, tenant, cuts)
	if err != nil {
		return Run{}, err
	}
	rep = withMediaSweep(rep, sweep)
	run, err := s.store.SaveRun(ctx, tenant, actor, "simulation", "completed", p, rep)
	if err != nil {
		return Run{}, err
	}
	s.audit.Event(ctx, tenant, actor, "retention.simulated", map[string]any{"run_id": run.ID})
	return run, nil
}

// withMediaSweep records, inside the stored report, which media window the simulation used.
func withMediaSweep(rep json.RawMessage, sweep MediaSweep) json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(rep, &m) != nil || m == nil {
		return rep
	}
	b, err := json.Marshal(sweep)
	if err != nil {
		return rep
	}
	m["media_sweep"] = b
	out, err := json.Marshal(m)
	if err != nil {
		return rep
	}
	return out
}

const (
	purgeBatch      = 200
	purgeMaxBatches = 5
)

// ExecuteCopilot erases the assistant's private memory that is past retention (or whose author lost access), unless held. Refused (and recorded) unless the
// server switch AND the tenant's switch are on AND the request carries the confirmation word. Bounded per call; call again for more.
func (s *Service) ExecuteCopilot(ctx context.Context, tenant, actor uuid.UUID, confirm string) (Run, error) {
	p, _, err := s.store.GetPolicy(ctx, tenant)
	if err != nil {
		return Run{}, err
	}
	refuse := func(why string, e error) (Run, error) {
		rep, _ := json.Marshal(map[string]any{"refused": why})
		run, serr := s.store.SaveRun(ctx, tenant, actor, "execution", "refused", p, rep)
		s.audit.Event(ctx, tenant, actor, "retention.execution_refused", map[string]any{"reason": why})
		if serr != nil {
			return Run{}, serr
		}
		return run, e
	}
	switch {
	case !s.executeEnabled:
		return refuse("server_switch_off", ErrExecuteDisabled)
	case !p.EnforcementEnabled:
		return refuse("tenant_switch_off", ErrNotEnforced)
	case confirm != ConfirmWord:
		return refuse("not_confirmed", ErrNotConfirmed)
	}
	cut := p.Cutoffs(s.now()).Copilot
	var sessions, messages, proposals int64
	blocked := ""
	for i := 0; i < purgeMaxBatches; i++ {
		raw, err := s.store.PurgeCopilot(ctx, tenant, cut, purgeBatch)
		if err != nil {
			return Run{}, err
		}
		var r struct {
			Sessions, Messages, Proposals int64
			BlockedBy                     *string `json:"blocked_by"`
		}
		_ = json.Unmarshal(raw, &r)
		if r.BlockedBy != nil {
			blocked = *r.BlockedBy
		}
		sessions += r.Sessions
		messages += r.Messages
		proposals += r.Proposals
		if r.Sessions < purgeBatch {
			break
		}
	}
	rep, _ := json.Marshal(map[string]any{"copilot_private": map[string]any{"sessions_erased": sessions, "messages_erased": messages, "proposals_erased": proposals, "blocked_by": blocked}, "cutoff": cut})
	run, err := s.store.SaveRun(ctx, tenant, actor, "execution", "completed", p, rep)
	if err != nil {
		return Run{}, err
	}
	s.audit.Event(ctx, tenant, actor, "retention.executed", map[string]any{"run_id": run.ID, "sessions": sessions, "messages": messages, "proposals": proposals})
	return run, nil
}

func (s *Service) Runs(ctx context.Context, tenant uuid.UUID) ([]Run, error) {
	return s.store.ListRuns(ctx, tenant, 30)
}

func (s *Service) Holds(ctx context.Context, tenant uuid.UUID, activeOnly bool) ([]Hold, error) {
	return s.store.ListHolds(ctx, tenant, activeOnly)
}

func (s *Service) CreateHold(ctx context.Context, tenant, actor uuid.UUID, scope string, conversation *uuid.UUID, reason string) (Hold, error) {
	if (scope != "tenant" && scope != "conversation") || (scope == "tenant") != (conversation == nil) || len([]rune(reason)) < 5 || len([]rune(reason)) > 500 {
		return Hold{}, ErrInvalid
	}
	h, err := s.store.CreateHold(ctx, tenant, actor, scope, conversation, reason)
	if err != nil {
		return Hold{}, err
	}
	// the reason is the administrator's own text about a legal matter: it is stored on the hold, not copied into the audit trail
	s.audit.Event(ctx, tenant, actor, "retention.hold_created", map[string]any{"hold_id": h.ID, "scope": scope, "conversation_id": conversation})
	return h, nil
}

func (s *Service) ReleaseHold(ctx context.Context, tenant, actor, id uuid.UUID) (Hold, error) {
	h, err := s.store.ReleaseHold(ctx, tenant, actor, id)
	if err != nil {
		return Hold{}, err
	}
	s.audit.Event(ctx, tenant, actor, "retention.hold_released", map[string]any{"hold_id": id, "scope": h.Scope})
	return h, nil
}
