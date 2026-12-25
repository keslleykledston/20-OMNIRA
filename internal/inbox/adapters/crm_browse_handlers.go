package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	ticketsadapters "github.com/omnira/omnira/internal/tickets/adapters"
	ticketsapplication "github.com/omnira/omnira/internal/tickets/application"
)

// crmBrowser is what the Copilot "Chamados" tab needs (read-only).
type crmBrowser interface {
	List(ctx context.Context, tenantID, conversationID uuid.UUID, q ticketsapplication.BrowseQuery) (*ticketsapplication.BrowseResult, error)
	Detail(ctx context.Context, tenantID, conversationID uuid.UUID, companyID, externalTicketID string) (*ticketsapplication.DetailResult, error)
}

// crmBrowserShort is the browse service's variant that touches the database only in short sessions (CP.09 R9): the CRM is called with no connection held.
type crmBrowserShort interface {
	ListShort(ctx context.Context, run ticketsapplication.SessionRunner, tenantID, conversationID uuid.UUID, q ticketsapplication.BrowseQuery) (*ticketsapplication.BrowseResult, error)
	DetailShort(ctx context.Context, run ticketsapplication.SessionRunner, tenantID, conversationID uuid.UUID, companyID, externalTicketID string) (*ticketsapplication.DetailResult, error)
}

// releaseToShortSessions ends the request transaction (the middleware already authorized the tenant in it) and returns the runner the service must use for every
// later database touch: each one is its own short session as the same human, re-authorized (Hub grant included) when it opens, so nothing is held while the CRM
// answers and a revocation during the wait is seen by the service's revalidation. Without a pool (unit tests) it returns a nil runner: the service then works
// inside the request's own transaction, as before. ok=false means the answer was already written.
func (h *CRMHandlers) releaseToShortSessions(w http.ResponseWriter, r *http.Request) (run ticketsapplication.SessionRunner, ok bool) {
	if h.dbPool == nil {
		return nil, true
	}
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil || tc.ActorID == uuid.Nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return nil, false
	}
	if err := platformdb.ReleaseSession(r.Context(), w); err != nil {
		log.Printf("crm: release session: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return nil, false
	}
	return ticketsadapters.ShortRunner(h.dbPool, tc.ActorID), true
}

// SetCRMBrowseService enables GET .../crm/tickets and GET .../crm/tickets/{external_id} (docs/product/COPILOT-WORKSPACE-API-CONTRACT.md §1).
func (h *CRMHandlers) SetCRMBrowseService(svc crmBrowser) { h.crmBrowse = svc }

type browseCompanyDTO struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

type browseItemDTO struct {
	ExternalID  string  `json:"external_id"`
	Number      string  `json:"number"`
	Title       string  `json:"title"`
	StatusCode  string  `json:"status_code"`
	StatusLabel string  `json:"status_label"`
	Assignee    *string `json:"assignee"`
	UpdatedAt   *string `json:"updated_at"`
	Linked      bool    `json:"linked"`
	Active      bool    `json:"active"`
}

func rfc3339OrNil(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func strOrNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func (h *CRMHandlers) browseIDs(w http.ResponseWriter, r *http.Request) (uuid.UUID, uuid.UUID, bool) {
	if _, err := authn.FromContext(r.Context()); err != nil {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return uuid.Nil, uuid.Nil, false
	}
	if h.crmBrowse == nil {
		ticketingUnavailable(w)
		return uuid.Nil, uuid.Nil, false
	}
	tid, err1 := uuid.Parse(r.PathValue("tenant_id"))
	cid, err2 := uuid.Parse(r.PathValue("conversation_id"))
	if err1 != nil || err2 != nil {
		http.Error(w, "invalid tenant or conversation ID", http.StatusBadRequest)
		return uuid.Nil, uuid.Nil, false
	}
	return tid, cid, true
}

func writeBrowseError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, tenancyadapters.ErrServeDenied):
		// a Hub grant revoked while the CRM was slow: the same answer as a stranger or an instance that does not exist, and no data
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, ticketsapplication.ErrForbidden), errors.Is(err, ticketsapplication.ErrCompanyNotAllowed):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, ticketsapplication.ErrConversationNotFound), errors.Is(err, ticketsapplication.ErrTicketNotInCompany):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, ticketsapplication.ErrInvalidBrowseScope):
		http.Error(w, "invalid scope", http.StatusBadRequest)
	case errors.Is(err, ticketsapplication.ErrBrowseUnsupported):
		http.Error(w, "the ticketing provider cannot list tickets", http.StatusNotImplemented)
	default:
		log.Printf("crm browse: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

// ListCRMTickets — GET /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/crm/tickets?company_id=&scope=&page=&page_size=&q=
func (h *CRMHandlers) ListCRMTickets(w http.ResponseWriter, r *http.Request) {
	tid, cid, ok := h.browseIDs(w, r)
	if !ok {
		return
	}
	qs := r.URL.Query()
	page, _ := strconv.Atoi(qs.Get("page"))
	size, _ := strconv.Atoi(qs.Get("page_size"))
	if size <= 0 {
		size = 20
	}
	text := qs.Get("q")
	if len(text) > 80 {
		text = text[:80]
	}
	bq := ticketsapplication.BrowseQuery{CompanyID: qs.Get("company_id"), Scope: qs.Get("scope"), Page: page, PageSize: size, Text: text}
	var (
		res *ticketsapplication.BrowseResult
		err error
	)
	if short, isShort := h.crmBrowse.(crmBrowserShort); isShort {
		run, ok := h.releaseToShortSessions(w, r)
		if !ok {
			return
		}
		res, err = short.ListShort(r.Context(), run, tid, cid, bq)
	} else {
		res, err = h.crmBrowse.List(r.Context(), tid, cid, bq)
	}
	if err != nil {
		writeBrowseError(w, err)
		return
	}
	items := make([]browseItemDTO, 0, len(res.Items))
	for _, t := range res.Items {
		items = append(items, browseItemDTO{ExternalID: t.ExternalID, Number: t.ExternalID, Title: t.Title, StatusCode: t.StatusCode, StatusLabel: t.StatusLabel,
			Assignee: strOrNil(t.Assignee), UpdatedAt: rfc3339OrNil(t.UpdatedAt), Linked: t.Linked, Active: t.Active})
	}
	out := map[string]any{"state": res.State, "items": items, "page": max(res.Page, 1), "page_size": res.PageSize, "has_more": res.HasMore, "total": res.Total, "q_scope": "page", "stale": false}
	if res.Company != nil {
		out["company"] = browseCompanyDTO{ID: res.Company.ExternalID, Name: res.Company.Name}
	}
	if !res.FetchedAt.IsZero() {
		out["fetched_at"] = res.FetchedAt.Format(time.RFC3339)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(out)
}

// GetCRMTicket — GET /api/v1/tenants/{tenant_id}/conversations/{conversation_id}/crm/tickets/{external_id}?company_id=
func (h *CRMHandlers) GetCRMTicket(w http.ResponseWriter, r *http.Request) {
	tid, cid, ok := h.browseIDs(w, r)
	if !ok {
		return
	}
	var (
		res *ticketsapplication.DetailResult
		err error
	)
	if short, isShort := h.crmBrowse.(crmBrowserShort); isShort {
		run, ok := h.releaseToShortSessions(w, r)
		if !ok {
			return
		}
		res, err = short.DetailShort(r.Context(), run, tid, cid, r.URL.Query().Get("company_id"), r.PathValue("external_id"))
	} else {
		res, err = h.crmBrowse.Detail(r.Context(), tid, cid, r.URL.Query().Get("company_id"), r.PathValue("external_id"))
	}
	if err != nil {
		writeBrowseError(w, err)
		return
	}
	out := map[string]any{"state": res.State}
	if d := res.Detail; d != nil {
		out["ticket"] = map[string]any{
			"external_id": d.ExternalID, "number": d.ExternalID, "title": d.Title, "status_code": d.StatusCode, "status_label": d.StatusLabel,
			"company": browseCompanyDTO{ID: d.CompanyID, Name: d.CompanyName}, "assignee": strOrNil(d.Assignee), "description": d.Description,
			"created_at": rfc3339OrNil(d.CreatedAt), "updated_at": rfc3339OrNil(d.UpdatedAt), "linked": res.Linked, "crm_url": strOrNil(res.CRMURL),
		}
		tl := []map[string]any{}
		timelineState := "ok"
		switch {
		case d.TimelineErr != nil:
			timelineState = "unavailable"
		case d.Timeline != nil:
			for _, it := range d.Timeline.Items {
				atts := make([]map[string]any, 0, len(it.Attachments))
				for _, a := range it.Attachments {
					atts = append(atts, map[string]any{"id": a.ID, "name": a.Name, "mime": a.MIME, "size": a.Size})
				}
				entry := map[string]any{"id": it.ID, "event_id": it.EventID, "type": it.Type, "author": it.Author, "date": rfc3339OrNil(it.Date), "content": it.Content, "attachments": atts}
				if it.Private != nil {
					entry["is_private"] = *it.Private
				}
				tl = append(tl, entry)
			}
			if d.Timeline.Truncated {
				timelineState = "partial"
			}
		}
		out["timeline"], out["timeline_state"] = tl, timelineState
		// Writes go through the existing note/follow-up/status services (each re-authorizes); status change is offered only when the CRM vocabulary is the K3G one.
		// the existing note/follow-up/status services act on the conversation's ACTIVE ticket and nothing else (a closed or older linked ticket is read-only too).
		out["capabilities"] = map[string]bool{"add_note": res.Acts, "add_followup": res.Acts, "attach": res.Acts, "change_status": res.Acts, "link": false}
	}
	if !res.FetchedAt.IsZero() {
		out["fetched_at"] = res.FetchedAt.Format(time.RFC3339)
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(out)
}
