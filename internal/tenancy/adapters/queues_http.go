package adapters

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	auditports "github.com/omnira/omnira/internal/audit/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// QueuesHandler manages the tenant's queues ("groups" in the UI): list with
// real counts, create, rename, change mode, choose the default and delete.
//
// The default queue is what routes new conversations (internal/inbox/adapters
// PostgresInboundStore.RouteNew): without one, a new conversation is not
// routed at all. That is why the API refuses to unset the default (only to
// switch it) and refuses to delete it. Permissions come from the role matrix
// (agent.read / agent.manage); RLS still scopes every row to the tenant.
type QueuesHandler struct {
	pool  *pgxpool.Pool
	audit auditports.AuditEventRepository
}

func NewQueuesHandler(p *pgxpool.Pool, a auditports.AuditEventRepository) *QueuesHandler {
	return &QueuesHandler{pool: p, audit: a}
}

// LeastLoadedEnabled says whether the least_loaded strategy can be configured. It is only honoured by the central routing engine, so the
// API process sets it from OMNIRA_ROUTING_ENGINE_ENABLED (the same value the worker reads); with the engine off a queue could be
// configured with a mode that is silently ignored, so the API refuses instead.
var LeastLoadedEnabled = false

const (
	queueModeManual      = "manual"
	queueModeRoundRobin  = "round_robin"
	queueModeLeastLoaded = "least_loaded"
	queueNameMaxRunes    = 60
)

// queueItem never carries tenant_id: the session already establishes it.
// member_count / available_count describe queue eligibility, not presence.
type queueItem struct {
	ID                    uuid.UUID `json:"id"`
	Name                  string    `json:"name"`
	Mode                  string    `json:"mode"`
	IsDefault             bool      `json:"is_default"`
	MemberCount           int       `json:"member_count"`
	AvailableCount        int       `json:"available_count"`
	OpenConversationCount int       `json:"open_conversation_count"`
	CreatedAt             time.Time `json:"created_at"`
	UpdatedAt             time.Time `json:"updated_at"`
}

const queueSelect = `SELECT q.id, q.name, q.mode, q.is_default, q.created_at, q.updated_at,
	(SELECT count(*) FROM queue_members m WHERE m.tenant_id = q.tenant_id AND m.queue_id = q.id),
	(SELECT count(*) FROM queue_members m WHERE m.tenant_id = q.tenant_id AND m.queue_id = q.id AND m.active AND m.available),
	(SELECT count(*) FROM conversations c WHERE c.tenant_id = q.tenant_id AND c.queue_id = q.id AND c.status = 'open')
	FROM queues q`

func scanQueue(row interface{ Scan(dest ...any) error }) (queueItem, error) {
	var it queueItem
	err := row.Scan(&it.ID, &it.Name, &it.Mode, &it.IsDefault, &it.CreatedAt, &it.UpdatedAt,
		&it.MemberCount, &it.AvailableCount, &it.OpenConversationCount)
	return it, err
}

func (h *QueuesHandler) authorize(w http.ResponseWriter, r *http.Request, permission string) (*tenancydomain.TenantContext, bool) {
	tc, err := (&TeamHandler{pool: h.pool}).authorize(r, permission)
	if err != nil {
		respondAuthzError(w, err)
		return nil, false
	}
	return tc, true
}

func queueIDParam(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue("queue_id"))
	if err != nil {
		http.Error(w, "invalid queue_id", http.StatusBadRequest)
		return uuid.Nil, false
	}
	return id, true
}

func validQueueName(raw string) (string, bool) {
	name := strings.TrimSpace(raw)
	n := utf8.RuneCountInString(name)
	return name, n >= 1 && n <= queueNameMaxRunes
}

// nameTaken answers "is this name already used by another queue of the tenant?"
// with a plain SELECT, so the common duplicate path ends in a clean 409 instead
// of a unique-violation that aborts the session transaction. The constraint
// still guards the race between two concurrent requests.
func nameTaken(r *http.Request, q platformdb.Querier, tenantID uuid.UUID, name string, exceptID uuid.UUID) (bool, error) {
	var taken bool
	err := q.QueryRow(r.Context(),
		`SELECT EXISTS(SELECT 1 FROM queues WHERE tenant_id = $1 AND name = $2 AND id <> $3)`, tenantID, name, exceptID).Scan(&taken)
	return taken, err
}

func isUniqueViolation(err error, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505" && pgErr.ConstraintName == constraint
}

func writeQueueJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (h *QueuesHandler) record(r *http.Request, id uuid.UUID, action auditdomain.AuditAction, meta map[string]any) {
	if h.audit == nil {
		return
	}
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil {
		return
	}
	ev, err := auditdomain.NewAuditEvent(tc.TenantID, tc.ActorID, action, auditdomain.ResourceQueue, id, auditdomain.OutcomeSuccess, uuid.Nil)
	if err != nil {
		return
	}
	for k, v := range meta {
		ev.SetMetadata(k, v)
	}
	_ = h.audit.Store(r.Context(), ev)
}

// List returns every queue of the tenant, default first, with real counts.
func (h *QueuesHandler) List(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.authorize(w, r, "agent.read")
	if !ok {
		return
	}
	rows, err := platformdb.QuerierFromContext(r.Context(), h.pool).Query(r.Context(),
		queueSelect+` WHERE q.tenant_id = $1 ORDER BY q.is_default DESC, q.name ASC, q.id ASC`, tc.TenantID)
	if err != nil {
		http.Error(w, "failed to list queues", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	items := []queueItem{}
	for rows.Next() {
		it, scanErr := scanQueue(rows)
		if scanErr != nil {
			http.Error(w, "failed to read queues", http.StatusInternalServerError)
			return
		}
		items = append(items, it)
	}
	if rows.Err() != nil {
		http.Error(w, "failed to read queues", http.StatusInternalServerError)
		return
	}
	writeQueueJSON(w, http.StatusOK, map[string]any{"items": items, "count": len(items)})
}

// Options: GET /inbox/queue-options - the queues a person may send a conversation to ("Enviar para uma fila"): names only, no counts, no members. Needs
// conversation.claim (any agent; the plain agent has no agent.read, which is what List needs). A queue whose sector is switched off is left out, because routing refuses it.
func (h *QueuesHandler) Options(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.authorize(w, r, "conversation.claim")
	if !ok {
		return
	}
	rows, err := platformdb.QuerierFromContext(r.Context(), h.pool).Query(r.Context(), `
		SELECT q.id, q.name, q.mode, q.is_default
		FROM queues q LEFT JOIN sectors sc ON sc.tenant_id = q.tenant_id AND sc.id = q.sector_id
		WHERE q.tenant_id = $1 AND COALESCE(sc.active, true)
		ORDER BY q.is_default DESC, q.name ASC, q.id ASC`, tc.TenantID)
	if err != nil {
		http.Error(w, "failed to list queues", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	type option struct {
		ID        uuid.UUID `json:"id"`
		Name      string    `json:"name"`
		Mode      string    `json:"mode"`
		IsDefault bool      `json:"is_default"`
	}
	items := []option{}
	for rows.Next() {
		var o option
		if err := rows.Scan(&o.ID, &o.Name, &o.Mode, &o.IsDefault); err != nil {
			http.Error(w, "failed to read queues", http.StatusInternalServerError)
			return
		}
		items = append(items, o)
	}
	if rows.Err() != nil {
		http.Error(w, "failed to read queues", http.StatusInternalServerError)
		return
	}
	writeQueueJSON(w, http.StatusOK, map[string]any{"items": items})
}

type createQueueRequest struct {
	Name      string `json:"name"`
	Mode      string `json:"mode"`
	IsDefault bool   `json:"is_default"`
}

// Create adds a queue. mode defaults to manual; is_default makes it the queue
// that routes new conversations (switching it away from the previous one).
func (h *QueuesHandler) Create(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.authorize(w, r, "agent.manage")
	if !ok {
		return
	}
	var req createQueueRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	name, valid := validQueueName(req.Name)
	if !valid {
		http.Error(w, "name must have 1 to 60 characters", http.StatusBadRequest)
		return
	}
	mode := req.Mode
	if mode == "" {
		mode = queueModeManual
	}
	if mode != queueModeManual && mode != queueModeRoundRobin && mode != queueModeLeastLoaded {
		http.Error(w, "mode must be manual, round_robin or least_loaded", http.StatusBadRequest)
		return
	}
	if mode == queueModeLeastLoaded && !LeastLoadedEnabled {
		http.Error(w, "least_loaded needs the central routing engine, which is not enabled", http.StatusConflict)
		return
	}

	q := platformdb.QuerierFromContext(r.Context(), h.pool)
	if taken, err := nameTaken(r, q, tc.TenantID, name, uuid.Nil); err != nil {
		http.Error(w, "failed to check the queue name", http.StatusInternalServerError)
		return
	} else if taken {
		http.Error(w, "a queue with this name already exists", http.StatusConflict)
		return
	}
	if req.IsDefault {
		if _, err := q.Exec(r.Context(), `UPDATE queues SET is_default = false, updated_at = now() WHERE tenant_id = $1 AND is_default`, tc.TenantID); err != nil {
			http.Error(w, "failed to switch the default queue", http.StatusInternalServerError)
			return
		}
	}
	id := uuid.New()
	if _, err := q.Exec(r.Context(),
		`INSERT INTO queues (id, tenant_id, name, mode, is_default) VALUES ($1,$2,$3,$4,$5)`,
		id, tc.TenantID, name, mode, req.IsDefault); err != nil {
		if isUniqueViolation(err, "queues_tenant_id_name_key") {
			http.Error(w, "a queue with this name already exists", http.StatusConflict)
			return
		}
		http.Error(w, "failed to create queue", http.StatusInternalServerError)
		return
	}
	it, err := scanQueue(q.QueryRow(r.Context(), queueSelect+` WHERE q.tenant_id = $1 AND q.id = $2`, tc.TenantID, id))
	if err != nil {
		http.Error(w, "failed to read queue", http.StatusInternalServerError)
		return
	}
	h.record(r, id, auditdomain.ActionQueueCreated, map[string]any{"mode": mode, "is_default": req.IsDefault})
	writeQueueJSON(w, http.StatusCreated, it)
}

type updateQueueRequest struct {
	Name      *string `json:"name"`
	Mode      *string `json:"mode"`
	IsDefault *bool   `json:"is_default"`
}

// Update renames a queue, changes its mode and/or makes it the default. The
// default cannot be unset, only switched to another queue: with no default the
// tenant stops routing new conversations.
func (h *QueuesHandler) Update(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.authorize(w, r, "agent.manage")
	if !ok {
		return
	}
	id, ok := queueIDParam(w, r)
	if !ok {
		return
	}
	var req updateQueueRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	if req.Name == nil && req.Mode == nil && req.IsDefault == nil {
		http.Error(w, "name, mode or is_default required", http.StatusBadRequest)
		return
	}
	var name string
	if req.Name != nil {
		n, valid := validQueueName(*req.Name)
		if !valid {
			http.Error(w, "name must have 1 to 60 characters", http.StatusBadRequest)
			return
		}
		name = n
	}
	if req.Mode != nil && *req.Mode != queueModeManual && *req.Mode != queueModeRoundRobin && *req.Mode != queueModeLeastLoaded {
		http.Error(w, "mode must be manual, round_robin or least_loaded", http.StatusBadRequest)
		return
	}
	if req.Mode != nil && *req.Mode == queueModeLeastLoaded && !LeastLoadedEnabled {
		http.Error(w, "least_loaded needs the central routing engine, which is not enabled", http.StatusConflict)
		return
	}

	q := platformdb.QuerierFromContext(r.Context(), h.pool)
	var currentDefault bool
	if err := q.QueryRow(r.Context(), `SELECT is_default FROM queues WHERE tenant_id = $1 AND id = $2`, tc.TenantID, id).Scan(&currentDefault); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "queue not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to read queue", http.StatusInternalServerError)
		return
	}
	if req.IsDefault != nil && !*req.IsDefault && currentDefault {
		http.Error(w, "choose another queue as the default instead of unsetting it", http.StatusConflict)
		return
	}

	if req.Name != nil {
		if taken, err := nameTaken(r, q, tc.TenantID, name, id); err != nil {
			http.Error(w, "failed to check the queue name", http.StatusInternalServerError)
			return
		} else if taken {
			http.Error(w, "a queue with this name already exists", http.StatusConflict)
			return
		}
	}

	switchedDefault := req.IsDefault != nil && *req.IsDefault && !currentDefault
	if switchedDefault {
		if _, err := q.Exec(r.Context(), `UPDATE queues SET is_default = false, updated_at = now() WHERE tenant_id = $1 AND is_default`, tc.TenantID); err != nil {
			http.Error(w, "failed to switch the default queue", http.StatusInternalServerError)
			return
		}
	}
	if _, err := q.Exec(r.Context(), `UPDATE queues SET
		name = COALESCE($3, name), mode = COALESCE($4, mode), is_default = is_default OR $5, updated_at = now()
		WHERE tenant_id = $1 AND id = $2`,
		tc.TenantID, id, nilIfEmpty(req.Name, name), req.Mode, switchedDefault); err != nil {
		if isUniqueViolation(err, "queues_tenant_id_name_key") {
			http.Error(w, "a queue with this name already exists", http.StatusConflict)
			return
		}
		http.Error(w, "failed to update queue", http.StatusInternalServerError)
		return
	}
	it, err := scanQueue(q.QueryRow(r.Context(), queueSelect+` WHERE q.tenant_id = $1 AND q.id = $2`, tc.TenantID, id))
	if err != nil {
		http.Error(w, "failed to read queue", http.StatusInternalServerError)
		return
	}
	if switchedDefault {
		h.record(r, id, auditdomain.ActionQueueDefaultChanged, nil)
	}
	if req.Name != nil || req.Mode != nil {
		h.record(r, id, auditdomain.ActionQueueUpdated, map[string]any{"renamed": req.Name != nil, "mode_changed": req.Mode != nil})
	}
	writeQueueJSON(w, http.StatusOK, it)
}

func nilIfEmpty(p *string, v string) *string {
	if p == nil {
		return nil
	}
	return &v
}

// Delete removes a queue and its member assignments. It refuses the default
// queue (it routes new conversations) and any queue that still holds
// conversations (the database restricts it; the check gives a clear answer).
func (h *QueuesHandler) Delete(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.authorize(w, r, "agent.manage")
	if !ok {
		return
	}
	id, ok := queueIDParam(w, r)
	if !ok {
		return
	}
	q := platformdb.QuerierFromContext(r.Context(), h.pool)
	var isDefault bool
	var conversations, members int
	if err := q.QueryRow(r.Context(), `SELECT is_default,
		(SELECT count(*) FROM conversations c WHERE c.tenant_id = q.tenant_id AND c.queue_id = q.id),
		(SELECT count(*) FROM queue_members m WHERE m.tenant_id = q.tenant_id AND m.queue_id = q.id)
		FROM queues q WHERE q.tenant_id = $1 AND q.id = $2`, tc.TenantID, id).Scan(&isDefault, &conversations, &members); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "queue not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to read queue", http.StatusInternalServerError)
		return
	}
	if isDefault {
		http.Error(w, "the default queue cannot be deleted; choose another default first", http.StatusConflict)
		return
	}
	if conversations > 0 {
		http.Error(w, "the queue still has conversations and cannot be deleted", http.StatusConflict)
		return
	}
	var lines int
	if err := q.QueryRow(r.Context(), `SELECT count(*) FROM channel_connections WHERE tenant_id = $1 AND default_queue_id = $2`, tc.TenantID, id).Scan(&lines); err != nil {
		http.Error(w, "failed to read queue", http.StatusInternalServerError)
		return
	}
	if lines > 0 {
		http.Error(w, "a channel line still sends new conversations to this queue; move the line first", http.StatusConflict)
		return
	}
	// quick replies of the queue (migration 000225, FK RESTRICT): never lost, never widened to the whole company by a delete. The count runs under the
	// caller's RLS; a reply it cannot see still blocks the DELETE below through the foreign key (same 409).
	var replies int
	if err := q.QueryRow(r.Context(), `SELECT count(*) FROM quick_replies WHERE tenant_id = $1 AND queue_id = $2`, tc.TenantID, id).Scan(&replies); err != nil {
		http.Error(w, "failed to read queue", http.StatusInternalServerError)
		return
	}
	if replies > 0 {
		http.Error(w, "the queue still has quick replies; move them to another queue first", http.StatusConflict)
		return
	}
	if _, err := q.Exec(r.Context(), `DELETE FROM queues WHERE tenant_id = $1 AND id = $2`, tc.TenantID, id); err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "23503" { // a line (or a conversation) was pointed at the queue between the check and the delete
			http.Error(w, "the queue is still in use and cannot be deleted", http.StatusConflict)
			return
		}
		http.Error(w, "failed to delete queue", http.StatusInternalServerError)
		return
	}
	h.record(r, id, auditdomain.ActionQueueDeleted, map[string]any{"members_removed": members})
	w.WriteHeader(http.StatusNoContent)
}

// ---- Sector entry rule (ADR-0043, S2): which queue a channel line sends NEW conversations to ----

type lineQueueItem struct {
	ConnectionID uuid.UUID `json:"connection_id"`
	QueueID      uuid.UUID `json:"queue_id"`
}

// ListLineQueues answers which lines name a queue of their own (a line absent from the list uses the tenant's default queue).
func (h *QueuesHandler) ListLineQueues(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.authorize(w, r, "agent.read")
	if !ok {
		return
	}
	rows, err := platformdb.QuerierFromContext(r.Context(), h.pool).Query(r.Context(),
		`SELECT id, default_queue_id FROM channel_connections WHERE tenant_id = $1 AND default_queue_id IS NOT NULL ORDER BY created_at, id`, tc.TenantID)
	if err != nil {
		http.Error(w, "failed to list line queues", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	items := []lineQueueItem{}
	for rows.Next() {
		var it lineQueueItem
		if err := rows.Scan(&it.ConnectionID, &it.QueueID); err != nil {
			http.Error(w, "failed to read line queues", http.StatusInternalServerError)
			return
		}
		items = append(items, it)
	}
	if rows.Err() != nil {
		http.Error(w, "failed to read line queues", http.StatusInternalServerError)
		return
	}
	writeQueueJSON(w, http.StatusOK, map[string]any{"items": items, "count": len(items)})
}

type setLineQueueRequest struct {
	// QueueID null (or absent) clears the rule: the line goes back to the tenant's default queue.
	QueueID *uuid.UUID `json:"queue_id"`
}

// SetLineQueue points a channel line at a queue, or clears it. Affects conversations routed after the change: a
// conversation already routed never moves. The line and the queue must both belong to the caller's tenant (RLS and the
// composite foreign key); anything else is a plain 404, so existence in another tenant is not revealed.
func (h *QueuesHandler) SetLineQueue(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.authorize(w, r, "agent.manage")
	if !ok {
		return
	}
	// the line is channel configuration: the row policy of channel_connections lets only a tenant administrator update it, and
	// `channel.manage` is the permission that names that power (a supervisor has agent.manage but not this one)
	if _, ok := h.authorize(w, r, "channel.manage"); !ok {
		return
	}
	connID, err := uuid.Parse(r.PathValue("connection_id"))
	if err != nil {
		http.Error(w, "invalid connection_id", http.StatusBadRequest)
		return
	}
	var req setLineQueueRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "invalid body", http.StatusBadRequest)
		return
	}
	q := platformdb.QuerierFromContext(r.Context(), h.pool)
	if req.QueueID != nil {
		var exists bool
		if err := q.QueryRow(r.Context(), `SELECT EXISTS(SELECT 1 FROM queues WHERE tenant_id = $1 AND id = $2)`, tc.TenantID, *req.QueueID).Scan(&exists); err != nil {
			http.Error(w, "failed to read queue", http.StatusInternalServerError)
			return
		}
		if !exists {
			http.Error(w, "queue not found", http.StatusNotFound)
			return
		}
	}
	var previous *uuid.UUID
	if err := q.QueryRow(r.Context(), `SELECT default_queue_id FROM channel_connections WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tc.TenantID, connID).Scan(&previous); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "channel line not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to read channel line", http.StatusInternalServerError)
		return
	}
	tag, err := q.Exec(r.Context(), `UPDATE channel_connections SET default_queue_id = $3, updated_at = now() WHERE tenant_id = $1 AND id = $2`, tc.TenantID, connID, req.QueueID)
	if err != nil {
		http.Error(w, "failed to set the line queue", http.StatusInternalServerError)
		return
	}
	if tag.RowsAffected() != 1 { // the row policy filtered the update out: never answer success (nor audit) for a change that did not happen
		http.Error(w, "not allowed to change this channel line", http.StatusForbidden)
		return
	}
	meta := map[string]any{}
	if previous != nil {
		meta["previous_queue_id"] = previous.String()
	}
	if req.QueueID != nil {
		meta["queue_id"] = req.QueueID.String()
	}
	h.recordOn(r, auditdomain.ResourceChannelConnection, connID, auditdomain.ActionChannelLineQueueChanged, meta)
	writeQueueJSON(w, http.StatusOK, lineQueueItemOrEmpty(connID, req.QueueID))
}

func lineQueueItemOrEmpty(conn uuid.UUID, queue *uuid.UUID) map[string]any {
	if queue == nil {
		return map[string]any{"connection_id": conn, "queue_id": nil}
	}
	return map[string]any{"connection_id": conn, "queue_id": *queue}
}

func (h *QueuesHandler) recordOn(r *http.Request, res auditdomain.ResourceType, id uuid.UUID, action auditdomain.AuditAction, meta map[string]any) {
	if h.audit == nil {
		return
	}
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil {
		return
	}
	ev, err := auditdomain.NewAuditEvent(tc.TenantID, tc.ActorID, action, res, id, auditdomain.OutcomeSuccess, uuid.Nil)
	if err != nil {
		return
	}
	for k, v := range meta {
		ev.SetMetadata(k, v)
	}
	_ = h.audit.Store(r.Context(), ev)
}
