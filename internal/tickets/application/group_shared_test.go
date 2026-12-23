package application

import (
	"errors"
	"testing"

	"github.com/google/uuid"
)

// In a group the status of a ticket belongs to who opened it, to the conversation's assignee or to a supervisor; nobody has to hold the conversation.
func TestUpdateExternalTicketStatusInAGroup(t *testing.T) {
	other := uuid.New()
	for name, tc := range map[string]struct {
		group, opener, holder, manage bool
		want                          error
	}{
		"group, the opener":                     {group: true, opener: true},
		"group, a colleague's ticket":           {group: true, want: ErrNotAssignedToYou},
		"group, a colleague's ticket, assignee": {group: true, holder: true},
		"group, a supervisor":                   {group: true, manage: true},
		"private, the opener without holding":   {opener: true, want: ErrNotAssignedToYou},
	} {
		t.Run(name, func(t *testing.T) {
			h := newStatusHarness(true)
			h.conversation.group, h.conversation.assignedTo, h.localTickets.openedBy = tc.group, &other, &other
			if tc.opener {
				h.localTickets.openedBy = &h.actorID
			}
			if tc.holder {
				h.conversation.assignedTo = &h.actorID
			}
			h.perms.granted[PermissionConversationManage] = tc.manage
			_, err := h.svc.UpdateExternalTicketStatus(h.ctx(), h.cmd("5"))
			if tc.want != nil {
				if !errors.Is(err, tc.want) || h.ticketing.updateCalls != 0 {
					t.Fatalf("err = %v, PUTs = %d; want %v and none", err, h.ticketing.updateCalls, tc.want)
				}
			} else if errors.Is(err, ErrNotAssignedToYou) || h.ticketing.updateCalls != 1 {
				t.Fatalf("err = %v, PUTs = %d; want one", err, h.ticketing.updateCalls)
			}
		})
	}
}
