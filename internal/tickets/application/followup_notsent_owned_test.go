package application

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	ticketsdomain "github.com/omnira/omnira/internal/tickets/domain"
)

// A first send whose own session fails (the agent lost access) settles its files as "not sent" ONLY if nobody has begun sending them: a file a retry already
// marked (send_count > 0, pending) belongs to that retry's upload and must stay pending (Codex round 4, H-1).
func TestFirstSendFailureNeverTakesAFileAnotherRequestIsSending(t *testing.T) {
	h := newFollowupHarness()
	attID := uuid.New()
	fid := "fu-1"
	owned, fresh := uuid.New(), uuid.New()
	h.files.files = map[uuid.UUID]*ticketsdomain.FollowupFile{
		owned: {ID: owned, AttemptID: attID, State: ticketsdomain.FilePending, SendCount: 1}, // a retry marked it and is uploading
		fresh: {ID: fresh, AttemptID: attID, State: ticketsdomain.FilePending, SendCount: 0}, // never begun
	}
	h.files.order = []uuid.UUID{owned, fresh}
	att := &ticketsdomain.ExternalNoteAttempt{ID: attID, TenantID: h.tenant, ExternalTicketID: "ext-1", FollowupID: &fid}

	denied := errors.New("access lost")
	act := SessionRunner(func(ctx context.Context, fn func(context.Context) error) error { return denied })
	settle := SettleRunner(func(ctx context.Context, _ uuid.UUID, fn func(context.Context) error) error { return fn(ctx) })

	err := h.svc.sendFilesShort(context.Background(), act, settle, h.tenant, h.convID, h.actor, nil, att,
		[]ticketsdomain.FollowupFile{*h.files.files[owned], *h.files.files[fresh]}, []ticketsdomain.FileState{ticketsdomain.FilePending}, false)
	if !errors.Is(err, denied) {
		t.Fatalf("err = %v, want the session error", err)
	}
	if got := h.files.files[owned]; got.State != ticketsdomain.FilePending {
		t.Errorf("the file another request is sending became %s, want pending", got.State)
	}
	if got := h.files.files[fresh]; got.State != ticketsdomain.FileRejected {
		t.Errorf("the never-begun file is %s, want rejected NOT_SENT", got.State)
	}
}
