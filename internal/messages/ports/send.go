package ports

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// ErrConversationChanged: the conversation's assignee or channel changed between the checks and the insert.
var ErrConversationChanged = errors.New("messages: conversation changed, retry")

// SendContext is what the send use case needs to know about a conversation,
// read inside the caller's tenant session (RLS + explicit tenant filter).
type SendContext struct {
	ConversationID  uuid.UUID
	AssignedTo      *uuid.UUID
	ConnectionID    *uuid.UUID
	ConnectionReady bool // connection exists, is active and supports text
	ToE164          string
	// Provider is the connection's provider (e.g. meta_cloud); LastInboundAt is when the contact last wrote in this
	// conversation. Together they decide whether the provider's 24 h customer-service window allows free text.
	Provider      string
	LastInboundAt *time.Time
	// Closed: the attendance was finalized (ADR-0020). A reply would be stored in a closed conversation while the contact's next
	// message starts a NEW one, splitting the context, so sending is refused.
	Closed bool
	// HeldExternally: an external application holds the conversation (ADR-0048). assigned_to_user_id is NULL for it, which a person's reply would
	// read as "unassigned"; the reply is refused with its own error instead.
	HeldExternally bool
	// Group: this is a WhatsApp group's conversation (ADR-0062). It has no contact, so ToE164 is empty and every path that needs a phone
	// (bot, notices, external applications, Hub) refuses it as "no channel". GroupChatID is the group's address at the provider
	// (wa_groups.provider_group_id, "...@g.us").
	Group       bool
	GroupChatID string
	// AllowGroup is set ONLY by the person's composer send (Sender.Compose, Sender.SendMedia) after its own checks: the insert accepts a
	// group conversation only with it (G2b). Every other writer leaves it false, so the statement keeps refusing a group conversation.
	AllowGroup bool
	// ReplyToMessageID, set by the composer when the person quotes a message: it must be a message of the same conversation; the insert
	// records it in messages.reply_to_message_id and the delivery worker quotes it at the provider.
	ReplyToMessageID *uuid.UUID
	// AttendanceName and AttendanceHeader (E1.3) are set ONLY by the person's composer, already cleaned: the insert copies them onto the
	// message and the delivery worker assembles the header from that copy. Empty name = the message leaves without a header.
	AttendanceName   string
	AttendanceHeader string
}

// QueuedMessage is the persisted outbound message returned to the caller.
type QueuedMessage struct {
	ID             uuid.UUID
	ConversationID uuid.UUID
	Body           string
	Status         string
	CreatedAt      time.Time
	RequestHash    string
}

// OutboundStore persists a queued outbound message and its delivery job
// atomically (one statement, one transaction).
type OutboundStore interface {
	LoadSendContext(ctx context.Context, conversationID uuid.UUID) (*SendContext, error)
	// InsertQueued inserts the message (status queued) and enqueues the delivery
	// job in the Outbox. When (tenant, sender, key) already exists it returns the
	// existing message with replayed=true and inserts nothing.
	//
	// The insertion re-checks, in the SAME statement and under a row lock on the conversation, that the
	// conversation still uses the same active text channel and (when requireAssignee) is still assigned to
	// the sender — closing the window between LoadSendContext and the insert (reassign/unassign/channel
	// change). When the state changed it returns ErrConversationChanged and inserts nothing.
	InsertQueued(ctx context.Context, sender uuid.UUID, in SendContext, body, idempotencyKey, requestHash string, requireAssignee bool) (msg *QueuedMessage, replayed bool, err error)
	// LoadTemplate reads a template that belongs to the given connection (nil when it is not that connection's).
	LoadTemplate(ctx context.Context, connectionID, templateID uuid.UUID) (*Template, error)
	// InsertQueuedTemplate is InsertQueued plus the template record, in the same transaction. body is the rendered text
	// shown in the inbox; tpl is what the provider receives.
	InsertQueuedTemplate(ctx context.Context, sender uuid.UUID, in SendContext, body, idempotencyKey, requestHash string, requireAssignee bool, tpl TemplateSend) (msg *QueuedMessage, replayed bool, err error)
}

// ReplyTargets is implemented by a store that can tell whether a message belongs to a conversation (under the caller's RLS). A store without it
// cannot record a quote, and a send that quotes is refused (ErrInvalidReply).
type ReplyTargets interface {
	MessageInConversation(ctx context.Context, conversationID, messageID uuid.UUID) (bool, error)
}

// MentionTargets is implemented by a store that knows who can be mentioned in a group's conversation (under the caller's RLS): for each of
// the given participants that wrote in that group, the digits a mention of them is written with ("@<digits>"). A participant that is not
// one of the group's is simply absent from the answer.
type MentionTargets interface {
	GroupMentionDigits(ctx context.Context, conversationID uuid.UUID, participantIDs []uuid.UUID) (map[uuid.UUID]string, error)
}

// AttendanceIdentity is what the attendance header (E1.3) of a person's message is made of, read under the caller's RLS: the company's
// switch and line, the name the person attends under in this company and the full name of their registration.
type AttendanceIdentity struct {
	Enabled  bool
	Header   string
	Name     string
	FullName string
}

// AttendanceIdentities is implemented by a store that knows the company's attendance header. A store without it sends without a header.
type AttendanceIdentities interface {
	LoadAttendanceIdentity(ctx context.Context, userID uuid.UUID) (AttendanceIdentity, error)
}

// Template is an approved WhatsApp Cloud API template of a connection, as the send use case needs it.
type Template struct {
	ID            uuid.UUID
	Name          string
	Language      string
	Body          string
	Status        string
	VariableCount int
	Sendable      bool
}

// TemplateSend is what a queued template message carries for the provider: the body variables in order.
type TemplateSend struct {
	Name     string
	Language string
	Params   []string
	// ID and ConnectionID identify the approved template that was loaded; the external write path re-proves, in the statement that queues the message, that it is
	// still approved and sendable for that line (it may have changed since it was read).
	ID           uuid.UUID
	ConnectionID uuid.UUID
}

// PermissionChecker resolves role permissions of a user in the TenantContext tenant.
type PermissionChecker interface {
	HasPermission(ctx context.Context, userID uuid.UUID, permission string) (bool, error)
}
