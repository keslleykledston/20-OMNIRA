package connectors

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// k3gBrowseMaxPageSize bounds one status request of the agent's list; k3gDescriptionMax bounds the description kept for display.
const (
	k3gBrowseMaxPageSize = 25
	k3gDescriptionMax    = 8 << 10
)

// k3gBrowseWire is the subset of the REAL list/detail ticket JSON (answered live for ticket 28677 and the company's list, 2026-12-09) read for display.
type k3gBrowseWire struct {
	ID             json.Number `json:"id"`
	Name           string      `json:"name"`
	Content        string      `json:"content"`
	StatusID       json.Number `json:"statusId"`
	Status         string      `json:"status"`
	StatusLabel    string      `json:"statusLabel"`
	TechnicianName string      `json:"technicianName"`
	Date           string      `json:"date"`
	DateMod        string      `json:"date_mod"`
	CRMCompany     struct {
		ID   json.RawMessage `json:"id"`
		Name string          `json:"name"`
	} `json:"crmCompany"`
}

func k3gParseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC()
		}
	}
	return time.Time{}
}

func (w k3gBrowseWire) toBrowsed() (BrowsedTicket, bool) {
	id := strings.TrimSpace(w.ID.String())
	if id == "" || id == "0" {
		return BrowsedTicket{}, false
	}
	code := strings.TrimSpace(w.StatusID.String())
	if code == "" {
		code = strings.TrimSpace(w.Status)
	}
	upd := k3gParseTime(w.DateMod)
	if upd.IsZero() {
		upd = k3gParseTime(w.Date)
	}
	return BrowsedTicket{ExternalID: id, Title: strings.TrimSpace(w.Name), StatusCode: code, StatusLabel: strings.TrimSpace(w.StatusLabel), Assignee: strings.TrimSpace(w.TechnicianName), UpdatedAt: upd}, true
}

// BrowseTickets implements TicketBrowser on GET /api/support/tickets?companyId=&status=&page=&pageSize= (paging and the single status filter are the
// ones proven real; the list's ordering is NOT VERIFIED, so each answer is ordered by last update here, page-locally). One request per status code.
func (c *K3GTicketingConnector) BrowseTickets(ctx context.Context, f BrowseFilter) (*BrowsePage, error) {
	company := strings.TrimSpace(f.CompanyID)
	if company == "" {
		return nil, &TicketingError{Code: TicketingValidationError, Message: "a company is required to browse tickets"}
	}
	page, size := f.Page, f.PageSize
	if page < 1 {
		page = 1
	}
	if size < 1 || size > k3gBrowseMaxPageSize {
		size = k3gBrowseMaxPageSize
	}
	statuses := f.StatusCodes
	if len(statuses) == 0 {
		statuses = []string{""}
	}
	out := &BrowsePage{Items: []BrowsedTicket{}}
	for _, st := range statuses {
		if st != "" {
			if _, ok := k3gStatusCodes[st]; !ok {
				return nil, &TicketingError{Code: TicketingValidationError, Message: "unknown status code"}
			}
		}
		q := url.Values{}
		q.Set("companyId", company)
		q.Set("page", strconv.Itoa(page))
		q.Set("pageSize", strconv.Itoa(size))
		if st != "" {
			q.Set("status", st)
		}
		body, err := c.doOnce(ctx, http.MethodGet, "/api/support/tickets?"+q.Encode(), nil, false)
		if err != nil {
			return nil, err
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(body, &raw); err != nil {
			return nil, &TicketingError{Code: TicketingUnknownProviderError, Message: "malformed list response", Err: err}
		}
		list, ok := raw["tickets"]
		if !ok {
			return nil, &TicketingError{Code: TicketingUnknownProviderError, Message: "list response has no tickets key (unrecognized shape)"}
		}
		var items []k3gBrowseWire
		if err := json.Unmarshal(list, &items); err != nil {
			return nil, &TicketingError{Code: TicketingUnknownProviderError, Message: "malformed tickets list", Err: err}
		}
		var total int
		if t, ok := raw["total"]; ok {
			_ = json.Unmarshal(t, &total)
		}
		if total < len(items) {
			total = len(items)
		}
		for _, it := range items {
			if b, ok := it.toBrowsed(); ok {
				out.Items = append(out.Items, b)
			}
		}
		out.Total += total
		if total > page*size {
			out.HasMore = true
		}
	}
	sort.SliceStable(out.Items, func(i, j int) bool { return out.Items[i].UpdatedAt.After(out.Items[j].UpdatedAt) })
	return out, nil
}

// GetTicketDetail implements TicketBrowser: GET /api/support/tickets/{id} for the ticket and, best effort, its timeline (a timeline that cannot be read
// is reported in TimelineErr; the ticket still shows).
func (c *K3GTicketingConnector) GetTicketDetail(ctx context.Context, externalTicketID string) (*TicketDetail, error) {
	if !k3gTicketIDPattern.MatchString(externalTicketID) {
		return nil, &TicketingError{Code: TicketingValidationError, Message: "externalTicketID is required and must be a plain identifier"}
	}
	body, err := c.doOnce(ctx, http.MethodGet, "/api/support/tickets/"+url.PathEscape(externalTicketID), nil, false)
	if err != nil {
		return nil, err
	}
	var env struct {
		Ticket k3gBrowseWire `json:"ticket"`
	}
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, &TicketingError{Code: TicketingUnknownProviderError, Message: "malformed ticket response", Err: err}
	}
	b, ok := env.Ticket.toBrowsed()
	if !ok {
		return nil, &TicketingError{Code: TicketingUnknownProviderError, Message: "ticket response has no usable id (unrecognized shape)"}
	}
	d := &TicketDetail{BrowsedTicket: b, CompanyName: strings.TrimSpace(env.Ticket.CRMCompany.Name), Description: env.Ticket.Content, CreatedAt: k3gParseTime(env.Ticket.Date)}
	if s, ok := jsonStringOrEmpty(env.Ticket.CRMCompany.ID); ok {
		d.CompanyID = strings.TrimSpace(s)
	} else {
		d.CompanyID = jsonIDText(env.Ticket.CRMCompany.ID)
	}
	if len(d.Description) > k3gDescriptionMax {
		d.Description = d.Description[:k3gDescriptionMax]
	}
	d.Timeline, d.TimelineErr = c.GetTicketTimeline(ctx, externalTicketID)
	return d, nil
}

var _ TicketBrowser = (*K3GTicketingConnector)(nil)
