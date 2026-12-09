package adapters_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

// Workspace "Todas as operações" (docs/product/W5-W6-PARITY.md): the aggregated view reads each operation through this same list, so the
// filters it offers are VIEW filters of the list, never authorization: assigned=none|<uuid> (who holds it), conversation_kind=private (every
// non-group attendance), and each item carries queue_name and assigned_to_name so a row says where it is and with whom without a request
// per row. A uuid of another tenant's queue/user finds nothing; malformed values are 400.
func TestListConversationsAggregateFiltersAndLabels(t *testing.T) {
	e := newKindEnv(t)
	tenantA, tenantB := e.tenant(), e.tenant()
	user := e.member(tenantA, "tenant_admin")
	colleague := e.member(tenantA, "tenant_agent")
	foreign := e.member(tenantB, "tenant_agent")
	e.exec(`UPDATE users SET display_name='Ana Colega' WHERE id=$1`, colleague)
	q := uuid.New()
	e.exec(`INSERT INTO queues(id,tenant_id,name,mode) VALUES($1,$2,'Financeiro','manual')`, q, tenantA)

	mine := e.conversation(tenantA, "Minha", "other", "+5592977770001")
	theirs := e.conversation(tenantA, "Da colega", "other", "+5592977770002")
	free := e.conversation(tenantA, "Livre", "other", "+5592977770003")
	e.exec(`UPDATE conversations SET assigned_to_user_id=$2 WHERE id=$1`, mine, user)
	e.exec(`UPDATE conversations SET assigned_to_user_id=$2, queue_id=$3 WHERE id=$1`, theirs, colleague, q)
	// held by an external application (ADR-0048): no assigned user, yet NOT "without an owner"
	ext := e.conversation(tenantA, "Com a aplicacao", "other", "+5592977770004")
	app := uuid.New()
	e.exec(`INSERT INTO external_app_installations(id,tenant_id,name,scopes) VALUES($1,$2,'CRM agregado',ARRAY['message.send'])`, app, tenantA)
	e.exec(`UPDATE conversations SET control_kind='crm_application', control_holder_id=$2, control_version=control_version+1, control_since=now(), control_origin='crm' WHERE id=$1`, ext, app)

	conn := e.connection(tenantA)
	group, groupConv := uuid.New(), uuid.New()
	e.exec(`INSERT INTO wa_groups(id,tenant_id,channel_connection_id,provider_group_id,name,enabled) VALUES($1,$2,$3,$4,'Grupo Agregado',true)`,
		group, tenantA, conn.ID, fmt.Sprintf("1203639%011d@g.us", uuid.New().ID()))
	e.exec(`INSERT INTO conversations(id,tenant_id,wa_group_id,channel_connection_id,conversation_kind,title,status) VALUES($1,$2,$3,$4,'group','Grupo Agregado','open')`,
		groupConv, tenantA, group, conn.ID)

	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(e.app), tenancyadapters.NewPostgresTenantRepository(e.app))
	h := inboxadapters.NewInboxAPIHandler(e.app).WithGroupConversations(true)
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/tenants/{tenant_id}/inbox/conversations", tenancyadapters.AuthorizationMiddleware(e.app, authz)(http.HandlerFunc(h.ListConversations)))
	type row struct {
		ID             string `json:"id"`
		QueueName      string `json:"queue_name"`
		AssignedToName string `json:"assigned_to_name"`
	}
	list := func(query string) (int, map[string]row) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/tenants/"+tenantA.String()+"/inbox/conversations"+query, nil)
		req = req.WithContext(authn.WithPrincipal(req.Context(), &authn.Principal{UserID: user, Subject: user.String()}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		out := map[string]row{}
		if rec.Code == 200 {
			var page struct {
				Items []row `json:"items"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			for _, it := range page.Items {
				out[it.ID] = it
			}
		}
		return rec.Code, out
	}
	want := func(name, query string, code int, ids ...uuid.UUID) map[string]row {
		t.Helper()
		gotCode, got := list(query)
		if gotCode != code || len(got) != len(ids) {
			t.Fatalf("%s: %d %v, want %d with %d items", name, gotCode, got, code, len(ids))
		}
		for _, id := range ids {
			if _, ok := got[id.String()]; !ok {
				t.Errorf("%s: missing %s", name, id)
			}
		}
		return got
	}

	all := want("no filter", "", 200, mine, theirs, free, ext, groupConv)
	if r := all[theirs.String()]; r.QueueName != "Financeiro" || r.AssignedToName != "Ana Colega" {
		t.Errorf("labels of the colleague's conversation: %+v", r)
	}
	if r := all[free.String()]; r.QueueName != "" || r.AssignedToName != "" {
		t.Errorf("an unqueued, unassigned conversation carries no labels: %+v", r)
	}
	want("assigned=none (not what an external application holds)", "?assigned=none", 200, free, groupConv)
	want("assigned=<colleague>", "?assigned="+colleague.String(), 200, theirs)
	want("assigned=me still works", "?assigned=me", 200, mine)
	want("assigned=<user of another tenant> finds nothing", "?assigned="+foreign.String(), 200)
	want("assigned malformed", "?assigned=zzz", 400)
	want("private = every non-group attendance", "?conversation_kind=private", 200, mine, theirs, free, ext)
	want("group", "?conversation_kind=group", 200, groupConv)
	want("a group by name (q)", "?conversation_kind=group&q=Agregado", 200, groupConv)
}
