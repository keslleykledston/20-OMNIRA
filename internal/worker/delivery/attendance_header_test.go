package delivery_test

// E1.3: the delivery assembles the attendance header from the copy stored on the message, only for a WAHA line, and never for a template,
// a menu or a file without a caption. Text (what the inbox shows) is never changed.

import (
	"context"
	"testing"

	"github.com/omnira/omnira/internal/channels/domain"
	"github.com/omnira/omnira/internal/worker/delivery"
)

func TestTheAttendanceHeaderIsAssembledAtDelivery(t *testing.T) {
	h, store, sender, raw := setup(t)
	store.job.Provider, store.job.AttendanceName, store.job.AttendanceHeader = "waha", "Keslley Santos", "NOC K3G Solutions"
	if err := h.Handle(context.Background(), raw, 1); err != nil {
		t.Fatal(err)
	}
	if sender.got.Text != "NOC K3G Solutions\n_Keslley Santos_\noi" || store.job.Text != "oi" {
		t.Fatalf("provider got %q, job text %q", sender.got.Text, store.job.Text)
	}
}

func TestOnlyAWAHATextOrCaptionTakesTheHeader(t *testing.T) {
	for name, prepare := range map[string]func(*delivery.OutboundJob){
		"another provider": func(j *delivery.OutboundJob) { j.Provider = "meta_cloud" },
		"no name stored":   func(j *delivery.OutboundJob) { j.AttendanceName = "" },
		"a template": func(j *delivery.OutboundJob) {
			j.Template = &delivery.TemplateJob{Name: "boas_vindas", Language: "pt_BR"}
		},
		"a menu": func(j *delivery.OutboundJob) {
			j.Interactive = &delivery.InteractiveJob{Body: "Escolha", Options: []domain.InteractiveOption{{ID: "1", Title: "Suporte"}}}
		},
		"an unknown source": func(j *delivery.OutboundJob) { j.Provider = "" },
	} {
		t.Run(name, func(t *testing.T) {
			h, store, sender, raw := setup(t)
			store.job.Provider, store.job.AttendanceName, store.job.AttendanceHeader = "waha", "Keslley Santos", "NOC K3G Solutions"
			prepare(store.job)
			if err := h.Handle(context.Background(), raw, 1); err != nil {
				t.Fatal(err)
			}
			if sender.got.Text != "" && sender.got.Text != "oi" {
				t.Fatalf("provider got %q", sender.got.Text)
			}
			if sender.interactiveGot != nil && sender.interactiveGot.Body != "Escolha" {
				t.Fatalf("menu body %q", sender.interactiveGot.Body)
			}
		})
	}
}

func TestAFileTakesTheHeaderInItsCaptionOnly(t *testing.T) {
	h, store, sender, _, raw := mediaSetup(t)
	store.job.Provider, store.job.AttendanceName, store.job.AttendanceHeader = "waha", "Keslley Santos", ""
	store.job.Text = "segue o boleto"
	if err := h.Handle(context.Background(), raw, 1); err != nil {
		t.Fatal(err)
	}
	if sender.mediaGot == nil || sender.mediaGot.Caption != "_Keslley Santos_\nsegue o boleto" {
		t.Fatalf("caption: %+v", sender.mediaGot)
	}

	h, store, sender, _, raw = mediaSetup(t)
	store.job.Provider, store.job.AttendanceName = "waha", "Keslley Santos"
	store.job.Text = ""
	if err := h.Handle(context.Background(), raw, 1); err != nil {
		t.Fatal(err)
	}
	if sender.mediaGot == nil || sender.mediaGot.Caption != "" {
		t.Fatalf("a file without a caption left with %+v", sender.mediaGot)
	}
}
