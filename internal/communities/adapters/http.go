// Package adapters is the HTTP surface of ADR-0061 (Operational Communities): a tenant-scoped,
// purely organizational grouping of wa_groups and conversations. Every handler here only ever reads what
// the caller's own RLS session would already let it read — linking an item to a community never widens
// access to it.
package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	auditports "github.com/omnira/omnira/internal/audit/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

const (
	permRead   = "community.read"
	permManage = "community.manage"
)

var operationalTypes = map[string]bool{
	"direct": true, "outsourced_isp": true, "client_group": true,
	"monitoring": true, "internal": true, "unclassified": true,
}

type Handler struct {
	pool  *pgxpool.Pool
	audit auditports.AuditEventRepository
	// routingEngineEnabled mirrors OMNIRA_ROUTING_ENGINE_ENABLED (ADR-0044): threaded into the same
	// inboxadapters.PostgresInboundStore.WithEngineRouting the inbound webhook path uses, so a
	// manually-opened attendance (OpenAttendanceFromGroup) is routed/SLA'd exactly like any other new
	// conversation — never a second, drifting copy of that decision.
	routingEngineEnabled bool
	// classifier is nil unless OMNIRA_OPERATIONAL_COMMUNITIES_AI_CLASSIFY_ENABLED wired one in main.go —
	// GenerateSuggestions answers 503 while it is nil, never a half-configured attempt to call a model.
	classifier AIClassifier
}

func NewHandler(pool *pgxpool.Pool, audit auditports.AuditEventRepository) *Handler {
	return &Handler{pool: pool, audit: audit}
}

func (h *Handler) WithRoutingEngine(enabled bool) *Handler {
	h.routingEngineEnabled = enabled
	return h
}

func (h *Handler) WithClassifier(c AIClassifier) *Handler {
	h.classifier = c
	return h
}

// ---- shapes

type communityItem struct {
	ID                 uuid.UUID  `json:"id"`
	Name               string     `json:"name"`
	Description        string     `json:"description"`
	Icon               string     `json:"icon"`
	Color              string     `json:"color"`
	OperationalType    string     `json:"operational_type"`
	PrimaryAccountID   *uuid.UUID `json:"primary_account_id"`
	PrimaryAccountName *string    `json:"primary_account_name"`
	ContractReference  string     `json:"contract_reference"`
	SortOrder          int        `json:"sort_order"`
	Status             string     `json:"status"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
}

type itemLinkItem struct {
	ID             uuid.UUID  `json:"id"`
	CommunityID    uuid.UUID  `json:"community_id"`
	GroupID        *uuid.UUID `json:"group_id"`
	ConversationID *uuid.UUID `json:"conversation_id"`
	Classification string     `json:"classification"`
	Origin         string     `json:"origin"`
	Status         string     `json:"status"`
	CreatedAt      time.Time  `json:"created_at"`
}

type preferenceItem struct {
	CommunityID     uuid.UUID `json:"community_id"`
	IsFavorite      bool      `json:"is_favorite"`
	IsExpanded      bool      `json:"is_expanded"`
	CustomSortOrder *int      `json:"custom_sort_order"`
}

type indicatorsResponse struct {
	CommunityID         uuid.UUID `json:"community_id"`
	Open                int       `json:"open"`
	InProgress          int       `json:"in_progress"`
	Waiting             int       `json:"waiting"`
	Resolved            int       `json:"resolved"`
	SLAAtRisk           int       `json:"sla_at_risk"`
	SLABreached         int       `json:"sla_breached"`
	LinkedGroups        int       `json:"linked_groups"`
	LinkedConversations int       `json:"linked_conversations"`
}

// resolveContextResponse mirrors ADR-0059's resolve-context 3-state contract (resolved/ambiguous/no_access,
// ADR-0061 Decision 4): a read, never a grant. No action (ERP, attendance) should proceed on "ambiguous"
// without the agent choosing explicitly.
type resolveContextResponse struct {
	Status            string     `json:"status"`
	CommunityID       *uuid.UUID `json:"community_id,omitempty"`
	CommunityName     *string    `json:"community_name,omitempty"`
	AccountID         *uuid.UUID `json:"account_id,omitempty"`
	AccountName       *string    `json:"account_name,omitempty"`
	ContractReference *string    `json:"contract_reference,omitempty"`
	Reason            string     `json:"reason,omitempty"`
}

// ---- helpers (same idiom as internal/groups/adapters/http.go)

func (h *Handler) session(w http.ResponseWriter, r *http.Request, permission string) (*tenancydomain.TenantContext, bool) {
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil || tc.TenantID == uuid.Nil || tc.ActorID == uuid.Nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return nil, false
	}
	var ok bool
	if err := platformdb.QuerierFromContext(r.Context(), h.pool).QueryRow(r.Context(), `
		SELECT EXISTS(
		  SELECT 1 FROM memberships m
		  JOIN role_permissions rp ON rp.role_id = m.role_id
		  WHERE m.tenant_id=$1 AND m.user_id=$2 AND m.status='active' AND rp.permission_key=$3)`,
		tc.TenantID, tc.ActorID, permission).Scan(&ok); err != nil {
		http.Error(w, "failed to check permission", http.StatusInternalServerError)
		return nil, false
	}
	if !ok {
		http.Error(w, "forbidden", http.StatusForbidden)
		return nil, false
	}
	return tc, true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func pgCode(err error) string {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		return pg.Code
	}
	return ""
}

// attempt runs one statement that may violate a constraint inside a savepoint: on failure only the
// savepoint is rolled back, so the request's own transaction stays usable (same pattern as
// internal/groups/adapters.attempt / internal/sectors/adapters.attempt).
func attempt(ctx context.Context, q platformdb.Querier, run func() error) error {
	if _, err := q.Exec(ctx, `SAVEPOINT community_attempt`); err != nil {
		return err
	}
	if err := run(); err != nil {
		_, _ = q.Exec(ctx, `ROLLBACK TO SAVEPOINT community_attempt`)
		return err
	}
	_, err := q.Exec(ctx, `RELEASE SAVEPOINT community_attempt`)
	return err
}

func pathUUID(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil {
		http.Error(w, "invalid "+name, http.StatusBadRequest)
		return uuid.Nil, false
	}
	return id, true
}

func (h *Handler) record(r *http.Request, tc *tenancydomain.TenantContext, resourceType auditdomain.ResourceType, id uuid.UUID, action auditdomain.AuditAction, meta map[string]any) {
	if h.audit == nil {
		return
	}
	ev, err := auditdomain.NewAuditEvent(tc.TenantID, tc.ActorID, action, resourceType, id, auditdomain.OutcomeSuccess, uuid.Nil)
	if err != nil {
		return
	}
	for k, v := range meta {
		ev.SetMetadata(k, v)
	}
	_ = h.audit.Store(r.Context(), ev)
}

// scanCommunity reads the plain (RETURNING-compatible, no JOIN) column set — Create/Update can't JOIN
// inside a RETURNING clause. fillAccountName below resolves the account's name afterwards.
func scanCommunity(row pgx.Row) (*communityItem, error) {
	var c communityItem
	if err := row.Scan(&c.ID, &c.Name, &c.Description, &c.Icon, &c.Color, &c.OperationalType,
		&c.PrimaryAccountID, &c.ContractReference, &c.SortOrder, &c.Status, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return nil, err
	}
	return &c, nil
}

func fillAccountName(ctx context.Context, q platformdb.Querier, c *communityItem) error {
	if c == nil || c.PrimaryAccountID == nil {
		return nil
	}
	return q.QueryRow(ctx, `SELECT name FROM customer_accounts WHERE id=$1`, *c.PrimaryAccountID).Scan(&c.PrimaryAccountName)
}

// scanCommunityWithAccount reads the JOINed column set used by List/Get (read-only, no RETURNING
// constraint): the SAME base columns plus the account's name in one round trip.
func scanCommunityWithAccount(row pgx.Row) (*communityItem, error) {
	var c communityItem
	if err := row.Scan(&c.ID, &c.Name, &c.Description, &c.Icon, &c.Color, &c.OperationalType,
		&c.PrimaryAccountID, &c.ContractReference, &c.SortOrder, &c.Status, &c.CreatedAt, &c.UpdatedAt, &c.PrimaryAccountName); err != nil {
		return nil, err
	}
	return &c, nil
}

const communitySelectColumns = `id, name, description, coalesce(icon,''), coalesce(color,''), operational_type,
	primary_account_id, coalesce(contract_reference,''), sort_order, status, created_at, updated_at`

const communitySelectColumnsWithAccount = `c.id, c.name, c.description, coalesce(c.icon,''), coalesce(c.color,''), c.operational_type,
	c.primary_account_id, coalesce(c.contract_reference,''), c.sort_order, c.status, c.created_at, c.updated_at, a.name`

// ---- Communities CRUD

type createCommunityRequest struct {
	Name              string  `json:"name"`
	Description       string  `json:"description"`
	Icon              string  `json:"icon"`
	Color             string  `json:"color"`
	OperationalType   string  `json:"operational_type"`
	PrimaryAccountID  *string `json:"primary_account_id"`
	ContractReference string  `json:"contract_reference"`
	SortOrder         int     `json:"sort_order"`
}

func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	var req createCommunityRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 200 {
		http.Error(w, "name must be between 1 and 200 characters", http.StatusBadRequest)
		return
	}
	if req.OperationalType == "" {
		req.OperationalType = "unclassified"
	}
	if !operationalTypes[req.OperationalType] {
		http.Error(w, "invalid operational_type", http.StatusBadRequest)
		return
	}
	var accountID *uuid.UUID
	if req.PrimaryAccountID != nil && *req.PrimaryAccountID != "" {
		id, err := uuid.Parse(*req.PrimaryAccountID)
		if err != nil {
			http.Error(w, "invalid primary_account_id", http.StatusBadRequest)
			return
		}
		accountID = &id
	}

	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)
	id := uuid.New()
	var created *communityItem
	err := attempt(ctx, q, func() error {
		row := q.QueryRow(ctx, `
			INSERT INTO operational_communities (id, tenant_id, name, description, icon, color, operational_type,
				primary_account_id, contract_reference, sort_order, created_by, updated_by)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$11)
			RETURNING `+communitySelectColumns,
			id, tc.TenantID, req.Name, req.Description, nullIfEmpty(req.Icon), nullIfEmpty(req.Color), req.OperationalType,
			accountID, nullIfEmpty(req.ContractReference), req.SortOrder, tc.ActorID)
		var scanErr error
		created, scanErr = scanCommunity(row)
		return scanErr
	})
	if err != nil {
		if pgCode(err) == "23503" { // FK violation: primary_account_id does not exist in this tenant
			http.Error(w, "primary_account_id not found", http.StatusBadRequest)
			return
		}
		http.Error(w, "failed to create community", http.StatusInternalServerError)
		return
	}
	if err := fillAccountName(ctx, q, created); err != nil {
		http.Error(w, "failed to read primary account name", http.StatusInternalServerError)
		return
	}
	h.record(r, tc, auditdomain.ResourceCommunity, id, auditdomain.ActionCommunityCreated, map[string]any{"name": req.Name})
	writeJSON(w, http.StatusCreated, created)
}

func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permRead)
	if !ok {
		return
	}
	status := r.URL.Query().Get("status")
	if status == "" {
		status = "active"
	}
	if status != "active" && status != "archived" && status != "all" {
		http.Error(w, "invalid status filter", http.StatusBadRequest)
		return
	}
	search := strings.TrimSpace(r.URL.Query().Get("search"))

	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)
	rows, err := q.Query(ctx, `
		SELECT `+communitySelectColumnsWithAccount+` FROM operational_communities c
		LEFT JOIN customer_accounts a ON a.tenant_id=c.tenant_id AND a.id=c.primary_account_id
		WHERE c.tenant_id=$1
		  AND ($2='all' OR c.status=$2)
		  AND ($3='' OR c.name ILIKE '%'||$3||'%')
		ORDER BY c.sort_order, lower(c.name)`, tc.TenantID, status, search)
	if err != nil {
		http.Error(w, "failed to list communities", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []communityItem{}
	for rows.Next() {
		c, err := scanCommunityWithAccount(rows)
		if err != nil {
			http.Error(w, "failed to read communities", http.StatusInternalServerError)
			return
		}
		out = append(out, *c)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) Get(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permRead)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "community_id")
	if !ok {
		return
	}
	ctx := r.Context()
	// tenant_id is filtered explicitly, never left to RLS alone: has_active_membership(tenant_id, ...)
	// checks the ROW's tenant against every tenant the session's user belongs to, not specifically the
	// tenant this request's URL names — a user who is also a member of another tenant must not reach it.
	c, err := scanCommunityWithAccount(platformdb.QuerierFromContext(ctx, h.pool).QueryRow(ctx,
		`SELECT `+communitySelectColumnsWithAccount+` FROM operational_communities c
		 LEFT JOIN customer_accounts a ON a.tenant_id=c.tenant_id AND a.id=c.primary_account_id
		 WHERE c.tenant_id=$1 AND c.id=$2`, tc.TenantID, id))
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to read community", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, c)
}

type updateCommunityRequest struct {
	Name              *string `json:"name"`
	Description       *string `json:"description"`
	Icon              *string `json:"icon"`
	Color             *string `json:"color"`
	OperationalType   *string `json:"operational_type"`
	PrimaryAccountID  *string `json:"primary_account_id"`
	ContractReference *string `json:"contract_reference"`
	SortOrder         *int    `json:"sort_order"`
}

func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "community_id")
	if !ok {
		return
	}
	var req updateCommunityRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Name != nil {
		trimmed := strings.TrimSpace(*req.Name)
		if trimmed == "" || len(trimmed) > 200 {
			http.Error(w, "name must be between 1 and 200 characters", http.StatusBadRequest)
			return
		}
		req.Name = &trimmed
	}
	if req.OperationalType != nil && !operationalTypes[*req.OperationalType] {
		http.Error(w, "invalid operational_type", http.StatusBadRequest)
		return
	}
	var accountID *uuid.UUID
	hasAccountChange := req.PrimaryAccountID != nil
	if hasAccountChange && *req.PrimaryAccountID != "" {
		parsed, err := uuid.Parse(*req.PrimaryAccountID)
		if err != nil {
			http.Error(w, "invalid primary_account_id", http.StatusBadRequest)
			return
		}
		accountID = &parsed
	}

	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)
	var updated *communityItem
	err := attempt(ctx, q, func() error {
		row := q.QueryRow(ctx, `
			UPDATE operational_communities SET
			  name = COALESCE($2, name),
			  description = COALESCE($3, description),
			  icon = CASE WHEN $4::boolean THEN $5 ELSE icon END,
			  color = CASE WHEN $6::boolean THEN $7 ELSE color END,
			  operational_type = COALESCE($8, operational_type),
			  primary_account_id = CASE WHEN $9::boolean THEN $10 ELSE primary_account_id END,
			  contract_reference = CASE WHEN $11::boolean THEN $12 ELSE contract_reference END,
			  sort_order = COALESCE($13, sort_order),
			  updated_by = $14, updated_at = now()
			WHERE id=$1 AND tenant_id=$15 AND status='active'
			RETURNING `+communitySelectColumns,
			id, req.Name, req.Description,
			req.Icon != nil, nullIfEmptyPtr(req.Icon),
			req.Color != nil, nullIfEmptyPtr(req.Color),
			req.OperationalType,
			hasAccountChange, accountID,
			req.ContractReference != nil, nullIfEmptyPtr(req.ContractReference),
			req.SortOrder, tc.ActorID, tc.TenantID)
		var scanErr error
		updated, scanErr = scanCommunity(row)
		return scanErr
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "not found or archived", http.StatusNotFound)
			return
		}
		if pgCode(err) == "23503" {
			http.Error(w, "primary_account_id not found", http.StatusBadRequest)
			return
		}
		http.Error(w, "failed to update community", http.StatusInternalServerError)
		return
	}
	if err := fillAccountName(ctx, q, updated); err != nil {
		http.Error(w, "failed to read primary account name", http.StatusInternalServerError)
		return
	}
	h.record(r, tc, auditdomain.ResourceCommunity, id, auditdomain.ActionCommunityUpdated, nil)
	writeJSON(w, http.StatusOK, updated)
}

func (h *Handler) Archive(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "community_id")
	if !ok {
		return
	}
	ctx := r.Context()
	tag, err := platformdb.QuerierFromContext(ctx, h.pool).Exec(ctx, `
		UPDATE operational_communities SET status='archived', archived_at=now(), updated_by=$2, updated_at=now()
		WHERE id=$1 AND tenant_id=$3 AND status='active'`, id, tc.ActorID, tc.TenantID)
	if err != nil {
		http.Error(w, "failed to archive community", http.StatusInternalServerError)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, "not found or already archived", http.StatusNotFound)
		return
	}
	h.record(r, tc, auditdomain.ResourceCommunity, id, auditdomain.ActionCommunityArchived, nil)
	w.WriteHeader(http.StatusNoContent)
}

func nullIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
func nullIfEmptyPtr(s *string) *string {
	if s == nil || *s == "" {
		return nil
	}
	return s
}
