// Package domain is the reply obligation of a WhatsApp group (group-operations F3, ADR-0062, P04).
//
// A reply obligation says "the team still owes an answer on THIS message of THIS group". It is a manual fact: a person marks it, a person resolves, dismisses or reopens it.
// Nothing creates or closes it by itself: not a reply in the group (an answer to topic A does not close the obligation on topic B), not a greeting, not a read, not an AI.
// It is different from a technical action (a service task) and from an open ticket: none of those is an obligation to answer.
package domain

import (
	"errors"
	"time"

	"github.com/google/uuid"
)

// Status is the state of an obligation.
type Status string

const (
	StatusOpen      Status = "open"
	StatusResolved  Status = "resolved"  // the team answered / dealt with it
	StatusDismissed Status = "dismissed" // it needs no answer (marked by mistake, informative)
)

// Obligation is one row of group_reply_obligations. ServiceCaseID and TopicThreadID are optional STABLE references (the occurrence that formalizes the demand, the topic that
// organizes it) so the later phases adopt them without a new migration.
type Obligation struct {
	ID              uuid.UUID  `json:"id"`
	ConversationID  uuid.UUID  `json:"conversation_id"`
	OriginMessageID *uuid.UUID `json:"origin_message_id,omitempty"`
	ServiceCaseID   *uuid.UUID `json:"service_case_id,omitempty"`
	TopicThreadID   *uuid.UUID `json:"topic_thread_id,omitempty"`
	Status          Status     `json:"status"`
	Note            *string    `json:"note,omitempty"`
	AssignedUserID  *uuid.UUID `json:"assigned_user_id,omitempty"`
	CreatedByUserID *uuid.UUID `json:"created_by_user_id,omitempty"`
	ClosedByUserID  *uuid.UUID `json:"closed_by_user_id,omitempty"`
	ClosedAt        *time.Time `json:"closed_at,omitempty"`
	ReopenCount     int        `json:"reopen_count"`
	// Version is the optimistic-concurrency token: every command carries the version it read and is refused (ErrVersionConflict) if the row moved since.
	Version   int       `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Typed refusals (errors.Is).
var (
	ErrDisabled        = errors.New("group reply obligations are not enabled for this company")
	ErrForbidden       = errors.New("the caller may not triage this conversation")
	ErrNotFound        = errors.New("conversation, message or obligation not found")
	ErrNotGroup        = errors.New("a reply obligation belongs to a group conversation")
	ErrVersionConflict = errors.New("the obligation changed since it was read")
	ErrInvalidState    = errors.New("the obligation is not in a state that allows this command")
	ErrInvalid         = errors.New("invalid reply obligation request")
)

// Command names the triage commands (closed set: audit action suffix and metric label).
type Command string

const (
	CmdCreate  Command = "create"
	CmdResolve Command = "resolve"
	CmdDismiss Command = "dismiss"
	CmdReopen  Command = "reopen"
	CmdUpdate  Command = "update" // link to an occurrence / topic, assign, note
)

// Target is the state a status command moves the obligation to, and the states it may start from.
func (c Command) Target() (to Status, from []Status, ok bool) {
	switch c {
	case CmdResolve:
		return StatusResolved, []Status{StatusOpen}, true
	case CmdDismiss:
		return StatusDismissed, []Status{StatusOpen}, true
	case CmdReopen:
		return StatusOpen, []Status{StatusResolved, StatusDismissed}, true
	}
	return "", nil, false
}

// Patch is a partial change of the optional fields; a field is changed only when its Set flag is true (so a value can be CLEARED by setting it to nil).
type Patch struct {
	ServiceCaseSet bool
	ServiceCaseID  *uuid.UUID
	TopicThreadSet bool
	TopicThreadID  *uuid.UUID
	AssigneeSet    bool
	AssignedUserID *uuid.UUID
	NoteSet        bool
	Note           *string
}

// Empty says the patch changes nothing.
func (p Patch) Empty() bool {
	return !p.ServiceCaseSet && !p.TopicThreadSet && !p.AssigneeSet && !p.NoteSet
}
