// Package application orchestrates the provider-neutral inbound persistence
// path. It deliberately accepts a trusted ChannelConnection, never a tenant
// identifier supplied by a webhook body.
package application

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	channeldomain "github.com/omnira/omnira/internal/channels/domain"
	contactdomain "github.com/omnira/omnira/internal/contacts/domain"
	conversationdomain "github.com/omnira/omnira/internal/conversations/domain"
	messagedomain "github.com/omnira/omnira/internal/messages/domain"
	"github.com/omnira/omnira/internal/platform/opsmetrics"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
	ticketdomain "github.com/omnira/omnira/internal/tickets/domain"
)

type ContactStore interface {
	UpsertByPhone(context.Context, *contactdomain.Contact) (*contactdomain.Contact, error)
}

type ConversationStore interface {
	FindOpen(context.Context, uuid.UUID, uuid.UUID) (*conversationdomain.Conversation, error)
	Store(context.Context, *conversationdomain.Conversation) error
}

type MessageStore interface {
	StoreInbound(context.Context, *messagedomain.Message) (*messagedomain.Message, bool, error)
	ApplyDeliveryStatus(context.Context, uuid.UUID, string, messagedomain.Status) (bool, error)
}

type TicketStore interface {
	FindOpenByConversation(context.Context, uuid.UUID) (*ticketdomain.Ticket, error)
	Store(context.Context, *ticketdomain.Ticket) error
}

type CRMConnector interface {
	FindCustomerByPhone(ctx context.Context, phone, companyID string) (contactID string, err error)
	CreateContact(ctx context.Context, name, phone, companyID string) (contactID string, err error)
}

// SenderIdentity is who an inbound sender is, decided from VERIFIED internal identities only (ADR-0018).
//   - Internal: a single verified staff member owns this phone / provider participant (no open conflict). The
//     sender is NOT a contact and gets no Contact row. It grants no permission: RBAC is untouched.
//   - Conflict: a verified internal identity AND an external contact share this address and a human has not decided yet.
//     The sender is handled as the existing contact but the conversation is "unclassified": no customer automation.
type SenderIdentity struct {
	Internal bool
	UserID   uuid.UUID
	Conflict bool
}

// IdentityResolver resolves the inbound sender against verified internal identities. Without one, ingestion is exactly as before.
type IdentityResolver interface {
	ResolveSender(ctx context.Context, connection channeldomain.ChannelConnection, phoneE164, participantID string) (SenderIdentity, error)
}

// InternalConversationFinder finds the open conversation with a staff member on one connection.
type InternalConversationFinder interface {
	FindOpenInternal(ctx context.Context, userID, connectionID uuid.UUID) (*conversationdomain.Conversation, error)
}

type InitialRouter interface {
	RouteNew(context.Context, uuid.UUID) error
}

// FlowGate lets the Flow Builder (ADR-0019) take a new conversation before default routing and be told about every inbound
// message. It must never fail or slow ingestion: implementations swallow and log their own errors. Without one, ingestion
// is exactly as before.
type FlowGate interface {
	// Engage is called for a NEW conversation of an external contact; true means a published flow holds it, so the default
	// queue routing is skipped (the flow routes it on handoff or at any end).
	Engage(ctx context.Context, conversationID uuid.UUID) bool
	// OnInbound is called once per persisted, non-duplicate inbound message of an external contact's conversation. It
	// reports false when the flow job could not be enqueued (the failure is contained, never an ingest error).
	OnInbound(ctx context.Context, conversationID, messageID uuid.UUID, newConversation bool) bool
	// Release gives back a conversation Engage took, when its job could not be enqueued: nothing would ever run it.
	Release(ctx context.Context, conversationID uuid.UUID)
}

type InboundService struct {
	flows         FlowGate
	contacts      ContactStore
	conversations ConversationStore
	messages      MessageStore
	tickets       TicketStore
	router        InitialRouter
	crm           CRMConnector
	crmCompanyID  string
	// crmAutoCreate lets ingestion CREATE a contact in the CRM when none is found. Default OFF (ADR-0018): a provider
	// write needs a proven idempotency key, which a phone lookup is not.
	crmAutoCreate bool
	participants  ParticipantRecorder
	identity      IdentityResolver
	internal      InternalConversationFinder
}

type InboundResult struct {
	Contact      *contactdomain.Contact
	Conversation *conversationdomain.Conversation
	Message      *messagedomain.Message
	Ticket       *ticketdomain.Ticket
	Duplicate    bool
}

func NewInboundService(contacts ContactStore, conversations ConversationStore, messages MessageStore, tickets TicketStore, router ...InitialRouter) *InboundService {
	service := &InboundService{contacts: contacts, conversations: conversations, messages: messages, tickets: tickets}
	if len(router) > 0 {
		service.router = router[0]
	}
	return service
}

// ParticipantInput is the metadata the provider gave about who wrote an inbound message and what it replied to.
type ParticipantInput struct {
	ConnectionID      uuid.UUID
	Provider          string
	ExternalID        string // empty when the provider gave no reliable sender id
	DisplayName       string
	ContactID         uuid.UUID
	ConversationID    uuid.UUID
	MessageID         uuid.UUID
	ReplyToExternalID string
	// Role of the participant in the conversation: "customer" (default) or "member" for a verified staff sender.
	Role string
}

// ParticipantRecorder stores the external participant, binds it to the conversation and resolves the reply relation.
// It must be idempotent: a replayed webhook never creates a second participant.
type ParticipantRecorder interface {
	RecordInbound(ctx context.Context, in ParticipantInput) error
}

// ParticipantContactLookup answers which contact phone a provider participant of ONE connection is already bound to (by an
// earlier message that came with a real phone). "" when none. A recorder that implements it lets a sender known only by
// an opaque id (WhatsApp "@lid" without SenderAlt) be ingested as that contact.
type ParticipantContactLookup interface {
	ContactPhoneForParticipant(ctx context.Context, connectionID uuid.UUID, provider, externalID string) (string, error)
}

// WithParticipants enables participant and reply tracking (ADR-0017). Without it ingestion is exactly as before.
func (s *InboundService) WithParticipants(r ParticipantRecorder) *InboundService {
	s.participants = r
	return s
}

// SenderResolvable reports whether Ingest can identify the sender of a message that came without a phone: a verified
// internal identity for the participant, or a participant of this connection already bound to a contact. A message with
// a phone is always resolvable. It only reads.
func (s *InboundService) SenderResolvable(ctx context.Context, connection channeldomain.ChannelConnection, inbound channeldomain.InboundMessage) (bool, error) {
	if inbound.FromE164 != "" {
		return true, nil
	}
	if s.identity != nil && s.internal != nil && inbound.ParticipantID != "" {
		sender, err := s.identity.ResolveSender(ctx, connection, "", inbound.ParticipantID)
		if err != nil {
			return false, err
		}
		if sender.Internal && sender.UserID != uuid.Nil {
			return true, nil
		}
	}
	phone, err := s.participantPhone(ctx, connection, inbound.ParticipantID)
	return phone != "", err
}

func (s *InboundService) participantPhone(ctx context.Context, connection channeldomain.ChannelConnection, participantID string) (string, error) {
	lookup, ok := s.participants.(ParticipantContactLookup)
	if !ok || participantID == "" {
		return "", nil
	}
	return lookup.ContactPhoneForParticipant(ctx, connection.ID, string(connection.Provider), participantID)
}

// storedType maps the canonical content to the message row's type, media reference and size.
func storedType(inbound channeldomain.InboundMessage) (messageType, mediaRef, mimeType string, sizeBytes int64) {
	switch {
	case inbound.Media != nil:
		return string(inbound.Media.Kind), inbound.Media.MediaRef, inbound.Media.MimeType, inbound.Media.SizeBytes
	case inbound.ContentKind != "":
		return string(inbound.ContentKind), "", "", 0
	}
	return "text", "", "", 0
}

// WithFlows enables the Flow Builder hook (OMNIRA_FLOWS_ENABLED). Without it ingestion is exactly as before.
func (s *InboundService) WithFlows(g FlowGate) *InboundService {
	s.flows = g
	return s
}

// WithIdentity enables the verified-internal-identity resolver (ADR-0018). A staff sender never becomes a Contact.
func (s *InboundService) WithIdentity(r IdentityResolver, f InternalConversationFinder) *InboundService {
	s.identity, s.internal = r, f
	return s
}

func (s *InboundService) WithCRM(crm CRMConnector, companyID string) *InboundService {
	s.crm = crm
	s.crmCompanyID = companyID
	return s
}

// WithCRMAutoCreate opts in to creating a CRM contact when the lookup finds none (OMNIRA_CRM_AUTO_CONTACT_CREATION_ENABLED).
func (s *InboundService) WithCRMAutoCreate(enabled bool) *InboundService {
	s.crmAutoCreate = enabled
	return s
}

// isAmbiguous recognises "more than one match" from any connector without importing it.
func isAmbiguous(err error) bool {
	var a interface{ Ambiguous() bool }
	return errors.As(err, &a) && a.Ambiguous()
}

// crmCreateOutcome counts what happened to an automatic CRM contact creation (closed set, no ids).
var crmCreateOutcome = opsmetrics.NewCounter("omnira_crm_contact_create_total", "Automatic CRM contact creations on a first message", "outcome",
	"created", "found_after_error", "unbound_after_error")

// createCRMContact creates the CRM contact once and never retries the creation blindly. A failed call may still have
// created it (a timeout after the CRM wrote it), so the only follow-up is one lookup by phone; if that finds nothing the
// conversation goes on without a CRM link (the next conversation looks it up again) and the message is never failed —
// failing it would make the provider redeliver and the creation run again.
func (s *InboundService) createCRMContact(ctx context.Context, name, phone string) string {
	id, err := s.crm.CreateContact(ctx, name, phone, s.crmCompanyID)
	if err == nil && id != "" {
		crmCreateOutcome.Inc("created")
		return id
	}
	if found, ferr := s.crm.FindCustomerByPhone(ctx, phone, s.crmCompanyID); ferr == nil && found != "" {
		crmCreateOutcome.Inc("found_after_error")
		return found
	}
	crmCreateOutcome.Inc("unbound_after_error")
	slog.Warn("crm contact creation failed; conversation left without a CRM link", "error", err)
	return ""
}

// Ingest persists an inbound canonical message. Callers must execute this in
// one tenant session/transaction. Connection ownership is checked against the
// TenantContext before any write, so a provider payload cannot switch tenant.
func (s *InboundService) Ingest(ctx context.Context, connection channeldomain.ChannelConnection, inbound channeldomain.InboundMessage) (*InboundResult, error) {
	if s == nil || s.contacts == nil || s.conversations == nil || s.messages == nil || s.tickets == nil {
		return nil, errors.New("inbox: inbound service is not configured")
	}
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("inbox: tenant context required: %w", err)
	}
	if connection.ID == uuid.Nil || connection.TenantID != tc.TenantID || inbound.ConnectionID != connection.ID.String() {
		return nil, errors.New("inbox: trusted connection mismatch")
	}
	if inbound.ProviderMessageID == "" || (inbound.FromE164 == "" && inbound.ParticipantID == "") {
		return nil, errors.New("inbox: inbound message identity is required")
	}
	// ADR-0018 resolver order: a VERIFIED internal identity first (never a name, a guessed phone or an AI), then the
	// external contact. An internal sender never reaches the contact upsert below.
	if s.identity != nil && s.internal != nil {
		sender, err := s.identity.ResolveSender(ctx, connection, inbound.FromE164, inbound.ParticipantID)
		if err != nil {
			return nil, fmt.Errorf("inbox: resolve sender identity: %w", err)
		}
		if sender.Internal && sender.UserID != uuid.Nil {
			return s.ingestInternal(ctx, tc.TenantID, connection, inbound, sender.UserID)
		}
	}
	if inbound.FromE164 == "" {
		// Known only by an opaque provider id: the contact is the one this participant is already bound to on THIS
		// connection, never a phone made up from the id. Nothing has been written yet when it is refused.
		phone, err := s.participantPhone(ctx, connection, inbound.ParticipantID)
		if err != nil {
			return nil, fmt.Errorf("inbox: resolve participant: %w", err)
		}
		if phone == "" {
			return nil, channeldomain.ErrUnresolvedSender
		}
		inbound.FromE164 = phone
	}
	contact, err := contactdomain.NewContact(tc.TenantID, inbound.FromE164, inbound.SenderName)
	if err != nil {
		return nil, err
	}
	contact, err = s.contacts.UpsertByPhone(ctx, contact)
	if err != nil || contact == nil {
		return nil, fmt.Errorf("inbox: resolve contact: %w", err)
	}
	conversation, err := s.conversations.FindOpen(ctx, contact.ID, connection.ID)
	if err != nil {
		return nil, fmt.Errorf("inbox: find conversation: %w", err)
	}
	newConversation := false
	heldNew := false // a flow holds this brand-new conversation (default routing was skipped)
	if conversation == nil {
		newConversation = true
		conversation, err = conversationdomain.NewConversation(tc.TenantID, contact.ID, &connection.ID)
		if err != nil {
			return nil, err
		}
		// Guarda o endereço em que a mensagem chegou para responder nele: o
		// provedor pode endereçar o contato por um identificador que não se
		// deriva do telefone (ex.: LID do WhatsApp).
		conversation.ProviderChatID = inbound.ProviderChatID

		// Sincroniza contato com CRM (R5): procura por número e empresa; se não
		// existe, cria automaticamente no primeiro atendimento.
		if s.crm != nil && s.crmCompanyID != "" {
			crmContactID, err := s.crm.FindCustomerByPhone(ctx, inbound.FromE164, s.crmCompanyID)
			if isAmbiguous(err) {
				// Several CRM contacts match: bind none and create none (never the first one).
				crmContactID, err = "", nil
			} else if err != nil {
				return nil, fmt.Errorf("inbox: find customer in crm: %w", err)
			} else if crmContactID == "" && s.crmAutoCreate {
				crmContactID = s.createCRMContact(ctx, contact.DisplayName, inbound.FromE164)
				err = nil
			}
			if crmContactID != "" {
				id, parseErr := uuid.Parse(crmContactID)
				if parseErr == nil {
					conversation.CRMContactID = &id
				}
			}
		}

		if err := s.conversations.Store(ctx, conversation); err != nil {
			return nil, fmt.Errorf("inbox: store conversation: %w", err)
		}
		// A published flow may take the conversation: it then routes it itself (handoff, or at any end).
		heldByFlow := s.flows != nil && s.flows.Engage(ctx, conversation.ID)
		heldNew = heldByFlow
		if s.router != nil && !heldByFlow {
			if err := s.router.RouteNew(ctx, conversation.ID); err != nil {
				return nil, fmt.Errorf("inbox: route conversation: %w", err)
			}
		}
	}
	messageType, mediaRef, mimeType, sizeBytes := storedType(inbound)
	message, err := messagedomain.NewMessage(tc.TenantID, conversation.ID, messagedomain.DirectionInbound, messageType, inbound.Text, mediaRef, mimeType, sizeBytes, inbound.ProviderMessageID)
	if err != nil {
		return nil, err
	}
	message.ChannelConnectionID = &connection.ID
	stored, duplicate, err := s.messages.StoreInbound(ctx, message)
	if err != nil {
		return nil, fmt.Errorf("inbox: store message: %w", err)
	}
	if duplicate {
		return &InboundResult{Contact: contact, Conversation: conversation, Message: stored, Duplicate: true}, nil
	}
	if s.participants != nil && (inbound.ParticipantID != "" || inbound.ReplyToExternalID != "") {
		if err := s.participants.RecordInbound(ctx, ParticipantInput{
			ConnectionID: connection.ID, Provider: string(connection.Provider), ExternalID: inbound.ParticipantID,
			DisplayName: inbound.SenderName, ContactID: contact.ID, ConversationID: conversation.ID, MessageID: stored.ID,
			ReplyToExternalID: inbound.ReplyToExternalID,
		}); err != nil {
			return nil, fmt.Errorf("inbox: record participant: %w", err)
		}
	}
	ticket, err := s.tickets.FindOpenByConversation(ctx, conversation.ID)
	if err != nil {
		return nil, fmt.Errorf("inbox: find ticket: %w", err)
	}
	if ticket == nil {
		ticket, err = ticketdomain.NewTicket(tc.TenantID, conversation.ID, "")
		if err != nil {
			return nil, err
		}
		if err := s.tickets.Store(ctx, ticket); err != nil {
			return nil, fmt.Errorf("inbox: store ticket: %w", err)
		}
	}
	if s.flows != nil && !s.flows.OnInbound(ctx, conversation.ID, stored.ID, newConversation) && heldNew {
		// The bot holds a brand-new conversation but its job could not be enqueued, so no run would ever start: take the
		// hold back and route it the normal way right now instead of leaving it to the sweeper's backstop.
		s.flows.Release(ctx, conversation.ID)
		if s.router != nil {
			if err := s.router.RouteNew(ctx, conversation.ID); err != nil {
				return nil, fmt.Errorf("inbox: route conversation: %w", err)
			}
		}
	}
	return &InboundResult{Contact: contact, Conversation: conversation, Message: stored, Ticket: ticket}, nil
}

// ingestInternal stores a message from a verified staff member: a conversation WITHOUT a Contact (kind internal), no
// queue routing, no CRM sync, no placeholder ticket, none of the customer automation.
func (s *InboundService) ingestInternal(ctx context.Context, tenantID uuid.UUID, connection channeldomain.ChannelConnection, inbound channeldomain.InboundMessage, userID uuid.UUID) (*InboundResult, error) {
	conversation, err := s.internal.FindOpenInternal(ctx, userID, connection.ID)
	if err != nil {
		return nil, fmt.Errorf("inbox: find internal conversation: %w", err)
	}
	if conversation == nil {
		conversation, err = conversationdomain.NewInternalConversation(tenantID, userID, &connection.ID)
		if err != nil {
			return nil, err
		}
		conversation.ProviderChatID = inbound.ProviderChatID
		if err := s.conversations.Store(ctx, conversation); err != nil {
			return nil, fmt.Errorf("inbox: store internal conversation: %w", err)
		}
	}
	messageType, mediaRef, mimeType, sizeBytes := storedType(inbound)
	message, err := messagedomain.NewMessage(tenantID, conversation.ID, messagedomain.DirectionInbound, messageType, inbound.Text, mediaRef, mimeType, sizeBytes, inbound.ProviderMessageID)
	if err != nil {
		return nil, err
	}
	message.ChannelConnectionID = &connection.ID
	stored, duplicate, err := s.messages.StoreInbound(ctx, message)
	if err != nil {
		return nil, fmt.Errorf("inbox: store message: %w", err)
	}
	if !duplicate && s.participants != nil && (inbound.ParticipantID != "" || inbound.ReplyToExternalID != "") {
		if err := s.participants.RecordInbound(ctx, ParticipantInput{
			ConnectionID: connection.ID, Provider: string(connection.Provider), ExternalID: inbound.ParticipantID,
			DisplayName: inbound.SenderName, ConversationID: conversation.ID, MessageID: stored.ID,
			ReplyToExternalID: inbound.ReplyToExternalID, Role: "member",
		}); err != nil {
			return nil, fmt.Errorf("inbox: record participant: %w", err)
		}
	}
	return &InboundResult{Conversation: conversation, Message: stored, Duplicate: duplicate}, nil
}

func (s *InboundService) ApplyDeliveryStatus(ctx context.Context, connection channeldomain.ChannelConnection, update channeldomain.DeliveryStatusUpdate) (bool, error) {
	if s == nil || s.messages == nil {
		return false, errors.New("inbox: inbound service is not configured")
	}
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || connection.TenantID != tc.TenantID || connection.ID == uuid.Nil || update.ProviderMessageID == "" {
		return false, errors.New("inbox: trusted delivery status context required")
	}
	status := messagedomain.Status(update.State)
	switch status {
	case messagedomain.StatusQueued, messagedomain.StatusSent, messagedomain.StatusDelivered, messagedomain.StatusRead, messagedomain.StatusFailed:
	default:
		return false, errors.New("inbox: unsupported delivery status")
	}
	applied, err := s.messages.ApplyDeliveryStatus(ctx, connection.ID, update.ProviderMessageID, status)
	if err == nil && applied && status == messagedomain.StatusFailed && strings.TrimSpace(update.Reason) != "" {
		if rec, ok := s.messages.(failureReasonRecorder); ok {
			reason := "provider:" + strings.TrimSpace(update.Reason)
			if r := []rune(reason); len(r) > 200 {
				reason = string(r[:200])
			}
			// best effort: the status is already applied; losing the explanation must not fail the webhook
			_ = rec.RecordFailureReason(ctx, connection.ID, update.ProviderMessageID, reason)
		}
	}
	return applied, err
}

// failureReasonRecorder is implemented by stores that can keep the provider's explanation of a late failure.
type failureReasonRecorder interface {
	RecordFailureReason(ctx context.Context, connectionID uuid.UUID, providerMessageID, reason string) error
}
