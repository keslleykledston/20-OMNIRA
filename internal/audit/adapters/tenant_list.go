package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// The tenant's audit screen (Configurações > Auditoria): who changed what in this company, newest first. Like the Hub's audit view
// (internal/hub/auditlog) it returns a WHITELIST of plain facts, never the raw metadata of a row: an event may carry an e-mail, a phone or
// any other payload a writer put there, and nothing a future writer adds can leak through this screen.

const (
	tenantAuditDefaultLimit = 50
	tenantAuditMaxLimit     = 100
)

// tenantAuditFactKeys are the only metadata keys passed on: short descriptions of a change (an enum, a role, a before/after value).
var tenantAuditFactKeys = []string{"from", "to", "status", "role", "role_key", "mode", "op", "phase", "login", "account_type", "identity_type", "resolution", "can_manage", "can_reply"}

// actionFilter: a full action ("membership.revoked") or a group ending in a dot ("membership.").
var actionFilter = regexp.MustCompile(`^[a-z0-9_]+(\.[a-z0-9_]+)*\.?$`)

type TenantAuditEvent struct {
	ID           uuid.UUID      `json:"id"`
	At           time.Time      `json:"at"`
	Action       string         `json:"action"`
	ResourceType string         `json:"resource_type"`
	Outcome      string         `json:"outcome"`
	ActorID      *uuid.UUID     `json:"actor_id,omitempty"`
	ActorName    string         `json:"actor_name,omitempty"`
	Via          string         `json:"via,omitempty"` // "hub" when done by someone attending through a Hub
	Facts        map[string]any `json:"facts,omitempty"`
}

type TenantAuditPage struct {
	Items []TenantAuditEvent `json:"items"`
	Next  string             `json:"next,omitempty"` // cursor for older events; empty on the last page
}

type tenantAuditFilter struct {
	From, To *time.Time
	Action   string
	Actor    *uuid.UUID
	BeforeAt *time.Time
	BeforeID uuid.UUID
	Limit    int
}

var errBadAuditQuery = errors.New("audit: invalid query")

func parseTenantAuditFilter(v url.Values) (tenantAuditFilter, error) {
	f := tenantAuditFilter{Limit: tenantAuditDefaultLimit}
	ts := func(key string) (*time.Time, error) {
		s := v.Get(key)
		if s == "" {
			return nil, nil
		}
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return nil, errBadAuditQuery
		}
		return &t, nil
	}
	var err error
	if f.From, err = ts("from"); err != nil {
		return f, err
	}
	if f.To, err = ts("to"); err != nil {
		return f, err
	}
	if a := v.Get("action"); a != "" {
		if len(a) > 80 || !actionFilter.MatchString(a) {
			return f, errBadAuditQuery
		}
		f.Action = a
	}
	if s := v.Get("actor"); s != "" {
		u, err := uuid.Parse(s)
		if err != nil {
			return f, errBadAuditQuery
		}
		f.Actor = &u
	}
	if s := v.Get("before"); s != "" {
		at, id, ok := strings.Cut(s, ",")
		t, terr := time.Parse(time.RFC3339Nano, at)
		u, uerr := uuid.Parse(id)
		if !ok || terr != nil || uerr != nil {
			return f, errBadAuditQuery
		}
		f.BeforeAt, f.BeforeID = &t, u
	}
	if s := v.Get("limit"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			return f, errBadAuditQuery
		}
		f.Limit = min(n, tenantAuditMaxLimit)
	}
	return f, nil
}

// listTenantAudit runs in the caller's RLS session (audit_events and users are read as the person, never as owner).
func (h *AuditAPIHandler) listTenantAudit(ctx context.Context, tenant uuid.UUID, f tenantAuditFilter) (TenantAuditPage, error) {
	exact, prefix := f.Action, ""
	if strings.HasSuffix(f.Action, ".") {
		exact, prefix = "", f.Action
	}
	rows, err := platformdb.QuerierFromContext(ctx, h.pool).Query(ctx, `
		SELECT e.id, e.created_at, e.action, e.resource_type, e.outcome, e.actor_id, COALESCE(u.display_name, ''), COALESCE(e.metadata, '{}'::jsonb)
		  FROM audit_events e
		  LEFT JOIN users u ON u.id = e.actor_id
		 WHERE e.tenant_id = $1
		   AND ($2::timestamptz IS NULL OR e.created_at >= $2)
		   AND ($3::timestamptz IS NULL OR e.created_at < $3)
		   AND ($4 = '' OR e.action = $4)
		   AND ($5 = '' OR left(e.action, length($5)) = $5)
		   AND ($6::uuid IS NULL OR e.actor_id = $6)
		   AND ($7::timestamptz IS NULL OR (e.created_at, e.id) < ($7, $8::uuid))
		 ORDER BY e.created_at DESC, e.id DESC
		 LIMIT $9`,
		tenant, f.From, f.To, exact, prefix, f.Actor, f.BeforeAt, f.BeforeID, f.Limit+1)
	if err != nil {
		return TenantAuditPage{}, err
	}
	defer rows.Close()
	out := TenantAuditPage{Items: []TenantAuditEvent{}}
	for rows.Next() {
		var ev TenantAuditEvent
		var raw []byte
		if err := rows.Scan(&ev.ID, &ev.At, &ev.Action, &ev.ResourceType, &ev.Outcome, &ev.ActorID, &ev.ActorName, &raw); err != nil {
			return TenantAuditPage{}, err
		}
		ev.At = ev.At.UTC()
		var meta map[string]any
		if json.Unmarshal(raw, &meta) == nil {
			if v, _ := meta["via"].(string); v == "hub" {
				ev.Via = "hub"
			}
			for _, k := range tenantAuditFactKeys {
				if v, ok := safeFact(meta[k]); ok {
					if ev.Facts == nil {
						ev.Facts = map[string]any{}
					}
					ev.Facts[k] = v
				}
			}
		}
		out.Items = append(out.Items, ev)
	}
	if err := rows.Err(); err != nil {
		return TenantAuditPage{}, err
	}
	if len(out.Items) > f.Limit {
		out.Items = out.Items[:f.Limit]
		last := out.Items[f.Limit-1]
		out.Next = last.At.Format(time.RFC3339Nano) + "," + last.ID.String()
	}
	return out, nil
}

// safeFact passes on only a scalar (a short text, a number, a yes/no): never an object or a list someone nested under a known key. A known
// key is no guarantee of its content (a future writer may put an e-mail or a phone under "from"/"to"), so a text that LOOKS like personal
// data or a credential is dropped too: conservative on purpose, an omitted fact costs less than a leaked one.
func safeFact(v any) (any, bool) {
	switch x := v.(type) {
	case string:
		if looksSensitive(x) {
			return nil, false
		}
		if r := []rune(x); len(r) > 120 {
			return string(r[:120]), true
		}
		return x, true
	case float64:
		if x >= 1e6 || x <= -1e6 { // 7+ digits: could be a phone or a document number
			return nil, false
		}
		return x, true
	case bool:
		return x, true
	}
	return nil, false
}

var (
	// a run of digits with the usual phone/document separators, holding 7 or more digits
	digitRun = regexp.MustCompile(`[0-9][0-9 ()+.\-/]*[0-9]`)
	// a long unbroken run of token/base64 characters
	tokenRun = regexp.MustCompile(`[A-Za-z0-9+/=_\-]{24,}`)
)

func looksSensitive(s string) bool {
	if strings.Contains(s, "@") || tokenRun.MatchString(s) {
		return true
	}
	for _, run := range digitRun.FindAllString(s, -1) {
		n := 0
		for _, c := range run {
			if c >= '0' && c <= '9' {
				n++
			}
		}
		if n >= 7 {
			return true
		}
	}
	return false
}
