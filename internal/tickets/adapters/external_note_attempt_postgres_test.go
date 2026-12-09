package adapters

import (
	"context"
	"testing"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/tickets/domain"
	"github.com/omnira/omnira/internal/tickets/ports"
)

// Real PostgreSQL: the note attempt store (the text is never a column; the follow-up id survives for the attachments slice; a dead in_flight does not hold the text).
func noteCmd(f *attemptFixture, key, hash string) ports.AcquireNoteAttemptCommand {
	return ports.AcquireNoteAttemptCommand{LocalTicketID: f.localTicketID, ConversationID: f.conversationID, ActorUserID: f.actorUserID, IdempotencyKey: key,
		RequestHash: hash, ContentChars: 12, Private: true, Provider: "k3g", ExternalTicketID: "28182"}
}

func TestNoteAttemptStoreLifecycleKeepsFollowupAndExpiresDeadInFlight(t *testing.T) {
	f := requireStatusAttemptStack(t)
	store := NewNoteAttemptStore(f.app)
	hash := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	k1, k2, k3 := "note-s-1-"+uuid.NewString(), "note-s-2-"+uuid.NewString(), "note-s-3-"+uuid.NewString()
	err := f.withSystemSession(t, func(ctx context.Context) error {
		a, out, err := store.Acquire(ctx, noteCmd(f, k1, hash))
		if err != nil || out != ports.AcquireAcquired || a.State != domain.AttemptInFlight || a.FollowupID != nil {
			t.Fatalf("first: %+v %q %v", a, out, err)
		}
		// same key, same hash: the row as it is; another hash: mismatch
		if again, out, err := store.Acquire(ctx, noteCmd(f, k1, hash)); err != nil || out != ports.AcquireExistingSameIntent || again.ID != a.ID {
			t.Fatalf("same key: %q %v", out, err)
		}
		if _, out, _ := store.Acquire(ctx, noteCmd(f, k1, "ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff")); out != ports.AcquireIdempotencyMismatch {
			t.Fatalf("other hash under the same key: %q", out)
		}
		// the same text under another key while it is in flight is not sent twice
		if _, out, _ := store.Acquire(ctx, noteCmd(f, k2, hash)); out != ports.AcquireBlockedByUnresolvedOperation {
			t.Fatalf("in flight, other key: %q", out)
		}
		done, err := store.MarkConfirmedSuccess(ctx, a.ID, "followup-uuid-1")
		if err != nil || done.State != domain.AttemptConfirmedSuccess {
			t.Fatalf("confirm: %+v %v", done, err)
		}
		// a terminal attempt does not move again
		if _, err := store.MarkOutcomeUnknown(ctx, a.ID, "X"); err != ErrNoteAttemptInvalidTransition {
			t.Fatalf("transition out of a terminal state: %v", err)
		}
		found, err := store.Find(ctx, a.ID)
		if err != nil || found == nil || found.FollowupID == nil || *found.FollowupID != "followup-uuid-1" {
			t.Fatalf("find: %+v %v", found, err)
		}
		// just confirmed under k1: the same text under k2 is a duplicate, not a new note
		if _, out, _ := store.Acquire(ctx, noteCmd(f, k2, hash)); out != ports.AcquireBlockedByUnresolvedOperation {
			t.Fatalf("recent duplicate: %q", out)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// age the confirmed one beyond the duplicate window and leave a dead in_flight for another text: it must not hold its text for ever
	hash2 := "abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789"
	if _, err := f.seed.Exec(context.Background(), `UPDATE ticket_external_note_attempts SET updated_at = now() - interval '5 minutes' WHERE tenant_id = $1`, f.tenantID); err != nil {
		t.Fatal(err)
	}
	err = f.withSystemSession(t, func(ctx context.Context) error {
		if _, out, err := store.Acquire(ctx, noteCmd(f, k2, hash)); err != nil || out != ports.AcquireAcquired {
			t.Fatalf("after the window the same text is a new note: %q %v", out, err)
		}
		dead, out, err := store.Acquire(ctx, noteCmd(f, k3, hash2))
		if err != nil || out != ports.AcquireAcquired {
			t.Fatal(out, err)
		}
		if _, err := platformdb.QuerierFromContext(ctx, f.app).Exec(ctx, `UPDATE ticket_external_note_attempts SET updated_at = now() - interval '10 minutes' WHERE id = $1`, dead.ID); err != nil {
			t.Fatal(err)
		}
		again, out, err := store.Acquire(ctx, noteCmd(f, "note-s-4-"+uuid.NewString(), hash2))
		if err != nil || out != ports.AcquireAcquired || again.ID == dead.ID {
			t.Fatalf("dead in_flight held the text: %q %v", out, err)
		}
		old, _ := store.Find(ctx, dead.ID)
		if old.State != domain.AttemptOutcomeUnknown {
			t.Fatalf("the dead in_flight is %q, want outcome_unknown (never failed, never resent)", old.State)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
