package adapters

import (
	"testing"
	"time"

	channeldomain "github.com/omnira/omnira/internal/channels/domain"
)

// Codex MEDIUM 2 (simp/unsupported-msgs) on real PostgreSQL: a group location / vCard / poll / unknown content, as the WAHA
// parser now hands it over (type "location" or "other", readable body), is stored like any group message — in the
// group's conversation when it is attended (shown as text), in the capture table otherwise — once, never dropped.
func TestGroupSpecialContentIsStoredInConversationAndInCapture(t *testing.T) {
	loc := channeldomain.LocationText(-23.561414, -46.655881, true, "MASP", "")
	for _, flag := range []bool{true, false} {
		g := newG2(t, flag)
		g.group(g.tenant, g.conn, jid1, "Grupo NOC", true)
		now := time.Now().UTC().Add(-time.Minute)
		m1 := groupMsg(g.conn, jid1, "false_"+jid1+"_LOC_111@lid", loc, now)
		m1.Type = "location"
		m2 := groupMsg(g.conn, jid1, "false_"+jid1+"_UNS_111@lid", channeldomain.UnsupportedText, now.Add(time.Second))
		m2.Type = "other"
		for i, m := range []channeldomain.InboundGroupMessage{m1, m2} {
			if ing, dup := g.process("ks"+string(rune('a'+i)), m); !ing || dup {
				t.Fatalf("flag=%v %d: ingested=%v duplicate=%v", flag, i, ing, dup)
			}
			if ing, dup := g.process("ks"+string(rune('a'+i))+"-again", m); ing || !dup {
				t.Fatalf("flag=%v %d redelivery: ingested=%v duplicate=%v", flag, i, ing, dup)
			}
		}
		inConv := g.count(`SELECT count(*) FROM messages WHERE tenant_id=$1 AND in_group_conversation AND message_type='text' AND body IN ($2,$3)`, g.tenant, loc, channeldomain.UnsupportedText)
		captured := g.count(`SELECT count(*) FROM wa_group_messages WHERE tenant_id=$1 AND ((message_type='location' AND body=$2) OR (message_type='other' AND body=$3))`, g.tenant, loc, channeldomain.UnsupportedText)
		if inConv+captured != 2 || (flag && inConv != 2) {
			t.Fatalf("flag=%v: in conversation %d, captured %d, want both stored once (in the conversation when attended)", flag, inConv, captured)
		}
	}
}
