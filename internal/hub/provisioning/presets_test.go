package provisioning

import "testing"

// The "copiloto" preset (CP.03) carries what the Copilot panel needs in the Hub inbox: copilot.use, the CRM ticket keys and service.read (the attendance's company binding),
// and nothing that opens more than that: no group.read (ADR-0062 G4) and no key of the broader presets.
func TestCopilotoPresetHasWhatThePanelNeedsAndNoGroupAccess(t *testing.T) {
	have := map[string]bool{}
	for _, k := range ServingPresets["copiloto"] {
		have[k] = true
	}
	for _, k := range []string{"copilot.use", "service.read", "ticket.read", "ticket.create", "ticket.update", "conversation.read"} {
		if !have[k] {
			t.Errorf("preset copiloto lacks %s", k)
		}
	}
	for _, k := range []string{"group.read", "conversation.finalize", "conversation.transfer", "contact.classify", "account.read"} {
		if have[k] {
			t.Errorf("preset copiloto must not carry %s", k)
		}
	}
	if !readOnlyKeys["service.read"] {
		t.Error("service.read must stay a read-only key")
	}
}
