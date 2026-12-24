package conversationcontrol_test

import (
	"errors"
	"testing"

	cc "github.com/omnira/omnira/internal/conversationcontrol"
)

func TestGroupAllowsOnlyRemovesSessionOperations(t *testing.T) {
	session := []cc.Operation{cc.OpClaim, cc.OpRelease, cc.OpTransfer, cc.OpTakeover, cc.OpFinalize, cc.OpOpenSession, cc.OpSLA}
	for _, op := range session {
		if cc.GroupAllows(op) || !op.IsSession() {
			t.Errorf("%s must be refused for a group", op)
		}
	}
	for _, op := range []cc.Operation{cc.OpSendMessage, cc.OpReceiveMessage, cc.OpOpenOccurrence, cc.Operation("something_new"), cc.Operation("")} {
		if !cc.GroupAllows(op) || op.IsSession() {
			t.Errorf("%q must stay allowed for a group", op)
		}
	}
}

func TestAppliesOnlyToTheExactGroupKind(t *testing.T) {
	for kind, want := range map[string]bool{"group": true, "": false, "Group": false, "groups": false, "customer_service": false, "unclassified": false, "internal": false, "external_other": false} {
		if got := cc.Applies(kind, cc.OpClaim); got != want {
			t.Errorf("Applies(%q, claim) = %v, want %v", kind, got, want)
		}
		if cc.Applies(kind, cc.OpSendMessage) {
			t.Errorf("Applies(%q, send_message) must be false", kind)
		}
	}
}

func TestRefusalIsTypedAndNamesTheOperation(t *testing.T) {
	var err error = &cc.GroupSessionOperationError{Op: cc.OpFinalize}
	if !errors.Is(err, cc.ErrGroupSessionOperation) {
		t.Fatal("not errors.Is the sentinel")
	}
	if errors.Is(err, cc.ErrNotAllowed) {
		t.Fatal("must not look like another refusal")
	}
	if got := err.Error(); got != "group_session_operation_not_allowed: finalize is not allowed on a group conversation" {
		t.Fatalf("message = %q", got)
	}
}
