package adapters_test

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
)

// ADR-0061 G3b: a group message keeps the id the external API first gave it. A capture row that the attendance promoted is still listed under
// the capture's id (its copy in `messages` is an internal detail); a message that only ever lived in the conversation is listed under its own id.
// The cursor pages over the same ids, so a client paging before and after a promotion sees each message once.
func TestReadAPIGroupMessageIdsSurviveThePromotion(t *testing.T) {
	e := newEnv(t)
	e.groupsAPI()
	a := e.tenant()
	adminA := e.member(a, "tenant_admin")
	connA := e.connection(a)
	g := e.group(a, connA, "Equipe A", true)
	captured := e.groupMessage(a, g, "Bob", "antes do atendimento", 3*time.Minute)
	later := e.groupMessage(a, g, "Ana", "ainda sem atendimento", 2*time.Minute) // never copied: stays a capture row

	app := e.install(adminA, a, "CRM", append(append([]string{}, readScopes...), "group.read.external")...)
	page := func(query string) ([]uuid.UUID, string) {
		code, raw, _ := e.callExt(http.MethodGet, "/api/v1/external/groups/"+g.String()+"/messages"+query, app.Credential.Token, nil)
		if code != http.StatusOK {
			t.Fatalf("messages%s = %d %s", query, code, raw)
		}
		var doc struct {
			Items []struct {
				ID uuid.UUID `json:"id"`
			} `json:"items"`
			NextCursor string `json:"next_cursor"`
		}
		_ = json.Unmarshal(raw, &doc)
		var ids []uuid.UUID
		for _, it := range doc.Items {
			ids = append(ids, it.ID)
		}
		return ids, doc.NextCursor
	}
	first, cursor := page("?limit=1")
	if len(first) != 1 || first[0] != captured || cursor == "" {
		t.Fatalf("before the attendance: %v %q", first, cursor)
	}

	// the attendance opens: the capture is copied into the conversation (same provider id, its sent_at) and promoted; then a live message
	conv := uuid.New()
	e.exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, status, automation_mode)
	        VALUES ($1,$2,$3,$4,'group','Equipe A','open','none')`, conv, a, g, connA)
	var copyID uuid.UUID
	if err := e.seed.QueryRow(e.ctx, `INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, body, provider_message_id, status, created_at)
	        SELECT $1,$2,$3,'inbound',body,provider_message_id,'received',sent_at FROM wa_group_messages WHERE id=$4 RETURNING id`, a, conv, connA, captured).Scan(&copyID); err != nil {
		t.Fatal(err)
	}
	var promoted int
	if err := e.seed.QueryRow(e.ctx, `SELECT promote_group_capture($1,$2)`, a, g).Scan(&promoted); err != nil || promoted != 1 {
		t.Fatalf("promotion: %d %v", promoted, err)
	}
	var live uuid.UUID
	if err := e.seed.QueryRow(e.ctx, `INSERT INTO messages (tenant_id, conversation_id, channel_connection_id, direction, body, provider_message_id, status)
	        VALUES ($1,$2,$3,'inbound','durante o atendimento','g3b-live','received') RETURNING id`, a, conv, connA).Scan(&live); err != nil {
		t.Fatal(err)
	}

	all, _ := page("?limit=50")
	if len(all) != 3 || all[0] != captured || all[1] != later || all[2] != live {
		t.Fatalf("after the promotion: %v, want [%s %s %s] (never the copy %s)", all, captured, later, live, copyID)
	}
	// the cursor taken before the promotion continues after it, without repeating the promoted message
	rest, _ := page("?limit=50&cursor=" + url.QueryEscape(cursor))
	if len(rest) != 2 || rest[0] != later || rest[1] != live {
		t.Fatalf("next page with the old cursor: %v, want [%s %s]", rest, later, live)
	}
}
