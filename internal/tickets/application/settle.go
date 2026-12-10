package application

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// CP.09 R9: the external WRITES (status, note, create) never hold a database transaction while they wait for the CRM. Each one runs in three phases:
//
//	A  act     one short session AS THE AGENT: authorize, resolve the credential and the target, record the intent (the attempt row, state in_flight, and the audit
//	           of the submission) and COMMIT. The connection goes back to the pool.
//	B  settle  the external call (no connection), then the result is written by id of the attempt row in a SYSTEM session of the tenant that row belongs to. It is
//	           written even if the agent lost access, or went away, while the CRM was answering: an action that already happened must be recorded and reconcilable.
//	C  act     a new short session as the agent: revalidate. An agent that lost access gets 403/404 and no data (the result stays recorded).
//
// If the process dies between the external call and B, the row stays in_flight: the same Idempotency-Key finds it and answers "reconciliation required" without a
// second request, and the stuck-attempt reconciliation (StaleInFlightAfter) sees it, because phase A was committed BEFORE the call.

// SettleRunner runs fn in a short SYSTEM session of tenantID and gives the connection back when fn returns. tenantID must come from the attempt row phase A
// committed (never from the request, a payload or the agent's current memberships): that is what keeps a result inside the tenant that owns the attempt.
// The session must not depend on the caller's context being alive (see tickets/adapters.NewSettleRunner). A nil SettleRunner means "inline": fn runs in the
// caller's own transaction (the pre-R9 behaviour used by the services' non-Short methods).
type SettleRunner func(ctx context.Context, tenantID uuid.UUID, fn func(ctx context.Context) error) error

// settleIn runs fn through settle, or inline when there is no runner.
func settleIn(ctx context.Context, settle SettleRunner, tenantID uuid.UUID, fn func(ctx context.Context) error) error {
	if settle == nil {
		return fn(ctx)
	}
	return settle(ctx, tenantID, fn)
}

// ErrShortRunnersRequired: a *Short method needs both runners (act and settle); with either missing it would touch the request's transaction after it was released.
var ErrShortRunnersRequired = errors.New("tickets: the short-session variants need an act runner and a settle runner")

// externalCallTimeout bounds an external WRITE once the caller's own cancellation no longer counts (see detachedExternalCall).
const externalCallTimeout = 60 * time.Second

// detachedExternalCall is the context of an external write made after its intent was committed: it keeps the request's values but not its cancellation. A client
// that hangs up while the CRM is answering must not abort a write whose outcome we are about to record; the connectors have their own HTTP timeout and
// externalCallTimeout is the belt on top of it.
func detachedExternalCall(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), externalCallTimeout)
}

// inFlightFresh: an in_flight attempt this young may still be running in another request or process; answering "in progress" (409) is honest. Older than
// InFlightFreshFor it is a dead one and belongs to the reconciliation.
func inFlightFresh(created, updated time.Time) bool {
	t := updated
	if t.IsZero() {
		t = created
	}
	return !t.IsZero() && time.Since(t) < InFlightFreshFor
}

// InFlightFreshFor mirrors adapters.StaleInFlightAfter (checked by a test in tickets/adapters).
const InFlightFreshFor = 10 * time.Minute
