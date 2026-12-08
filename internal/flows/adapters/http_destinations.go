package adapters

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/omnira/omnira/internal/external/netpolicy"
	"github.com/omnira/omnira/internal/flows/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// Destinations of the HTTP node (ADR-0019 addendum): the company's allowlist, managed ONLY by its administrator (integration.manage). A flow
// editor (flow.view) sees the list without secrets and picks one; the secret is written here, sealed with the platform key, and never
// returned by any endpoint.

const (
	PermIntegrationManage = "integration.manage"
	maxSecretBytes        = 4096
)

// Encrypter seals a credential with the platform key (channels/adapters/crypto.AESGCM).
type Encrypter interface {
	Encrypt(plaintext []byte) ([]byte, error)
}

// WithHTTPDestinations sets the cipher of destination credentials (without one a destination can only be saved without a secret) and the
// auditor of their changes.
func (h *Handler) WithHTTPDestinations(cipher Encrypter, audit ports.Auditor) *Handler {
	h.destCipher, h.audit = cipher, audit
	return h
}

type httpDestinationDTO struct {
	ID         uuid.UUID `json:"id"`
	Name       string    `json:"name"`
	BaseURL    string    `json:"base_url"`
	AuthKind   string    `json:"auth_kind"`
	AuthHeader *string   `json:"auth_header"`
	HasSecret  bool      `json:"has_secret"`
	Active     bool      `json:"active"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type httpDestinationInput struct {
	Name       *string `json:"name"`
	BaseURL    *string `json:"base_url"`
	AuthKind   *string `json:"auth_kind"`
	AuthHeader *string `json:"auth_header"`
	Secret     *string `json:"secret"` // write-only; on update, absent or "" keeps the stored one
	Active     *bool   `json:"active"`
}

var authHeaderName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)

// framing headers the client owns; a credential header may be any other token (X-Api-Key, Authorization...)
var framingHeaders = map[string]bool{"host": true, "content-length": true, "transfer-encoding": true, "connection": true, "content-type": true, "te": true, "upgrade": true}

const destCols = `id, name, base_url, auth_kind, auth_header, flow_http_destination_has_secret(tenant_id, id), active, created_at, updated_at`

func scanDest(row pgx.Row) (httpDestinationDTO, error) {
	var d httpDestinationDTO
	err := row.Scan(&d.ID, &d.Name, &d.BaseURL, &d.AuthKind, &d.AuthHeader, &d.HasSecret, &d.Active, &d.CreatedAt, &d.UpdatedAt)
	return d, err
}

func (h *Handler) ListHTTPDestinations(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, PermView)
	if !ok {
		return
	}
	rows, err := platformdb.QuerierFromContext(r.Context(), h.pool).Query(r.Context(),
		`SELECT `+destCols+` FROM flow_http_destinations WHERE tenant_id = $1 ORDER BY active DESC, name`, tc.TenantID)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "failed to list destinations")
		return
	}
	defer rows.Close()
	items := []httpDestinationDTO{}
	for rows.Next() {
		d, err := scanDest(rows)
		if err != nil {
			writeErr(w, http.StatusInternalServerError, "internal", "failed to list destinations")
			return
		}
		items = append(items, d)
	}
	if rows.Err() != nil {
		writeErr(w, http.StatusInternalServerError, "internal", "failed to list destinations")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func decodeDestInput(w http.ResponseWriter, r *http.Request) (httpDestinationInput, bool) {
	var in httpDestinationInput
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, "invalid", "invalid body")
		return in, false
	}
	return in, true
}

// checkDest validates the final state of a destination. secretNeeded: the kind needs a secret and none is stored nor sent.
func checkDest(name, baseURL, kind string, header *string, secret string, secretNeeded bool) string {
	switch {
	case strings.TrimSpace(name) == "" || len([]rune(name)) > 80:
		return "name must have 1 to 80 characters"
	case netpolicy.ValidateDestinationURL(baseURL) != nil:
		return "base_url must be http(s)://host[:80|443|8080|8443][/path], without credentials, query or fragment, and not a loopback, link-local or metadata address"
	}
	switch kind {
	case "none", "bearer", "basic":
		if header != nil {
			return "auth_header is only for auth_kind header"
		}
	case "header":
		if header == nil || !authHeaderName.MatchString(*header) || framingHeaders[strings.ToLower(*header)] {
			return "auth_header must be a header name such as X-Api-Key"
		}
	default:
		return "auth_kind must be none, bearer, basic or header"
	}
	if secret != "" {
		if kind == "none" {
			return "a destination without authentication has no secret"
		}
		if len(secret) > maxSecretBytes || strings.ContainsAny(secret, "\r\n\x00") {
			return "the secret is too long or has line breaks"
		}
		if kind == "basic" && !strings.Contains(secret, ":") {
			return "a basic secret is user:password"
		}
	}
	if secretNeeded {
		return "this authentication needs a secret"
	}
	return ""
}

func (h *Handler) seal(secret string) ([]byte, error) {
	if h.destCipher == nil {
		return nil, errors.New("no cipher")
	}
	return h.destCipher.Encrypt([]byte(secret))
}

func writeDestDBErr(w http.ResponseWriter, err error) {
	var pe *pgconn.PgError
	switch {
	case errors.As(err, &pe) && pe.Code == "23505":
		writeErr(w, http.StatusConflict, "name_taken", "a destination with this name already exists")
	case errors.As(err, &pe) && (pe.Code == "42501" || pe.Code == "23514"):
		writeErr(w, http.StatusForbidden, "forbidden", "not allowed")
	case errors.Is(err, pgx.ErrNoRows):
		writeErr(w, http.StatusNotFound, "not_found", "not found")
	default:
		writeErr(w, http.StatusInternalServerError, "internal", "failed to save the destination")
	}
}

func (h *Handler) CreateHTTPDestination(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, PermIntegrationManage)
	if !ok {
		return
	}
	in, ok := decodeDestInput(w, r)
	if !ok {
		return
	}
	str := func(p *string, def string) string {
		if p == nil {
			return def
		}
		return *p
	}
	name, base, kind, secret := strings.TrimSpace(str(in.Name, "")), strings.TrimSpace(str(in.BaseURL, "")), str(in.AuthKind, "none"), str(in.Secret, "")
	if msg := checkDest(name, base, kind, in.AuthHeader, secret, kind != "none" && secret == ""); msg != "" {
		writeErr(w, http.StatusBadRequest, "invalid", msg)
		return
	}
	var sealed []byte
	if secret != "" {
		var err error
		if sealed, err = h.seal(secret); err != nil {
			writeErr(w, http.StatusServiceUnavailable, "unavailable", "credential encryption is not configured")
			return
		}
	}
	active := in.Active == nil || *in.Active
	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)
	var id uuid.UUID
	if err := q.QueryRow(ctx, `INSERT INTO flow_http_destinations (tenant_id, name, base_url, auth_kind, auth_header, secret_ciphertext, active, created_by, updated_by)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$8) RETURNING id`, tc.TenantID, name, base, kind, in.AuthHeader, sealed, active, tc.ActorID).Scan(&id); err != nil {
		writeDestDBErr(w, err)
		return
	}
	d, err := scanDest(q.QueryRow(ctx, `SELECT `+destCols+` FROM flow_http_destinations WHERE tenant_id = $1 AND id = $2`, tc.TenantID, id))
	if err != nil {
		writeDestDBErr(w, err)
		return
	}
	if h.audit != nil {
		h.audit.Record(ctx, "flow_http_destination.created", id, map[string]any{"host": hostOf(base), "auth_kind": kind})
	}
	writeJSON(w, http.StatusCreated, d)
}

func (h *Handler) UpdateHTTPDestination(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, PermIntegrationManage)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("destination_id"))
	if err != nil {
		writeErr(w, http.StatusNotFound, "not_found", "not found")
		return
	}
	in, ok := decodeDestInput(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)
	cur, err := scanDest(q.QueryRow(ctx, `SELECT `+destCols+` FROM flow_http_destinations WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tc.TenantID, id))
	if err != nil {
		writeDestDBErr(w, err)
		return
	}
	name, base, kind, header, active := cur.Name, cur.BaseURL, cur.AuthKind, cur.AuthHeader, cur.Active
	if in.Name != nil {
		name = strings.TrimSpace(*in.Name)
	}
	if in.BaseURL != nil {
		base = strings.TrimSpace(*in.BaseURL)
	}
	if in.AuthKind != nil {
		kind = *in.AuthKind
		header = nil
	}
	if in.AuthHeader != nil || in.AuthKind != nil {
		header = in.AuthHeader
	}
	if in.Active != nil {
		active = *in.Active
	}
	secret := ""
	if in.Secret != nil {
		secret = *in.Secret
	}
	// a stored secret survives only while the kind stays the same and the host does not change (a credential follows its destination)
	keep := cur.HasSecret && kind == cur.AuthKind && hostOf(base) == hostOf(cur.BaseURL)
	if msg := checkDest(name, base, kind, header, secret, kind != "none" && secret == "" && !keep); msg != "" {
		writeErr(w, http.StatusBadRequest, "invalid", msg)
		return
	}
	setSecret := "" // keep: the column is not even readable by this role, so it is left out of SET
	var sealed []byte
	switch {
	case kind == "none":
		setSecret = ", secret_ciphertext=NULL"
	case secret != "":
		if sealed, err = h.seal(secret); err != nil {
			writeErr(w, http.StatusServiceUnavailable, "unavailable", "credential encryption is not configured")
			return
		}
		setSecret = ", secret_ciphertext=$9"
	}
	args := []any{tc.TenantID, id, name, base, kind, header, active, tc.ActorID}
	if sealed != nil {
		args = append(args, sealed)
	}
	if _, err := q.Exec(ctx, `UPDATE flow_http_destinations SET name=$3, base_url=$4, auth_kind=$5, auth_header=$6, active=$7, updated_by=$8,
		updated_at=now()`+setSecret+` WHERE tenant_id=$1 AND id=$2`, args...); err != nil {
		writeDestDBErr(w, err)
		return
	}
	d, err := scanDest(q.QueryRow(ctx, `SELECT `+destCols+` FROM flow_http_destinations WHERE tenant_id = $1 AND id = $2`, tc.TenantID, id))
	if err != nil {
		writeDestDBErr(w, err)
		return
	}
	if h.audit != nil {
		h.audit.Record(ctx, "flow_http_destination.updated", id, map[string]any{"host": hostOf(base), "auth_kind": kind, "secret_changed": secret != "", "active": active})
	}
	writeJSON(w, http.StatusOK, d)
}

func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Hostname())
}
