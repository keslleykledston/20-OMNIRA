package conversationcontrol

import (
	"context"
	"errors"
	"log"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/omnira/omnira/internal/entitlements"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/opsmetrics"
)

// Group lifecycle policy (group-operations F1, ADR-0062).
//
// A WhatsApp group is a permanent, shared conversation: nobody "assumes" it, hands it over or finalizes its attendance, and no protocol opens by itself because
// somebody claimed or finalized it. With the per-company switch entitlements.GroupLifecyclePolicy ON, the operations of a SESSION are refused for a conversation of
// kind 'group' by the DOMAIN, on every door (workspace, Hub, external API), not only hidden in the UI. Writing and receiving messages, opening cases (ocorrencias)
// and tickets, and commenting on them are not session operations and stay as they are (ADR-0062 "Grupo e atendimento compartilhado"). With the switch OFF nothing
// changes. A private conversation is never affected, and an unknown or missing kind never becomes a group. What already exists (a session, an attendance, a hold)
// is left alone: only the NEW operation is refused.

// Operation is something a person or an application asks to do with the lifecycle of a conversation.
type Operation string

const (
	OpClaim          Operation = "claim"           // assume, or assign to somebody
	OpRelease        Operation = "release"         // give it back
	OpTransfer       Operation = "transfer"        // hand to a person or send to another queue
	OpTakeover       Operation = "takeover"        // a supervisor takes it from an external application
	OpFinalize       Operation = "finalize"        // end the attendance
	OpOpenSession    Operation = "open_session"    // open the service session (protocol) on claim or on finalize
	OpSLA            Operation = "sla"             // the attendance SLA clock of the conversation
	OpSendMessage    Operation = "send_message"    // write to the conversation
	OpReceiveMessage Operation = "receive_message" // inbound message
	OpOpenOccurrence Operation = "open_occurrence" // ocorrencia / chamado / comentario (ADR-0062)
)

// KindGroup is conversations.conversation_kind of a WhatsApp group's conversation (migration 000212).
const KindGroup = "group"

// ProblemCode is the stable machine code of the refusal in every response.
const ProblemCode = "group_session_operation_not_allowed"

// IsSession says whether the operation belongs to the lifecycle of a service session (what a group does not have).
func (o Operation) IsSession() bool {
	switch o {
	case OpClaim, OpRelease, OpTransfer, OpTakeover, OpFinalize, OpOpenSession, OpSLA:
		return true
	}
	return false
}

// GroupAllows is the pure rule: may a conversation of kind group, with the lifecycle policy ON, do this operation? Session operations: no. Anything else
// (messages, cases, tickets, an unknown operation): yes, because the policy only ever REMOVES session operations.
func GroupAllows(op Operation) bool { return !op.IsSession() }

// ErrGroupSessionOperation is the typed refusal (errors.Is); the concrete error is a *GroupSessionOperationError that names the operation.
var ErrGroupSessionOperation = errors.New("group conversations have no service-session operations")

// GroupSessionOperationError is ErrGroupSessionOperation with the operation that was refused.
type GroupSessionOperationError struct{ Op Operation }

func (e *GroupSessionOperationError) Error() string {
	return ProblemCode + ": " + string(e.Op) + " is not allowed on a group conversation"
}
func (e *GroupSessionOperationError) Is(target error) bool { return target == ErrGroupSessionOperation }

// refusedCounter counts the refusals by operation (a closed set: never a company, a person or a conversation).
var refusedCounter = opsmetrics.NewCounter("omnira_group_session_operation_refused_total", "Session operations refused on a group conversation by the group lifecycle policy, by operation", "operation",
	string(OpClaim), string(OpRelease), string(OpTransfer), string(OpTakeover), string(OpFinalize), string(OpOpenSession), string(OpSLA))

// GroupRefusals reads the refusal counter (tests).
func GroupRefusals(op Operation) uint64 { return refusedCounter.Value(string(op)) }

// Applies says whether the policy refuses op for a conversation of this kind, WITHOUT reading the switch: only the exact kind 'group' and a session
// operation. Everything else (empty, unknown, private kinds) is never a group.
func Applies(kind string, op Operation) bool { return kind == KindGroup && !GroupAllows(op) }

// LifecycleEnabled reads the company's switch on the caller's querier (its tenant session, or a system session scoped to the company).
func LifecycleEnabled(ctx context.Context, q platformdb.Querier, tenantID uuid.UUID) (bool, error) {
	return entitlements.EnabledOn(ctx, q, tenantID, entitlements.GroupLifecyclePolicy)
}

// EnforceKind refuses op when the kind is group, op is a session operation and the company's switch is ON. The switch is read only in that case, so a private
// conversation costs nothing. A failure to read the switch for a group fails closed (the error is returned, nothing is allowed through).
func EnforceKind(ctx context.Context, q platformdb.Querier, tenantID uuid.UUID, kind string, op Operation) error {
	if !Applies(kind, op) {
		return nil
	}
	on, err := LifecycleEnabled(ctx, q, tenantID)
	if err != nil {
		return err
	}
	if !on {
		return nil
	}
	refusedCounter.Inc(string(op))
	log.Printf("group lifecycle policy: refused operation=%s", op) // no tenant, person or conversation: the counter carries the volume
	return &GroupSessionOperationError{Op: op}
}

// Enforce reads the conversation's kind (inside the caller's tenant context/transaction) and applies EnforceKind. A conversation that is not found is not
// refused here: the caller answers its own not-found.
func Enforce(ctx context.Context, q platformdb.Querier, tenantID, conversationID uuid.UUID, op Operation) error {
	var kind *string
	err := q.QueryRow(ctx, `SELECT conversation_kind FROM conversations WHERE tenant_id = $1 AND id = $2`, tenantID, conversationID).Scan(&kind)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if kind == nil {
		return nil
	}
	return EnforceKind(ctx, q, tenantID, *kind, op)
}

// WriteRefusal answers a refusal as RFC 9457 problem+json: 409 with the stable code. Fixed sentences only.
func WriteRefusal(w http.ResponseWriter, err error) {
	op := ""
	var ge *GroupSessionOperationError
	if errors.As(err, &ge) {
		op = string(ge.Op)
	}
	h := w.Header()
	h.Set("Content-Type", "application/problem+json")
	h.Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusConflict)
	body := `{"type":"urn:omnira:problem:` + ProblemCode + `","title":"Operation not allowed on a group conversation","status":409,` +
		`"detail":"A group is a shared conversation: assuming, releasing, transferring and finalizing its attendance are not available.","code":"` + ProblemCode + `"`
	if op != "" {
		body += `,"operation":"` + op + `"`
	}
	_, _ = w.Write([]byte(body + "}\n"))
}

// Capabilities is what the SERVER says a conversation allows, so a client renders actions from it instead of guessing from the kind (group-operations F3, ADR-0062). It
// is derived from this file's own rule (Applies) and the company's switches; it is information for the UI, never the authorization (every door still enforces).
// With the switches OFF the values are today's behaviour: every session operation is allowed.
type Capabilities struct {
	CanClaim         bool `json:"can_claim"`
	CanTransfer      bool `json:"can_transfer"`
	CanFinalize      bool `json:"can_finalize"`
	SessionLifecycle bool `json:"session_lifecycle"` // the conversation has a service session (protocol, age of the attendance, SLA clock)
	CanTriage        bool `json:"can_triage"`        // the team may mark / resolve a reply obligation on it (groups only, switch group_reply_obligations ON, caller holds service.create)
	ERPEnabled       bool `json:"erp_enabled"`       // a group with no company linked has no ERP: communication and manual triage only
}

// CapabilitiesFor derives Capabilities. lifecyclePolicyOn is the company's group_lifecycle_policy; triageOn is group_reply_obligations AND the caller's service.create;
// hasCompany says the conversation's group has a linked company (only read for a group).
func CapabilitiesFor(kind string, lifecyclePolicyOn, triageOn, hasCompany bool) Capabilities {
	refused := func(op Operation) bool { return lifecyclePolicyOn && Applies(kind, op) }
	isGroup := kind == KindGroup
	return Capabilities{
		CanClaim:         !refused(OpClaim),
		CanTransfer:      !refused(OpTransfer),
		CanFinalize:      !refused(OpFinalize),
		SessionLifecycle: !refused(OpOpenSession) && !refused(OpSLA),
		CanTriage:        isGroup && triageOn,
		ERPEnabled:       !isGroup || hasCompany,
	}
}
