// Package application implements PRODUCT.6-O2B3: the provider-neutral
// EXTERNAL STATUS MUTATION use case — a real write against the tenant's
// ERP (K3G confirmed real: PUT /api/support/tickets/{id}/status,
// PRODUCT.6-O2A3/O2B2). It reuses the exact same conversation-ownership
// authorization, active-local-ticket lookup, and existing-link
// preconditions already frozen by CreateExternalTicket (PRODUCT.6-K2) and
// RefreshTicketProjection (PRODUCT.6-O1R) — ErrForbidden,
// ErrConversationNotFound, ErrUnassigned, ErrNotAssignedToYou,
// ErrNoActiveTicket, ErrInconsistentExternalLink, ErrTicketNotLinked and
// ErrProviderMismatch are all defined in sibling files of this same
// package and are never redefined here.
package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// PermissionTicketUpdate mirrors PermissionTicketCreate/PermissionConversationManage's
// convention (permission keys checked through the role-permission matrix,
// never a role-name branch). Distinct from both ticket.create ("create a
// ticket from my own conversation") and ticket.read (tenant-wide) —
// PRODUCT.6-O2A section 7/13, migration 000049.
const PermissionTicketUpdate = "ticket.update"

var (
	ErrInvalidStatusCommand      = errors.New("tickets: tenant, conversation, actor, target status and idempotency key are required")
	ErrStatusIdempotencyMismatch = errors.New("tickets: Idempotency-Key was already used with a different request")
)

// StatusOutcome is the provider-neutral result of an
// UpdateExternalTicketStatus call. Mirrors CreateExternalTicket's Outcome
// convention: every branch that reaches a durable state returns a
// populated Result with err == nil; a Go error is reserved for failures
// that abort BEFORE any durable state could be established, or for the
// narrow crash windows where a provider-confirmed fact could not itself be
// made durable.
type StatusOutcome string

const (
	// OutcomeStatusUpdated: this call performed the provider PUT, it
	// succeeded, its returned identity/status were validated, and the
	// local projection was enriched and marked synced.
	OutcomeStatusUpdated StatusOutcome = "updated"
	// OutcomeStatusReplaySuccess: a prior call already confirmed this exact
	// (tenant, idempotency key) mutation; this call made no provider call.
	// Covers both an already-fully-synced replay and a projection-only
	// recovery from the attempt's own durable confirmed snapshot.
	OutcomeStatusReplaySuccess StatusOutcome = "replay_success"
	// OutcomeStatusReconciledSuccess: the mutation's outcome was ambiguous
	// (transport failure, 5xx/429, malformed 2xx, or a returned identity/
	// status mismatch), and exactly one GetTicket confirmed the provider's
	// current status matches the originally requested target.
	OutcomeStatusReconciledSuccess StatusOutcome = "reconciled_success"
	// OutcomeStatusDefinitiveFailure: the provider definitively rejected
	// the mutation (validation/unauthorized) — this call's own PUT, or a
	// prior confirmed_failure attempt being replayed. No lifecycle change
	// occurred.
	OutcomeStatusDefinitiveFailure StatusOutcome = "definitive_failure"
	// OutcomeStatusReconciliationRequired: the write outcome is not safely
	// resolvable automatically — covers an in-flight replay, an ambiguous
	// write whose reconciliation GetTicket disagreed or failed, a
	// cross-key block by another unresolved operation, and the narrow
	// crash windows where a provider-confirmed fact or a local write could
	// not be made durable. No automatic provider retry ever happens here.
	OutcomeStatusReconciliationRequired StatusOutcome = "reconciliation_required"
)

// UpdateExternalTicketStatusCommand is the provider-neutral V1 status
// mutation intent. TargetStatus is an OPAQUE provider-neutral code
// (PRODUCT.6-O2A3/O2B2's ExternalStatusTarget.Code) — this service never
// encodes K3G-specific "1".."6" validation; the connector/adapter owns
// that.
type UpdateExternalTicketStatusCommand struct {
	TenantID       uuid.UUID
	ConversationID uuid.UUID
	ActorUserID    uuid.UUID
	TargetStatus   string
	IdempotencyKey string
	// ExpectedExternalTicketID (optional): see AddFollowupCommand; a mismatch is ErrActiveTicketChanged and nothing is sent.
	ExpectedExternalTicketID string
	// ServiceCaseID (optional): the demand whose ticket is meant (a group has one per demand); nil = the conversation's active ticket.
	ServiceCaseID *uuid.UUID
}

// StatusResult is returned for every non-error outcome.
type StatusResult struct {
	Outcome             StatusOutcome
	AttemptID           uuid.UUID
	AttemptState        ticketsdomain.AttemptState
	LocalTicketID       uuid.UUID
	Provider            string
	ExternalTicketID    string
	ExternalStatus      string
	ExternalStatusLabel string
	SyncStatus          string
	LastSyncedAt        *time.Time
	// Replayed is true for every outcome except a fresh OutcomeStatusUpdated
	// — mirrors CreateExternalTicket's Result.Replayed intent (did THIS
	// call's own PUT produce this result, or did it recover a prior one).
	Replayed bool
	// Reconciled is true only when the success was recovered via the
	// ambiguous-write GetTicket path (OutcomeStatusReconciledSuccess).
	Reconciled bool
	// FailureCode is set only for OutcomeStatusDefinitiveFailure, taken
	// from connectors.TicketingErrorCodeOf — never fabricated.
	FailureCode connectors.TicketingErrorCode
	// Severe marks the narrow crash window where a provider-confirmed fact
	// (success or ambiguity) could not itself be made durable — mirrors
	// CreateExternalTicket's Result.Severe.
	Severe bool
	// InProgress: OutcomeStatusReconciliationRequired because the same key is STILL in flight and young (it may be running in another request): the HTTP
	// layer answers 409 "in progress" rather than "reconciliation required".
	InProgress bool
	// Superseded: the CRM applied this change but a LATER confirmed change of the same ticket already owns the local status, so this projection was discarded (logged).
	Superseded bool
}

// UpdateExternalTicketStatusService implements PRODUCT.6-O2B3. It never
// imports a concrete adapter or K3G wire type — only internal/tickets/ports
// and internal/tool/connectors' provider-neutral ticketing boundary.
type UpdateExternalTicketStatusService struct {
	perms        ports.PermissionChecker
	conversation ports.ConversationAuthorizer
	attempts     ports.StatusMutationAttemptStore
	localTickets ports.LocalTicketStore
	runtime      ports.TicketingRuntimeResolver
	// hubGate answers whether the company lets a Hub agent change the ERP status (a per-company switch, on by default). Without it a Hub agent is refused.
	hubGate func(ctx context.Context, tenant uuid.UUID) error
}

// WithHubGate installs the company's switch for the Hub's right to change the ERP status. It returns ErrHubStatusDisabled when the company turned it off.
func (s *UpdateExternalTicketStatusService) WithHubGate(g func(ctx context.Context, tenant uuid.UUID) error) *UpdateExternalTicketStatusService {
	s.hubGate = g
	return s
}

func NewUpdateExternalTicketStatusService(perms ports.PermissionChecker, conversation ports.ConversationAuthorizer, attempts ports.StatusMutationAttemptStore, localTickets ports.LocalTicketStore, runtime ports.TicketingRuntimeResolver) *UpdateExternalTicketStatusService {
	return &UpdateExternalTicketStatusService{perms: perms, conversation: conversation, attempts: attempts, localTickets: localTickets, runtime: runtime}
}

func validateStatusCommand(cmd UpdateExternalTicketStatusCommand) error {
	if cmd.TenantID == uuid.Nil || cmd.ConversationID == uuid.Nil || cmd.ActorUserID == uuid.Nil {
		return ErrInvalidStatusCommand
	}
	if strings.TrimSpace(cmd.TargetStatus) == "" {
		return ErrInvalidStatusCommand
	}
	if !idempotencyKeyPattern.MatchString(cmd.IdempotencyKey) {
		return ErrInvalidIdempotencyKey
	}
	return nil
}

// statusRequestHash fingerprints the effective status-mutation intent
// (PRODUCT.6-O2B3 section 7): tenant, local ticket, conversation, provider,
// external ticket id, and the requested target — the durable identity the
// mutation is scoped to, never actor/timestamps/random values. ActorUserID
// is deliberately EXCLUDED for the same reason requestHash (CreateExternalTicket)
// excludes it: a shift handoff or a different agent retrying the identical
// intent must be recognized as the SAME operation, not a mismatch.
func statusRequestHash(tenantID, localTicketID, conversationID uuid.UUID, provider, externalTicketID, targetStatus string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{
		tenantID.String(), localTicketID.String(), conversationID.String(), provider, externalTicketID, targetStatus,
	}, "\n")))
	return hex.EncodeToString(sum[:])
}

// UpdateExternalTicketStatus implements PRODUCT.6-O2B3 sections 3-21 in
// order: validate -> authorize (ticket.update AND conversation ownership)
// -> load the active local ticket -> require a CONSISTENT existing link
// (never linked=false, never partial) -> resolve the tenant's ticketing
// runtime -> require the resolved provider to match the ticket's linked
// provider -> acquire the durable status-mutation attempt -> either replay
// a prior outcome or perform exactly one provider PUT and durably record
// its outcome before touching local projection.
func (s *UpdateExternalTicketStatusService) UpdateExternalTicketStatus(ctx context.Context, cmd UpdateExternalTicketStatusCommand) (*StatusResult, error) {
	if err := validateStatusCommand(cmd); err != nil {
		return nil, err
	}
	ticket, rt, hash, err := s.prepare(ctx, cmd)
	if err != nil {
		return nil, err
	}
	attempt, outcome, err := s.acquire(ctx, cmd, ticket, rt, hash)
	if err != nil {
		return nil, err
	}
	return s.dispatch(ctx, nil, attempt, outcome, ticket, rt.TicketingConnector)
}

// authorizeTicket is everything the status change asks of the caller BEFORE any provider-facing or durable-attempt work: the context, ticket.update, the Hub's
// switch, the ownership of the conversation, and the conversation's active, consistently linked ticket (the caller never names it). It reads the database
// through ctx, so it runs in the session the caller is in; the short-session variant runs it again after the CRM answered (phase C).
func (s *UpdateExternalTicketStatusService) authorizeTicket(ctx context.Context, cmd UpdateExternalTicketStatusCommand) (*ticketsdomain.Ticket, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil || tc.TenantID != cmd.TenantID || tc.ActorID != cmd.ActorUserID || !servesTickets(tc) {
		return nil, ErrForbidden
	}

	// Authorization BEFORE any provider-facing or durable-attempt work —
	// same ordering CreateExternalTicket already uses.
	canUpdate, err := s.perms.HasPermission(ctx, cmd.ActorUserID, PermissionTicketUpdate)
	if err != nil {
		return nil, err
	}
	if !canUpdate {
		return nil, ErrForbidden
	}
	// A Hub agent changes the ERP status only where the company allows it (the key above says the contract and the grant do).
	if tc.Source == tenancydomain.AccessSourceHubServe {
		if s.hubGate == nil {
			return nil, ErrForbidden
		}
		if err := s.hubGate(ctx, cmd.TenantID); err != nil {
			return nil, err
		}
	}

	group, held := holdsConversation(ctx, s.perms, s.conversation, cmd.ConversationID, cmd.ActorUserID)
	if held != nil && !(group && notHeld(held)) {
		return nil, held
	}

	ticket, err := activeTicket(ctx, s.localTickets, cmd.ConversationID, cmd.ServiceCaseID)
	if err != nil {
		return nil, err
	}
	if ticket == nil {
		return nil, ErrNoActiveTicket
	}
	// In a group everyone may add to a ticket; its status answers to whoever opened it, besides the assignee and a manager (ADR-0062).
	if held != nil {
		openedBy, err := s.localTickets.OpenedBy(ctx, ticket.ID)
		if err != nil {
			return nil, err
		}
		if openedBy == nil || *openedBy != cmd.ActorUserID {
			return nil, held
		}
	}

	hasProvider := ticket.Provider != nil && strings.TrimSpace(*ticket.Provider) != ""
	hasExternalID := ticket.ExternalTicketID != nil && strings.TrimSpace(*ticket.ExternalTicketID) != ""
	if hasProvider != hasExternalID {
		return nil, ErrInconsistentExternalLink
	}
	if !hasProvider {
		return nil, ErrTicketNotLinked
	}
	if cmd.ExpectedExternalTicketID != "" && cmd.ExpectedExternalTicketID != *ticket.ExternalTicketID {
		return nil, ErrActiveTicketChanged
	}
	return ticket, nil
}

// prepare: authorizeTicket, then PRODUCT.6-L: resolve THIS tenant's TicketingConnector fresh for this call, after authorization, exactly like
// CreateExternalTicket/RefreshTicketProjection, and require the resolved provider to match the ticket's linked provider.
func (s *UpdateExternalTicketStatusService) prepare(ctx context.Context, cmd UpdateExternalTicketStatusCommand) (*ticketsdomain.Ticket, *ports.TicketingRuntime, string, error) {
	ticket, err := s.authorizeTicket(ctx, cmd)
	if err != nil {
		return nil, nil, "", err
	}
	rt, err := s.runtime.Resolve(ctx, cmd.TenantID)
	if err != nil {
		return nil, nil, "", err
	}
	if rt.TicketingConnector.Name() != *ticket.Provider {
		return nil, nil, "", ErrProviderMismatch
	}
	hash := statusRequestHash(cmd.TenantID, ticket.ID, cmd.ConversationID, *ticket.Provider, *ticket.ExternalTicketID, cmd.TargetStatus)
	return ticket, rt, hash, nil
}

// acquire records the durable status-mutation attempt (state in_flight) or finds the one that already owns this key / this local ticket.
func (s *UpdateExternalTicketStatusService) acquire(ctx context.Context, cmd UpdateExternalTicketStatusCommand, ticket *ticketsdomain.Ticket, _ *ports.TicketingRuntime, hash string) (*ticketsdomain.ExternalStatusAttempt, ports.AcquireOutcome, error) {
	return s.attempts.Acquire(ctx, ports.AcquireStatusMutationAttemptCommand{
		LocalTicketID: ticket.ID, ConversationID: cmd.ConversationID, ActorUserID: cmd.ActorUserID,
		IdempotencyKey: cmd.IdempotencyKey, RequestHash: hash,
		Provider: *ticket.Provider, ExternalTicketID: *ticket.ExternalTicketID, TargetStatus: cmd.TargetStatus,
	})
}

// dispatch answers what the acquire outcome says. settle is nil in the request-transaction flow (every database write then runs inline in ctx's transaction).
func (s *UpdateExternalTicketStatusService) dispatch(ctx context.Context, settle SettleRunner, attempt *ticketsdomain.ExternalStatusAttempt, outcome ports.AcquireOutcome, ticket *ticketsdomain.Ticket, connector connectors.TicketingConnector) (*StatusResult, error) {
	switch outcome {
	case ports.AcquireIdempotencyMismatch:
		return nil, ErrStatusIdempotencyMismatch
	case ports.AcquireBlockedByUnresolvedOperation:
		// A DIFFERENT key already owns an unresolved operation for this
		// local ticket. Never hijack/reconcile another operation's key
		// from this new intent (PRODUCT.6-O2B3 section 12).
		return &StatusResult{Outcome: OutcomeStatusReconciliationRequired, AttemptID: attempt.ID, AttemptState: attempt.State,
			LocalTicketID: ticket.ID, Provider: attempt.Provider, ExternalTicketID: attempt.ExternalTicketID}, nil
	case ports.AcquireAcquired:
		return s.mutateAndRecord(ctx, settle, attempt, ticket, connector)
	case ports.AcquireExistingSameIntent:
		return s.replay(ctx, settle, attempt, ticket, connector)
	default:
		return nil, fmt.Errorf("tickets: unknown acquire outcome %q", outcome)
	}
}

// replay implements PRODUCT.6-O2B3 section 10: EXISTING_SAME_INTENT
// behavior depends entirely on the durable attempt's current state. Never
// issues a PUT.
func (s *UpdateExternalTicketStatusService) replay(ctx context.Context, settle SettleRunner, attempt *ticketsdomain.ExternalStatusAttempt, ticket *ticketsdomain.Ticket, connector connectors.TicketingConnector) (*StatusResult, error) {
	switch attempt.State {
	case ticketsdomain.AttemptConfirmedSuccess:
		if attempt.ProjectionSyncedAt != nil {
			// Already fully synced — no PUT, no GetTicket, no projection write.
			return &StatusResult{
				Outcome: OutcomeStatusReplaySuccess, AttemptID: attempt.ID, AttemptState: attempt.State, LocalTicketID: ticket.ID,
				Provider: attempt.Provider, ExternalTicketID: attempt.ExternalTicketID,
				ExternalStatus: derefOr(attempt.ConfirmedExternalStatus, ""), ExternalStatusLabel: derefOr(attempt.ConfirmedExternalStatusLabel, ""),
				SyncStatus: "synced", LastSyncedAt: attempt.ProjectionSyncedAt, Replayed: true,
			}, nil
		}
		// Projection-only recovery from the attempt's OWN durable confirmed
		// snapshot (PRODUCT.6-O2B3 section 16) — never a PUT, never a GetTicket.
		return s.syncProjection(ctx, settle, attempt, ticket, OutcomeStatusReplaySuccess)
	case ticketsdomain.AttemptConfirmedFailure:
		// No fabricated FailureCode on replay — same documented decision as
		// CreateExternalTicket's OutcomeDefinitiveFailure.
		return &StatusResult{Outcome: OutcomeStatusDefinitiveFailure, AttemptID: attempt.ID, AttemptState: attempt.State, LocalTicketID: ticket.ID}, nil
	case ticketsdomain.AttemptInFlight:
		// Never auto-reconcile an in_flight row — the original request may
		// still be executing. No stale-timeout unlock (section 10 IMPORTANT).
		// InProgress: young enough to be running in another request (CP.09 R9) - the caller answers "in progress" instead of "reconciliation".
		return &StatusResult{Outcome: OutcomeStatusReconciliationRequired, AttemptID: attempt.ID, AttemptState: attempt.State,
			LocalTicketID: ticket.ID, Provider: attempt.Provider, ExternalTicketID: attempt.ExternalTicketID,
			InProgress: inFlightFresh(attempt.CreatedAt, attempt.UpdatedAt)}, nil
	case ticketsdomain.AttemptOutcomeUnknown:
		return s.reconcileAmbiguous(ctx, settle, attempt, ticket, connector)
	default:
		return nil, fmt.Errorf("tickets: unknown status attempt state %q", attempt.State)
	}
}

// isDefinitiveStatusRejection classifies a TicketingConnector.UpdateTicketStatus
// error as a DEFINITIVE provider rejection (PRODUCT.6-O2B3 section 18) —
// every other code (WRITE_OUTCOME_UNKNOWN, NOT_FOUND, NOT_MIGRATED,
// PROVIDER_UNAVAILABLE, UNKNOWN_PROVIDER_ERROR) is treated as ambiguous
// (section 19/26): OMNIRA's durable link is historical evidence and must
// never be treated as "the provider rejected this mutation" merely because
// the ticket could not be confirmed right now.
func isDefinitiveStatusRejection(code connectors.TicketingErrorCode) bool {
	return code == connectors.TicketingValidationError || code == connectors.TicketingUnauthorized
}

// mutateAndRecord implements PRODUCT.6-O2B3 sections 13-21: exactly one
// provider UpdateTicketStatus call, durable recording of its outcome
// BEFORE any local projection write, and — only after that durable record
// succeeds — enrichment of the local ticket.
//
// settle is nil in the request-transaction flow. In the short-session flow (CP.09 R9) the call is made with NO connection held and every database write goes
// through settle: a system session of the attempt's own tenant, by attempt id.
func (s *UpdateExternalTicketStatusService) mutateAndRecord(ctx context.Context, settle SettleRunner, attempt *ticketsdomain.ExternalStatusAttempt, ticket *ticketsdomain.Ticket, connector connectors.TicketingConnector) (*StatusResult, error) {
	callCtx, stop := ctx, context.CancelFunc(func() {})
	if settle != nil {
		callCtx, stop = detachedExternalCall(ctx)
	}
	result, err := connector.UpdateTicketStatus(callCtx, attempt.ExternalTicketID, connectors.ExternalStatusTarget{Code: attempt.TargetStatus})
	stop()
	unresolved := func() *StatusResult {
		return &StatusResult{Outcome: OutcomeStatusReconciliationRequired, AttemptID: attempt.ID, AttemptState: attempt.State,
			LocalTicketID: ticket.ID, Provider: attempt.Provider, ExternalTicketID: attempt.ExternalTicketID}
	}
	if err != nil {
		code := connectors.TicketingErrorCodeOf(err)
		if !isDefinitiveStatusRejection(code) {
			// Section 19: ambiguous write — durably record BEFORE any
			// reconciliation read.
			marked, markErr := s.markOutcomeUnknown(ctx, settle, attempt)
			if markErr != nil {
				return unresolved(), nil
			}
			return s.reconcileAmbiguous(ctx, settle, marked, ticket, connector)
		}
		// Section 18: definitive provider rejection.
		var confirmed *ticketsdomain.ExternalStatusAttempt
		markErr := settleIn(ctx, settle, attempt.TenantID, func(c context.Context) (e error) {
			confirmed, e = s.attempts.MarkConfirmedFailure(c, attempt.ID)
			return e
		})
		if markErr != nil {
			// Durable operation state is still unresolved — never present a
			// clean definitive outcome in that case.
			return unresolved(), nil
		}
		return &StatusResult{Outcome: OutcomeStatusDefinitiveFailure, AttemptID: confirmed.ID, AttemptState: confirmed.State,
			LocalTicketID: ticket.ID, FailureCode: code}, nil
	}

	// Section 13/21: a syntactically successful result is not trusted
	// blindly. Durable identity must match; a foreign returned ID is never
	// adopted, and reconciliation (if any) always targets the DURABLE
	// external_ticket_id, never the foreign one.
	if result.ExternalID != attempt.ExternalTicketID || result.ExternalStatus != attempt.TargetStatus {
		marked, markErr := s.markOutcomeUnknown(ctx, settle, attempt)
		if markErr != nil {
			return unresolved(), nil
		}
		return s.reconcileAmbiguous(ctx, settle, marked, ticket, connector)
	}

	// Section 14: durable success BEFORE local projection.
	var confirmed *ticketsdomain.ExternalStatusAttempt
	err = settleIn(ctx, settle, attempt.TenantID, func(c context.Context) (e error) {
		confirmed, e = s.attempts.MarkConfirmedSuccess(c, attempt.ID, result.ExternalStatus, result.ExternalStatusLabel)
		return e
	})
	if err != nil {
		// Section 15: provider success is real, but OMNIRA could not
		// durably record it. Never PUT again; never project first.
		r := unresolved()
		r.Severe = true
		return r, fmt.Errorf("tickets: status mutation succeeded but could not be durably recorded: %w", err)
	}

	return s.syncProjection(ctx, settle, confirmed, ticket, OutcomeStatusUpdated)
}

// markOutcomeUnknown records the ambiguity (the attempt stays blocking and is never sent again).
func (s *UpdateExternalTicketStatusService) markOutcomeUnknown(ctx context.Context, settle SettleRunner, attempt *ticketsdomain.ExternalStatusAttempt) (*ticketsdomain.ExternalStatusAttempt, error) {
	var marked *ticketsdomain.ExternalStatusAttempt
	err := settleIn(ctx, settle, attempt.TenantID, func(c context.Context) (e error) {
		marked, e = s.attempts.MarkOutcomeUnknown(c, attempt.ID)
		return e
	})
	return marked, err
}

// reconcileAmbiguous implements PRODUCT.6-O2B3 section 20: exactly ONE
// GetTicket against the durable external_ticket_id, comparing the
// provider's current identity/status against what this operation durably
// owns. Never issues a second PUT. Never marks confirmed_failure — the
// provider's true state remains unknown, not rejected.
func (s *UpdateExternalTicketStatusService) reconcileAmbiguous(ctx context.Context, settle SettleRunner, attempt *ticketsdomain.ExternalStatusAttempt, ticket *ticketsdomain.Ticket, connector connectors.TicketingConnector) (*StatusResult, error) {
	unresolved := func() *StatusResult {
		return &StatusResult{Outcome: OutcomeStatusReconciliationRequired, AttemptID: attempt.ID, AttemptState: attempt.State,
			LocalTicketID: ticket.ID, Provider: attempt.Provider, ExternalTicketID: attempt.ExternalTicketID}
	}

	callCtx, stop := ctx, context.CancelFunc(func() {})
	if settle != nil {
		callCtx, stop = detachedExternalCall(ctx)
	}
	snapshot, err := connector.GetTicket(callCtx, attempt.ExternalTicketID)
	stop()
	if err != nil {
		// Case C: GetTicket itself fails (includes NOT_FOUND/NOT_MIGRATED —
		// the durable link is historical evidence, never reinterpreted as
		// "no ticket"). Leave outcome_unknown.
		return unresolved(), nil
	}
	if snapshot.ExternalID != attempt.ExternalTicketID {
		// Case D: never adopt a different identity.
		return unresolved(), nil
	}
	if snapshot.ExternalStatus != attempt.TargetStatus {
		// Case B: same identity, different status — the provider may have
		// changed status later through another actor/system. Never mark
		// confirmed_failure; never retry.
		return unresolved(), nil
	}

	// Case A: reconciled success.
	var confirmed *ticketsdomain.ExternalStatusAttempt
	err = settleIn(ctx, settle, attempt.TenantID, func(c context.Context) (e error) {
		confirmed, e = s.attempts.MarkConfirmedSuccess(c, attempt.ID, snapshot.ExternalStatus, snapshot.ExternalStatusLabel)
		return e
	})
	if err != nil {
		r := unresolved()
		r.Severe = true
		return r, fmt.Errorf("tickets: status mutation reconciled but could not be durably recorded: %w", err)
	}
	return s.syncProjection(ctx, settle, confirmed, ticket, OutcomeStatusReconciledSuccess)
}

// syncProjection enriches the local ticket from a confirmed_success
// attempt's durable snapshot and marks the attempt's projection synced.
// Idempotent and safe to call repeatedly. outcome fixes the caller's
// intended StatusResult.Outcome; Replayed/Reconciled are derived from it.
// The two writes are separate sessions in the short flow: a failed projection must not roll back the confirmed fact (it is already committed).
func (s *UpdateExternalTicketStatusService) syncProjection(ctx context.Context, settle SettleRunner, confirmed *ticketsdomain.ExternalStatusAttempt, ticket *ticketsdomain.Ticket, outcome StatusOutcome) (*StatusResult, error) {
	externalStatus := derefOr(confirmed.ConfirmedExternalStatus, "")
	externalStatusLabel := derefOr(confirmed.ConfirmedExternalStatusLabel, "")
	now := time.Now().UTC()
	pending := func() *StatusResult {
		return &StatusResult{Outcome: OutcomeStatusReconciliationRequired, AttemptID: confirmed.ID, AttemptState: confirmed.State,
			LocalTicketID: ticket.ID, Provider: confirmed.Provider, ExternalTicketID: confirmed.ExternalTicketID}
	}
	// H1: the confirmation is committed before this projection and no longer blocks the next change, so a LATER change of the same ticket may already have been
	// confirmed (and projected) while this one waited. The store serializes the projections of the ticket and refuses to write over a later confirmed attempt.
	superseded := false
	if err := settleIn(ctx, settle, confirmed.TenantID, func(c context.Context) error {
		applied, e := s.localTickets.EnrichFromStatusAttempt(c, confirmed.ID, ticket.ID, confirmed.Provider, confirmed.ExternalTicketID, externalStatus, externalStatusLabel, now)
		superseded = e == nil && !applied
		return e
	}); err != nil {
		// Section 16/17: provider success remains durable on the attempt
		// row even though local enrichment failed. Never PUT again; a
		// later replay retries only this projection step.
		return pending(), nil
	}
	var synced *ticketsdomain.ExternalStatusAttempt
	if err := settleIn(ctx, settle, confirmed.TenantID, func(c context.Context) (e error) {
		synced, e = s.attempts.MarkProjectionSynced(c, confirmed.ID)
		return e
	}); err != nil {
		return pending(), nil
	}
	if superseded {
		// The discard is recorded, not silent: the attempt stays confirmed_success with ITS status (what the CRM was told), the ticket keeps the newer one, and this line
		// names both. Marking it synced keeps a replay of this key from trying (and discarding) again.
		log.Printf("tickets: status projection superseded (attempt=%s ticket=%s tenant=%s status=%q): a later confirmed change owns the local status", confirmed.ID, ticket.ID, confirmed.TenantID, externalStatus)
	}
	return &StatusResult{
		Superseded: superseded,
		Outcome:    outcome, AttemptID: synced.ID, AttemptState: synced.State, LocalTicketID: ticket.ID,
		Provider: synced.Provider, ExternalTicketID: synced.ExternalTicketID,
		ExternalStatus: externalStatus, ExternalStatusLabel: externalStatusLabel, SyncStatus: "synced", LastSyncedAt: &now,
		Replayed: outcome != OutcomeStatusUpdated, Reconciled: outcome == OutcomeStatusReconciledSuccess,
	}, nil
}

// UpdateExternalTicketStatusShort is UpdateExternalTicketStatus WITHOUT a transaction held while the CRM answers (CP.09 R9; see settle.go for the three phases).
// ctx carries the caller's TenantContext but the caller's request transaction must already be released (platformdb.ReleaseSession): nothing here touches the
// database through ctx; act and settle open their own short sessions.
//
//	A (act)    authorize, load the ticket, resolve the runtime, Acquire the attempt (in_flight), COMMIT.
//	B (settle) exactly one PUT with no connection; Mark* and the projection are written by attempt id in a system session of the attempt's tenant.
//	C (act)    revalidate the agent; if they lost access: ErrForbidden/ErrNoActiveTicket... and no data, the result stays recorded.
//
// A replay (the key already has an attempt) never sends: it answers from the row, or reads the CRM once for an outcome_unknown one (also with no connection held).
func (s *UpdateExternalTicketStatusService) UpdateExternalTicketStatusShort(ctx context.Context, act SessionRunner, settle SettleRunner, cmd UpdateExternalTicketStatusCommand) (*StatusResult, error) {
	if act == nil || settle == nil {
		return nil, ErrShortRunnersRequired
	}
	if err := validateStatusCommand(cmd); err != nil {
		return nil, err
	}
	var (
		ticket  *ticketsdomain.Ticket
		rt      *ports.TicketingRuntime
		attempt *ticketsdomain.ExternalStatusAttempt
		outcome ports.AcquireOutcome
	)
	if err := act(ctx, func(c context.Context) error {
		var hash string
		var err error
		if ticket, rt, hash, err = s.prepare(c, cmd); err != nil {
			return err
		}
		attempt, outcome, err = s.acquire(c, cmd, ticket, rt, hash)
		return err
	}); err != nil {
		return nil, err
	}
	res, err := s.dispatch(ctx, settle, attempt, outcome, ticket, rt.TicketingConnector)
	if res == nil {
		return nil, err
	}
	if !statusWaited(outcome, attempt) {
		return res, err // nothing external or settled in between: the authorization of phase A is still the current one
	}
	// Phase C: the CRM (and the settle sessions) took time; the agent may have lost the conversation, the ticket, the permission or the Hub grant meanwhile.
	// What they must not get is the data. The attempt is already recorded either way.
	if rerr := act(ctx, func(c context.Context) error {
		again, e := s.authorizeTicket(c, cmd)
		if e != nil {
			return e
		}
		if again.ID != ticket.ID {
			return ErrActiveTicketChanged
		}
		return nil
	}); rerr != nil {
		return nil, rerr
	}
	return res, err
}

// statusWaited: whether the flow went out to the CRM or wrote through settle after phase A, so that phase C must revalidate.
func statusWaited(outcome ports.AcquireOutcome, a *ticketsdomain.ExternalStatusAttempt) bool {
	switch outcome {
	case ports.AcquireAcquired:
		return true
	case ports.AcquireExistingSameIntent:
		return a.State == ticketsdomain.AttemptOutcomeUnknown || (a.State == ticketsdomain.AttemptConfirmedSuccess && a.ProjectionSyncedAt == nil)
	}
	return false
}
