// Package adapters serves the quick replies of a company (respostas rápidas): short texts an agent inserts into the reply box by typing "/shortcut".
// Nothing here sends a message. Reading is for whoever attends the company (a member, or a Hub agent serving it with conversation.reply, both decided
// by RLS, migration 000228); writing needs tenant.manage, asked of the database in the request's own transaction and enforced again by RLS.
package adapters

import (
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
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
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// PermManage is the key that changes the company's quick replies (not delegable to a Hub).
const PermManage = "tenant.manage"

const (
	titleMax = 80
	bodyMax  = 4000
	listMax  = 500
	maxBody  = 32 << 10
)

var shortcutRe = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

type Handler struct {
	pool  *pgxpool.Pool
	audit auditports.AuditEventRepository
}

func NewHandler(p *pgxpool.Pool, a auditports.AuditEventRepository) *Handler {
	return &Handler{pool: p, audit: a}
}

// QuickReply is the API representation.
type QuickReply struct {
	ID        uuid.UUID  `json:"id"`
	Shortcut  string     `json:"shortcut"`
	Title     string     `json:"title"`
	Body      string     `json:"body"`
	QueueID   *uuid.UUID `json:"queue_id"`
	QueueName *string    `json:"queue_name,omitempty"`
	Active    bool       `json:"active"`
	UpdatedAt time.Time  `json:"updated_at"`
}

const selectCols = `r.id, r.shortcut, r.title, r.body, r.queue_id, q.name, r.active, r.updated_at`
const fromJoin = `FROM quick_replies r LEFT JOIN queues q ON q.tenant_id = r.tenant_id AND q.id = r.queue_id`

func scan(row pgx.Row) (QuickReply, error) {
	var v QuickReply
	err := row.Scan(&v.ID, &v.Shortcut, &v.Title, &v.Body, &v.QueueID, &v.QueueName, &v.Active, &v.UpdatedAt)
	return v, err
}

func tenantCtx(w http.ResponseWriter, r *http.Request) (*tenancydomain.TenantContext, bool) {
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil || tc.TenantID == uuid.Nil {
		http.Error(w, "tenant context not found", http.StatusInternalServerError)
		return nil, false
	}
	return tc, true
}

func (h *Handler) manager(w http.ResponseWriter, r *http.Request) (*tenancydomain.TenantContext, platformdb.Querier, bool) {
	tc, ok := tenantCtx(w, r)
	if !ok {
		return nil, nil, false
	}
	q := platformdb.QuerierFromContext(r.Context(), h.pool)
	allowed, err := tenancyadapters.ActorHasPermission(r.Context(), q, tc.TenantID, tc.ActorID, PermManage)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return nil, nil, false
	}
	if !allowed {
		http.Error(w, "forbidden", http.StatusForbidden)
		return nil, nil, false
	}
	return tc, q, true
}

// List serves GET /tenants/{t}/quick-replies?queue_id=<uuid|none>&q=<text>&include_inactive=true.
// queue_id=<uuid>: the company's replies plus that queue's; queue_id=none: the company's only; absent: every reply the caller may read.
func (h *Handler) List(w http.ResponseWriter, r *http.Request) {
	tc, ok := tenantCtx(w, r)
	if !ok {
		return
	}
	q := platformdb.QuerierFromContext(r.Context(), h.pool)
	where := []string{"r.tenant_id = $1"}
	args := []any{tc.TenantID}
	switch v := r.URL.Query().Get("queue_id"); v {
	case "":
	case "none":
		where = append(where, "r.queue_id IS NULL")
	default:
		id, err := uuid.Parse(v)
		if err != nil {
			http.Error(w, "invalid queue_id", http.StatusBadRequest)
			return
		}
		args = append(args, id)
		where = append(where, "(r.queue_id IS NULL OR r.queue_id = $2)")
	}
	if r.URL.Query().Get("include_inactive") != "true" {
		where = append(where, "r.active")
	}
	if s := strings.TrimSpace(r.URL.Query().Get("q")); s != "" {
		if utf8.RuneCountInString(s) > 100 {
			http.Error(w, "q too long", http.StatusBadRequest)
			return
		}
		args = append(args, "%"+escapeLike(strings.TrimPrefix(s, "/"))+"%")
		n := len(args)
		where = append(where, "(r.shortcut ILIKE $"+itoa(n)+" OR r.title ILIKE $"+itoa(n)+" OR r.body ILIKE $"+itoa(n)+")")
	}
	rows, err := q.Query(r.Context(), `SELECT `+selectCols+` `+fromJoin+` WHERE `+strings.Join(where, " AND ")+
		` ORDER BY r.shortcut, r.queue_id NULLS FIRST LIMIT `+itoa(listMax), args...)
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	items := []QuickReply{}
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			http.Error(w, "internal server error", http.StatusInternalServerError)
			return
		}
		items = append(items, v)
	}
	if rows.Err() != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	write(w, http.StatusOK, map[string]any{"items": items})
}

type createRequest struct {
	Shortcut string     `json:"shortcut"`
	Title    string     `json:"title"`
	Body     string     `json:"body"`
	QueueID  *uuid.UUID `json:"queue_id"`
}

// Create serves POST /tenants/{t}/quick-replies (tenant.manage).
func (h *Handler) Create(w http.ResponseWriter, r *http.Request) {
	tc, q, ok := h.manager(w, r)
	if !ok {
		return
	}
	var req createRequest
	if !decode(w, r, &req) {
		return
	}
	shortcut, title, body, msg := clean(req.Shortcut, req.Title, req.Body)
	if msg != "" {
		http.Error(w, msg, http.StatusBadRequest)
		return
	}
	if req.QueueID != nil && !h.queueExists(w, r, q, tc.TenantID, *req.QueueID) {
		return
	}
	var id uuid.UUID
	// the row and its audit are one unit: a failed audit rolls the insert back (savepoint) and the answer is an error, never a false success
	err := attempt(r, q, func() error {
		if err := q.QueryRow(r.Context(), `INSERT INTO quick_replies (tenant_id, shortcut, title, body, queue_id, created_by, updated_by)
			VALUES ($1,$2,$3,$4,$5,$6,$6) RETURNING id`, tc.TenantID, shortcut, title, body, req.QueueID, tc.ActorID).Scan(&id); err != nil {
			return err
		}
		return h.record(r, tc, id, auditdomain.ActionQuickReplyCreated, map[string]any{"shortcut": shortcut, "queue_id": queueText(req.QueueID)})
	})
	if isUnique(err) {
		// a retry of the same create (same shortcut, scope, title and body) answers the reply that already exists; anything else is a conflict
		same, serr := scan(q.QueryRow(r.Context(), `SELECT `+selectCols+` `+fromJoin+`
			WHERE r.tenant_id=$1 AND r.queue_id IS NOT DISTINCT FROM $2 AND r.shortcut=$3`, tc.TenantID, req.QueueID, shortcut))
		if serr == nil && same.Active && same.Title == title && same.Body == body {
			write(w, http.StatusOK, same)
			return
		}
	}
	if err != nil {
		h.fail(w, err)
		return
	}
	v, err := scan(q.QueryRow(r.Context(), `SELECT `+selectCols+` `+fromJoin+` WHERE r.tenant_id=$1 AND r.id=$2`, tc.TenantID, id))
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	write(w, http.StatusCreated, v)
}

// Update serves PATCH /tenants/{t}/quick-replies/{quick_reply_id} (tenant.manage). Absent fields stay; "queue_id": null makes it the whole company's.
func (h *Handler) Update(w http.ResponseWriter, r *http.Request) {
	tc, q, ok := h.manager(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("quick_reply_id"))
	if err != nil {
		http.Error(w, "invalid quick_reply_id", http.StatusBadRequest)
		return
	}
	var raw map[string]json.RawMessage
	if !decode(w, r, &raw) {
		return
	}
	cur, err := scan(q.QueryRow(r.Context(), `SELECT `+selectCols+` `+fromJoin+` WHERE r.tenant_id=$1 AND r.id=$2 FOR UPDATE OF r`, tc.TenantID, id))
	if errors.Is(err, pgx.ErrNoRows) {
		http.Error(w, "quick reply not found", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	next := cur
	str := func(key string, dst *string) bool {
		if v, ok := raw[key]; ok {
			if err := json.Unmarshal(v, dst); err != nil {
				http.Error(w, "invalid "+key, http.StatusBadRequest)
				return false
			}
		}
		return true
	}
	if !str("shortcut", &next.Shortcut) || !str("title", &next.Title) || !str("body", &next.Body) {
		return
	}
	if v, ok := raw["active"]; ok {
		if err := json.Unmarshal(v, &next.Active); err != nil {
			http.Error(w, "invalid active", http.StatusBadRequest)
			return
		}
	}
	if v, ok := raw["queue_id"]; ok {
		next.QueueID = nil
		if string(v) != "null" {
			var qid uuid.UUID
			if err := json.Unmarshal(v, &qid); err != nil || qid == uuid.Nil {
				http.Error(w, "invalid queue_id", http.StatusBadRequest)
				return
			}
			if !h.queueExists(w, r, q, tc.TenantID, qid) {
				return
			}
			next.QueueID = &qid
		}
	}
	var msg string
	next.Shortcut, next.Title, next.Body, msg = clean(next.Shortcut, next.Title, next.Body)
	if msg != "" {
		http.Error(w, msg, http.StatusBadRequest)
		return
	}
	var v QuickReply
	err = attempt(r, q, func() error {
		if _, err := q.Exec(r.Context(), `UPDATE quick_replies SET shortcut=$3, title=$4, body=$5, queue_id=$6, active=$7, updated_by=$8, updated_at=now()
			WHERE tenant_id=$1 AND id=$2`, tc.TenantID, id, next.Shortcut, next.Title, next.Body, next.QueueID, next.Active, tc.ActorID); err != nil {
			return err
		}
		var err error
		if v, err = scan(q.QueryRow(r.Context(), `SELECT `+selectCols+` `+fromJoin+` WHERE r.tenant_id=$1 AND r.id=$2`, tc.TenantID, id)); err != nil {
			return err
		}
		return h.record(r, tc, id, auditdomain.ActionQuickReplyUpdated, map[string]any{
			"shortcut": v.Shortcut, "queue_id": queueText(v.QueueID), "active": v.Active,
			"body_changed": cur.Body != v.Body, "title_changed": cur.Title != v.Title,
		})
	})
	if err != nil {
		h.fail(w, err)
		return
	}
	write(w, http.StatusOK, v)
}

func (h *Handler) queueExists(w http.ResponseWriter, r *http.Request, q platformdb.Querier, tenant, queue uuid.UUID) bool {
	var n int
	if err := q.QueryRow(r.Context(), `SELECT count(*) FROM queues WHERE tenant_id=$1 AND id=$2`, tenant, queue).Scan(&n); err != nil {
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return false
	}
	if n == 0 {
		http.Error(w, "queue not found", http.StatusBadRequest)
		return false
	}
	return true
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	var pg *pgconn.PgError
	if errors.As(err, &pg) {
		switch pg.Code {
		case "23505":
			http.Error(w, "this shortcut already exists in this scope", http.StatusConflict)
			return
		case "23503", "23514":
			http.Error(w, "invalid quick reply", http.StatusBadRequest)
			return
		case "42501":
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
	}
	http.Error(w, "internal server error", http.StatusInternalServerError)
}

// clean normalizes and validates (the database checks the same limits).
func clean(shortcut, title, body string) (string, string, string, string) {
	shortcut = strings.ToLower(strings.TrimPrefix(strings.TrimSpace(shortcut), "/"))
	title = strings.TrimSpace(title)
	body = strings.TrimSpace(body)
	switch {
	case !shortcutRe.MatchString(shortcut):
		return "", "", "", "shortcut must be 1-32 characters: letters, digits, - or _"
	case title == "" || utf8.RuneCountInString(title) > titleMax:
		return "", "", "", "title must be 1-80 characters"
	case body == "" || utf8.RuneCountInString(body) > bodyMax:
		return "", "", "", "body must be 1-4000 characters"
	}
	return shortcut, title, body, ""
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		} else {
			http.Error(w, "invalid body", http.StatusBadRequest)
		}
		return false
	}
	return true
}

// attempt runs a statement that may violate a constraint inside a savepoint, so the request's transaction stays usable for the error answer.
func attempt(r *http.Request, q platformdb.Querier, run func() error) error {
	if _, err := q.Exec(r.Context(), `SAVEPOINT quick_reply`); err != nil {
		return err
	}
	if err := run(); err != nil {
		_, _ = q.Exec(r.Context(), `ROLLBACK TO SAVEPOINT quick_reply`)
		return err
	}
	_, err := q.Exec(r.Context(), `RELEASE SAVEPOINT quick_reply`)
	return err
}

// record writes the audit event in the request's transaction; its error fails the write it belongs to.
func (h *Handler) record(r *http.Request, tc *tenancydomain.TenantContext, id uuid.UUID, action auditdomain.AuditAction, meta map[string]any) error {
	if h.audit == nil {
		return nil
	}
	ev, err := auditdomain.NewAuditEvent(tc.TenantID, tc.ActorID, action, auditdomain.ResourceQuickReply, id, auditdomain.OutcomeSuccess, uuid.Nil)
	if err != nil {
		return err
	}
	for k, v := range meta {
		ev.SetMetadata(k, v)
	}
	return h.audit.Store(r.Context(), ev)
}

func isUnique(err error) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505"
}

func write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

func queueText(id *uuid.UUID) string {
	if id == nil {
		return ""
	}
	return id.String()
}

func itoa(n int) string { return strconv.Itoa(n) }
