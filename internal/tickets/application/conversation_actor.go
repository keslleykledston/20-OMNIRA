package application

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/tickets/ports"
)

// authorizeConversationActor is the conversation's part of every ticket operation, after its ticket.* key. A private conversation answers to its
// assignee or to conversation.manage. In a WhatsApp group's (ADR-0062) nobody has to hold it: whoever reaches it (group.read, by RLS) opens the
// ticket of a demand and adds to the ticket a colleague opened.
func authorizeConversationActor(ctx context.Context, perms ports.PermissionChecker, conversation ports.ConversationAuthorizer, conversationID, actor uuid.UUID) error {
	group, err := holdsConversation(ctx, perms, conversation, conversationID, actor)
	if group && notHeld(err) {
		return nil
	}
	return err
}

// holdsConversation: the actor is the assignee or manages the conversations of the company. group is known whenever the conversation was found.
func holdsConversation(ctx context.Context, perms ports.PermissionChecker, conversation ports.ConversationAuthorizer, conversationID, actor uuid.UUID) (group bool, err error) {
	assignedTo, group, found, err := conversation.LoadAssignment(ctx, conversationID)
	if err != nil {
		return false, err
	}
	if !found {
		return false, ErrConversationNotFound
	}
	if assignedTo != nil && *assignedTo == actor {
		return group, nil
	}
	if assignedTo == nil && !group {
		return false, ErrUnassigned
	}
	manage, err := perms.HasPermission(ctx, actor, PermissionConversationManage)
	if err != nil {
		return group, err
	}
	if !manage {
		return group, ErrNotAssignedToYou
	}
	return group, nil
}

func notHeld(err error) bool {
	return errors.Is(err, ErrUnassigned) || errors.Is(err, ErrNotAssignedToYou)
}
