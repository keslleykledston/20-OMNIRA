package delivery_test

// ADR-0061 G2b: a group message is delivered to the group's chat id with the quote, and a line whose provider cannot send to a group fails
// the message ("group_send_unsupported") without calling the provider.

import (
	"context"
	"testing"

	"github.com/omnira/omnira/internal/channels/ports"
)

func TestAGroupMessageGoesToTheGroupWithItsQuote(t *testing.T) {
	h, store, sender, raw := setup(t)
	store.job.Group, store.job.Provider = true, "waha"
	store.job.ToE164, store.job.ProviderChatID = "", "120363000000000077@g.us"
	store.job.ReplyToProviderMessageID = "false_120363000000000077@g.us_AAA_111@lid"
	if err := h.Handle(context.Background(), raw, 1); err != nil {
		t.Fatal(err)
	}
	if sender.calls != 1 || sender.got.ProviderChatID != "120363000000000077@g.us" || sender.got.ToE164 != "" ||
		sender.got.ReplyToProviderMessageID != store.job.ReplyToProviderMessageID || store.job.Status != "sent" {
		t.Fatalf("provider got %+v status=%s", sender.got, store.job.Status)
	}
}

func TestAGroupMessageOnALineThatCannotSendToGroupsFails(t *testing.T) {
	h, store, sender, raw := setup(t)
	store.job.Group, store.job.Provider = true, "meta_cloud"
	store.job.ToE164, store.job.ProviderChatID = "", "120363000000000077@g.us"
	if err := h.Handle(context.Background(), raw, 1); err != nil {
		t.Fatal(err)
	}
	if sender.calls != 0 || store.job.Status != "failed" || store.failure != "group_send_unsupported" {
		t.Fatalf("calls=%d status=%s failure=%q", sender.calls, store.job.Status, store.failure)
	}
}

// Homologation recipient guard: a refusal by OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST ends the message as failed with its own readable
// class, never retried (nothing reached the provider).
func TestARecipientOutsideTheAllowlistFailsWithoutRetry(t *testing.T) {
	h, store, sender, raw := setup(t)
	sender.err = ports.ErrRecipientNotAllowed
	if err := h.Handle(context.Background(), raw, 1); err != nil {
		t.Fatal(err)
	}
	if store.job.Status != "failed" || store.failure != "recipient_not_allowlisted" {
		t.Fatalf("status=%s failure=%q", store.job.Status, store.failure)
	}
}
