package adapters

import (
	"context"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/entitlements"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// Inbox views (group-operations F2, P02/P03, ADR-0062).
//
// `view` = all | private | group on the conversation list, behind the per-company switch entitlements.InboxGroupViews (default OFF; OFF: `view` is ignored and the
// list is exactly what it was). With it ON:
//   - view=private: every conversation that is not a WhatsApp group's.
//   - view=group:   every group of the caller's scope, with no window (old groups stay reachable).
//   - view=all (Todos): everything view=private shows, plus the groups that are inside the window (last VALID message at or after the cutoff, inclusive) or that have a
//     KNOWN PENDENCY (groupPendingExceptionSQL). A known pendency is never hidden by age.
//
// The order is the list's own (last valid message DESC, id DESC; a private note never counts) in every view, so the cursor of one page is valid on the next page and on
// the other tabs, and a window that moves between two requests only removes rows OLDER than the cursor: no row is lost or repeated.

// DefaultGroupWindow is the window of "Todos" for groups when nothing is configured (OMNIRA_INBOX_GROUP_WINDOW_HOURS).
const DefaultGroupWindow = 24 * time.Hour

// groupPendingExceptionSQL is the list of reasons that keep an OLD group in "Todos". It is a SQL boolean over the columns of ListConversations (c = conversation, lm = last
// valid message, w = the unanswered-inbound probe: w.since is set when the customers' last message has no operator reply after it).
//
// EXTENSION POINT FOR F3 (do not hide a known pendency): add here, as further OR terms, "messages unread by the caller" (the per-agent read cursor) and "answer
// obligation open" (the obligation tied to a topic/message). Until F3 the only known pendency is the one the list already computes (waiting_since).
const groupPendingExceptionSQL = "w.since IS NOT NULL"

// groupViewCutoff is the instant at or after which a group's last message is "recent": now - window, rounded UP to the microsecond that PostgreSQL stores, so that a
// message exactly at the limit is in and one a single microsecond older is out.
func groupViewCutoff(now time.Time, window time.Duration) time.Time {
	if window <= 0 {
		window = DefaultGroupWindow
	}
	c := now.Add(-window)
	if t := c.Truncate(time.Microsecond); t.Before(c) {
		c = t.Add(time.Microsecond)
	}
	return c.UTC()
}

// WithGroupWindow sets the window of "Todos" for groups (config OMNIRA_INBOX_GROUP_WINDOW_HOURS); zero or negative keeps DefaultGroupWindow.
func (h *InboxAPIHandler) WithGroupWindow(d time.Duration) *InboxAPIHandler {
	h.groupWindow = d
	return h
}

// WithClock injects the clock the window is measured with (tests); nil keeps time.Now.
func (h *InboxAPIHandler) WithClock(now func() time.Time) *InboxAPIHandler {
	h.now = now
	return h
}

func (h *InboxAPIHandler) clock() time.Time {
	if h.now != nil {
		return h.now()
	}
	return time.Now()
}

// parseView validates the `view` parameter (never silently widened: an unknown value is a 400).
func parseView(w http.ResponseWriter, raw string) (string, bool) {
	switch raw {
	case "", "all", "private", "group":
		return raw, true
	}
	http.Error(w, "invalid view filter", http.StatusBadRequest)
	return "", false
}

// groupViewsEnabled reads the company's switch in the caller's own session (RLS).
func (h *InboxAPIHandler) groupViewsEnabled(ctx context.Context, tenant uuid.UUID) (bool, error) {
	return entitlements.EnabledOn(ctx, platformdb.QuerierFromContext(ctx, h.pool), tenant, entitlements.InboxGroupViews)
}
