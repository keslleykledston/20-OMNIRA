package adapters_test

// A person mentions ("@") someone in a WhatsApp group's conversation, on a real PostgreSQL under RLS: the picked "@<name>" becomes the
// provider's own form in the stored body, the worker sends it to WAHA with "mentions", and only someone who wrote in THAT group can be
// mentioned (not a participant of the same line who never wrote there, not another company's).

import (
	"context"
	"reflect"
	"testing"

	"github.com/google/uuid"
)

func TestAPersonMentionsSomeoneWhoWroteInTheGroup(t *testing.T) {
	f := newGroupFixture(t)
	ctx := context.Background()
	t.Cleanup(func() {
		_, _ = f.seed.Exec(context.Background(), `DELETE FROM channel_participants WHERE tenant_id IN ($1,$2)`, f.tenantA, f.tenantB)
	})
	participant := func(tenant, conn uuid.UUID, externalID, name, alias string) uuid.UUID {
		id := uuid.New()
		f.exec(`INSERT INTO channel_participants (id, tenant_id, channel_connection_id, provider, external_participant_id, display_name, alias)
			VALUES ($1,$2,$3,'waha',$4,$5,NULLIF($6,''))`, id, tenant, conn, externalID, name, alias)
		return id
	}
	felipe := participant(f.tenantA, f.wahaConn, "205200000000001@lid", "felipe", "Felipe Redes")
	ana := participant(f.tenantA, f.wahaConn, "205200000000002@lid", "Ana", "")
	silent := participant(f.tenantA, f.wahaConn, "205200000000003@lid", "Nunca escreveu", "")
	f.exec(`UPDATE messages SET sender_channel_participant_id=$1 WHERE id=$2`, felipe, f.quoted)
	f.exec(`INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, body, status, sender_channel_participant_id)
		VALUES ($1,$2,$3,'inbound','bom dia','received',$4)`, f.tenantA, f.conv, f.wahaConn, ana)
	// another company's group, with its own participant
	var connB uuid.UUID
	if err := f.seed.QueryRow(ctx, `SELECT channel_connection_id FROM conversations WHERE id=$1`, f.convB).Scan(&connB); err != nil {
		t.Fatal(err)
	}
	other := participant(f.tenantB, connB, "205200000000009@lid", "De outra empresa", "")
	f.exec(`INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, body, status, sender_channel_participant_id)
		VALUES ($1,$2,$3,'inbound','oi','received',$4)`, f.tenantB, f.convB, connB, other)

	mention := func(id uuid.UUID, name string) string {
		return `{"participant_id":"` + id.String() + `","name":"` + name + `"}`
	}
	r := f.sendReq(f.supervisor, f.tenantA, f.conv, "mention-0001",
		`{"text":"@Felipe Redes e @Ana, podem ver? (cc @Ana Paula)","mentions":[`+mention(ana, "Ana")+`,`+mention(felipe, "Felipe Redes")+`]}`)
	code(t, r, 202, "a mention of two people who wrote in the group")
	msgID := r.m["id"].(string)
	const stored = "@205200000000001 e @205200000000002, podem ver? (cc @Ana Paula)"
	var body string
	if err := f.seed.QueryRow(ctx, `SELECT body FROM messages WHERE id=$1`, msgID).Scan(&body); err != nil || body != stored {
		t.Fatalf("stored body = %q (%v), want %q", body, err, stored)
	}
	// the same request again is the same message
	again := f.sendReq(f.supervisor, f.tenantA, f.conv, "mention-0001",
		`{"text":"@Felipe Redes e @Ana, podem ver? (cc @Ana Paula)","mentions":[`+mention(ana, "Ana")+`,`+mention(felipe, "Felipe Redes")+`]}`)
	if again.code != 200 || again.m["id"] != msgID {
		t.Fatalf("replay: %d %s", again.code, again.body)
	}

	fake := &fakeWAHA{}
	f.deliver(t, fake, msgID)
	var send *wahaCall
	for i := range fake.calls {
		if fake.calls[i].path == "/api/sendText" {
			send = &fake.calls[i]
		}
	}
	if send == nil || send.body["text"] != stored ||
		!reflect.DeepEqual(send.body["mentions"], []any{"205200000000001@lid", "205200000000002@lid"}) {
		t.Fatalf("WAHA got %+v", fake.calls)
	}

	// who never wrote in this group, another company's participant, an unknown id: refused, nothing queued
	before := f.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND direction='outbound'`, f.conv)
	code(t, f.sendReq(f.supervisor, f.tenantA, f.conv, "mention-0002", `{"text":"@Nunca escreveu","mentions":[`+mention(silent, "Nunca escreveu")+`]}`), 422, "someone who never wrote in the group")
	code(t, f.sendReq(f.supervisor, f.tenantA, f.conv, "mention-0003", `{"text":"@De outra empresa","mentions":[`+mention(other, "De outra empresa")+`]}`), 422, "another company's participant")
	code(t, f.sendReq(f.supervisor, f.tenantA, f.conv, "mention-0004", `{"text":"@Alguém","mentions":[`+mention(uuid.New(), "Alguém")+`]}`), 422, "an unknown participant")
	if after := f.count(`SELECT count(*) FROM messages WHERE conversation_id=$1 AND direction='outbound'`, f.conv); after != before {
		t.Fatalf("a refused mention left %d message(s)", after-before)
	}
	// and the other way round: the same person, also a supervisor of company B, cannot mention company A's participant in B's group
	f.exec(`INSERT INTO memberships(tenant_id,user_id,role_id,status) SELECT $1,$2,id,'active' FROM roles WHERE key='tenant_supervisor' AND tenant_id IS NULL`, f.tenantB, f.supervisor)
	code(t, f.sendReq(f.supervisor, f.tenantB, f.convB, "mention-0005", `{"text":"@Felipe Redes","mentions":[`+mention(felipe, "Felipe Redes")+`]}`), 422, "company A's participant from company B")

	// a text without a picked mention is stored as written (what the worker makes of an "@" is TestMentionedIDs)
	plain := f.sendReq(f.supervisor, f.tenantA, f.conv, "mention-0006", `{"text":"mande para suporte@exemplo.com"}`)
	code(t, plain, 202, "plain text with an @")
	if err := f.seed.QueryRow(ctx, `SELECT body FROM messages WHERE id=$1`, plain.m["id"]).Scan(&body); err != nil || body != "mande para suporte@exemplo.com" {
		t.Fatalf("plain text stored as %q (%v)", body, err)
	}
}
