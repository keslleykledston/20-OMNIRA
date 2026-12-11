package adapters

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	auditports "github.com/omnira/omnira/internal/audit/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/opsmetrics"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
	"github.com/omnira/omnira/internal/tool/connectors"
)

// The reconciliation ACTION on a stuck external create attempt (migration 000226, ADR-0013 addendum "Reconciliação de tentativa presa").
//
// A create attempt whose provider write may have happened (outcome_unknown, or in_flight older than StaleInFlightAfter) blocks every new
// external create for its local ticket (000048) and is never retried automatically. A person with ticket.reconcile looks in the ERP and
// records what they found:
//   - external_exists: the ticket exists; they type its id. It is ALWAYS verified first with one provider read (GetTicket — part of every
//     TicketingConnector); an id the ERP does not confirm is refused. The provider's ticket carries only id and status (no customer or
//     contact), so the association with this local ticket cannot be checked by the server: a note saying who checked and how is required,
//     and the residual risk is documented in docs/ops/TICKET-RECONCILIATION.md. The attempt becomes confirmed_success with that id and the
//     local ticket is linked exactly as after a normal success. CreateTicket is never called.
//   - not_created: nothing was opened. A note describing the check in the ERP is required. The attempt becomes confirmed_failure, which
//     000048 does not count as blocking: a new create is allowed. (A second approver is a possible evolution, not done.)
//
// Everything happens in the request's tenant transaction, under a row lock on the attempt (FOR UPDATE), so concurrent actions serialise
// and only the first one changes anything. The action is idempotent per Idempotency-Key (stored on the row, unique per tenant) and audited
// in the same transaction: no audit, no change.

// StaleInFlightAfter is when an in_flight attempt may be reconciled. The provider HTTP client gives up after 15s (k3gcrm.go default), so a
// row still in_flight 10 minutes later belongs to a process that died between the provider call and recording its outcome; before that the
// call may still be running and the action is refused. The worker's stuck-attempt gauge uses the same value.
const StaleInFlightAfter = 10 * time.Minute

const (
	resolutionExternalExists = "external_exists"
	resolutionNotCreated     = "not_created"
	// minNoteChars: the note is the evidence of the check in the ERP (who, how); a few characters cannot be one.
	minNoteChars = 10
	maxNoteChars = 500
)

var (
	reconcileKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{8,128}$`)

	reconciliationsTotal = opsmetrics.NewCounter("omnira_ticket_create_reconciliations_total",
		"Stuck external ticket create attempts resolved by a person, by resolution", "resolution", resolutionExternalExists, resolutionNotCreated)
	stuckOutcomeUnknown = opsmetrics.NewGauge("omnira_ticket_create_attempts_outcome_unknown",
		"External ticket create attempts in outcome_unknown (each blocks its local ticket until reconciled)")
	stuckInFlight = opsmetrics.NewGauge("omnira_ticket_create_attempts_in_flight_stale",
		"External ticket create attempts still in_flight after the stale threshold (the process died mid-call)")
	stuckOldest = opsmetrics.NewGauge("omnira_ticket_create_attempts_stuck_oldest_seconds",
		"Age of the oldest stuck external ticket create attempt (0 when none)")
)

// WithReconciliation enables the reconciliation action: runtime names the provider (and serves the verification read), audit
// records the action. Without them the action answers 503.
func (h *Handler) WithReconciliation(runtime ports.TicketingRuntimeResolver, audit auditports.AuditEventRepository) *Handler {
	h.runtime, h.audit = runtime, audit
	return h
}

// resolveRequest has no way to skip the ERP check: an unknown field (e.g. "verify") is a 400.
type resolveRequest struct {
	Resolution       string `json:"resolution"`
	ExternalTicketID string `json:"external_ticket_id"`
	Note             string `json:"note"`
}

// hash is the SHA-256 of the canonical request (after trimming): a replay must carry exactly the same resolution, id and note.
func (r resolveRequest) hash() string {
	sum := sha256.Sum256([]byte(r.Resolution + "\x00" + r.ExternalTicketID + "\x00" + r.Note))
	return hex.EncodeToString(sum[:])
}

// ResolveCreateAttemptResponse is the answer of the action (and of its replay).
type ResolveCreateAttemptResponse struct {
	AttemptID        uuid.UUID  `json:"attempt_id"`
	Resolution       string     `json:"resolution"`
	State            string     `json:"state"`
	FromState        string     `json:"from_state"`
	Provider         *string    `json:"provider"`
	ExternalTicketID *string    `json:"external_ticket_id"`
	LocalTicketID    *uuid.UUID `json:"local_ticket_id"`
	Verified         bool       `json:"verified"`
	ReconciledAt     time.Time  `json:"reconciled_at"`
	Replayed         bool       `json:"replayed"`
}

func validExternalID(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

type lockedAttempt struct {
	state             string
	provider          *string
	externalID        *string
	localTicketID     *uuid.UUID
	updatedAt         time.Time
	reconciledAt      *time.Time
	reconciledFrom    *string
	reconciliationKey *string
	verified          *bool
	requestHash       *string
}

// ResolveCreateAttempt — POST /tenants/{tenant_id}/ticket-reconciliation/create/{attempt_id}/resolve.
func (h *Handler) ResolveCreateAttempt(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		http.Error(w, "tenant context not found", http.StatusInternalServerError)
		return
	}
	// Not delegable: ticket.reconcile is not in the Hub's delegable catalogue (000108), and the route is not wrapped in Delegable. Checked
	// here too, so a future wiring mistake cannot open it.
	if tc.Source != tenancydomain.AccessSourceDirect {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	if err := h.authorizeTicketReconcile(r, tc); err != nil {
		if errors.Is(err, errPermissionDenied) {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	if h.runtime == nil || h.audit == nil {
		http.Error(w, "reconciliation is not available", http.StatusServiceUnavailable)
		return
	}

	attemptID, err := uuid.Parse(r.PathValue("attempt_id"))
	if err != nil {
		http.Error(w, "invalid attempt id", http.StatusBadRequest)
		return
	}
	key := r.Header.Get("Idempotency-Key")
	if !reconcileKeyPattern.MatchString(key) {
		http.Error(w, "Idempotency-Key must be 8-128 chars of [A-Za-z0-9._:-]", http.StatusBadRequest)
		return
	}
	var req resolveRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	req.ExternalTicketID = strings.TrimSpace(req.ExternalTicketID)
	req.Note = strings.TrimSpace(req.Note)
	switch req.Resolution {
	case resolutionExternalExists:
		if !validExternalID(req.ExternalTicketID) {
			http.Error(w, "external_ticket_id is required (1-128 printable chars)", http.StatusBadRequest)
			return
		}
	case resolutionNotCreated:
		if req.ExternalTicketID != "" {
			http.Error(w, "not_created takes no external_ticket_id", http.StatusBadRequest)
			return
		}
	default:
		http.Error(w, "resolution must be external_exists or not_created", http.StatusBadRequest)
		return
	}
	if n := len([]rune(req.Note)); n < minNoteChars || n > maxNoteChars {
		http.Error(w, "note is required (10-500 characters): who checked the ERP and how", http.StatusBadRequest)
		return
	}
	reqHash := req.hash()

	if req.Resolution == resolutionExternalExists {
		h.resolveExternalExists(w, r, tc, attemptID, key, req, reqHash)
		return
	}

	// not_created: no provider call, so the whole action is one transaction (the request's own), under the row lock.
	q := platformdb.QuerierFromContext(ctx, h.pool)
	a, replay, fail := h.resolvePrecheck(ctx, q, tc, attemptID, key, req, reqHash)
	if fail != nil {
		http.Error(w, fail.msg, fail.code)
		return
	}
	if replay != nil {
		writeJSON(w, replay)
		return
	}
	resp := ResolveCreateAttemptResponse{AttemptID: attemptID, Resolution: req.Resolution, FromState: a.state, LocalTicketID: a.localTicketID}
	note := &req.Note
	err = q.QueryRow(ctx, `
		UPDATE ticket_external_create_attempts
		SET state = 'confirmed_failure', reconciled_by = $3, reconciled_at = now(), reconciled_from_state = state,
		    reconciliation_key = $4, reconciliation_verified = false, reconciliation_note = $5, reconciliation_request_hash = $6, updated_at = now()
		WHERE tenant_id = $1 AND id = $2 AND state IN ('in_flight', 'outcome_unknown')
		RETURNING state, reconciled_at`, tc.TenantID, attemptID, tc.ActorID, key, note, reqHash).Scan(&resp.State, &resp.ReconciledAt)
	if err != nil {
		writeWriteError(w, err)
		return
	}
	if err := h.auditReconciled(ctx, tc, attemptID, req, a, &resp); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	reconciliationsTotal.Inc(req.Resolution)
	writeJSON(w, resp)
}

// errResolveRefused ends the short session of phase B without committing: the refusal itself is in resolveFail.
var errResolveRefused = errors.New("tickets: reconciliation refused")

// resolveFail is a refusal of the action: the status and the words the caller gets.
type resolveFail struct {
	code int
	msg  string
}

func failWith(code int, msg string) *resolveFail { return &resolveFail{code: code, msg: msg} }

// failOfWrite maps a unique violation of the write (the same key used at the same time on two different attempts, or an id linked meanwhile) to a conflict.
func failOfWrite(err error, conflictMsg string) *resolveFail {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		return failWith(http.StatusConflict, conflictMsg)
	}
	return failWith(http.StatusInternalServerError, "internal server error")
}

// resolvePrecheck locks the attempt (FOR UPDATE) and decides whether the action may go on: a replay (the answer is returned), a refusal, or the attempt as it
// is (stuck, not reconciled, the key free). Everything is read in the session q belongs to.
func (h *Handler) resolvePrecheck(ctx context.Context, q platformdb.Querier, tc *tenancydomain.TenantContext, attemptID uuid.UUID, key string, req resolveRequest, reqHash string) (*lockedAttempt, *ResolveCreateAttemptResponse, *resolveFail) {
	var a lockedAttempt
	err := q.QueryRow(ctx, `
		SELECT state, provider, external_ticket_id, local_ticket_id, updated_at, reconciled_at, reconciled_from_state, reconciliation_key, reconciliation_verified, reconciliation_request_hash
		FROM ticket_external_create_attempts WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tc.TenantID, attemptID).
		Scan(&a.state, &a.provider, &a.externalID, &a.localTicketID, &a.updatedAt, &a.reconciledAt, &a.reconciledFrom, &a.reconciliationKey, &a.verified, &a.requestHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil, failWith(http.StatusNotFound, "attempt not found")
	}
	if err != nil {
		return nil, nil, failWith(http.StatusInternalServerError, "internal server error")
	}

	// Already reconciled: the same key and the same request is a replay; anything else is refused.
	if a.reconciledAt != nil {
		if a.reconciliationKey != nil && *a.reconciliationKey == key && a.requestHash != nil && *a.requestHash == reqHash {
			return &a, &ResolveCreateAttemptResponse{AttemptID: attemptID, Resolution: req.Resolution, State: a.state, FromState: derefOr(a.reconciledFrom),
				Provider: a.provider, ExternalTicketID: a.externalID, LocalTicketID: a.localTicketID, Verified: a.verified != nil && *a.verified,
				ReconciledAt: *a.reconciledAt, Replayed: true}, nil
		}
		return nil, nil, failWith(http.StatusConflict, "attempt_already_reconciled")
	}
	var keyTaken bool
	if err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ticket_external_create_attempts WHERE tenant_id = $1 AND reconciliation_key = $2)`,
		tc.TenantID, key).Scan(&keyTaken); err != nil {
		return nil, nil, failWith(http.StatusInternalServerError, "internal server error")
	}
	if keyTaken {
		return nil, nil, failWith(http.StatusConflict, "idempotency_key_in_use")
	}

	switch {
	case a.state == "outcome_unknown":
	case a.state == "in_flight":
		var stale bool
		if err := q.QueryRow(ctx, `SELECT $1::timestamptz < now() - make_interval(secs => $2)`, a.updatedAt, StaleInFlightAfter.Seconds()).Scan(&stale); err != nil {
			return nil, nil, failWith(http.StatusInternalServerError, "internal server error")
		}
		if !stale {
			return nil, nil, failWith(http.StatusConflict, "attempt_in_flight_recent: the provider call may still be running")
		}
	default:
		return nil, nil, failWith(http.StatusConflict, "attempt_not_stuck")
	}
	return &a, nil, nil
}

// resolveExternalExists is the "the ticket exists" action with no database transaction held while the ERP answers (CP.09 R9, class 2; the ERP is only READ,
// so nothing external has to be recorded when the agent loses access):
//
//	A  the request's own transaction: the attempt under FOR UPDATE, every check, and the provider's runtime (the credential is read from the database). The
//	   transaction is COMMITTED (the lock is released) before the ERP is read.
//	   GetTicket with no connection.
//	B  a new short session AS THE ACTOR (the person reconciling): ticket.reconcile is asked again, the attempt is locked again and must be exactly what A saw
//	   (same state and updated_at, not reconciled meanwhile), else 409 and nothing is written. The local ticket, the attempt and the audit are written in
//	   this one transaction. The answer leaves only after its commit.
//
// The action is the actor's own (it records WHO reconciled), so an actor who lost the permission or the membership while the ERP answered changes nothing and
// gets 403: there is no executed external write to protect.
func (h *Handler) resolveExternalExists(w http.ResponseWriter, r *http.Request, tc *tenancydomain.TenantContext, attemptID uuid.UUID, key string, req resolveRequest, reqHash string) {
	ctx := r.Context()
	var (
		a        *lockedAttempt
		replay   *ResolveCreateAttemptResponse
		fail     *resolveFail
		provider string
		conn     connectors.TicketingConnector
	)
	q := platformdb.QuerierFromContext(ctx, h.pool)
	a, replay, fail = h.resolvePrecheck(ctx, q, tc, attemptID, key, req, reqHash)
	if fail == nil && replay == nil {
		rt, rerr := h.runtime.Resolve(ctx, tc.TenantID)
		if rerr != nil || rt == nil || rt.TicketingConnector == nil {
			fail = failWith(http.StatusConflict, "ticketing_not_configured: the ERP connection of this company could not be resolved")
		} else {
			conn, provider = rt.TicketingConnector, rt.TicketingConnector.Name()
		}
	}
	if fail != nil {
		http.Error(w, fail.msg, fail.code)
		return
	}
	if replay != nil {
		writeJSON(w, replay)
		return
	}
	// the lock is released and the connection goes back to the pool BEFORE the ERP is read
	if err := platformdb.ReleaseSession(ctx, w); err != nil {
		log.Printf("tickets: reconciliation: release session: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	// Mandatory: one read (never a write). The ERP's ticket has no customer/contact to compare with the local one (id + status only),
	// so beyond "it exists" the evidence is the required note.
	rctx, stop := context.WithTimeout(context.WithoutCancel(ctx), reconcileReadTimeout)
	snap, gerr := conn.GetTicket(rctx, req.ExternalTicketID)
	stop()
	if gerr != nil {
		switch connectors.TicketingErrorCodeOf(gerr) {
		case connectors.TicketingNotFound, connectors.TicketingNotMigrated:
			http.Error(w, "external_ticket_not_found: the ERP does not know this ticket id", http.StatusUnprocessableEntity)
		default:
			http.Error(w, "provider_unavailable: the ERP could not be read; nothing was changed", http.StatusBadGateway)
		}
		return
	}
	if snap == nil || snap.ExternalID != req.ExternalTicketID {
		http.Error(w, "external_ticket_mismatch: the ERP answered about another ticket", http.StatusUnprocessableEntity)
		return
	}

	var (
		resp    ResolveCreateAttemptResponse
		replay2 *ResolveCreateAttemptResponse
	)
	serr := tenancyadapters.ShortSession(ctx, h.pool, tc.ActorID, func(c context.Context) error {
		fail, replay2, resp = h.writeExternalExists(c, tc, attemptID, key, req, reqHash, a, provider, snap)
		if fail != nil {
			return errResolveRefused // rolls the session back: a failed statement leaves the transaction unusable, and a refusal writes nothing
		}
		return nil
	})
	switch {
	case fail != nil && errors.Is(serr, errResolveRefused):
		http.Error(w, fail.msg, fail.code)
	case serr != nil && errors.Is(serr, tenancyadapters.ErrServeDenied):
		http.Error(w, "forbidden", http.StatusForbidden)
	case serr != nil:
		log.Printf("tickets: reconciliation: write session: %v", serr)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	case replay2 != nil:
		writeJSON(w, replay2)
	default:
		reconciliationsTotal.Inc(req.Resolution)
		writeJSON(w, resp)
	}
}

// reconcileReadTimeout bounds the ERP read of a reconciliation once the caller's own cancellation no longer counts.
const reconcileReadTimeout = 30 * time.Second

// writeExternalExists is phase B: inside a fresh short session of the actor. A refusal is returned (not an error: nothing is rolled back because nothing was
// written); an error is a session error (the permission was lost, the database failed) and rolls the transaction back.
func (h *Handler) writeExternalExists(ctx context.Context, tc *tenancydomain.TenantContext, attemptID uuid.UUID, key string, req resolveRequest, reqHash string, seen *lockedAttempt, provider string, snap *connectors.ExternalTicket) (*resolveFail, *ResolveCreateAttemptResponse, ResolveCreateAttemptResponse) {
	var none ResolveCreateAttemptResponse
	q := platformdb.QuerierFromContext(ctx, h.pool)
	// ticket.reconcile again: the person must still hold it to record the finding
	var ok bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS(
		  SELECT 1 FROM memberships m
		  JOIN role_permissions rp ON rp.role_id = m.role_id
		  WHERE m.tenant_id=$1 AND m.user_id=$2 AND m.status='active' AND rp.permission_key='ticket.reconcile')`, tc.TenantID, tc.ActorID).Scan(&ok); err != nil {
		return failWith(http.StatusInternalServerError, "internal server error"), nil, none
	}
	if !ok {
		return failWith(http.StatusForbidden, "forbidden"), nil, none
	}
	a, replay, fail := h.resolvePrecheck(ctx, q, tc, attemptID, key, req, reqHash)
	if fail != nil {
		return fail, nil, none
	}
	if replay != nil {
		return nil, replay, none
	}
	if a.state != seen.state || !a.updatedAt.Equal(seen.updatedAt) {
		return failWith(http.StatusConflict, "attempt_changed: the attempt moved while the ERP was read; nothing was changed"), nil, none
	}
	status, label := snap.ExternalStatus, snap.ExternalStatusLabel
	resp := ResolveCreateAttemptResponse{AttemptID: attemptID, Resolution: req.Resolution, FromState: a.state, LocalTicketID: a.localTicketID, Verified: true}
	// The external id must not already be another local ticket's, and the local ticket must not already point elsewhere. Checked before
	// any write: a unique violation would abort the whole transaction.
	var conflict bool
	if err := q.QueryRow(ctx, `
		SELECT EXISTS(SELECT 1 FROM tickets WHERE tenant_id = $1 AND provider = $2 AND external_ticket_id = $3 AND id IS DISTINCT FROM $4)
		    OR EXISTS(SELECT 1 FROM tickets WHERE tenant_id = $1 AND id = $4 AND external_ticket_id IS NOT NULL AND external_ticket_id <> $3)`,
		tc.TenantID, provider, req.ExternalTicketID, a.localTicketID).Scan(&conflict); err != nil {
		return failWith(http.StatusInternalServerError, "internal server error"), nil, none
	}
	if conflict {
		return failWith(http.StatusConflict, "external_ticket_already_linked: this id belongs to another ticket, or the ticket is linked to another id"), nil, none
	}
	if a.localTicketID != nil {
		if _, err := q.Exec(ctx, `
			UPDATE tickets SET provider = $3, external_ticket_id = $4, external_status = NULLIF($5, ''), external_status_label = NULLIF($6, ''),
			       sync_status = 'synced', last_synced_at = now(), updated_at = now()
			WHERE tenant_id = $1 AND id = $2 AND (external_ticket_id IS NULL OR external_ticket_id = $4)`,
			tc.TenantID, *a.localTicketID, provider, req.ExternalTicketID, status, label); err != nil {
			return failOfWrite(err, "external_ticket_already_linked"), nil, none
		}
	}
	note := &req.Note
	if err := q.QueryRow(ctx, `
		UPDATE ticket_external_create_attempts
		SET state = 'confirmed_success', provider = $3, external_ticket_id = $4,
		    projection_synced_at = CASE WHEN local_ticket_id IS NULL THEN NULL ELSE now() END,
		    reconciled_by = $5, reconciled_at = now(), reconciled_from_state = state,
		    reconciliation_key = $6, reconciliation_verified = $7, reconciliation_note = $8, reconciliation_request_hash = $9, updated_at = now()
		WHERE tenant_id = $1 AND id = $2 AND state IN ('in_flight', 'outcome_unknown')
		RETURNING state, reconciled_at, provider, external_ticket_id`,
		tc.TenantID, attemptID, provider, req.ExternalTicketID, tc.ActorID, key, resp.Verified, note, reqHash).
		Scan(&resp.State, &resp.ReconciledAt, &resp.Provider, &resp.ExternalTicketID); err != nil {
		return failOfWrite(err, "idempotency_key_in_use"), nil, none
	}
	// Same transaction: if the audit cannot be written, the change is not committed either.
	if err := h.auditReconciled(ctx, tc, attemptID, req, a, &resp); err != nil {
		return failWith(http.StatusInternalServerError, "internal server error"), nil, none
	}
	return nil, nil, resp
}

// auditReconciled records the action in the session ctx belongs to.
func (h *Handler) auditReconciled(ctx context.Context, tc *tenancydomain.TenantContext, attemptID uuid.UUID, req resolveRequest, a *lockedAttempt, resp *ResolveCreateAttemptResponse) error {
	ev, err := auditdomain.NewAuditEvent(tc.TenantID, tc.ActorID, auditdomain.ActionTicketCreateAttemptReconciled,
		auditdomain.ResourceTicketCreateAttempt, attemptID, auditdomain.OutcomeSuccess, uuid.Nil)
	if err != nil {
		return err
	}
	ev.SetMetadata("resolution", req.Resolution)
	ev.SetMetadata("from_state", a.state)
	ev.SetMetadata("to_state", resp.State)
	ev.SetMetadata("verified", resp.Verified)
	ev.SetMetadata("has_note", true)
	if a.localTicketID != nil {
		ev.SetMetadata("local_ticket_id", a.localTicketID.String())
	}
	if resp.ExternalTicketID != nil {
		ev.SetMetadata("provider", *resp.Provider)
		ev.SetMetadata("external_ticket_id", *resp.ExternalTicketID)
	}
	if err := h.audit.Store(ctx, ev); err != nil {
		log.Printf("tickets: reconciliation audit failed (attempt=%s): %v", attemptID, err)
		return err
	}
	return nil
}

// writeWriteError: the same Idempotency-Key used at the same time on two DIFFERENT attempts passes the pre-check in both transactions and
// the second one hits the unique index of 000226 — that is a conflict of the caller's, not a server error.
func writeWriteError(w http.ResponseWriter, err error) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		http.Error(w, "idempotency_key_in_use", http.StatusConflict)
		return
	}
	http.Error(w, "internal server error", http.StatusInternalServerError)
}

func writeLinkError(w http.ResponseWriter, err error) {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23505" {
		http.Error(w, "external_ticket_already_linked", http.StatusConflict)
		return
	}
	http.Error(w, "internal server error", http.StatusInternalServerError)
}

func derefOr(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// ReportStuckCreateAttempts refreshes the stuck-attempt gauges from ticket_create_attempts_stuck (000226: counts only, every tenant, callable
// by the runtime role without a tenant session). Returns the total stuck.
func ReportStuckCreateAttempts(ctx context.Context, pool *pgxpool.Pool) (int64, error) {
	var unknown, stale int64
	var oldest float64
	if err := pool.QueryRow(ctx, `SELECT outcome_unknown, in_flight_stale, oldest_seconds FROM ticket_create_attempts_stuck(make_interval(secs => $1))`,
		StaleInFlightAfter.Seconds()).Scan(&unknown, &stale, &oldest); err != nil {
		return 0, err
	}
	stuckOutcomeUnknown.Set(float64(unknown))
	stuckInFlight.Set(float64(stale))
	stuckOldest.Set(oldest)
	return unknown + stale, nil
}

// RunStuckCreateAttemptsReporter refreshes the gauges every `every` until ctx ends. A failure (e.g. the function missing before migration
// 000226) is logged once per change, never fatal.
func RunStuckCreateAttemptsReporter(ctx context.Context, pool *pgxpool.Pool, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	lastErr := ""
	for {
		if _, err := ReportStuckCreateAttempts(ctx, pool); err != nil && ctx.Err() == nil {
			if err.Error() != lastErr {
				log.Printf("tickets: stuck create attempts report: %v", err)
				lastErr = err.Error()
			}
		} else {
			lastErr = ""
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
