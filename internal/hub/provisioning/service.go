// Package provisioning is the operator-facing way to create and change Service Hub relationships:
// hubs, hub members, tenant service contracts and per-agent grants.
//
// There is deliberately no HTTP API for this yet: OMNIRA has no notion of a human "platform administrator" (system
// admin is an internal session mode used by workers and identity provisioning). Until that model exists, an operator
// runs cmd omnira-hubctl on the server, which calls this service.
//
// Every operation is one database transaction in a system session and writes its audit event in the SAME transaction,
// so a change and its audit trail succeed or fail together. All identifiers are validated against persisted state:
// a grant never takes a contract id (it is derived from hub + tenant), queues must belong to the contract's own
// tenant, and an agent can only be granted if they are an active user and a member of the hub.
package provisioning

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	hubdomain "github.com/omnira/omnira/internal/hub/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

var (
	ErrInvalid  = errors.New("invalid request")
	ErrNotFound = errors.New("not found")
	ErrConflict = errors.New("already exists")
	// ErrForbidden: an authenticated actor (WithActor) is not an active admin of the hub, or the change is reserved to hubctl.
	ErrForbidden = errors.New("forbidden")
)

func invalid(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, a...))
}
func notFound(format string, a ...any) error {
	return fmt.Errorf("%w: %s", ErrNotFound, fmt.Sprintf(format, a...))
}

const (
	RoleAgent = "hub_agent"
	RoleAdmin = "hub_admin"
)

type Service struct {
	pool     *pgxpool.Pool
	operator string
	now      func() time.Time
}

// New requires an operator name: it is stored in every audit event so a change is always attributable to a person.
func New(pool *pgxpool.Pool, operator string) (*Service, error) {
	operator = strings.TrimSpace(operator)
	if operator == "" || utf8.RuneCountInString(operator) > 100 {
		return nil, invalid("an operator name (1-100 characters) is required for the audit trail")
	}
	return &Service{pool: pool, operator: operator, now: time.Now}, nil
}

type actorKey struct{}

// WithActor marks the calls made with the returned context as done on behalf of an AUTHENTICATED person (the Access panel),
// not by an operator at a shell. Every state-changing call then (1) re-asks the database, inside its own transaction, whether
// that person is an admin of the hub, (2) refuses what is reserved to hubctl (creating/demoting/removing hub admins), and
// (3) writes the person's id to audit_events.actor_id. Without it behaviour is unchanged (hubctl).
func WithActor(ctx context.Context, user uuid.UUID) context.Context {
	return context.WithValue(ctx, actorKey{}, user)
}

func actorOf(ctx context.Context) uuid.UUID {
	id, _ := ctx.Value(actorKey{}).(uuid.UUID)
	return id
}

// guard is the in-transaction authorization for an actor-driven call (no-op for hubctl).
func (s *Service) guard(ctx context.Context, q platformdb.Querier, hub uuid.UUID) error {
	actor := actorOf(ctx)
	if actor == uuid.Nil {
		return nil
	}
	var ok bool
	if err := q.QueryRow(ctx, `SELECT is_hub_admin($1, $2) AND EXISTS (SELECT 1 FROM service_hubs WHERE id = $1 AND status = 'active')
	                    AND EXISTS (SELECT 1 FROM users WHERE id = $2 AND status = 'active')`, hub, actor).Scan(&ok); err != nil {
		return err
	}
	if !ok {
		return ErrForbidden
	}
	return nil
}

type joinKey struct{}

// Join makes the calls made with the returned context run inside q, an already open SYSTEM-session transaction of the
// caller, instead of each opening its own (each call becomes a savepoint, so a refused call leaves nothing behind and the
// caller may go on). It exists so a caller that must apply several changes together (a person's authorization: membership
// plus grants) does it atomically, on ONE connection, under the locks it already holds. q must come from
// platformdb.WithTenantSession(..., isSystemAdmin=true).
func Join(ctx context.Context, q platformdb.Querier) context.Context {
	return context.WithValue(ctx, joinKey{}, q)
}

// tx runs fn in one system-session transaction (or, after Join, inside the caller's).
func (s *Service) tx(ctx context.Context, fn func(ctx context.Context, q platformdb.Querier) error) error {
	if q, ok := ctx.Value(joinKey{}).(platformdb.Querier); ok {
		tx, isTx := q.(pgx.Tx)
		if !isTx {
			return fn(ctx, q)
		}
		sp, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if err := fn(ctx, sp); err != nil {
			_ = sp.Rollback(ctx)
			return err
		}
		return sp.Commit(ctx)
	}
	return platformdb.WithTenantSession(ctx, s.pool, uuid.Nil, true, func(c context.Context) error {
		return fn(c, platformdb.QuerierFromContext(c, s.pool))
	})
}

func (s *Service) audit(ctx context.Context, q platformdb.Querier, tenant *uuid.UUID, action, resourceType string, resourceID uuid.UUID, meta map[string]any) error {
	if meta == nil {
		meta = map[string]any{}
	}
	meta["operator"] = s.operator
	meta["via"] = "omnira-hubctl"
	var actor *uuid.UUID
	if a := actorOf(ctx); a != uuid.Nil {
		actor = &a
		meta["via"] = "omnira-access-panel"
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	_, err = q.Exec(ctx, `INSERT INTO audit_events (id, tenant_id, actor_id, action, resource_type, resource_id, outcome, correlation_id, metadata)
	                      VALUES ($1, $2, $3, $4, $5, $6, 'success', $7, $8)`,
		uuid.New(), tenant, actor, action, resourceType, resourceID, uuid.NewString(), raw)
	return err
}

// lockedHubRole locks the person's membership row and returns the role key it has NOW. The row is locked on its own, and the
// role is read in a second statement: joining roles in the locking query lets PostgreSQL's recheck of a concurrently updated
// row drop it from the result (the join was matched against the old role), which would read "not a member" for a person who was
// just promoted - and let the caller delete or demote them.
func lockedHubRole(ctx context.Context, q platformdb.Querier, hub, user uuid.UUID) (key string, found bool, err error) {
	var roleID uuid.UUID
	switch err := q.QueryRow(ctx, `SELECT role_id FROM hub_memberships WHERE hub_id = $1 AND user_id = $2 FOR UPDATE`, hub, user).Scan(&roleID); {
	case errors.Is(err, pgx.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, err
	}
	if err := q.QueryRow(ctx, `SELECT key FROM roles WHERE id = $1`, roleID).Scan(&key); err != nil {
		return "", false, err
	}
	return key, true, nil
}

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

// ---------------------------------------------------------------- hubs

func (s *Service) CreateHub(ctx context.Context, name, description string) (uuid.UUID, error) {
	name, description = strings.TrimSpace(name), strings.TrimSpace(description)
	if n := utf8.RuneCountInString(name); n < 1 || n > 200 {
		return uuid.Nil, invalid("hub name must have 1-200 characters")
	}
	if utf8.RuneCountInString(description) > 1000 {
		return uuid.Nil, invalid("description must have at most 1000 characters")
	}
	id := uuid.New()
	err := s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		if _, err := q.Exec(c, `INSERT INTO service_hubs (id, name, description) VALUES ($1, $2, $3)`, id, name, description); err != nil {
			return err
		}
		return s.audit(c, q, nil, "hub.created", "service_hub", id, map[string]any{"name": name})
	})
	return id, err
}

func (s *Service) SetHubStatus(ctx context.Context, hub uuid.UUID, status string) error {
	if status != "active" && status != "suspended" {
		return invalid("hub status must be active or suspended")
	}
	return s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		var from string
		if err := q.QueryRow(c, `SELECT status FROM service_hubs WHERE id = $1 FOR UPDATE`, hub).Scan(&from); err != nil {
			return mapNoRows(err, "hub %s", hub)
		}
		if from == status {
			return nil
		}
		if _, err := q.Exec(c, `UPDATE service_hubs SET status = $2, updated_at = now() WHERE id = $1`, hub, status); err != nil {
			return err
		}
		return s.audit(c, q, nil, "hub.status_changed", "service_hub", hub, map[string]any{"from": from, "to": status})
	})
}

func mapNoRows(err error, format string, a ...any) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return notFound(format, a...)
	}
	return err
}

// ---------------------------------------------------------------- members

// AddMember adds a user to the hub or changes their role. It never grants access to any tenant by itself.
func (s *Service) AddMember(ctx context.Context, hub, user uuid.UUID, role string) error {
	if role != RoleAgent && role != RoleAdmin {
		return invalid("role must be %s or %s", RoleAgent, RoleAdmin)
	}
	if actorOf(ctx) != uuid.Nil && role != RoleAgent {
		return ErrForbidden // making hub admins is hubctl's job, not a button
	}
	return s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		if err := s.guard(c, q, hub); err != nil {
			return err
		}
		if err := s.requireHub(c, q, hub); err != nil {
			return err
		}
		if err := requireActiveUser(c, q, user); err != nil {
			return err
		}
		var roleID uuid.UUID
		if err := q.QueryRow(c, `SELECT id FROM roles WHERE tenant_id IS NULL AND key = $1 LIMIT 1`, role).Scan(&roleID); err != nil {
			return mapNoRows(err, "system role %s", role)
		}
		// FOR UPDATE: a concurrent hubctl promotion of this person must not slip between this read and the write below, or the
		// panel would demote a hub admin it believed to be an agent (Codex).
		prevKey, found, err := lockedHubRole(c, q, hub, user)
		if err != nil {
			return err
		}
		var prev *string
		if found {
			prev = &prevKey
		}
		if prev != nil && *prev == role {
			return nil // idempotent: nothing changes, nothing to audit
		}
		if prev != nil && *prev == RoleAdmin && actorOf(c) != uuid.Nil {
			return ErrForbidden // demoting an admin is hubctl's job
		}
		// Acting people may only ADD an agent: if a hub admin appeared in the meantime (no row existed when we looked), the
		// conflict must not demote them.
		guardAdmin := ""
		if actorOf(c) != uuid.Nil {
			guardAdmin = ` WHERE hub_memberships.role_id NOT IN (SELECT id FROM roles WHERE tenant_id IS NULL AND key = 'hub_admin')`
		}
		if _, err := q.Exec(c, `INSERT INTO hub_memberships (hub_id, user_id, role_id) VALUES ($1, $2, $3)
		                        ON CONFLICT (hub_id, user_id) DO UPDATE SET role_id = EXCLUDED.role_id, updated_at = now()`+guardAdmin, hub, user, roleID); err != nil {
			return err
		}
		action, meta := "hub.member.added", map[string]any{"user_id": user, "role": role}
		if prev != nil {
			action, meta["previous_role"] = "hub.member.role_changed", *prev
		}
		return s.audit(c, q, nil, action, "hub_membership", hub, meta)
	})
}

// RemoveMember removes the user from the hub. Their grants disappear with it (foreign key cascade); the count is audited.
func (s *Service) RemoveMember(ctx context.Context, hub, user uuid.UUID) (grantsRemoved int, err error) {
	err = s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		if err := s.guard(c, q, hub); err != nil {
			return err
		}
		if actorOf(c) != uuid.Nil {
			// locked read: a promotion by hubctl committed after this point waits for us instead of being deleted under its feet
			key, found, err := lockedHubRole(c, q, hub, user)
			if err != nil {
				return err
			}
			if found && key == RoleAdmin {
				return ErrForbidden // removing a hub admin is hubctl's job
			}
		}
		if err := q.QueryRow(c, `SELECT count(*) FROM effective_access_grants WHERE hub_id = $1 AND user_id = $2`, hub, user).Scan(&grantsRemoved); err != nil {
			return err
		}
		tag, err := q.Exec(c, `DELETE FROM hub_memberships WHERE hub_id = $1 AND user_id = $2`, hub, user)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return notFound("user %s is not a member of hub %s", user, hub)
		}
		return s.audit(c, q, nil, "hub.member.removed", "hub_membership", hub, map[string]any{"user_id": user, "grants_removed": grantsRemoved})
	})
	if err != nil {
		grantsRemoved = 0
	}
	return grantsRemoved, err
}

// ---------------------------------------------------------------- contracts

type ContractSpec struct {
	Hub, Tenant uuid.UUID
	ValidUntil  *time.Time
	// Queue scope (migration 000219): QueueMode all | listed | none; "" = none, the safe default (every queue is never implicit).
	// QueueIDs is the list of a listed scope (queues of the tenant).
	QueueMode string
	QueueIDs  []uuid.UUID
}

// queueScopeOf validates the administrator's choice; "" with a list means listed, "" without one means none.
func queueScopeOf(mode string, queues []uuid.UUID) (hubdomain.QueueScope, error) {
	if mode == "" {
		mode = hubdomain.QueueScopeNone
		if len(queues) > 0 {
			mode = hubdomain.QueueScopeListed
		}
	}
	qs, err := hubdomain.NewQueueScope(mode, queues)
	if err != nil {
		return qs, invalid("%s", err.Error())
	}
	return qs, nil
}

// requireTenantQueues: every queue of a listed scope exists and is the tenant's.
func requireTenantQueues(c context.Context, q platformdb.Querier, tenant uuid.UUID, qs hubdomain.QueueScope) error {
	if qs.Mode != hubdomain.QueueScopeListed {
		return nil
	}
	var found int
	if err := q.QueryRow(c, `SELECT count(*) FROM queues WHERE tenant_id = $1 AND id = ANY($2::uuid[])`, tenant, qs.QueueIDs).Scan(&found); err != nil {
		return err
	}
	if found != len(qs.QueueIDs) {
		return invalid("every queue must exist and belong to tenant %s", tenant)
	}
	return nil
}

func (s *Service) CreateContract(ctx context.Context, spec ContractSpec) (uuid.UUID, error) {
	if spec.Hub == uuid.Nil || spec.Tenant == uuid.Nil {
		return uuid.Nil, invalid("hub and tenant are required")
	}
	if spec.ValidUntil != nil && !spec.ValidUntil.After(s.now()) {
		return uuid.Nil, invalid("valid_until must be in the future")
	}
	qs, err := queueScopeOf(spec.QueueMode, spec.QueueIDs)
	if err != nil {
		return uuid.Nil, err
	}
	id := uuid.New()
	err = s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		if err := s.requireHub(c, q, spec.Hub); err != nil {
			return err
		}
		var tenantStatus string
		if err := q.QueryRow(c, `SELECT status FROM tenants WHERE id = $1`, spec.Tenant).Scan(&tenantStatus); err != nil {
			return mapNoRows(err, "tenant %s", spec.Tenant)
		}
		if tenantStatus != "active" {
			return invalid("tenant %s is %s", spec.Tenant, tenantStatus)
		}
		if err := requireTenantQueues(c, q, spec.Tenant, qs); err != nil {
			return err
		}
		scopeJSON, err := json.Marshal(qs.Stored())
		if err != nil {
			return err
		}
		if _, err := q.Exec(c, `INSERT INTO hub_tenant_service_contracts (id, hub_id, tenant_id, valid_until, service_scope)
		                        VALUES ($1, $2, $3, $4, $5::jsonb)`, id, spec.Hub, spec.Tenant, spec.ValidUntil, string(scopeJSON)); err != nil {
			if isUnique(err) {
				return fmt.Errorf("%w: hub %s already has a contract with tenant %s (change its status instead)", ErrConflict, spec.Hub, spec.Tenant)
			}
			return err
		}
		meta := map[string]any{"hub_id": spec.Hub, "queues": qs.Mode, "queue_ids": qs.QueueIDs}
		if spec.ValidUntil != nil {
			meta["valid_until"] = spec.ValidUntil.UTC().Format(time.RFC3339)
		}
		return s.audit(c, q, &spec.Tenant, "hub.contract.created", "hub_contract", id, meta)
	})
	return id, err
}

// SetContractScope replaces the contract's queue scope (all | listed | none) with an explicit choice; the other keys of service_scope are kept.
// This is also how a legacy_all contract (existing before migration 000219) is reviewed.
func (s *Service) SetContractScope(ctx context.Context, hub, tenant uuid.UUID, mode string, queues []uuid.UUID) error {
	if mode == "" {
		return invalid("choose the queue scope explicitly: all, listed or none")
	}
	qs, err := queueScopeOf(mode, queues)
	if err != nil {
		return err
	}
	return s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		var id uuid.UUID
		var prev map[string]any
		if err := q.QueryRow(c, `SELECT id, service_scope FROM hub_tenant_service_contracts WHERE hub_id = $1 AND tenant_id = $2 FOR UPDATE`, hub, tenant).Scan(&id, &prev); err != nil {
			return mapNoRows(err, "no contract between hub %s and tenant %s", hub, tenant)
		}
		if err := requireTenantQueues(c, q, tenant, qs); err != nil {
			return err
		}
		raw, err := json.Marshal(qs.Stored())
		if err != nil {
			return err
		}
		if _, err := q.Exec(c, `UPDATE hub_tenant_service_contracts SET service_scope = (service_scope - 'queues' - 'queue_ids') || $2::jsonb, updated_at = now() WHERE id = $1`, id, string(raw)); err != nil {
			return err
		}
		from := hubdomain.ParseQueueScope(prev)
		return s.audit(c, q, &tenant, "hub.contract.scope_changed", "hub_contract", id, map[string]any{"hub_id": hub,
			"from": from.Mode, "from_queue_ids": from.QueueIDs, "to": qs.Mode, "to_queue_ids": qs.QueueIDs})
	})
}

func (s *Service) SetContractStatus(ctx context.Context, hub, tenant uuid.UUID, status string) error {
	if status != "active" && status != "suspended" && status != "revoked" {
		return invalid("contract status must be active, suspended or revoked")
	}
	return s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		var id uuid.UUID
		var from string
		var until *time.Time
		if err := q.QueryRow(c, `SELECT id, status, valid_until FROM hub_tenant_service_contracts WHERE hub_id = $1 AND tenant_id = $2 FOR UPDATE`, hub, tenant).Scan(&id, &from, &until); err != nil {
			return mapNoRows(err, "no contract between hub %s and tenant %s", hub, tenant)
		}
		if from == status {
			return nil
		}
		if status == "active" && until != nil && !until.After(s.now()) {
			return invalid("the contract expired on %s; it cannot be reactivated without a new validity", until.UTC().Format(time.RFC3339))
		}
		if _, err := q.Exec(c, `UPDATE hub_tenant_service_contracts SET status = $2, updated_at = now() WHERE id = $1`, id, status); err != nil {
			return err
		}
		return s.audit(c, q, &tenant, "hub.contract.status_changed", "hub_contract", id, map[string]any{"hub_id": hub, "from": from, "to": status})
	})
}

// ---------------------------------------------------------------- grants

type GrantSpec struct {
	Hub, Tenant, User uuid.UUID
	ValidUntil        *time.Time
	// CanReply lets the agent claim and reply in the tenant's conversations. Default false: read-only (least privilege).
	// Granting again sets it exactly as given, so renewing without it deliberately removes the capability.
	CanReply bool
	// Renew is the explicit "yes, widen it" for a grant that already exists. Without it, granting over an existing row can
	// only keep or narrow access: a revoked grant is not silently revived, a validity is not silently lifted or extended,
	// and read-only is not silently upgraded to reply. (Codex review: re-running `grant add` must not widen access.)
	Renew bool
	// ServingMode is the Access panel's mode ("read" | "reply"): besides can_reply, the grant's KEYS are written from the panel's preset (PanelModeKeys),
	// inside the contract's ceiling, so the person can work in the Workspace (W5/W6 passo 2). "" keeps the keys untouched (hubctl `grant add`; keys
	// are hubctl `serving grant`). See servingKeysForMode for how keys chosen before are kept or narrowed.
	ServingMode string
}

// PanelModePresets: what the Access panel's two modes mean as keys (existing presets, decisão do dono 2026-12-08). "read" = see the conversations,
// their files and the contact card (leitura); "reply" = that plus taking a conversation and answering it (atendimento).
var PanelModePresets = map[string]string{"read": "leitura", "reply": "atendimento"}

// PanelModeKeys is what a panel mode writes before the ceiling cut: its preset, and for "reply" also conversation.transfer (the legacy Hub inbox
// let whoever could reply hand a conversation to a colleague; decisão do orquestrador 2026-12-08). The hubctl preset atendimento is unchanged.
func PanelModeKeys(mode string) []string {
	keys := append([]string{}, ServingPresets[PanelModePresets[mode]]...)
	if mode == "reply" {
		keys = append(keys, "conversation.transfer")
	}
	return keys
}

// LegacyServingKeys is what the Hub's text inbox let a grant WITHOUT keys do, as keys (mirror of hub_legacy_serving_keys, migration 000229):
// read = list, open and read the text; reply = also take it, answer it (text and outbound files) and hand it over to a hub colleague or release it.
func LegacyServingKeys(canReply bool) []string {
	if canReply {
		return []string{"conversation.claim", "conversation.read", "conversation.reply", "conversation.transfer"}
	}
	return []string{"conversation.read"}
}

// readOnlyKeys are the keys a grant set to "read" keeps from keys it had before (chosen by hubctl): reading only, nothing that writes or takes.
var readOnlyKeys = map[string]bool{"conversation.read": true, "media.read": true, "contact.read": true, "account.read": true, "ticket.read": true,
	"topic.read": true, "attendance.history": true, "service.read": true, "group.read": true}

// servingKeysForMode computes the keys of a grant set from the panel. A new grant, a grant without keys or one coming back from revocation gets the
// mode's preset; a live grant whose keys were chosen before (hubctl presets such as completo_fin) is never narrowed by "reply" (preset added) and,
// for "read", keeps only its reading keys plus the preset. Everything is cut to the contract's ceiling; withheld = the preset's keys the ceiling lacks.
// The SetServing invariants hold on the result: claim needs read, reply needs claim, group.read needs read.
func servingKeysForMode(mode string, prior []string, priorLive bool, ceiling []string) (keys, withheld []string) {
	preset := PanelModeKeys(mode)
	set := map[string]bool{}
	if priorLive {
		for _, k := range prior {
			if mode == "reply" || readOnlyKeys[k] {
				set[k] = true
			}
		}
	}
	for _, k := range preset {
		set[k] = true
	}
	inCeiling := map[string]bool{}
	for _, k := range ceiling {
		inCeiling[k] = true
	}
	for k := range set {
		if !inCeiling[k] {
			delete(set, k)
		}
	}
	if !set["conversation.read"] {
		delete(set, "conversation.claim")
		delete(set, "group.read")
	}
	if !set["conversation.claim"] {
		delete(set, "conversation.reply")
		delete(set, "conversation.transfer")
	}
	keys = []string{}
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	withheld = []string{}
	for _, k := range preset {
		if !set[k] {
			withheld = append(withheld, k)
		}
	}
	sort.Strings(withheld)
	return keys, withheld
}

// Grant lets a hub member act on a tenant. The contract is derived from (hub, tenant), never supplied.
// Granting again over an existing grant keeps or narrows it; widening it needs GrantSpec.Renew.
func (s *Service) Grant(ctx context.Context, spec GrantSpec) (uuid.UUID, error) {
	if spec.Hub == uuid.Nil || spec.Tenant == uuid.Nil || spec.User == uuid.Nil {
		return uuid.Nil, invalid("hub, tenant and user are required")
	}
	if spec.ValidUntil != nil && !spec.ValidUntil.After(s.now()) {
		return uuid.Nil, invalid("valid_until must be in the future")
	}
	if spec.ServingMode != "" && PanelModePresets[spec.ServingMode] == "" {
		return uuid.Nil, invalid("serving mode must be read or reply")
	}
	if spec.ServingMode != "" && spec.CanReply != (spec.ServingMode == "reply") {
		return uuid.Nil, invalid("serving mode %q disagrees with can_reply", spec.ServingMode)
	}
	var id uuid.UUID
	err := s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		if err := s.guard(c, q, spec.Hub); err != nil {
			return err
		}
		if err := s.requireHub(c, q, spec.Hub); err != nil {
			return err
		}
		if err := requireActiveUser(c, q, spec.User); err != nil {
			return err
		}
		var member bool
		if err := q.QueryRow(c, `SELECT EXISTS (SELECT 1 FROM hub_memberships WHERE hub_id = $1 AND user_id = $2)`, spec.Hub, spec.User).Scan(&member); err != nil {
			return err
		}
		if !member {
			return invalid("user %s is not a member of hub %s; add them first", spec.User, spec.Hub)
		}
		var contract uuid.UUID
		var status string
		var until *time.Time
		var ceiling []string
		// FOR SHARE conflicts with SetContractStatus's FOR UPDATE: a contract revoked concurrently cannot be granted
		// against after the check (the check and the write see the same contract state). It also holds the ceiling (SetCeiling waits).
		if err := q.QueryRow(c, `SELECT id, status, valid_until, delegable_permissions FROM hub_tenant_service_contracts WHERE hub_id = $1 AND tenant_id = $2 FOR SHARE`, spec.Hub, spec.Tenant).Scan(&contract, &status, &until, &ceiling); err != nil {
			return mapNoRows(err, "no contract between hub %s and tenant %s", spec.Hub, spec.Tenant)
		}
		if status != "active" || (until != nil && !until.After(s.now())) {
			return invalid("the contract between hub %s and tenant %s is not active", spec.Hub, spec.Tenant)
		}
		if !spec.Renew {
			var exStatus string
			var exUntil *time.Time
			var exReply bool
			err := q.QueryRow(c, `SELECT status, valid_until, can_reply FROM effective_access_grants
			                      WHERE hub_id = $1 AND user_id = $2 AND tenant_id = $3 AND service_contract_id = $4 FOR UPDATE`,
				spec.Hub, spec.User, spec.Tenant, contract).Scan(&exStatus, &exUntil, &exReply)
			if err == nil {
				widens := exStatus != "active" ||
					(exUntil != nil && (spec.ValidUntil == nil || spec.ValidUntil.Truncate(time.Microsecond).After(*exUntil))) || // the column keeps microseconds
					(!exReply && spec.CanReply)
				if widens {
					return fmt.Errorf("%w: user %s already has a %s grant on tenant %s that this would widen; renew it explicitly", ErrConflict, spec.User, exStatus, spec.Tenant)
				}
			} else if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
		}
		// the keys before this call (the panel's mode keeps or narrows what hubctl chose; see servingKeysForMode)
		var priorKeys []string
		priorLive := false
		if spec.ServingMode != "" {
			var st string
			err := q.QueryRow(c, `SELECT status, permissions FROM effective_access_grants WHERE hub_id = $1 AND user_id = $2 AND tenant_id = $3 AND service_contract_id = $4 FOR UPDATE`,
				spec.Hub, spec.User, spec.Tenant, contract).Scan(&st, &priorKeys)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			priorLive = err == nil && st == "active"
		}
		if err := q.QueryRow(c, `INSERT INTO effective_access_grants (hub_id, user_id, tenant_id, service_contract_id, valid_until, can_reply)
		                         VALUES ($1, $2, $3, $4, $5, $6)
		                         ON CONFLICT (hub_id, user_id, tenant_id, service_contract_id) DO UPDATE SET
		                           status = 'active', valid_until = EXCLUDED.valid_until, can_reply = EXCLUDED.can_reply,
		                           -- management survives a change of the reading/replying mode of a LIVE grant, but a grant that was
		                           -- revoked or suspended comes back WITHOUT it: renewing access never revives a delegation of management
		                           can_manage = CASE WHEN effective_access_grants.status = 'active' THEN effective_access_grants.can_manage ELSE false END,
		                           grant_version = effective_access_grants.grant_version + 1, updated_at = now()
		                         RETURNING id`, spec.Hub, spec.User, spec.Tenant, contract, spec.ValidUntil, spec.CanReply).Scan(&id); err != nil {
			return err
		}
		meta := map[string]any{"hub_id": spec.Hub, "user_id": spec.User, "contract_id": contract, "can_reply": spec.CanReply}
		if spec.ValidUntil != nil {
			meta["valid_until"] = spec.ValidUntil.UTC().Format(time.RFC3339)
		}
		if spec.ServingMode != "" {
			keys, withheld := servingKeysForMode(spec.ServingMode, priorKeys, priorLive, ceiling)
			// an explicit choice of the mode is also the administrator's review of a grant marked by migration 000229
			if _, err := q.Exec(c, `UPDATE effective_access_grants SET permissions = $2, serving_review_pending = false, serving_review_withheld = '{}', serving_backfilled_keys = NULL,
			                        grant_version = grant_version + 1, updated_at = now() WHERE id = $1`, id, keys); err != nil {
				return err
			}
			meta["mode"], meta["permissions"], meta["withheld_by_ceiling"] = spec.ServingMode, keys, withheld
		}
		return s.audit(c, q, &spec.Tenant, "hub.grant.granted", "hub_grant", id, meta)
	})
	if err != nil {
		return uuid.Nil, err
	}
	return id, nil
}

// RevokeGrant revokes the user's grant on the tenant. Revoking an already revoked grant is a no-op.
func (s *Service) RevokeGrant(ctx context.Context, hub, tenant, user uuid.UUID) error {
	return s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		if err := s.guard(c, q, hub); err != nil {
			return err
		}
		var id uuid.UUID
		var status string
		if err := q.QueryRow(c, `SELECT id, status FROM effective_access_grants WHERE hub_id = $1 AND tenant_id = $2 AND user_id = $3 FOR UPDATE`, hub, tenant, user).Scan(&id, &status); err != nil {
			return mapNoRows(err, "user %s has no grant on tenant %s in hub %s", user, tenant, hub)
		}
		if status == "revoked" {
			return nil
		}
		if _, err := q.Exec(c, `UPDATE effective_access_grants SET status = 'revoked', can_manage = false, grant_version = grant_version + 1, updated_at = now() WHERE id = $1`, id); err != nil {
			return err
		}
		return s.audit(c, q, &tenant, "hub.grant.revoked", "hub_grant", id, map[string]any{"hub_id": hub, "user_id": user, "from": status})
	})
}

// SetManage switches the delegated MANAGEMENT of channels/integrations on or off for one live grant (ADR-0038 phase 3). It is never
// implied by reading or replying, and it needs an active grant: management without the right to see the instance makes no sense.
func (s *Service) SetManage(ctx context.Context, hub, tenant, user uuid.UUID, can bool) error {
	return s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		if err := s.guard(c, q, hub); err != nil {
			return err
		}
		// the contract must be live and stay live until this transaction ends (a suspension in flight waits for it): management cannot be staged on an ended contract
		var contract string
		if err := q.QueryRow(c, `SELECT CASE WHEN status = 'active' AND valid_from <= now() AND (valid_until IS NULL OR valid_until > now()) THEN 'active' ELSE status || ' (not valid now)' END
		                         FROM hub_tenant_service_contracts WHERE hub_id = $1 AND tenant_id = $2 FOR SHARE`, hub, tenant).Scan(&contract); err != nil {
			return mapNoRows(err, "no contract between hub %s and tenant %s", hub, tenant)
		}
		if contract != "active" {
			return invalid("the contract is %s: management cannot be changed", contract)
		}
		var id uuid.UUID
		var status string
		var prev bool
		if err := q.QueryRow(c, `SELECT id, status, can_manage FROM effective_access_grants WHERE hub_id = $1 AND tenant_id = $2 AND user_id = $3 FOR UPDATE`, hub, tenant, user).Scan(&id, &status, &prev); err != nil {
			return mapNoRows(err, "user %s has no grant on tenant %s in hub %s", user, tenant, hub)
		}
		if status != "active" {
			return invalid("the grant is %s: give the person access first", status)
		}
		if prev == can {
			return nil
		}
		if _, err := q.Exec(c, `UPDATE effective_access_grants SET can_manage = $2, grant_version = grant_version + 1, updated_at = now() WHERE id = $1`, id, can); err != nil {
			return err
		}
		return s.audit(c, q, &tenant, "hub.grant.manage_changed", "hub_grant", id, map[string]any{"hub_id": hub, "user_id": user, "can_manage": can})
	})
}

// ---------------------------------------------------------------- delegated serving (ADR-0040)

// ServingPresets are named sets of permission keys. "atendimento" is what an agent needs to attend an instance end to end (read, claim, reply,
// open the files, read the contact card); "classificacao" is that plus saying who the contact is (kind, companies, name and e-mail: contact.classify,
// account.read; phase 04a); "chamados" is that plus opening the ERP ticket of a conversation the agent holds (ticket.read, ticket.create; phase 04b);
// "completo" is that plus handing a conversation over to a colleague and the notes of the contact (conversation.transfer, contact.note; phase 04c);
// "completo_fin" is "completo" plus ending the attendance of a conversation the agent holds (conversation.finalize; phase 05b); "completo_pleno" is every optional key together (transfer and notes, finalize, memory of the contact, AI: phase 07 adds the AI draft of the closing, which needs ai.assist and conversation.finalize); "completo_ia" is "completo" plus the AI summary of a conversation (ai.assist; phase 05): the conversation text goes to the platform's AI provider, so it is never in
// a preset by default; "leitura" is the read-only part, without claiming or replying. No preset carries group.read (ADR-0062 G4): the company's
// WhatsApp groups are delegated only by naming the key explicitly, in the ceiling AND in the grant.
var ServingPresets = map[string][]string{
	"atendimento":    {"conversation.read", "conversation.claim", "conversation.reply", "media.read", "contact.read"},
	"classificacao":  {"conversation.read", "conversation.claim", "conversation.reply", "media.read", "contact.read", "contact.classify", "account.read"},
	"chamados":       {"conversation.read", "conversation.claim", "conversation.reply", "media.read", "contact.read", "contact.classify", "account.read", "ticket.read", "ticket.create"},
	"completo":       {"conversation.read", "conversation.claim", "conversation.reply", "media.read", "contact.read", "contact.classify", "account.read", "ticket.read", "ticket.create", "conversation.transfer", "contact.note"},
	"completo_fin":   {"conversation.read", "conversation.claim", "conversation.reply", "media.read", "contact.read", "contact.classify", "account.read", "ticket.read", "ticket.create", "conversation.transfer", "contact.note", "conversation.finalize"},
	"completo_hist":  {"conversation.read", "conversation.claim", "conversation.reply", "media.read", "contact.read", "contact.classify", "account.read", "ticket.read", "ticket.create", "conversation.transfer", "contact.note", "attendance.history", "followup.resolve"},
	"completo_pleno": {"conversation.read", "conversation.claim", "conversation.reply", "media.read", "contact.read", "contact.classify", "account.read", "ticket.read", "ticket.create", "conversation.transfer", "contact.note", "conversation.finalize", "attendance.history", "followup.resolve", "ai.assist"},
	"completo_ia":    {"conversation.read", "conversation.claim", "conversation.reply", "media.read", "contact.read", "contact.classify", "account.read", "ticket.read", "ticket.create", "conversation.transfer", "contact.note", "ai.assist"},
	// CP.03: the Copilot for a Hub agent: attend, read the CRM tickets and prepare the ones the agent may confirm (ticket.create/update), plus service.read (read-only: it is how the panel learns WHICH company the attendance is bound to; without it the
	// Hub inbox shows "Empresa não selecionada" and the CRM tools have no company; found by journey CJ21) and copilot.use. Not part of any
	// other preset; the contract's ceiling must carry copilot.use too, and the server switch OMNIRA_COPILOT_DELEGATED_ENABLED must be on.
	"copiloto": {"conversation.read", "conversation.claim", "conversation.reply", "media.read", "contact.read", "ticket.read", "ticket.create", "ticket.update", "service.read", "copilot.use"},
	"leitura":  {"conversation.read", "media.read", "contact.read"},
}

// cleanKeys sorts, de-duplicates and checks that every key can be delegated at all (it has a row in permission_domains).
func cleanKeys(ctx context.Context, q platformdb.Querier, keys []string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	sort.Strings(out)
	for _, k := range out {
		var ok bool
		if err := q.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM permission_domains WHERE permission_key = $1)`, k).Scan(&ok); err != nil {
			return nil, err
		}
		if !ok {
			return nil, invalid("%q cannot be delegated to a hub (it is not a delegable permission)", k)
		}
	}
	if out == nil {
		out = []string{}
	}
	return out, nil
}

// SetCeiling replaces the permission keys the CONTRACT lets the hub delegate to the people it serves this company with. It is a platform
// decision (made with the company's consent), so it is reached through hubctl and not through the hub's own panel. Lowering it takes effect
// at once: what a grant may use is always the grant AND the ceiling, evaluated live.
func (s *Service) SetCeiling(ctx context.Context, hub, tenant uuid.UUID, keys []string) error {
	return s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		if err := s.guard(c, q, hub); err != nil {
			return err
		}
		clean, err := cleanKeys(c, q, keys)
		if err != nil {
			return err
		}
		var id uuid.UUID
		if err := q.QueryRow(c, `SELECT id FROM hub_tenant_service_contracts WHERE hub_id = $1 AND tenant_id = $2 FOR UPDATE`, hub, tenant).Scan(&id); err != nil {
			return mapNoRows(err, "no contract between hub %s and tenant %s", hub, tenant)
		}
		if _, err := q.Exec(c, `UPDATE hub_tenant_service_contracts SET delegable_permissions = $2, updated_at = now() WHERE id = $1`, id, clean); err != nil {
			return err
		}
		return s.audit(c, q, &tenant, "hub.contract.ceiling_changed", "hub_contract", id, map[string]any{"hub_id": hub, "delegable_permissions": clean})
	})
}

// SetServing replaces the permission keys of one live grant. They must lie inside the contract's ceiling. Replying needs claiming and claiming
// needs reading (an agent cannot answer what they may not take, nor take what they may not see); can_reply follows the key 'conversation.reply',
// so the two ways the system knows "may answer" cannot disagree after this call. The contract row is held (FOR SHARE) while the keys are checked against
// its ceiling, so a SetCeiling running at the same moment waits instead of leaving a grant above the ceiling (Codex review).
func (s *Service) SetServing(ctx context.Context, hub, tenant, user uuid.UUID, keys []string) error {
	return s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		if err := s.guard(c, q, hub); err != nil {
			return err
		}
		clean, err := cleanKeys(c, q, keys)
		if err != nil {
			return err
		}
		has := func(k string) bool {
			for _, x := range clean {
				if x == k {
					return true
				}
			}
			return false
		}
		if has("conversation.reply") && !has("conversation.claim") {
			return invalid("conversation.reply needs conversation.claim")
		}
		if (has("conversation.claim") || has("conversation.reply")) && !has("conversation.read") {
			return invalid("claiming or replying needs conversation.read")
		}
		// ADR-0062 G4: group.read opens the company's WhatsApp group conversations (inside the contract's queue scope) on top of reading conversations
		if has("group.read") && !has("conversation.read") {
			return invalid("group.read needs conversation.read")
		}
		var grant uuid.UUID
		var status string
		var ceiling []string
		err = q.QueryRow(c, `
			SELECT g.id, g.status, k.delegable_permissions
			FROM effective_access_grants g JOIN hub_tenant_service_contracts k ON k.id = g.service_contract_id
			WHERE g.hub_id = $1 AND g.tenant_id = $2 AND g.user_id = $3 FOR UPDATE OF g FOR SHARE OF k`, hub, tenant, user).Scan(&grant, &status, &ceiling)
		if err != nil {
			return mapNoRows(err, "user %s has no grant on tenant %s in hub %s", user, tenant, hub)
		}
		if status != "active" {
			return invalid("the grant is %s: give the person access first", status)
		}
		inCeiling := map[string]bool{}
		for _, k := range ceiling {
			inCeiling[k] = true
		}
		for _, k := range clean {
			if !inCeiling[k] {
				return invalid("%q is above the contract's ceiling for this company: the platform must delegate it first", k)
			}
		}
		if _, err := q.Exec(c, `UPDATE effective_access_grants SET permissions = $2, can_reply = $3, serving_review_pending = false, serving_review_withheld = '{}', serving_backfilled_keys = NULL,
		                        grant_version = grant_version + 1, updated_at = now() WHERE id = $1`,
			grant, clean, has("conversation.reply")); err != nil {
			return err
		}
		return s.audit(c, q, &tenant, "hub.grant.serving_changed", "hub_grant", grant, map[string]any{"hub_id": hub, "user_id": user, "permissions": clean})
	})
}

// KeepServingReview answers the review of a grant marked by migration 000229 by keeping it exactly as it is: the keys stay (only what the Hub inbox
// already gave), the mark goes. Needs a live grant that is marked; audited with what was kept and what stays withheld.
func (s *Service) KeepServingReview(ctx context.Context, hub, tenant, user uuid.UUID) error {
	return s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		if err := s.guard(c, q, hub); err != nil {
			return err
		}
		var id uuid.UUID
		var status string
		var pending bool
		var keys, withheld []string
		if err := q.QueryRow(c, `SELECT id, status, serving_review_pending, permissions, serving_review_withheld FROM effective_access_grants
		                         WHERE hub_id = $1 AND tenant_id = $2 AND user_id = $3 FOR UPDATE`, hub, tenant, user).Scan(&id, &status, &pending, &keys, &withheld); err != nil {
			return mapNoRows(err, "user %s has no grant on tenant %s in hub %s", user, tenant, hub)
		}
		if status != "active" {
			return invalid("the grant is %s", status)
		}
		if !pending {
			return nil // idempotent
		}
		if _, err := q.Exec(c, `UPDATE effective_access_grants SET serving_review_pending = false, serving_review_withheld = '{}', serving_backfilled_keys = NULL, updated_at = now() WHERE id = $1`, id); err != nil {
			return err
		}
		return s.audit(c, q, &tenant, "hub.grant.review_kept", "hub_grant", id, map[string]any{"hub_id": hub, "user_id": user, "permissions": keys, "not_granted": withheld})
	})
}

// ---------------------------------------------------------------- reading

type Summary struct {
	Hub       HubInfo
	Members   []MemberInfo
	Contracts []ContractInfo
	Grants    []GrantInfo
}
type HubInfo struct {
	ID           uuid.UUID
	Name, Status string
}
type MemberInfo struct {
	UserID      uuid.UUID
	Email, Role string
}
type ContractInfo struct {
	TenantID   uuid.UUID
	TenantName string
	Status     string
	ValidUntil *time.Time
	QueueIDs   []string
	Restricted bool
	// QueueMode: all | listed | none | legacy_all (migration 000219); NeedsReview for legacy_all.
	QueueMode   string
	NeedsReview bool
}
type GrantInfo struct {
	UserID, TenantID uuid.UUID
	Status           string
	ValidUntil       *time.Time
	CanReply         bool
}

// Describe is read-only and is the operator's way to check what a hub can currently do.
func (s *Service) Describe(ctx context.Context, hub uuid.UUID) (Summary, error) {
	var out Summary
	err := s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		if err := q.QueryRow(c, `SELECT id, name, status FROM service_hubs WHERE id = $1`, hub).Scan(&out.Hub.ID, &out.Hub.Name, &out.Hub.Status); err != nil {
			return mapNoRows(err, "hub %s", hub)
		}
		rows, err := q.Query(c, `SELECT hm.user_id, COALESCE(u.email, ''), r.key FROM hub_memberships hm JOIN users u ON u.id = hm.user_id JOIN roles r ON r.id = hm.role_id WHERE hm.hub_id = $1 ORDER BY r.key, u.email`, hub)
		if err != nil {
			return err
		}
		for rows.Next() {
			var m MemberInfo
			if err := rows.Scan(&m.UserID, &m.Email, &m.Role); err != nil {
				rows.Close()
				return err
			}
			out.Members = append(out.Members, m)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = q.Query(c, `SELECT c.tenant_id, COALESCE(NULLIF(t.trade_name, ''), t.legal_name), c.status, c.valid_until, c.service_scope
		                        FROM hub_tenant_service_contracts c JOIN tenants t ON t.id = c.tenant_id WHERE c.hub_id = $1 ORDER BY 2`, hub)
		if err != nil {
			return err
		}
		for rows.Next() {
			var ci ContractInfo
			var scope map[string]any
			if err := rows.Scan(&ci.TenantID, &ci.TenantName, &ci.Status, &ci.ValidUntil, &scope); err != nil {
				rows.Close()
				return err
			}
			qs := hubdomain.ParseQueueScope(scope)
			ci.QueueMode, ci.QueueIDs, ci.NeedsReview = qs.Mode, qs.QueueIDs, qs.NeedsReview
			ci.Restricted = qs.Mode == hubdomain.QueueScopeListed || qs.Mode == hubdomain.QueueScopeNone
			out.Contracts = append(out.Contracts, ci)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		rows, err = q.Query(c, `SELECT user_id, tenant_id, status, valid_until, can_reply FROM effective_access_grants WHERE hub_id = $1 ORDER BY tenant_id, user_id`, hub)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var g GrantInfo
			if err := rows.Scan(&g.UserID, &g.TenantID, &g.Status, &g.ValidUntil, &g.CanReply); err != nil {
				return err
			}
			out.Grants = append(out.Grants, g)
		}
		return rows.Err()
	})
	return out, err
}

// FindUserByEmail resolves an operator-supplied e-mail to exactly one user (case-insensitive). Zero or several matches are errors:
// provisioning never guesses who a grant is for.
func (s *Service) FindUserByEmail(ctx context.Context, email string) (uuid.UUID, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return uuid.Nil, invalid("e-mail is required")
	}
	var ids []uuid.UUID
	err := s.tx(ctx, func(c context.Context, q platformdb.Querier) error {
		rows, err := q.Query(c, `SELECT id FROM users WHERE lower(email) = lower($1) LIMIT 2`, email)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id uuid.UUID
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		return uuid.Nil, err
	}
	switch len(ids) {
	case 0:
		return uuid.Nil, notFound("no user with e-mail %s", email)
	case 1:
		return ids[0], nil
	default:
		return uuid.Nil, invalid("e-mail %s matches more than one user; use --user with the id", email)
	}
}

// ---------------------------------------------------------------- helpers

func (s *Service) requireHub(ctx context.Context, q platformdb.Querier, hub uuid.UUID) error {
	var status string
	if err := q.QueryRow(ctx, `SELECT status FROM service_hubs WHERE id = $1`, hub).Scan(&status); err != nil {
		return mapNoRows(err, "hub %s", hub)
	}
	if status != "active" {
		return invalid("hub %s is %s", hub, status)
	}
	return nil
}

func requireActiveUser(ctx context.Context, q platformdb.Querier, user uuid.UUID) error {
	var status string
	if err := q.QueryRow(ctx, `SELECT status FROM users WHERE id = $1`, user).Scan(&status); err != nil {
		return mapNoRows(err, "user %s", user)
	}
	if status != "active" {
		return invalid("user %s is %s", user, status)
	}
	return nil
}
