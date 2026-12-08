package waha

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/sha512"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/channels/ports"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

const MaxWebhookBody = 1 << 20

var (
	ErrInvalidWebhookSignature = fmt.Errorf("%w: waha signature mismatch", ports.ErrInvalidWebhookSignature)
	ErrMalformedWebhook        = errors.New("waha: malformed webhook")
	ErrUnsupportedWebhookEvent = errors.New("waha: unsupported webhook event")
	ErrIgnoredWebhookMessage   = errors.New("waha: ignored provider-originated message")
	// A private message no retry can ever make usable. Both wrap ErrUnsupportedWebhookEvent, so the handler answers 202
	// (WAHA stops retrying) instead of a 400 that WAHA retried until it gave up; each has its own metric status so the
	// loss stays visible.
	//   - ErrUnresolvedLIDSender: the sender is an opaque @lid and WAHA sent no _data.Info.SenderAlt, so there is no phone
	//     to identify the contact by — inventing one from the LID would create a contact with a false identity.
	//   - ErrUnsupportedContent: no text and no media (location, vCard, poll, reaction...): nothing the 1:1 model stores.
	ErrUnresolvedLIDSender = fmt.Errorf("%w: @lid sender without SenderAlt", ErrUnsupportedWebhookEvent)
	ErrUnsupportedContent  = fmt.Errorf("%w: message without text or media", ErrUnsupportedWebhookEvent)
)

type WebhookRequest struct {
	Headers map[string]string
	Body    []byte
}

// VerifyWebhook authenticates raw WAHA bytes before JSON parsing. HMAC key
// lives in CredentialStore under webhook_hmac_key and never leaves adapter.
func (p *WahaProvider) VerifyWebhook(ctx context.Context, conn domain.ChannelConnection, req ports.WebhookVerificationRequest) error {
	if err := validateConnection(conn); err != nil {
		return err
	}
	if p.credentials == nil || conn.SecretRef == "" {
		return ports.ErrNotConfigured
	}
	credential, err := p.credentials.Resolve(ctx, conn.SecretRef)
	if err != nil {
		return errors.New("waha: resolve webhook credential failed")
	}
	secret := credential.Fields["webhook_hmac_key"]
	if secret == "" {
		return ports.ErrNotConfigured
	}
	if !verifyHMAC(req.Body, req.Headers["X-Webhook-Hmac"], req.Headers["X-Webhook-Hmac-Algorithm"], secret) {
		return ErrInvalidWebhookSignature
	}
	return nil
}

func verifyHMAC(body []byte, signature, algorithm, secret string) bool {
	if !strings.EqualFold(algorithm, "sha512") || signature == "" {
		return false
	}
	want, err := hex.DecodeString(signature)
	if err != nil || len(want) != sha512.Size {
		return false
	}
	h := hmac.New(sha512.New, []byte(secret))
	_, _ = h.Write(body)
	got := h.Sum(nil)
	return subtle.ConstantTimeCompare(want, got) == 1
}

type webhookEnvelope struct {
	ID      string          `json:"id"`
	Event   string          `json:"event"`
	Session string          `json:"session"`
	Payload json.RawMessage `json:"payload"`
}

type webhookMessage struct {
	ID        string  `json:"id"`
	Timestamp float64 `json:"timestamp"`
	From      string  `json:"from"`
	FromMe    bool    `json:"fromMe"`
	// Participant é, numa mensagem de grupo, o autor (From é o JID do grupo).
	Participant string `json:"participant"`
	Body        string `json:"body"`
	HasMedia    bool   `json:"hasMedia"`
	Media       *struct {
		URL      string `json:"url"`
		MIMEType string `json:"mimetype"`
		Filename string `json:"filename"`
	} `json:"media"`
	// ReplyTo é a mensagem respondida/citada. O id vem no formato curto (só o segmento do meio do id serializado).
	ReplyTo *struct {
		ID          string `json:"id"`
		Participant string `json:"participant"`
	} `json:"replyTo"`
	Data *struct {
		Info *struct {
			SenderAlt string `json:"SenderAlt"`
			PushName  string `json:"PushName"`
		} `json:"Info"`
	} `json:"_data"`
}

// sanitizeSenderName limpa o nome de perfil vindo do remetente. O valor é
// escolhido livremente por quem envia, então entra só como rótulo: remove
// controles (que quebrariam log e UI) e limita o tamanho.
func sanitizeSenderName(name string) string {
	name = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == '\t' {
			return ' '
		}
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	name = strings.Join(strings.Fields(name), " ")
	if len([]rune(name)) > maxSenderNameRunes {
		name = string([]rune(name)[:maxSenderNameRunes])
	}
	return name
}

const maxSenderNameRunes = 80

// senderJID devolve o endereço de onde extrair o telefone.
//
// O WhatsApp passou a entregar o remetente como "@lid" (Linked ID), um
// identificador opaco que NÃO é número de telefone — tratá-lo como tal
// produziria um contato com identidade falsa. Nesses eventos o número real vem
// em _data.Info.SenderAlt, já no formato @s.whatsapp.net.
func senderJID(m webhookMessage) string {
	if strings.HasSuffix(m.From, "@lid") && m.Data != nil && m.Data.Info != nil && m.Data.Info.SenderAlt != "" {
		return m.Data.Info.SenderAlt
	}
	return m.From
}

type ParsedWebhook struct {
	EventID          string
	DeduplicationKey string
	Event            string
	Message          *domain.InboundMessage
	DeliveryStatus   *domain.DeliveryStatusUpdate
	// Group é preenchido para mensagens de grupo (@g.us). Sem ingestor de grupos configurado o
	// handler as ignora com 202, exatamente como antes do ADR-0015.
	Group *domain.InboundGroupMessage
}

// ParseWebhook normalizes message/message.any and safely acknowledges
// message.ack/session.status without exposing WAHA payload structs.
func (p *WahaProvider) ParseWebhook(conn domain.ChannelConnection, body []byte) (ParsedWebhook, error) {
	var envelope webhookEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil || envelope.Event == "" || envelope.Session == "" {
		return ParsedWebhook{}, ErrMalformedWebhook
	}
	expectedSession, err := p.SessionRef(conn)
	if err != nil {
		return ParsedWebhook{}, err
	}
	if envelope.Session != expectedSession {
		return ParsedWebhook{}, ErrSessionOwnership
	}
	if envelope.ID == "" {
		return ParsedWebhook{}, ErrMalformedWebhook
	}
	result := ParsedWebhook{EventID: envelope.ID, DeduplicationKey: envelope.ID, Event: envelope.Event}
	if envelope.Event != "message" && envelope.Event != "message.any" {
		if envelope.Event != "message.ack" && envelope.Event != "session.status" {
			return ParsedWebhook{}, ErrUnsupportedWebhookEvent
		}
		if envelope.Event == "message.ack" {
			status, err := p.parseDeliveryStatus(conn, body)
			if err != nil {
				return ParsedWebhook{}, err
			}
			result.DeliveryStatus = status
		}
		return result, nil
	}
	var payload webhookMessage
	if err := json.Unmarshal(envelope.Payload, &payload); err != nil || payload.ID == "" || payload.From == "" {
		return ParsedWebhook{}, ErrMalformedWebhook
	}
	result.DeduplicationKey = payload.ID
	// Group chats (@g.us) are NOT 1:1 conversations: `from` is the GROUP's JID, never a person's.
	// They used to fail normalizeSender, become a 400, and WAHA retried each event up to 15x
	// (measured 2026-09-21: 176/196 distinct events in 40 minutes). They are therefore parsed on
	// their own branch that can only succeed or be "unsupported" (202, no retry) - never a 400.
	if strings.HasSuffix(payload.From, "@g.us") {
		return parseGroupMessage(conn, payload, result)
	}
	if payload.FromMe {
		return result, ErrIgnoredWebhookMessage
	}
	if payload.From == "status@broadcast" {
		return result, ErrUnsupportedWebhookEvent
	}
	sender := senderJID(payload)
	if strings.HasSuffix(sender, "@lid") {
		return result, ErrUnresolvedLIDSender
	}
	from, err := normalizeSender(sender)
	if err != nil {
		return ParsedWebhook{}, err
	}
	if payload.Body == "" && !payload.HasMedia {
		return result, ErrUnsupportedContent
	}
	senderName := ""
	if payload.Data != nil && payload.Data.Info != nil {
		senderName = sanitizeSenderName(payload.Data.Info.PushName)
	}
	message := &domain.InboundMessage{
		ProviderMessageID: payload.ID,
		ConnectionID:      conn.ID.String(),
		FromE164:          from,
		SenderName:        senderName,
		ProviderChatID:    payload.From,
		Text:              payload.Body,
		Timestamp:         time.Unix(int64(payload.Timestamp), int64((payload.Timestamp-float64(int64(payload.Timestamp)))*1e9)).UTC(),
	}
	if payload.Timestamp <= 0 {
		return ParsedWebhook{}, ErrMalformedWebhook
	}
	if payload.HasMedia && payload.Media != nil {
		message.Media = &domain.InboundMedia{
			Kind:     mediaKind(payload.Media.MIMEType),
			MediaRef: firstNonEmpty(payload.Media.URL, payload.Media.Filename),
			MimeType: payload.Media.MIMEType,
		}
	}
	// Metadados de participante e resposta: só o que o WAHA realmente informa, validado; qualquer coisa fora do formato
	// é descartada (a mensagem segue normalmente sem esse metadado).
	if participantChatPattern.MatchString(payload.From) {
		message.ParticipantID = payload.From
	}
	if payload.ReplyTo != nil {
		message.ReplyToExternalID = cleanReplyID(payload.ReplyTo.ID)
	}
	result.Message = message
	return result, nil
}

var participantChatPattern = regexp.MustCompile(`^[0-9A-Za-z._:-]{1,64}@(lid|s\.whatsapp\.net|c\.us)$`)

// cleanReplyID keeps a provider message id only if it is short and printable; the value is later compared with ids
// stored from other webhooks, never executed or rendered.
func cleanReplyID(id string) string {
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

var (
	groupJIDPattern  = regexp.MustCompile(`^[0-9]{5,20}(-[0-9]{1,20})?@g\.us$`)
	authorJIDPattern = regexp.MustCompile(`^[0-9A-Za-z._:-]{1,64}@(lid|s\.whatsapp\.net|c\.us)$`)
)

const maxGroupBodyRunes = 8000

// parseGroupMessage turns a WAHA group message into the ADR-0015 shape. Anything it cannot use
// (bad group id, no text and no media, bad timestamp) is "unsupported" so WAHA does not retry.
func parseGroupMessage(conn domain.ChannelConnection, payload webhookMessage, result ParsedWebhook) (ParsedWebhook, error) {
	if !groupJIDPattern.MatchString(payload.From) || payload.Timestamp <= 0 {
		return result, ErrUnsupportedWebhookEvent
	}
	kind := "text"
	if payload.HasMedia {
		kind = "other"
		if payload.Media != nil {
			kind = string(mediaKind(payload.Media.MIMEType))
		}
	}
	if payload.Body == "" && !payload.HasMedia {
		return result, ErrUnsupportedWebhookEvent
	}
	body := payload.Body
	if r := []rune(body); len(r) > maxGroupBodyRunes {
		body = string(r[:maxGroupBodyRunes])
	}
	author := ""
	if authorJIDPattern.MatchString(payload.Participant) {
		author = payload.Participant
	}
	name := ""
	if payload.Data != nil && payload.Data.Info != nil {
		name = sanitizeSenderName(payload.Data.Info.PushName)
	}
	if name == "" && payload.FromMe {
		name = "Você"
	}
	replyID := ""
	if payload.ReplyTo != nil {
		replyID = cleanReplyID(payload.ReplyTo.ID)
	}
	result.Group = &domain.InboundGroupMessage{
		ProviderMessageID: payload.ID,
		ConnectionID:      conn.ID.String(),
		GroupJID:          payload.From,
		AuthorJID:         author,
		AuthorName:        name,
		FromMe:            payload.FromMe,
		Type:              kind,
		Text:              body,
		ReplyToExternalID: replyID,
		SentAt:            time.Unix(int64(payload.Timestamp), int64((payload.Timestamp-float64(int64(payload.Timestamp)))*1e9)).UTC(),
	}
	if payload.HasMedia && payload.Media != nil {
		result.Group.Media = &domain.InboundMedia{
			Kind:     mediaKind(payload.Media.MIMEType),
			MediaRef: firstNonEmpty(payload.Media.URL, payload.Media.Filename),
			MimeType: payload.Media.MIMEType,
		}
	}
	return result, nil
}

// GroupIntake stores the message of a group an administrator enabled (ADR-0015), or of a group still
// pending classification when the company opted into pending capture (migration 000208). It reports
// whether it stored the message, and whether it was a duplicate. Any other group is dropped before
// anything is persisted.
type GroupIntake interface {
	ProcessGroupMessage(ctx context.Context, connection domain.ChannelConnection, deduplicationKey, eventType, payloadDigest string, message domain.InboundGroupMessage) (ingested, duplicate bool, err error)
}

// UseGroups enables group-message intake. Without it group messages are ignored (202).
func (h *WebhookHandler) UseGroups(g GroupIntake) *WebhookHandler {
	h.Groups = g
	return h
}

func (p *WahaProvider) ParseInbound(ctx context.Context, conn domain.ChannelConnection, payload []byte) (*domain.InboundMessage, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	default:
	}
	parsed, err := p.ParseWebhook(conn, payload)
	if err != nil {
		return nil, err
	}
	if parsed.Message == nil {
		return nil, ErrUnsupportedWebhookEvent
	}
	return parsed.Message, nil
}

type WahaConnectionResolver interface {
	ResolveWahaConnection(ctx context.Context, connectionToken string) (*domain.ChannelConnection, error)
}

// WebhookIntake atomically reserves one provider event and applies its
// canonical inbound effects in the tenant derived from the connection.
type WebhookIntake interface {
	ProcessWebhook(ctx context.Context, connection domain.ChannelConnection, deduplicationKey, eventType, payloadDigest string, message *domain.InboundMessage, status *domain.DeliveryStatusUpdate) (duplicate bool, err error)
}

// SessionRunner runs fn inside a tenant-scoped system session. The unauthenticated webhook has
// no user, but signature verification must read the connection's encrypted HMAC key, which RLS
// only exposes inside a session for that tenant. The tenant always comes from the resolved
// connection row, never from the payload.
type SessionRunner func(ctx context.Context, tenantID uuid.UUID, fn func(context.Context) error) error

type WebhookHandler struct {
	Session  SessionRunner
	Provider *WahaProvider
	Resolver WahaConnectionResolver
	Events   ports.WebhookEventStore
	Intake   WebhookIntake
	Groups   GroupIntake
	MaxBody  int64
	webhook  metric.Int64Counter
	invalid  metric.Int64Counter
}

// UseSession makes signature verification run in a tenant-scoped system session.
func (h *WebhookHandler) UseSession(runner SessionRunner) *WebhookHandler {
	h.Session = runner
	return h
}

func (h *WebhookHandler) UseIntake(intake WebhookIntake) *WebhookHandler {
	h.Intake = intake
	return h
}

func NewWebhookHandler(provider *WahaProvider, resolver WahaConnectionResolver, stores ...ports.WebhookEventStore) *WebhookHandler {
	meter := otel.Meter("omnira/channels")
	webhook, _ := meter.Int64Counter("channel_webhook_total")
	invalid, _ := meter.Int64Counter("channel_webhook_invalid_total")
	var events ports.WebhookEventStore
	if len(stores) > 0 {
		events = stores[0]
	}
	return &WebhookHandler{Provider: provider, Resolver: resolver, Events: events, MaxBody: MaxWebhookBody, webhook: webhook, invalid: invalid}
}

func (h *WebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.addMetric(r.Context(), h.webhook, "received")
	if r.Method != http.MethodPost {
		h.reject(r.Context(), w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if h.Provider == nil || h.Resolver == nil {
		h.reject(r.Context(), w, http.StatusServiceUnavailable, "webhook unavailable")
		return
	}
	token := webhookToken(r.URL.Path)
	if token == "" {
		h.reject(r.Context(), w, http.StatusNotFound, "unknown connection")
		return
	}
	conn, err := h.Resolver.ResolveWahaConnection(r.Context(), token)
	if err != nil || conn == nil {
		h.reject(r.Context(), w, http.StatusNotFound, "unknown connection")
		return
	}
	if conn.Provider != domain.ProviderWAHA || conn.ProviderKind != domain.ProviderKindUnofficial {
		h.reject(r.Context(), w, http.StatusConflict, "provider mismatch")
		return
	}
	if conn.Status != domain.ConnectionStatusActive {
		h.reject(r.Context(), w, http.StatusConflict, "connection inactive")
		return
	}
	limit := h.MaxBody
	if limit <= 0 {
		limit = MaxWebhookBody
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err != nil {
		h.reject(r.Context(), w, http.StatusRequestEntityTooLarge, "payload too large or unreadable")
		return
	}
	verifyReq := ports.WebhookVerificationRequest{
		Headers: map[string]string{
			"X-Webhook-Hmac":           r.Header.Get("X-Webhook-Hmac"),
			"X-Webhook-Hmac-Algorithm": r.Header.Get("X-Webhook-Hmac-Algorithm"),
		},
		Body: body,
	}
	verify := func(ctx context.Context) error { return h.Provider.VerifyWebhook(ctx, *conn, verifyReq) }
	var verifyErr error
	if h.Session != nil {
		verifyErr = h.Session(r.Context(), conn.TenantID, verify)
	} else {
		verifyErr = verify(r.Context())
	}
	if verifyErr != nil {
		if errors.Is(verifyErr, ErrInvalidWebhookSignature) {
			h.reject(r.Context(), w, http.StatusUnauthorized, "invalid webhook signature")
		} else {
			// Not-configured / credential lookup failure is ours, not the sender's: 503 makes WAHA retry.
			h.reject(r.Context(), w, http.StatusServiceUnavailable, "webhook verification unavailable")
		}
		return
	}
	parsed, parseErr := h.Provider.ParseWebhook(*conn, body)
	if parseErr != nil && !errors.Is(parseErr, ErrIgnoredWebhookMessage) {
		if errors.Is(parseErr, ErrUnsupportedWebhookEvent) {
			switch {
			case errors.Is(parseErr, ErrUnresolvedLIDSender):
				h.addMetric(r.Context(), h.webhook, "unresolved_lid_sender")
			case errors.Is(parseErr, ErrUnsupportedContent):
				h.addMetric(r.Context(), h.webhook, "unsupported_content")
			}
			h.reject(r.Context(), w, http.StatusAccepted, "event ignored")
			return
		}
		h.reject(r.Context(), w, http.StatusBadRequest, "malformed webhook")
		return
	}
	digest := sha256.Sum256(body)
	digestHex := hex.EncodeToString(digest[:])
	if parsed.Group != nil {
		if h.Groups == nil {
			h.reject(r.Context(), w, http.StatusAccepted, "event ignored")
			return
		}
		ingested, duplicate, err := h.Groups.ProcessGroupMessage(r.Context(), *conn, parsed.DeduplicationKey, parsed.Event, digestHex, *parsed.Group)
		if err != nil {
			h.reject(r.Context(), w, http.StatusServiceUnavailable, "webhook intake unavailable")
			return
		}
		switch {
		case duplicate:
			h.addMetric(r.Context(), h.webhook, "duplicate")
			w.WriteHeader(http.StatusOK)
		case ingested:
			h.addMetric(r.Context(), h.webhook, "accepted")
			w.WriteHeader(http.StatusOK)
		default: // an excluded group, or a pending/unknown one without pending capture: dropped before persistence, not an error
			h.addMetric(r.Context(), h.webhook, "group_not_enabled")
			w.WriteHeader(http.StatusAccepted)
		}
		return
	}
	if h.Intake != nil {
		duplicate, err := h.Intake.ProcessWebhook(r.Context(), *conn, parsed.DeduplicationKey, parsed.Event, digestHex, parsed.Message, parsed.DeliveryStatus)
		if err != nil {
			h.reject(r.Context(), w, http.StatusServiceUnavailable, "webhook intake unavailable")
			return
		}
		if duplicate {
			h.addMetric(r.Context(), h.webhook, "duplicate")
			w.WriteHeader(http.StatusOK)
			return
		}
	} else if h.Events != nil {
		duplicate, err := h.Events.MarkReceived(r.Context(), *conn, parsed.DeduplicationKey, parsed.Event, hex.EncodeToString(digest[:]))
		if err != nil {
			h.reject(r.Context(), w, http.StatusServiceUnavailable, "webhook intake unavailable")
			return
		}
		if duplicate {
			h.addMetric(r.Context(), h.webhook, "duplicate")
			w.WriteHeader(http.StatusOK)
			return
		}
	}
	h.addMetric(r.Context(), h.webhook, "accepted")
	w.WriteHeader(http.StatusOK)
}

func (h *WebhookHandler) reject(ctx context.Context, w http.ResponseWriter, status int, message string) {
	h.addMetric(ctx, h.invalid, strconv.Itoa(status))
	http.Error(w, message, status)
}

func (h *WebhookHandler) addMetric(ctx context.Context, counter metric.Int64Counter, status string) {
	if counter == nil {
		return
	}
	counter.Add(ctx, 1,
		metric.WithAttributes(
			attribute.String("provider", domain.ProviderWAHA),
			attribute.String("provider_type", string(domain.ProviderKindUnofficial)),
			attribute.String("operation", "webhook"),
			attribute.String("status", status),
		))
}

func webhookToken(path string) string {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) != 5 || parts[0] != "webhooks" || parts[1] != "v1" || parts[2] != "whatsapp" || parts[3] != "waha" {
		return ""
	}
	return parts[4]
}

func normalizeSender(jid string) (string, error) {
	parts := strings.SplitN(jid, "@", 2)
	if len(parts) != 2 || (parts[1] != "c.us" && parts[1] != "s.whatsapp.net") {
		return "", fmt.Errorf("waha: unsupported sender address")
	}
	// Multi-device JIDs append ":<deviceID>" to the local part (observed in
	// production 2026-09-21: "559293477602:7@s.whatsapp.net", the ":7" being
	// the linked device index) — only the phone number is the identity;
	// the device index is not part of it and must not reach digit validation.
	local, _, _ := strings.Cut(parts[0], ":")
	value := strings.TrimPrefix(local, "+")
	if len(value) < 7 || len(value) > 15 {
		return "", fmt.Errorf("waha: invalid sender address")
	}
	for _, r := range value {
		if r < '0' || r > '9' {
			return "", fmt.Errorf("waha: invalid sender address")
		}
	}
	return "+" + value, nil
}

func mediaKind(mime string) domain.MediaKind {
	switch {
	case strings.HasPrefix(mime, "image/"):
		return domain.MediaKindImage
	case strings.HasPrefix(mime, "video/"):
		return domain.MediaKindVideo
	case strings.HasPrefix(mime, "audio/"):
		return domain.MediaKindAudio
	default:
		return domain.MediaKindDocument
	}
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}
