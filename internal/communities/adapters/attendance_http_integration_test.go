package adapters

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

var attendanceTestSeq int64

func nextAttendancePhone() string {
	attendanceTestSeq++
	return fmt.Sprintf("+5511%09d", attendanceTestSeq+time.Now().Unix()%100000)
}

// ADR-0061 Decision 2: opening an attendance is the ONLY way a group's conversation gets a real ticket and
// a routed/SLA'd queue — and it must be idempotent (a double click must never duplicate the ticket or the
// community link).
func TestOpenAttendanceFromGroup_CreatesAndIsIdempotent(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	admin := e.member(tenant, "tenant_admin", "active")
	agent := e.member(tenant, "tenant_agent", "active")
	conn := e.connection(tenant)
	group := e.group(tenant, conn)
	community := e.community(tenant, admin, "Fixture")
	// community.manage (LinkItem) is admin/supervisor-only; the agent (community.read + conversation.claim)
	// only ever triggers OpenAttendanceFromGroup below — this mirrors the real permission split.
	linkRec := call(t, e.app, tenant, admin, "POST", "/x", linkItemRequest{GroupID: strPtr(group.String()), Classification: "primary"},
		map[string]string{"community_id": community.String()}, e.h.LinkItem)
	if linkRec.Code != http.StatusCreated {
		t.Fatalf("fixture: link group to community: status=%d body=%s", linkRec.Code, linkRec.Body)
	}

	phone := nextAttendancePhone()
	req := openAttendanceRequest{PhoneE164: strPtr(phone), DisplayName: "Cliente do grupo", Subject: "Pedido de anúncio BGP visto no grupo"}
	rec := call(t, e.app, tenant, agent, "POST", "/x", req, map[string]string{"group_id": group.String()}, e.h.OpenAttendanceFromGroup)
	if rec.Code != http.StatusOK {
		t.Fatalf("open attendance: status=%d body=%s", rec.Code, rec.Body)
	}
	first := decodeBody[openAttendanceResponse](t, rec)
	if !first.ConversationCreated || !first.TicketCreated {
		t.Fatalf("first click should create both: %+v", first)
	}

	var subject, status string
	if err := e.seed.QueryRow(e.ctx, `SELECT subject, status FROM tickets WHERE id=$1`, first.TicketID).Scan(&subject, &status); err != nil {
		t.Fatal(err)
	}
	if subject != req.Subject || status != "open" {
		t.Fatalf("unexpected ticket row: subject=%q status=%q", subject, status)
	}
	var linkedCommunity int
	if err := e.seed.QueryRow(e.ctx, `SELECT count(*) FROM community_item_links WHERE community_id=$1 AND conversation_id=$2`,
		community, first.ConversationID).Scan(&linkedCommunity); err != nil {
		t.Fatal(err)
	}
	if linkedCommunity != 1 {
		t.Fatalf("expected the new conversation linked once to the group's community, got %d", linkedCommunity)
	}

	// Second click, same phone: must reuse the SAME conversation and ticket, and must not duplicate the link.
	rec = call(t, e.app, tenant, agent, "POST", "/x", req, map[string]string{"group_id": group.String()}, e.h.OpenAttendanceFromGroup)
	if rec.Code != http.StatusOK {
		t.Fatalf("second open attendance: status=%d body=%s", rec.Code, rec.Body)
	}
	second := decodeBody[openAttendanceResponse](t, rec)
	if second.ConversationCreated || second.TicketCreated {
		t.Fatalf("second click should reuse, not create: %+v", second)
	}
	if second.ConversationID != first.ConversationID || second.TicketID != first.TicketID {
		t.Fatalf("second click opened a different conversation/ticket: first=%+v second=%+v", first, second)
	}
	if err := e.seed.QueryRow(e.ctx, `SELECT count(*) FROM community_item_links WHERE community_id=$1 AND conversation_id=$2`,
		community, first.ConversationID).Scan(&linkedCommunity); err != nil {
		t.Fatal(err)
	}
	if linkedCommunity != 1 {
		t.Fatalf("second click duplicated the community link, got %d rows", linkedCommunity)
	}
}

func TestOpenAttendanceFromGroup_RequiresSubjectAndOneIdentity(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	agent := e.member(tenant, "tenant_agent", "active")
	conn := e.connection(tenant)
	group := e.group(tenant, conn)

	rec := call(t, e.app, tenant, agent, "POST", "/x", openAttendanceRequest{PhoneE164: strPtr(nextAttendancePhone())},
		map[string]string{"group_id": group.String()}, e.h.OpenAttendanceFromGroup)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("missing subject should 400, got status=%d body=%s", rec.Code, rec.Body)
	}

	phone := nextAttendancePhone()
	contactID := uuid.New()
	rec = call(t, e.app, tenant, agent, "POST", "/x",
		openAttendanceRequest{PhoneE164: strPtr(phone), ContactID: strPtr(contactID.String()), Subject: "x"},
		map[string]string{"group_id": group.String()}, e.h.OpenAttendanceFromGroup)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("both contact_id and phone_e164 should 400, got status=%d body=%s", rec.Code, rec.Body)
	}
}

func TestOpenAttendanceFromGroup_UnknownGroupIs404(t *testing.T) {
	e := newEnv(t)
	tenant := e.tenant()
	agent := e.member(tenant, "tenant_agent", "active")

	rec := call(t, e.app, tenant, agent, "POST", "/x", openAttendanceRequest{PhoneE164: strPtr(nextAttendancePhone()), Subject: "x"},
		map[string]string{"group_id": uuid.New().String()}, e.h.OpenAttendanceFromGroup)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown group should 404, got status=%d body=%s", rec.Code, rec.Body)
	}
}
