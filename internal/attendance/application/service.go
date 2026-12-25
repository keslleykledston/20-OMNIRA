// Package application finalizes attendances and manages what is pending or promised to a contact (ADR-0020).
package application

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/attendance/domain"
	"github.com/omnira/omnira/internal/attendance/ports"
	"github.com/omnira/omnira/internal/conversationcontrol"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// Permissions (existing keys: no migration, no change to the role matrix).
const (
	PermissionClaim  = "conversation.claim"
	PermissionManage = "conversation.manage"
)

// KindGroup is conversations.conversation_kind of a WhatsApp group's conversation (migration 000212).
const KindGroup = "group"

// Audit actions and resource types (plain strings: the shared audit domain file stays untouched).
const (
	ActionConversationClosed = "conversation.closed"
	ActionFollowUpResolved   = "followup.resolved"
	ResourceConversation     = "conversation"
	ResourceFollowUp         = "follow_up"
)

type Service struct {
	repo  ports.Repository
	authz ports.Authorizer
	audit ports.Auditor
	now   func() time.Time
	// suggester is optional (the intelligence module); nil means the AI suggestion is not offered.
	suggester ports.ClosingSuggester
	// draftAllowed bounds the paid drafts of a Hub agent (ADR-0040 phase 07); nil = no bound. It is asked AFTER the request was validated, right before the provider.
	draftAllowed func(ctx context.Context, actor uuid.UUID) bool
	// memberNotice / agentNotice queue the closing notice for the customer INSIDE the finalize transaction (before the conversation is marked closed, because a
	// closed conversation refuses outbound text). They return the state to report; a transient error aborts the whole finalize (nothing is closed, nothing queued).
	// nil = this deployment cannot send it (the state says so, finalizing still works).
	memberNotice func(ctx context.Context, conversationID uuid.UUID, text, key string) (domain.FarewellState, error)
	agentNotice  func(ctx context.Context, agent, conversationID uuid.UUID, text, key string) (domain.FarewellState, error)
	// sessionNotice, when set, tells the customer that the attendance's protocol ends (ADR-0049 addendum). nil = nobody is told.
	sessionNotice SessionNotice
	// sessionCloser, when set, closes the conversation's service session in the finalize transaction (ADR-0049). nil = the service-context module is not on.
	sessionCloser SessionCloser
	// externalNotice, when set, tells the customer the protocol ends when an external application finalizes (ADR-0048). nil = nobody is told.
	externalNotice ExternalSessionNotice
}

// SessionCloser closes (or creates and closes) the service session of a conversation that is being finalized. source says who finalized ("finalize" for a
// person, "flow" for the flow engine) and actor is that person (uuid.Nil when none). It is called INSIDE the finalize transaction, after the conversation was
// locked and closed; the installer is responsible for making its failure harmless to the finalization (a savepoint), because ending the attendance never waits
// on the optional module.
type SessionCloser func(ctx context.Context, conversationID uuid.UUID, reason string, source string, actor uuid.UUID, result string) error

// SessionNotice tells the customer, in the conversation, that the attendance's protocol ends. It is called INSIDE the finalize transaction BEFORE the conversation
// is marked closed (a closed conversation refuses outbound text), by a person (delegated=false: a member; true: a Hub agent in the Hub's write path). The installer
// makes its failure harmless (a savepoint): ending the attendance never waits on a courtesy.
type SessionNotice func(ctx context.Context, conversationID, actor uuid.UUID, delegated bool, reason domain.CloseReason)

// ExternalSessionNotice is SessionNotice for an external application that HOLDS the conversation at controlVersion: the notice is queued as that application's own
// message (the sender proves the hold at exactly that version). Same placement and the same harmlessness as SessionNotice.
type ExternalSessionNotice func(ctx context.Context, conversationID, installationID uuid.UUID, controlVersion int64, reason domain.CloseReason)

// WithExternalSessionNotice installs the hook that tells the customer the protocol ends when an application finalizes. nil keeps finalizing exactly as before.
func (s *Service) WithExternalSessionNotice(n ExternalSessionNotice) *Service {
	s.externalNotice = n
	return s
}

// WithSessionNotice installs the hook that tells the customer the protocol ends. nil keeps finalizing exactly as before.
func (s *Service) WithSessionNotice(n SessionNotice) *Service {
	s.sessionNotice = n
	return s
}

// WithSessionCloser installs the service-context hook (ADR-0049). nil keeps finalizing exactly as before.
func (s *Service) WithSessionCloser(c SessionCloser) *Service {
	s.sessionCloser = c
	return s
}

func (s *Service) closeSession(ctx context.Context, conversationID uuid.UUID, reason domain.CloseReason, source string, actor uuid.UUID, result string) {
	if s.sessionCloser == nil {
		return
	}
	_ = s.sessionCloser(ctx, conversationID, string(reason), source, actor, result)
}

// WithClosingNotice installs how the closing notice is queued: member for a tenant member finalizing, agent for a Hub agent (ADR-0040). Either may be nil.
func (s *Service) WithClosingNotice(
	member func(ctx context.Context, conversationID uuid.UUID, text, key string) (domain.FarewellState, error),
	agent func(ctx context.Context, agent, conversationID uuid.UUID, text, key string) (domain.FarewellState, error),
) *Service {
	s.memberNotice, s.agentNotice = member, agent
	return s
}

// farewellKey is the idempotency key of the closing notice: one per conversation (the contact's next message starts a NEW conversation), so a replay can never message twice.
func farewellKey(conversationID uuid.UUID) string { return "farewell-" + conversationID.String() }

// WithDraftLimit installs the per-person bound on the drafts a Hub agent asks for; allow reports (and counts) one draft.
func (s *Service) WithDraftLimit(allow func(ctx context.Context, actor uuid.UUID) bool) *Service {
	s.draftAllowed = allow
	return s
}

func NewService(repo ports.Repository, authz ports.Authorizer, audit ports.Auditor) *Service {
	return &Service{repo: repo, authz: authz, audit: audit, now: func() time.Time { return time.Now().UTC() }}
}

// WithSuggester enables the AI closing suggestion.
func (s *Service) WithSuggester(g ports.ClosingSuggester) *Service {
	s.suggester = g
	return s
}

// SuggestClosing asks the model for a DRAFT summary and follow-up items. Same authorization as finalizing (the owner, or a
// supervisor), because what it reads is the conversation the person is about to close. Read-only: it takes no lock (a model call
// is slow), stores nothing, and a finalized conversation has nothing left to suggest.
func (s *Service) SuggestClosing(ctx context.Context, conversationID uuid.UUID) (domain.ClosingSuggestion, error) {
	tc, err := actor(ctx)
	if err != nil {
		return domain.ClosingSuggestion{}, err
	}
	if s.suggester == nil {
		return domain.ClosingSuggestion{}, domain.ErrSuggestionDisabled
	}
	claim, err := s.has(ctx, tc.ActorID, PermissionClaim)
	if err != nil {
		return domain.ClosingSuggestion{}, err
	}
	manage, err := s.has(ctx, tc.ActorID, PermissionManage)
	if err != nil {
		return domain.ClosingSuggestion{}, err
	}
	if !claim && !manage {
		return domain.ClosingSuggestion{}, domain.ErrForbidden
	}
	return s.suggestFor(ctx, tc, conversationID, manage)
}

// SuggestClosingAsHubAgent is SuggestClosing for a Hub agent attending the instance (ADR-0040 phase 07): there is no role matrix to consult for someone who is not a
// member, so the route is Delegable with the key ai.assist (the text of the conversation goes to the platform's AI provider) and the handler proved conversation.read;
// like finalizing, only the person who HOLDS the conversation gets a draft (a delegate has no supervisor path).
func (s *Service) SuggestClosingAsHubAgent(ctx context.Context, conversationID uuid.UUID) (domain.ClosingSuggestion, error) {
	tc, err := actor(ctx)
	if err != nil {
		return domain.ClosingSuggestion{}, err
	}
	if tc.Source != tenancydomain.AccessSourceHubServe || tc.HubID == nil {
		return domain.ClosingSuggestion{}, domain.ErrForbidden
	}
	if s.suggester == nil {
		return domain.ClosingSuggestion{}, domain.ErrSuggestionDisabled
	}
	bound, ok := s.suggester.(ports.HolderBoundClosingSuggester)
	if !ok {
		return domain.ClosingSuggestion{}, domain.ErrSuggestionUnavailable // a suggester that cannot bind the holder is never used for a delegate
	}
	if err := s.checkDraftable(ctx, tc, conversationID, false); err != nil {
		return domain.ClosingSuggestion{}, err
	}
	if s.draftAllowed != nil && !s.draftAllowed(ctx, tc.ActorID) {
		return domain.ClosingSuggestion{}, domain.ErrDraftRateLimited // only a request that would reach the provider spends one of the person's drafts
	}
	// the clear answers above come from a read; what guarantees that the text of a conversation the person no longer holds never reaches the provider is that the
	// statement that reads the text carries the same condition
	return bound.SuggestClosingHeldBy(ctx, conversationID, tc.ActorID)
}

func (s *Service) suggestFor(ctx context.Context, tc *tenancydomain.TenantContext, conversationID uuid.UUID, supervisor bool) (domain.ClosingSuggestion, error) {
	if err := s.checkDraftable(ctx, tc, conversationID, supervisor); err != nil {
		return domain.ClosingSuggestion{}, err
	}
	return s.suggester.SuggestClosing(ctx, conversationID)
}

func (s *Service) checkDraftable(ctx context.Context, tc *tenancydomain.TenantContext, conversationID uuid.UUID, supervisor bool) error {
	facts, err := s.repo.ReadConversation(ctx, conversationID)
	if err != nil {
		return err
	}
	if facts.ContactID == nil || facts.Kind == "internal" {
		return domain.ErrNotAContact
	}
	if owner := facts.AssignedTo != nil && *facts.AssignedTo == tc.ActorID; !owner && !supervisor {
		return domain.ErrForbidden
	}
	if facts.Status == "closed" {
		return domain.ErrNothingToSuggest
	}
	return nil
}

type FinalizeResult struct {
	Closure   *domain.Closure
	FollowUps []domain.FollowUp
	// Changed is false when the conversation was already finalized (the call is idempotent and returns the original).
	Changed bool
	// Farewell is what became of the closing notice the person asked for (FarewellNotRequested when none was asked, and always on an idempotent replay).
	Farewell domain.FarewellState
}

// enforceGroupPolicy refuses finalizing the attendance of a group conversation when the company's group lifecycle policy is ON (group-operations F1). It runs in
// the request or system session the finalize already holds, right after the conversation is locked; a private conversation costs nothing. A group that was
// already finalized is not asked: the idempotent answer is not a new operation.
func enforceGroupPolicy(ctx context.Context, tenantID uuid.UUID, facts *ports.ConversationFacts) error {
	if !conversationcontrol.Applies(facts.Kind, conversationcontrol.OpFinalize) || facts.Status == "closed" {
		return nil
	}
	q := platformdb.QuerierFromContext(ctx, nil)
	if q == nil {
		return errors.New("attendance: no database session to read the group lifecycle policy")
	}
	return conversationcontrol.EnforceKind(ctx, q, tenantID, facts.Kind, conversationcontrol.OpFinalize)
}

func actor(ctx context.Context) (*tenancydomain.TenantContext, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil || tc.ActorID == uuid.Nil {
		return nil, errors.New("attendance: authenticated tenant context required")
	}
	return tc, nil
}

func (s *Service) has(ctx context.Context, user uuid.UUID, permission string) (bool, error) {
	return s.authz.Has(ctx, user, permission)
}

// Finalize ends the attendance of one conversation: closes it, closes its local tickets, records the summary and what
// remains pending or was promised. One transaction (the request's), serialized with the flow engine by the row lock.
func (s *Service) Finalize(ctx context.Context, raw domain.FinalizeInput) (FinalizeResult, error) {
	tc, err := actor(ctx)
	if err != nil {
		return FinalizeResult{}, err
	}
	in, err := raw.Normalize()
	if err != nil {
		return FinalizeResult{}, err
	}
	claim, err := s.has(ctx, tc.ActorID, PermissionClaim)
	if err != nil {
		return FinalizeResult{}, err
	}
	manage, err := s.has(ctx, tc.ActorID, PermissionManage)
	if err != nil {
		return FinalizeResult{}, err
	}
	// Baseline first: a role with neither permission learns nothing about the conversation.
	if !claim && !manage {
		return FinalizeResult{}, domain.ErrForbidden
	}
	facts, err := s.repo.LockConversation(ctx, in.ConversationID)
	if err != nil {
		return FinalizeResult{}, err
	}
	if err := enforceGroupPolicy(ctx, tc.TenantID, facts); err != nil {
		return FinalizeResult{}, err
	}
	// GROUPCONV.2 (ADR-0062 G2): a WhatsApp group's conversation has no contact but is an attendance; it is finalized by a person (RLS already let
	// only who may read groups lock it). Nothing is sent to the group and nothing is remembered about a contact; the closure and the audit stay.
	group := facts.Kind == KindGroup
	if !group && (facts.ContactID == nil || facts.Kind == "internal") {
		return FinalizeResult{}, domain.ErrNotAContact
	}
	owner := facts.AssignedTo != nil && *facts.AssignedTo == tc.ActorID
	if !owner && !manage {
		// somebody else's or an unassigned conversation: only a supervisor
		return FinalizeResult{}, domain.ErrForbidden
	}
	if facts.Status == "closed" {
		existing, err := s.repo.ClosureByConversation(ctx, in.ConversationID)
		if err != nil {
			return FinalizeResult{}, err
		}
		res := FinalizeResult{Closure: existing}
		if existing != nil {
			if res.FollowUps, err = s.repo.FollowUpsOfClosure(ctx, existing.ID); err != nil {
				return FinalizeResult{}, err
			}
		}
		return res, nil
	}
	if group && len(in.FollowUps) > 0 {
		return FinalizeResult{}, errors.Join(domain.ErrInvalid, errors.New("a group attendance has no contact to keep follow-ups for"))
	}
	for _, f := range in.FollowUps {
		if f.OwnerUserID == nil {
			continue
		}
		ok, err := s.repo.IsActiveMember(ctx, *f.OwnerUserID)
		if err != nil {
			return FinalizeResult{}, err
		}
		if !ok {
			return FinalizeResult{}, errors.Join(domain.ErrInvalid, errors.New("a follow-up owner is not an active member of this tenant"))
		}
	}
	// the protocol notice goes first: the farewell the person wrote is the last word the customer reads. A group gets neither (nothing is sent
	// to a group until the send slice): a farewell asked for is reported unavailable.
	if !group && s.sessionNotice != nil && in.WantsProtocolNotice() {
		s.sessionNotice(ctx, in.ConversationID, tc.ActorID, false, in.Reason)
	}
	farewell := domain.FarewellNotRequested
	if in.Farewell != "" {
		farewell = domain.FarewellUnavailable
		if !group && s.memberNotice != nil {
			if farewell, err = s.memberNotice(ctx, in.ConversationID, in.Farewell, farewellKey(in.ConversationID)); err != nil {
				return FinalizeResult{}, err
			}
		}
	}
	closed, kept, err := s.repo.CloseLocalTickets(ctx, in.ConversationID)
	if err != nil {
		return FinalizeResult{}, err
	}
	if err := s.repo.MarkClosed(ctx, in.ConversationID); err != nil {
		return FinalizeResult{}, err
	}
	source := domain.SourceAgent
	if !owner {
		source = domain.SourceSupervisor
	}
	by := tc.ActorID
	now := s.now()
	contact := uuid.Nil // a group's closure names no contact (the repository stores NULL)
	if facts.ContactID != nil {
		contact = *facts.ContactID
	}
	closure := &domain.Closure{
		ID: uuid.New(), TenantID: tc.TenantID, ConversationID: in.ConversationID, ContactID: contact, ClosedBy: &by,
		Source: source, Reason: in.Reason, Note: in.Note, Summary: in.Summary, SummaryTruth: in.SummaryTruth,
		LocalTicketsClosed: closed, TicketsKept: kept, CreatedAt: now,
	}
	if err := s.repo.InsertClosure(ctx, closure); err != nil {
		return FinalizeResult{}, err
	}
	s.closeSession(ctx, in.ConversationID, in.Reason, "finalize", by, in.ServiceResult)
	items := make([]domain.FollowUp, 0, len(in.FollowUps))
	for _, f := range in.FollowUps { // none for a group (refused above)
		cid := closure.ID
		items = append(items, domain.FollowUp{
			ID: uuid.New(), TenantID: tc.TenantID, ContactID: contact, ConversationID: in.ConversationID, ClosureID: &cid,
			Kind: f.Kind, Text: f.Text, OwnerUserID: f.OwnerUserID, DueAt: f.DueAt, Status: domain.StatusOpen,
			// the person listed (or confirmed) them while finalizing: that is what "agent_confirmed" means
			Truth: domain.TruthAgentConfirmed, CreatedBy: &by, CreatedAt: now,
		})
	}
	if err := s.repo.InsertFollowUps(ctx, items); err != nil {
		return FinalizeResult{}, err
	}
	s.audit.Record(ctx, ActionConversationClosed, ResourceConversation, in.ConversationID, map[string]any{
		"reason": string(in.Reason), "source": string(source), "local_tickets_closed": closed, "tickets_kept": kept, "follow_ups": len(items), "farewell": string(farewell),
	})
	return FinalizeResult{Closure: closure, FollowUps: items, Changed: true, Farewell: farewell}, nil
}

// FinalizeAsHubAgent finalizes the attendance for a Hub agent attending the instance (ADR-0040). The caller is the Hub's write path (hub/replying.Act), which
// has already authorized the agent (live grant, contract, key conversation.finalize, reply capability) and runs this in a tenant-scoped SYSTEM session with the
// conversation row locked. What stays here is the attendance rule: only the person who HOLDS the conversation closes it (a delegate has no supervisor path),
// follow-up owners must be active members of the instance, and an already finalized conversation returns its existing closure. The audit row is written by the
// caller (it names the Hub); nothing is audited here because the system session has no actor. mayNotify says whether the caller proved, in the delegated session, that
// the agent holds the key conversation.reply: only then is the closing notice for the customer queued (otherwise the state is not_permitted and the finalize goes on).
func (s *Service) FinalizeAsHubAgent(ctx context.Context, agent uuid.UUID, raw domain.FinalizeInput, mayNotify bool) (FinalizeResult, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil || tc.Source != tenancydomain.AccessSourceSystem || agent == uuid.Nil {
		return FinalizeResult{}, domain.ErrForbidden
	}
	in, err := raw.Normalize()
	if err != nil {
		return FinalizeResult{}, err
	}
	facts, err := s.repo.LockConversation(ctx, in.ConversationID)
	if err != nil {
		return FinalizeResult{}, err
	}
	if err := enforceGroupPolicy(ctx, tc.TenantID, facts); err != nil {
		return FinalizeResult{}, err
	}
	// ADR-0062 G4: a WhatsApp group's conversation is finalized by the agent who holds it, like a person's (attendance.Finalize): the caller proved
	// group.read through the hub inside this transaction. Nothing is sent to the group, nothing is remembered about a contact.
	group := facts.Kind == KindGroup
	if !group && (facts.ContactID == nil || facts.Kind == "internal") {
		return FinalizeResult{}, domain.ErrNotAContact
	}
	if facts.AssignedTo == nil || *facts.AssignedTo != agent {
		return FinalizeResult{}, domain.ErrForbidden
	}
	if facts.Status == "closed" {
		existing, err := s.repo.ClosureByConversation(ctx, in.ConversationID)
		if err != nil {
			return FinalizeResult{}, err
		}
		res := FinalizeResult{Closure: existing}
		if existing != nil {
			if res.FollowUps, err = s.repo.FollowUpsOfClosure(ctx, existing.ID); err != nil {
				return FinalizeResult{}, err
			}
		}
		return res, nil
	}
	if group && len(in.FollowUps) > 0 {
		return FinalizeResult{}, errors.Join(domain.ErrInvalid, errors.New("a group attendance has no contact to keep follow-ups for"))
	}
	for _, f := range in.FollowUps {
		if f.OwnerUserID == nil {
			continue
		}
		ok, err := s.repo.IsActiveMember(ctx, *f.OwnerUserID)
		if err != nil {
			return FinalizeResult{}, err
		}
		if !ok {
			return FinalizeResult{}, errors.Join(domain.ErrInvalid, errors.New("a follow-up owner is not an active member of this tenant"))
		}
	}
	// the protocol notice goes first (the farewell is the last word); for a Hub agent only when the key conversation.reply was proven by the caller
	if !group && s.sessionNotice != nil && mayNotify && in.WantsProtocolNotice() {
		s.sessionNotice(ctx, in.ConversationID, agent, true, in.Reason)
	}
	farewell := domain.FarewellNotRequested
	if in.Farewell != "" {
		farewell = domain.FarewellUnavailable
		if !mayNotify {
			farewell = domain.FarewellNotAllowed // the key conversation.reply is proven by the caller in the delegated session (a system session cannot see delegated keys)
		} else if !group && s.agentNotice != nil { // a group gets no farewell (unavailable), like a person's finalize
			if farewell, err = s.agentNotice(ctx, agent, in.ConversationID, in.Farewell, farewellKey(in.ConversationID)); err != nil {
				return FinalizeResult{}, err
			}
		}
	}
	closed, kept, err := s.repo.CloseLocalTickets(ctx, in.ConversationID)
	if err != nil {
		return FinalizeResult{}, err
	}
	if err := s.repo.MarkClosed(ctx, in.ConversationID); err != nil {
		return FinalizeResult{}, err
	}
	by := agent
	now := s.now()
	contact := uuid.Nil // a group's closure names no contact (the repository stores NULL)
	if facts.ContactID != nil {
		contact = *facts.ContactID
	}
	closure := &domain.Closure{
		ID: uuid.New(), TenantID: tc.TenantID, ConversationID: in.ConversationID, ContactID: contact, ClosedBy: &by,
		Source: domain.SourceAgent, Reason: in.Reason, Note: in.Note, Summary: in.Summary, SummaryTruth: in.SummaryTruth,
		LocalTicketsClosed: closed, TicketsKept: kept, CreatedAt: now,
	}
	if err := s.repo.InsertClosure(ctx, closure); err != nil {
		return FinalizeResult{}, err
	}
	s.closeSession(ctx, in.ConversationID, in.Reason, "finalize", by, in.ServiceResult)
	items := make([]domain.FollowUp, 0, len(in.FollowUps))
	for _, f := range in.FollowUps {
		cid := closure.ID
		items = append(items, domain.FollowUp{
			ID: uuid.New(), TenantID: tc.TenantID, ContactID: contact, ConversationID: in.ConversationID, ClosureID: &cid,
			Kind: f.Kind, Text: f.Text, OwnerUserID: f.OwnerUserID, DueAt: f.DueAt, Status: domain.StatusOpen,
			Truth: domain.TruthAgentConfirmed, CreatedBy: &by, CreatedAt: now,
		})
	}
	if err := s.repo.InsertFollowUps(ctx, items); err != nil {
		return FinalizeResult{}, err
	}
	return FinalizeResult{Closure: closure, FollowUps: items, Changed: true, Farewell: farewell}, nil
}

// FinalizeByExternalApp ends the attendance for an external application (ADR-0048) that HOLDS the conversation. The caller (the external write path) runs
// this in a tenant-scoped SYSTEM session with the conversation already locked by the control service, has re-checked the installation in this transaction
// and has proved the hold and the control version; what stays here is the attendance rule, the same as a person's finalize: the contact must be a customer,
// local tickets are closed and ERP-linked ones are left alone, and an already finalized conversation returns its existing closure. The closure is attributed
// to the installation (never to a user); the application's text is a short note, there is no summary and no follow-up (those are a person's confirmation).
// The service session (protocol) ends with the attendance, like a person's finalize; the customer is told the protocol number unless the application opts out
// (notifyProtocol=false, same switch as the Workspace's "Informar o número do protocolo ao cliente"; nil = tell). controlVersion is the version the application holds
// the conversation at (the notice is its own message). No farewell is sent: the application sends its own message first if it wants one.
func (s *Service) FinalizeByExternalApp(ctx context.Context, installationID uuid.UUID, conversationID uuid.UUID, reason domain.CloseReason, note string, controlVersion int64, notifyProtocol *bool) (FinalizeResult, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil || tc.Source != tenancydomain.AccessSourceSystem || installationID == uuid.Nil {
		return FinalizeResult{}, domain.ErrForbidden
	}
	in, err := domain.FinalizeInput{ConversationID: conversationID, Reason: reason, Note: note, SummaryTruth: domain.TruthAgentConfirmed}.Normalize()
	if err != nil {
		return FinalizeResult{}, err
	}
	facts, err := s.repo.LockConversation(ctx, conversationID)
	if err != nil {
		return FinalizeResult{}, err
	}
	if err := enforceGroupPolicy(ctx, tc.TenantID, facts); err != nil {
		return FinalizeResult{}, err
	}
	if facts.ContactID == nil || facts.Kind == "internal" {
		return FinalizeResult{}, domain.ErrNotAContact
	}
	if facts.Status == "closed" {
		existing, err := s.repo.ClosureByConversation(ctx, conversationID)
		return FinalizeResult{Closure: existing}, err
	}
	// the protocol notice goes before the conversation is closed (a closed conversation refuses outbound text)
	if s.externalNotice != nil && (notifyProtocol == nil || *notifyProtocol) {
		s.externalNotice(ctx, conversationID, installationID, controlVersion, in.Reason)
	}
	closed, kept, err := s.repo.CloseLocalTickets(ctx, conversationID)
	if err != nil {
		return FinalizeResult{}, err
	}
	if err := s.repo.MarkClosed(ctx, conversationID); err != nil {
		return FinalizeResult{}, err
	}
	inst := installationID
	closure := &domain.Closure{
		ID: uuid.New(), TenantID: tc.TenantID, ConversationID: conversationID, ContactID: *facts.ContactID, ClosedBy: nil, ClosedByInstallation: &inst,
		Source: domain.SourceExternalApp, Reason: in.Reason, Note: in.Note, SummaryTruth: in.SummaryTruth,
		LocalTicketsClosed: closed, TicketsKept: kept, CreatedAt: s.now(),
	}
	if err := s.repo.InsertClosure(ctx, closure); err != nil {
		return FinalizeResult{}, err
	}
	s.closeSession(ctx, conversationID, in.Reason, "api", uuid.Nil, "")
	return FinalizeResult{Closure: closure, Changed: true}, nil
}

// FinalizeBySystem ends the attendance because the CONTACT asked for it (the flow engine is the actor, with a system
// TenantContext). Same effects as an agent's finalize (conversation closed, local tickets closed, ERP and topic tickets left
// alone) but recorded with source "system", no author, reason "other" and the command in the note. Idempotent: an already
// closed conversation returns its existing closure.
func (s *Service) FinalizeBySystem(ctx context.Context, conversationID uuid.UUID, note string) (FinalizeResult, error) {
	return s.FinalizeBySystemWithReason(ctx, conversationID, domain.ReasonOther, note)
}

// FinalizeBySystemWithReason is FinalizeBySystem with the close reason chosen by the caller (ADR-0045: a flow closing an attendance whose contact
// stopped answering records no_response).
func (s *Service) FinalizeBySystemWithReason(ctx context.Context, conversationID uuid.UUID, reason domain.CloseReason, note string) (FinalizeResult, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil || tc.Source != tenancydomain.AccessSourceSystem {
		return FinalizeResult{}, domain.ErrForbidden
	}
	in, err := domain.FinalizeInput{ConversationID: conversationID, Reason: reason, Note: note, SummaryTruth: domain.TruthAgentConfirmed}.Normalize()
	if err != nil {
		return FinalizeResult{}, err
	}
	facts, err := s.repo.LockConversation(ctx, conversationID)
	if err != nil {
		return FinalizeResult{}, err
	}
	// group-operations F8/B6: the system (the flow engine) never ends the attendance of a group either: with the company's lifecycle policy ON the refusal is the group's own
	// (409 group_session_operation_not_allowed); with it OFF this is exactly what it was (a group has no contact: ErrNotAContact below)
	if err := enforceGroupPolicy(ctx, tc.TenantID, facts); err != nil {
		return FinalizeResult{}, err
	}
	if facts.ContactID == nil || facts.Kind == "internal" {
		return FinalizeResult{}, domain.ErrNotAContact
	}
	if facts.Status == "closed" {
		existing, err := s.repo.ClosureByConversation(ctx, conversationID)
		return FinalizeResult{Closure: existing}, err
	}
	closed, kept, err := s.repo.CloseLocalTickets(ctx, conversationID)
	if err != nil {
		return FinalizeResult{}, err
	}
	if err := s.repo.MarkClosed(ctx, conversationID); err != nil {
		return FinalizeResult{}, err
	}
	closure := &domain.Closure{
		ID: uuid.New(), TenantID: tc.TenantID, ConversationID: conversationID, ContactID: *facts.ContactID, ClosedBy: nil,
		Source: domain.SourceSystem, Reason: in.Reason, Note: in.Note, SummaryTruth: in.SummaryTruth,
		LocalTicketsClosed: closed, TicketsKept: kept, CreatedAt: s.now(),
	}
	if err := s.repo.InsertClosure(ctx, closure); err != nil {
		return FinalizeResult{}, err
	}
	s.closeSession(ctx, conversationID, in.Reason, "flow", uuid.Nil, "")
	return FinalizeResult{Closure: closure, Changed: true}, nil
}

// CloseForCustomer is FinalizeBySystem without the result, for callers that only need the closing (the flow engine).
func (s *Service) CloseForCustomer(ctx context.Context, conversationID uuid.UUID, note string) error {
	_, err := s.FinalizeBySystem(ctx, conversationID, note)
	return err
}

// CloseForFlow is the flow engine's closing with a reason (ADR-0045); the reason must be a valid attendance close reason.
func (s *Service) CloseForFlow(ctx context.Context, conversationID uuid.UUID, reason, note string) error {
	r := domain.CloseReason(reason)
	if !r.Valid() {
		return domain.ErrInvalid
	}
	_, err := s.FinalizeBySystemWithReason(ctx, conversationID, r, note)
	return err
}

// ClosureView is a closure with its follow-ups, for the history panel.
type ClosureView struct {
	Closure   domain.Closure
	FollowUps []domain.FollowUp
}

// History is what the next attendant (and, in ADR-0020 wave 3, the copilot) needs to know about a contact.
type History struct {
	ContactID     uuid.UUID
	Attendances   []ClosureView
	OpenFollowUps []domain.FollowUp
}

const (
	defaultHistoryLimit = 5
	maxHistoryLimit     = 20
	maxFollowUpList     = 50
)

// History of the contact of a conversation. Any active member may read it (same visibility as the Inbox); RLS scopes the
// tenant. `exclude` leaves one conversation out (the one being looked at).
func (s *Service) HistoryOfConversation(ctx context.Context, conversationID uuid.UUID, limit int) (History, error) {
	if _, err := actor(ctx); err != nil {
		return History{}, err
	}
	contactID, err := s.repo.ContactOfConversation(ctx, conversationID)
	if err != nil {
		return History{}, err
	}
	if contactID == uuid.Nil {
		return History{}, domain.ErrNotAContact
	}
	return s.HistoryOfContact(ctx, contactID, limit)
}

func (s *Service) HistoryOfContact(ctx context.Context, contactID uuid.UUID, limit int) (History, error) {
	if _, err := actor(ctx); err != nil {
		return History{}, err
	}
	if limit <= 0 {
		limit = defaultHistoryLimit
	}
	if limit > maxHistoryLimit {
		limit = maxHistoryLimit
	}
	closures, err := s.repo.ListClosures(ctx, contactID, limit)
	if err != nil {
		return History{}, err
	}
	h := History{ContactID: contactID, Attendances: make([]ClosureView, 0, len(closures))}
	for _, c := range closures {
		fu, err := s.repo.FollowUpsOfClosure(ctx, c.ID)
		if err != nil {
			return History{}, err
		}
		h.Attendances = append(h.Attendances, ClosureView{Closure: c, FollowUps: fu})
	}
	if h.OpenFollowUps, err = s.repo.ListFollowUps(ctx, contactID, domain.StatusOpen, maxFollowUpList); err != nil {
		return History{}, err
	}
	return h, nil
}

// SearchHistoryOfContact finds earlier messages of one contact. Any active member may read (same visibility as the Inbox);
// the caller supplies a contact it can already see (derived from a conversation or a topic, never from user input).
func (s *Service) SearchHistoryOfContact(ctx context.Context, contactID uuid.UUID, raw domain.SearchInput) ([]domain.HistoryHit, error) {
	if _, err := actor(ctx); err != nil {
		return nil, err
	}
	in, err := raw.Normalize()
	if err != nil {
		return nil, err
	}
	return s.repo.SearchContactMessages(ctx, contactID, in)
}

// SearchHistoryOfConversation searches the contact of a conversation, leaving that conversation out.
func (s *Service) SearchHistoryOfConversation(ctx context.Context, conversationID uuid.UUID, query string, limit int) ([]domain.HistoryHit, error) {
	if _, err := actor(ctx); err != nil {
		return nil, err
	}
	contactID, err := s.repo.ContactOfConversation(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	if contactID == uuid.Nil {
		return nil, domain.ErrNotAContact
	}
	return s.SearchHistoryOfContact(ctx, contactID, domain.SearchInput{Query: query, Limit: limit, ExcludeConversationID: &conversationID})
}

// OpenFollowUpsOfContact lists the contact's open items (dated first), at most `limit` (default and cap: 50).
func (s *Service) OpenFollowUpsOfContact(ctx context.Context, contactID uuid.UUID, limit int) ([]domain.FollowUp, error) {
	if _, err := actor(ctx); err != nil {
		return nil, err
	}
	if limit <= 0 || limit > maxFollowUpList {
		limit = maxFollowUpList
	}
	return s.repo.ListFollowUps(ctx, contactID, domain.StatusOpen, limit)
}

// ResolveFollowUp marks an open item done or dropped. Needs conversation.claim or conversation.manage.
func (s *Service) ResolveFollowUp(ctx context.Context, id uuid.UUID, raw domain.ResolveFollowUpInput) (*domain.FollowUp, error) {
	tc, err := actor(ctx)
	if err != nil {
		return nil, err
	}
	in, err := raw.Normalize()
	if err != nil {
		return nil, err
	}
	claim, err := s.has(ctx, tc.ActorID, PermissionClaim)
	if err != nil {
		return nil, err
	}
	manage, err := s.has(ctx, tc.ActorID, PermissionManage)
	if err != nil {
		return nil, err
	}
	if !claim && !manage {
		return nil, domain.ErrForbidden
	}
	return s.resolve(ctx, tc, id, in)
}

// ResolveFollowUpAsHubAgent is ResolveFollowUp for a Hub agent attending the instance (ADR-0040 phase 06). A Hub agent has no membership, so the role matrix has
// nothing to say about them: the key followup.resolve is what lets the request reach this point (the route is Delegable with it) and the database asks for it again
// (migration 117), together with attendance.history and the visibility of the contact. The audit trail names the hub the person acts for (the audit repository adds it).
func (s *Service) ResolveFollowUpAsHubAgent(ctx context.Context, id uuid.UUID, raw domain.ResolveFollowUpInput) (*domain.FollowUp, error) {
	tc, err := actor(ctx)
	if err != nil {
		return nil, err
	}
	if tc.Source != tenancydomain.AccessSourceHubServe || tc.HubID == nil {
		return nil, domain.ErrForbidden
	}
	in, err := raw.Normalize()
	if err != nil {
		return nil, err
	}
	return s.resolve(ctx, tc, id, in)
}

func (s *Service) resolve(ctx context.Context, tc *tenancydomain.TenantContext, id uuid.UUID, in domain.ResolveFollowUpInput) (*domain.FollowUp, error) {
	item, err := s.repo.LockFollowUp(ctx, id)
	if err != nil {
		return nil, err
	}
	if item.Status != domain.StatusOpen {
		return item, domain.ErrAlreadyHandled
	}
	if err := s.repo.ResolveFollowUp(ctx, id, in.Status, in.Note, tc.ActorID); err != nil {
		return nil, err
	}
	now := s.now()
	item.Status, item.ResolvedAt, item.ResolvedBy, item.ResolutionNote = in.Status, &now, &tc.ActorID, in.Note
	s.audit.Record(ctx, ActionFollowUpResolved, ResourceFollowUp, id, map[string]any{"status": string(in.Status)})
	return item, nil
}
