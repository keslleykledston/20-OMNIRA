package application

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/messages/ports"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

const (
	PermissionClaim  = "conversation.claim"
	PermissionManage = "conversation.manage"
	MaxTextRunes     = 4096
	// MaxNoteRunes (ADR-0053) mirrors contact_notes' own limit — an internal note is short working context, not a document.
	MaxNoteRunes = 4000
)

var (
	ErrForbidden           = errors.New("messages: forbidden")
	ErrNotFound            = errors.New("messages: conversation not found")
	ErrNotAssignedToYou    = errors.New("messages: conversation is assigned to another agent")
	ErrUnassigned          = errors.New("messages: conversation must be assigned before replying")
	ErrHeldByExternal      = errors.New("messages: conversation is held by an external application")
	ErrConversationClosed  = errors.New("messages: the conversation was finalized; the contact's next message starts a new attendance")
	ErrChannelUnavailable  = errors.New("messages: conversation has no active text channel")
	ErrTemplateUnsupported = errors.New("messages: this channel does not use message templates")
	ErrTemplateNotAllowed  = errors.New("messages: template is not available for this conversation's channel (not approved, not supported or from another line)")
	ErrTemplateParams      = errors.New("messages: the template variables are missing, empty, too long or contain line breaks")
	ErrWindowClosed        = errors.New("messages: the 24 h customer-service window is closed, a template is required")
	ErrInvalidText         = errors.New("messages: text is required (max 4096 characters)")
	// ErrInvalidNote (ADR-0053): the external note's own validation, separate from ErrInvalidText — a note has its own limit and nothing to do
	// with templates/attachments, so its error can never be confused with a real message's.
	ErrInvalidNote         = errors.New("messages: note text is required (max 4000 characters)")
	ErrInvalidKey          = errors.New("messages: Idempotency-Key must be 8-128 chars of [A-Za-z0-9._:-]")
	ErrConversationChanged = ports.ErrConversationChanged
	ErrIdempotencyMismatch = errors.New("messages: Idempotency-Key was already used with a different request")
	// ErrGroupSendUnsupported (ADR-0062 G2b): the conversation is a WhatsApp group's and its line's provider cannot send to a group (only
	// the WhatsApp line connected by QR code, WAHA, can; the WhatsApp Cloud API cannot).
	ErrGroupSendUnsupported = errors.New("messages: this channel cannot send to WhatsApp groups")
	// ErrInvalidReply: the quoted message is not a message of this conversation.
	ErrInvalidReply = errors.New("messages: the quoted message is not in this conversation")
	// ErrInvalidMention: a mentioned person is not someone who wrote in this group (or there are too many mentions).
	ErrInvalidMention = errors.New("messages: a mentioned person is not a participant of this group")
)

// Mention is one "@" the person picked in the composer: who, and the name that stands for them in the typed text ("@<Label>").
type Mention struct {
	ParticipantID uuid.UUID
	Label         string
}

// maxMentions bounds the mentions of one message; maxMentionLabel, the name of one.
const (
	maxMentions     = 20
	maxMentionLabel = 200
)

// ComposeOptions is what only a person's composer may ask for (ADR-0062 G2b). A composer send is also the only kind that may reach a
// WhatsApp group's conversation: the bot, notices, the farewell, external applications and the Hub never do.
type ComposeOptions struct {
	// ReplyTo quotes a message of the same conversation (nil: no quote).
	ReplyTo *uuid.UUID
	// Mentions are the people picked with "@" (a WhatsApp group's conversation only; ignored anywhere else).
	Mentions []Mention
}

var keyPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{8,128}$`)

// SendResult is the queued message plus whether it was an idempotent replay.
type SendResult struct {
	Message  *ports.QueuedMessage
	Replayed bool
}

// Sender queues outbound text. It never talks to a provider: the message and
// its delivery job are persisted atomically and delivered by the worker.
type Sender struct {
	store ports.OutboundStore
	perms ports.PermissionChecker
	now   func() time.Time
	// mediaReady reports whether delivery of files is configured for a provider (nil: every supported provider). The API checks it at upload and
	// at send, so a conversation on a provider this deployment cannot deliver through is refused up front instead of failing later.
	mediaReady func(provider string) bool
	// entitled is the per-company capability switch (ADR-0038). nil: no switches (tests, tooling).
	entitled func(ctx context.Context, tenant uuid.UUID, capability string) error
}

// WithEntitlements makes sending a file depend on the company's outbound_attachments switch. The route-level gate only
// covers upload and removal; an attachment uploaded BEFORE the switch went off must not leave through POST .../messages.
func (s *Sender) WithEntitlements(g func(ctx context.Context, tenant uuid.UUID, capability string) error) *Sender {
	s.entitled = g
	return s
}

// WithMediaProviders installs the delivery-readiness check for outbound files.
func (s *Sender) WithMediaProviders(ready func(provider string) bool) *Sender {
	s.mediaReady = ready
	return s
}

func NewSender(store ports.OutboundStore, perms ports.PermissionChecker) *Sender {
	return &Sender{store: store, perms: perms, now: time.Now}
}

func (s *Sender) clock() time.Time {
	if s.now == nil {
		return time.Now()
	}
	return s.now()
}

func (s *Sender) has(ctx context.Context, user uuid.UUID, permission string) (bool, error) {
	return s.perms.HasPermission(ctx, user, permission)
}

// prepared is the outcome of the checks every outbound send shares: who may send in which conversation, over which line.
type prepared struct {
	tc *tenancydomain.TenantContext
	sc *ports.SendContext
	// requireAssignee: the sender must still hold the conversation when the row is inserted (re-checked atomically by the store)
	requireAssignee bool
}

// mayWrite is the rule of who may write in a conversation the caller already reaches: a conversation an application holds belongs to that
// application; a private one belongs to its assignee (or to a manager); a WhatsApp group's belongs to nobody in particular (ADR-0062, shared
// attendance): everyone who may answer the group writes in it, whoever claimed it.
func mayWrite(sc *ports.SendContext, actor uuid.UUID, manage bool) error {
	switch {
	case sc.HeldExternally:
		return ErrHeldByExternal
	case sc.Group:
		return nil
	case sc.AssignedTo == nil:
		return ErrUnassigned
	case *sc.AssignedTo != actor && !manage:
		return ErrNotAssignedToYou
	}
	return nil
}

// authorize runs the checks common to text and template sends. Order matters and is the same as before: shape of the
// request first (the caller validates the payload), then permission, then the conversation's own state.
func (s *Sender) authorize(ctx context.Context, conversationID uuid.UUID, idempotencyKey string, allowGroup bool) (*prepared, error) {
	if conversationID == uuid.Nil {
		return nil, ErrNotFound
	}
	if tc, err := tenancydomain.FromContext(ctx); err != nil || tc.TenantID == uuid.Nil || tc.ActorID == uuid.Nil || tc.Source != tenancydomain.AccessSourceDirect {
		return nil, ErrForbidden
	}
	if !keyPattern.MatchString(idempotencyKey) {
		return nil, ErrInvalidKey
	}
	return s.authorizeConversation(ctx, conversationID, allowGroup)
}

// authorizeConversation is the part of authorize that does not depend on an idempotency key: who may send in which conversation.
// allowGroup is true only for the person's composer (text, file upload, file send): a WhatsApp group's conversation is refused as "no
// channel" to every other caller (the notices a person's action triggers), exactly as a conversation without a phone.
func (s *Sender) authorizeConversation(ctx context.Context, conversationID uuid.UUID, allowGroup bool) (*prepared, error) {
	if conversationID == uuid.Nil {
		return nil, ErrNotFound
	}
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil || tc.ActorID == uuid.Nil || tc.Source != tenancydomain.AccessSourceDirect {
		return nil, ErrForbidden
	}
	ok, err := s.has(ctx, tc.ActorID, PermissionClaim)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrForbidden
	}
	sc, err := s.store.LoadSendContext(ctx, conversationID)
	if err != nil {
		return nil, err
	}
	if sc == nil {
		return nil, ErrNotFound
	}
	if sc.Closed {
		return nil, ErrConversationClosed
	}
	manage, err := s.has(ctx, tc.ActorID, PermissionManage)
	if err != nil {
		return nil, err
	}
	if err := mayWrite(sc, tc.ActorID, manage); err != nil {
		return nil, err
	}
	if sc.Group {
		// ADR-0062 G2b: RLS already required group.read to load it at all; nobody has to hold it (mayWrite). Then the group's line rules
		switch {
		case !allowGroup:
			return nil, ErrChannelUnavailable
		case sc.ConnectionID != nil && !channeldomain.GroupSendSupported(sc.Provider):
			return nil, ErrGroupSendUnsupported
		case sc.ConnectionID == nil || !sc.ConnectionReady || !channeldomain.IsGroupChatID(sc.GroupChatID):
			return nil, ErrChannelUnavailable
		}
		sc.AllowGroup = true
		return &prepared{tc: tc, sc: sc}, nil
	}
	if sc.ConnectionID == nil || !sc.ConnectionReady || sc.ToE164 == "" {
		return nil, ErrChannelUnavailable
	}
	return &prepared{tc: tc, sc: sc, requireAssignee: !manage}, nil
}

// withReply checks a quote (it must be a message of this conversation, under the caller's RLS) and records it on the send context.
func (s *Sender) withReply(ctx context.Context, sc *ports.SendContext, opts ComposeOptions) error {
	if opts.ReplyTo == nil {
		return nil
	}
	targets, ok := s.store.(ports.ReplyTargets)
	if !ok || *opts.ReplyTo == uuid.Nil {
		return ErrInvalidReply
	}
	in, err := targets.MessageInConversation(ctx, sc.ConversationID, *opts.ReplyTo)
	if err != nil {
		return err
	}
	if !in {
		return ErrInvalidReply
	}
	id := *opts.ReplyTo
	sc.ReplyToMessageID = &id
	return nil
}

// withMentions turns each picked "@<Label>" of the typed text into the form the provider reads as a mention ("@<digits of the person's id>"),
// which is also how a mention arrives in a group message, so both are shown by name the same way. Only someone who wrote in this group can
// be mentioned (checked under the caller's RLS); the worker derives the send's mentions from the stored body, nothing else is recorded.
// A label that is no longer in the text is skipped: the person erased that mention.
func (s *Sender) withMentions(ctx context.Context, sc *ports.SendContext, text string, opts ComposeOptions) (string, error) {
	if len(opts.Mentions) == 0 || !sc.Group {
		return text, nil
	}
	targets, ok := s.store.(ports.MentionTargets)
	if !ok || len(opts.Mentions) > maxMentions {
		return "", ErrInvalidMention
	}
	ids := make([]uuid.UUID, 0, len(opts.Mentions))
	for _, m := range opts.Mentions {
		if m.ParticipantID == uuid.Nil || strings.TrimSpace(m.Label) == "" || utf8.RuneCountInString(m.Label) > maxMentionLabel {
			return "", ErrInvalidMention
		}
		ids = append(ids, m.ParticipantID)
	}
	digits, err := targets.GroupMentionDigits(ctx, sc.ConversationID, ids)
	if err != nil {
		return "", err
	}
	// the longest label first: "@Ana Paula" is never taken for a mention of "@Ana"
	ordered := append([]Mention(nil), opts.Mentions...)
	sort.SliceStable(ordered, func(i, j int) bool { return len(ordered[i].Label) > len(ordered[j].Label) })
	for _, m := range ordered {
		d, known := digits[m.ParticipantID]
		if !known {
			return "", ErrInvalidMention
		}
		// one occurrence per pick, so two people with the same name are each mentioned once
		text = strings.Replace(text, "@"+m.Label, "@"+d, 1)
	}
	if utf8.RuneCountInString(text) > MaxTextRunes {
		return "", ErrInvalidText
	}
	return text, nil
}

// replyHash extends a request hash with the quote, when there is one (a request without a quote hashes exactly as before).
func replyHash(base string, opts ComposeOptions) string {
	if opts.ReplyTo == nil {
		return base
	}
	return base + "\nreply:" + opts.ReplyTo.String()
}

// Send queues a person's text that is NOT typed in the composer (the notices a person's action triggers: ticket opened, protocol, farewell).
// It never reaches a WhatsApp group's conversation (ErrChannelUnavailable there, the same "not sent" those callers already handle).
func (s *Sender) Send(ctx context.Context, conversationID uuid.UUID, text, idempotencyKey string) (SendResult, error) {
	return s.send(ctx, conversationID, text, idempotencyKey, false, ComposeOptions{})
}

// Compose queues what a person typed in the inbox composer: Send plus a WhatsApp group's conversation (ADR-0062 G2b) and an optional quote.
func (s *Sender) Compose(ctx context.Context, conversationID uuid.UUID, text, idempotencyKey string, opts ComposeOptions) (SendResult, error) {
	return s.send(ctx, conversationID, text, idempotencyKey, true, opts)
}

func (s *Sender) send(ctx context.Context, conversationID uuid.UUID, text, idempotencyKey string, composer bool, opts ComposeOptions) (SendResult, error) {
	if strings.TrimSpace(text) == "" || utf8.RuneCountInString(text) > MaxTextRunes {
		// payload shape is judged before anything about the conversation is revealed, as before
		if conversationID == uuid.Nil {
			return SendResult{}, ErrNotFound
		}
		if tc, err := tenancydomain.FromContext(ctx); err != nil || tc.TenantID == uuid.Nil || tc.ActorID == uuid.Nil || tc.Source != tenancydomain.AccessSourceDirect {
			return SendResult{}, ErrForbidden
		}
		if !keyPattern.MatchString(idempotencyKey) {
			return SendResult{}, ErrInvalidKey
		}
		return SendResult{}, ErrInvalidText
	}
	p, err := s.authorize(ctx, conversationID, idempotencyKey, composer)
	if err != nil {
		return SendResult{}, err
	}
	tc, sc := p.tc, p.sc
	if _, open := SessionWindow(sc.Provider, sc.LastInboundAt, time.Now()); !open {
		return SendResult{}, ErrWindowClosed
	}
	if err := s.withReply(ctx, sc, opts); err != nil {
		return SendResult{}, err
	}
	if text, err = s.withMentions(ctx, sc, text, opts); err != nil {
		return SendResult{}, err
	}
	if composer {
		// E1.3: only what a person typed carries the attendance header; the notices their action triggers (Send) never do
		if err := s.withAttendanceHeader(ctx, tc.ActorID, sc); err != nil {
			return SendResult{}, err
		}
	}
	sum := sha256.Sum256([]byte(replyHash(conversationID.String()+"\n"+text, opts)))
	hash := hex.EncodeToString(sum[:])
	// In a private conversation a non-manager must still be the assignee at insert time (re-checked atomically by the store).
	msg, replayed, err := s.store.InsertQueued(ctx, tc.ActorID, *sc, text, idempotencyKey, hash, p.requireAssignee)
	if err != nil {
		return SendResult{}, err
	}
	if replayed && (msg.RequestHash != hash || msg.ConversationID != conversationID) {
		return SendResult{}, ErrIdempotencyMismatch
	}
	if !replayed {
		// PILOT.4B: the first observable point in the outbound lifecycle,
		// logged only after InsertQueued's atomic transaction has committed.
		// message_id is the durable cross-stage correlation key from here on
		// (through outbox publish and worker delivery) — no message text.
		log.Printf("messages: accepted message_id=%s tenant_id=%s conversation_id=%s outcome=queued", msg.ID, tc.TenantID, conversationID)
	}
	return SendResult{Message: msg, Replayed: replayed}, nil
}

// SendTemplate queues an approved WhatsApp template (allowed inside or outside the 24 h window, which is how a
// conversation starts with someone who has not written to this number). Same permission and assignment rules as
// Send. The inbox shows the rendered text; the provider receives the template name, language and variables.
func (s *Sender) SendTemplate(ctx context.Context, conversationID, templateID uuid.UUID, params []string, idempotencyKey string) (SendResult, error) {
	p, err := s.authorize(ctx, conversationID, idempotencyKey, false)
	if err != nil {
		return SendResult{}, err
	}
	tc, sc := p.tc, p.sc
	if sc.Provider != ProviderMetaCloud {
		return SendResult{}, ErrTemplateUnsupported
	}
	tpl, err := s.store.LoadTemplate(ctx, *sc.ConnectionID, templateID)
	if err != nil {
		return SendResult{}, err
	}
	if tpl == nil || tpl.Status != "APPROVED" || !tpl.Sendable {
		return SendResult{}, ErrTemplateNotAllowed
	}
	body, err := RenderTemplate(tpl.Body, tpl.VariableCount, params)
	if err != nil {
		return SendResult{}, err
	}
	sum := sha256.Sum256([]byte(conversationID.String() + "\ntpl:" + templateID.String() + "\n" + strings.Join(params, "\x1f")))
	hash := hex.EncodeToString(sum[:])
	msg, replayed, err := s.store.InsertQueuedTemplate(ctx, tc.ActorID, *sc, body, idempotencyKey, hash, p.requireAssignee,
		ports.TemplateSend{Name: tpl.Name, Language: tpl.Language, Params: params})
	if err != nil {
		return SendResult{}, err
	}
	if replayed && (msg.RequestHash != hash || msg.ConversationID != conversationID) {
		return SendResult{}, ErrIdempotencyMismatch
	}
	if !replayed {
		log.Printf("messages: accepted template message_id=%s tenant_id=%s conversation_id=%s outcome=queued", msg.ID, tc.TenantID, conversationID)
	}
	return SendResult{Message: msg, Replayed: replayed}, nil
}
