package realtime

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

// GROUPCONV.2: the bridge marks an event of a group conversation from what the database says about the conversation (never from the payload),
// and remembers it with the pair.
func TestForwardMarksGroupConversationEventsFromTheDatabaseAnswer(t *testing.T) {
	tenant, group, plain := uuid.New(), uuid.New(), uuid.New()
	pub := &capturePublisher{}
	b := NewBridge(nil, pub)
	asked := 0
	b.verifyKind = func(_ context.Context, tn, conv uuid.UUID) (bool, bool, error) {
		asked++
		return tn == tenant, conv == group, nil
	}
	send := func(conv uuid.UUID, data string) map[string]any {
		t.Helper()
		before := len(pub.bodies)
		b.forward(context.Background(), `{"tenant_id":"`+tenant.String()+`","conversation_id":"`+conv.String()+`","type":"message_received","data":`+data+`}`)
		if len(pub.bodies) != before+1 {
			t.Fatalf("not published")
		}
		var ev map[string]any
		_ = json.Unmarshal(pub.bodies[len(pub.bodies)-1], &ev)
		return ev
	}
	if ev := send(group, `{}`); ev["group"] != true {
		t.Fatalf("group conversation event not marked: %v", ev)
	}
	if ev := send(group, `{}`); ev["group"] != true || asked != 1 {
		t.Fatalf("cached answer lost the mark (asked %d): %v", asked, ev)
	}
	// a producer cannot mark (or unmark) anything: the field lives outside data and only the bridge sets it
	if ev := send(plain, `{"group":true}`); ev["group"] != nil {
		t.Fatalf("ordinary conversation event marked: %v", ev)
	}
}
