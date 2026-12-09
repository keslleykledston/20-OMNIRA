package connectors

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// k3gTimelineMaxBytes bounds one read of the timeline: bigger is TicketingUnexpectedFormat, never a silently cut list (a cut list would read as "not there").
const k3gTimelineMaxBytes = 4 << 20

// k3gTimelineMaxItems bounds what is kept of one answer: more entries than this is TicketingUnexpectedFormat as well.
const k3gTimelineMaxItems = 2000

func unexpectedTimeline(msg string, err error) error {
	return &TicketingError{Code: TicketingUnexpectedFormat, Message: msg, Err: err}
}

// GetTicketTimeline implements TicketTimelineReader on GET /api/support/tickets/{id}/timeline (path in the CRM's OpenAPI 1.61.1, answered live for ticket
// 28180 with entries carrying id, eventId, author, date, type, content, isPrivate, attachments: docs/architecture/K3G-CRM-INTEGRATION.md). READ-ONLY, one
// attempt, same network policy as every other call of this connector.
//
// The OpenAPI body is an untyped JsonValue and the list's wrapper is NOT VERIFIED, so the answer is read strictly:
//   - a root array, or an object whose "items" or "timeline" is an array (exactly one of them); anything else is TicketingUnexpectedFormat;
//   - every entry must be an object; an entry with neither id nor eventId cannot be matched and is only counted (Skipped); a non-empty list in which NO entry
//     has an id is not a timeline this connector understands (TicketingUnexpectedFormat);
//   - no key beyond id, eventId, content, isPrivate, attachments (+ date when RFC 3339; inside an attachment: id, name, eventId) is read for MATCHING; type and author (and an attachment's mime/size) are read for DISPLAY only;
//   - there is no paging in the OpenAPI: only the first page is read, and Truncated is set when the answer itself says there is more (nextCursor, hasMore, or a
//     total above the number of entries).
func (c *K3GTicketingConnector) GetTicketTimeline(ctx context.Context, externalTicketID string) (*TicketTimeline, error) {
	if !k3gTicketIDPattern.MatchString(externalTicketID) {
		return nil, &TicketingError{Code: TicketingValidationError, Message: "externalTicketID is required and must be a plain identifier"}
	}
	body, err := c.doOnceMax(ctx, http.MethodGet, "/api/support/tickets/"+url.PathEscape(externalTicketID)+"/timeline", nil, false, k3gTimelineMaxBytes, true)
	if err != nil {
		return nil, err
	}
	return parseK3GTimeline(body)
}

type k3gTimelineWire struct {
	ID          json.RawMessage `json:"id"`
	EventID     json.RawMessage `json:"eventId"`
	Content     json.RawMessage `json:"content"`
	IsPrivate   json.RawMessage `json:"isPrivate"`
	Date        json.RawMessage `json:"date"`
	Attachments json.RawMessage `json:"attachments"`
	Type        json.RawMessage `json:"type"`
	Author      json.RawMessage `json:"author"`
}

func parseK3GTimeline(body []byte) (*TicketTimeline, error) {
	trimmed := bytes.TrimSpace(body)
	var list json.RawMessage
	var hintMore bool
	var total int64 = -1
	switch {
	case len(trimmed) > 0 && trimmed[0] == '[':
		list = trimmed
	case len(trimmed) > 0 && trimmed[0] == '{':
		var root map[string]json.RawMessage
		if err := json.Unmarshal(trimmed, &root); err != nil {
			return nil, unexpectedTimeline("malformed timeline response", err)
		}
		items, hasItems := root["items"]
		timeline, hasTimeline := root["timeline"]
		switch {
		case hasItems && hasTimeline:
			return nil, unexpectedTimeline("timeline response has both items and timeline", nil)
		case hasItems:
			list = items
		case hasTimeline:
			list = timeline
		default:
			return nil, unexpectedTimeline("timeline response has no list (items or timeline)", nil)
		}
		if v, ok := root["nextCursor"]; ok && jsonHasValue(v) {
			hintMore = true
		}
		if v, ok := root["hasMore"]; ok {
			var b bool
			if json.Unmarshal(v, &b) == nil && b {
				hintMore = true
			}
		}
		if v, ok := root["total"]; ok {
			var n json.Number
			if json.Unmarshal(v, &n) == nil {
				if t, err := n.Int64(); err == nil {
					total = t
				}
			}
		}
	default:
		return nil, unexpectedTimeline("timeline response is not a list", nil)
	}

	var wires []json.RawMessage
	if err := json.Unmarshal(list, &wires); err != nil {
		return nil, unexpectedTimeline("timeline list is not an array", err)
	}
	if len(wires) > k3gTimelineMaxItems {
		return nil, unexpectedTimeline("timeline has more entries than the limit", nil)
	}
	out := &TicketTimeline{Items: make([]TimelineItem, 0, len(wires))}
	for _, raw := range wires {
		var w k3gTimelineWire
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, unexpectedTimeline("a timeline entry is not an object", err)
		}
		it := TimelineItem{ID: jsonIDText(w.ID), EventID: jsonIDText(w.EventID)}
		if it.ID == "" && it.EventID == "" {
			out.Skipped++
			continue
		}
		if len(it.ID) > 128 || len(it.EventID) > 128 {
			return nil, unexpectedTimeline("a timeline entry has an id that is too long", nil)
		}
		if s, ok := jsonStringOrEmpty(w.Content); ok {
			it.Content, it.HasContent = s, true
		}
		if s, ok := jsonStringOrEmpty(w.Type); ok {
			it.Type = strings.TrimSpace(s)
		}
		if s, ok := jsonStringOrEmpty(w.Author); ok {
			it.Author = strings.TrimSpace(s)
		}
		var priv bool
		if len(w.IsPrivate) > 0 && json.Unmarshal(w.IsPrivate, &priv) == nil {
			it.Private = &priv
		}
		if s, ok := jsonStringOrEmpty(w.Date); ok {
			if d, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(s)); err == nil {
				it.Date = d
			}
		}
		if len(bytes.TrimSpace(w.Attachments)) > 0 && bytes.TrimSpace(w.Attachments)[0] == '[' {
			var atts []json.RawMessage
			if err := json.Unmarshal(w.Attachments, &atts); err == nil {
				it.AttachmentsListed = true
				for _, a := range atts {
					it.Attachments = append(it.Attachments, readTimelineAttachment(a))
				}
			}
		}
		out.Items = append(out.Items, it)
	}
	if len(wires) > 0 && len(out.Items) == 0 {
		return nil, unexpectedTimeline("no timeline entry has an id or eventId", nil)
	}
	out.Truncated = hintMore || (total >= 0 && total > int64(len(wires)))
	return out, nil
}

// readTimelineAttachment: an attachment is an object {id, name} (the keys of the upload answer) or, tolerated, a plain file name.
func readTimelineAttachment(raw json.RawMessage) TimelineAttachment {
	if s, ok := jsonStringOrEmpty(raw); ok {
		return TimelineAttachment{Name: strings.TrimSpace(s)}
	}
	var o struct {
		ID      json.RawMessage `json:"id"`
		Name    json.RawMessage `json:"name"`
		EventID json.RawMessage `json:"eventId"`
		MIME    json.RawMessage `json:"mime"`
		Size    json.RawMessage `json:"size"`
	}
	if json.Unmarshal(raw, &o) != nil {
		return TimelineAttachment{}
	}
	name, _ := jsonStringOrEmpty(o.Name)
	mime, _ := jsonStringOrEmpty(o.MIME)
	var size int64
	if n, err := json.Number(strings.TrimSpace(string(o.Size))).Int64(); err == nil && n > 0 {
		size = n
	}
	return TimelineAttachment{ID: jsonIDText(o.ID), Name: strings.TrimSpace(name), EventID: jsonIDText(o.EventID), MIME: strings.TrimSpace(mime), Size: size}
}

// jsonHasValue: a JSON value that says something (not null, "", false or 0).
func jsonHasValue(v json.RawMessage) bool {
	switch strings.TrimSpace(string(v)) {
	case "", "null", `""`, "false", "0":
		return false
	}
	return true
}

var _ TicketTimelineReader = (*K3GTicketingConnector)(nil)
