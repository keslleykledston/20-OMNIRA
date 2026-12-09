package meta

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/platform/opsmetrics"
)

// groupSkipped counts Cloud API group messages acknowledged without being stored (no group support through Meta yet).
var groupSkipped = opsmetrics.NewCounter("omnira_meta_group_messages_skipped_total", "Meta group messages acknowledged and not stored", "kind", "group_message")

// specialContent counts customer messages that are neither text nor media, by what was done with them. location/contacts become a
// readable message; reaction and request_welcome are deliberately not messages (log + this counter); every other type (Meta's
// "unsupported", a type added after this code, an interactive reply without a title, media without an id) becomes the
// "unsupported" placeholder in the conversation. Counted at parse time, so a Meta redelivery counts again.
var specialContent = opsmetrics.NewCounter("omnira_meta_inbound_special_content_total", "Meta customer messages that are not plain text or media, by type",
	"type", "location", "contacts", "reaction", "request_welcome", "unsupported", "interactive", "media_without_id", "other")

func countSpecial(metaType string) {
	switch metaType {
	case "location", "contacts", "reaction", "request_welcome", "unsupported", "interactive":
		specialContent.Inc(metaType)
	case "image", "video", "audio", "document", "sticker":
		specialContent.Inc("media_without_id")
	default:
		specialContent.Inc("other")
	}
}

// Event is one canonical webhook effect extracted from a Meta payload. Exactly
// one of Message or Status is set. Key is the provider id (wamid) used for
// idempotent intake.
type Event struct {
	Key     string
	Type    string
	Message *domain.InboundMessage
	Status  *domain.DeliveryStatusUpdate
}

type mediaRef struct {
	ID       string `json:"id"`
	MimeType string `json:"mime_type"`
}

type payload struct {
	Entry []struct {
		Changes []struct {
			Value struct {
				Messages []struct {
					From string `json:"from"`
					ID   string `json:"id"`
					// GroupID is set when the message was sent inside a WhatsApp group (Groups API); "from" is then the
					// participant, not a 1:1 customer.
					GroupID   string `json:"group_id"`
					Timestamp string `json:"timestamp"`
					Type      string `json:"type"`
					// Context is present when the customer replied to a specific message (context.id is its wamid).
					Context struct {
						ID string `json:"id"`
					} `json:"context"`
					Text        struct{ Body string } `json:"text"`
					Image       *mediaRef             `json:"image"`
					Video       *mediaRef             `json:"video"`
					Audio       *mediaRef             `json:"audio"`
					Document    *mediaRef             `json:"document"`
					Sticker     *mediaRef             `json:"sticker"`
					Button      struct{ Text string } `json:"button"`
					Interactive struct {
						ButtonReply struct{ Title string } `json:"button_reply"`
						ListReply   struct{ Title string } `json:"list_reply"`
					} `json:"interactive"`
					// Decoded only for their own type, best effort (metaLocation/metaContacts): an unexpected shape becomes the
					// placeholder, never a malformed payload that would make Meta retry the whole batch.
					Location json.RawMessage `json:"location"`
					Contacts json.RawMessage `json:"contacts"`
				} `json:"messages"`
				Statuses []struct {
					ID        string `json:"id"`
					Status    string `json:"status"`
					Timestamp string `json:"timestamp"`
					Errors    []struct {
						Code  int    `json:"code"`
						Title string `json:"title"`
					} `json:"errors"`
				} `json:"statuses"`
			} `json:"value"`
		} `json:"changes"`
	} `json:"entry"`
}

// ParseEvents translates a signature-verified Meta payload into canonical
// events. It never reads tenant information from the payload; the connection
// is resolved beforehand from phone_number_id. A message type it cannot show
// becomes a visible "unsupported" placeholder (never an error, so Meta does not
// retry it, and never a silent drop).
func ParseEvents(conn domain.ChannelConnection, body []byte) ([]Event, error) {
	var p payload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("meta: malformed payload: %w", err)
	}
	var events []Event
	for _, entry := range p.Entry {
		for _, change := range entry.Changes {
			for _, m := range change.Value.Messages {
				if m.ID == "" || m.From == "" {
					continue
				}
				// Groups through the Cloud API are not supported yet (ADR-0062: groups come through WAHA). Ingesting one as a
				// 1:1 chat would open a conversation with the participant and could run flows and auto-replies to them.
				// Skipped (acknowledged), counted, never stored.
				if m.GroupID != "" {
					groupSkipped.Inc("group_message")
					continue
				}
				msg := &domain.InboundMessage{
					ProviderMessageID: m.ID,
					ConnectionID:      conn.ID.String(),
					FromE164:          "+" + strings.TrimPrefix(m.From, "+"),
					Timestamp:         parseUnix(m.Timestamp),
					// For the Cloud API the sender id is the customer's wa_id (digits), the same value as "from".
					ParticipantID:     metaParticipantID(m.From),
					ReplyToExternalID: metaReplyID(m.Context.ID),
				}
				switch m.Type {
				case "text":
					msg.Text = m.Text.Body
				case "button":
					msg.Text = m.Button.Text
				case "interactive":
					msg.Text = m.Interactive.ButtonReply.Title
					if msg.Text == "" {
						msg.Text = m.Interactive.ListReply.Title
					}
				case "image":
					msg.Media = media(domain.MediaKindImage, m.Image)
				case "video":
					msg.Media = media(domain.MediaKindVideo, m.Video)
				case "audio":
					msg.Media = media(domain.MediaKindAudio, m.Audio)
				case "document":
					msg.Media = media(domain.MediaKindDocument, m.Document)
				case "sticker":
					msg.Media = media(domain.MediaKindSticker, m.Sticker)
				case "location":
					msg.Text, msg.ContentKind = metaLocation(m.Location), domain.ContentLocation
				case "contacts":
					msg.Text, msg.ContentKind = metaContacts(m.Contacts), domain.ContentContact
				case "reaction", "request_welcome":
					// Not a message: a reaction is an emoji on a message we already show (the messages table has no field for it),
					// request_welcome is the customer opening the chat before writing anything. Counted and logged, never stored.
					countSpecial(m.Type)
					slog.Info("meta: customer event not stored as a message", "type", m.Type, "connection_id", conn.ID)
					continue
				}
				if msg.Text == "" && msg.Media == nil {
					// Never a silent drop: anything the customer sent that we cannot show becomes a visible placeholder.
					countSpecial(m.Type)
					msg.Text, msg.ContentKind = domain.UnsupportedText, domain.ContentUnsupported
				} else if msg.ContentKind != "" {
					countSpecial(m.Type)
				}
				events = append(events, Event{Key: m.ID, Type: "message", Message: msg})
			}
			for _, s := range change.Value.Statuses {
				state, ok := deliveryState(s.Status)
				if !ok || s.ID == "" {
					continue
				}
				u := &domain.DeliveryStatusUpdate{ProviderMessageID: s.ID, State: state, OccurredAt: parseUnix(s.Timestamp)}
				if state == domain.DeliveryStateFailed && len(s.Errors) > 0 {
					u.Reason = fmt.Sprintf("%d: %s", s.Errors[0].Code, s.Errors[0].Title)
				}
				events = append(events, Event{Key: s.ID + ":" + s.Status, Type: "status", Status: u})
			}
		}
	}
	return events, nil
}

func metaLocation(raw json.RawMessage) string {
	var l struct {
		Latitude  *float64 `json:"latitude"`
		Longitude *float64 `json:"longitude"`
		Name      string   `json:"name"`
		Address   string   `json:"address"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &l) != nil {
		return ""
	}
	var lat, lng float64
	if l.Latitude != nil && l.Longitude != nil {
		lat, lng = *l.Latitude, *l.Longitude
	}
	return domain.LocationText(lat, lng, l.Latitude != nil && l.Longitude != nil, l.Name, l.Address)
}

func metaContacts(raw json.RawMessage) string {
	var contacts []struct {
		Name struct {
			FormattedName string `json:"formatted_name"`
			FirstName     string `json:"first_name"`
			LastName      string `json:"last_name"`
		} `json:"name"`
		Phones []struct {
			Phone string `json:"phone"`
			WaID  string `json:"wa_id"`
		} `json:"phones"`
	}
	if len(raw) == 0 || json.Unmarshal(raw, &contacts) != nil {
		return ""
	}
	var shared []domain.SharedContact
	for _, c := range contacts {
		sc := domain.SharedContact{Name: c.Name.FormattedName}
		if strings.TrimSpace(sc.Name) == "" {
			sc.Name = strings.TrimSpace(c.Name.FirstName + " " + c.Name.LastName)
		}
		for _, p := range c.Phones {
			phone := p.Phone
			if strings.TrimSpace(phone) == "" && p.WaID != "" {
				phone = "+" + p.WaID
			}
			sc.Phones = append(sc.Phones, phone)
		}
		shared = append(shared, sc)
	}
	return domain.ContactsText(shared)
}

func media(kind domain.MediaKind, r *mediaRef) *domain.InboundMedia {
	if r == nil || r.ID == "" {
		return nil
	}
	return &domain.InboundMedia{Kind: kind, MediaRef: r.ID, MimeType: r.MimeType}
}

func deliveryState(s string) (domain.DeliveryState, bool) {
	switch s {
	case "sent":
		return domain.DeliveryStateSent, true
	case "delivered":
		return domain.DeliveryStateDelivered, true
	case "read":
		return domain.DeliveryStateRead, true
	case "failed":
		return domain.DeliveryStateFailed, true
	}
	return "", false
}

func parseUnix(s string) time.Time {
	sec, err := strconv.ParseInt(s, 10, 64)
	if err != nil || sec <= 0 {
		return time.Now().UTC()
	}
	return time.Unix(sec, 0).UTC()
}

func metaParticipantID(from string) string {
	from = strings.TrimPrefix(strings.TrimSpace(from), "+")
	if from == "" || len(from) > 32 {
		return ""
	}
	for _, r := range from {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return from
}

func metaReplyID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 300 {
		return ""
	}
	for _, r := range id {
		if r < 0x21 || r > 0x7e {
			return ""
		}
	}
	return id
}
