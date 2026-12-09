package connectors

import (
	"context"
	"time"
)

// TicketBrowser is what the agent's "Chamados" tab needs from the ticketing provider: a page-wise list of one company's tickets (open or closed) and
// the detail of one ticket. READ-ONLY. It is separate from TicketLister (which answers the one-shot "open tickets" of the context) so a provider that
// can only do the latter is still valid.
type TicketBrowser interface {
	BrowseTickets(ctx context.Context, f BrowseFilter) (*BrowsePage, error)
	GetTicketDetail(ctx context.Context, externalTicketID string) (*TicketDetail, error)
}

// BrowseFilter: CompanyID is the provider's company id (required). StatusCodes are provider status codes ("1".."6" for K3G); empty = no status filter.
// Page is 1-based; PageSize is per status code asked (the K3G list takes one status per request).
type BrowseFilter struct {
	CompanyID   string
	StatusCodes []string
	Page        int
	PageSize    int
}

// BrowsedTicket is one row of the list. UpdatedAt is zero when the provider did not say (never invented).
type BrowsedTicket struct {
	ExternalID  string
	Title       string
	StatusCode  string
	StatusLabel string
	Assignee    string
	UpdatedAt   time.Time
}

// BrowsePage: Total counts all matches for the asked statuses; HasMore says some status still has rows after this page.
type BrowsePage struct {
	Items   []BrowsedTicket
	Total   int
	HasMore bool
}

// TicketDetail is a ticket read for display: the row plus the company, description, creation time and the provider's timeline (which may be
// unreadable: TimelineErr is set and Timeline nil, the rest still shows).
type TicketDetail struct {
	BrowsedTicket
	CompanyID   string
	CompanyName string
	Description string
	CreatedAt   time.Time
	Timeline    *TicketTimeline
	TimelineErr error
}
