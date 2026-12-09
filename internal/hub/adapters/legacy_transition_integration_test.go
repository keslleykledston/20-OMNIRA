package adapters_test

// W5/W6 passo 2 (decisão do dono 2026-12-08): the Access panel's legacy grants (can_reply only, no keys) move to the Workspace with EXACTLY the
// capability the Hub's text inbox gave them (migration 000229), on a real PostgreSQL with the application's role:
//   - the backfill writes conversation.read (ler) / + claim, reply, transfer (responder), inside the contract's ceiling, and marks every grant for review
//     with what it withheld (files, contact card, keys outside the ceiling); revoked/expired grants and keyed grants keep their keys;
//   - through the Workspace's own routes the backfilled person lists, opens, reads, claims, replies and hands over, and does NOT open files, contact
//     cards, finalize, another company, a queue outside the contract, anything after revocation or with a contract of no queue;
//   - a delegate without contact keys never sees the conversations of contacts declared internal (the Hub inbox never projected them).

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	contactsadapters "github.com/omnira/omnira/internal/contacts/adapters"
	adapters "github.com/omnira/omnira/internal/hub/adapters"
	"github.com/omnira/omnira/internal/hub/provisioning"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	mediaadapters "github.com/omnira/omnira/internal/media/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

// workspaceAPI mounts the Workspace routes a legacy grant needs, exactly as server.go marks them (Delegable key, session, Hub write wrappers).
type workspaceAPI struct {
	w        *world
	h        http.Handler
	original int
}

func (w *world) workspaceAPI(t *testing.T) *workspaceAPI {
	t.Helper()
	tenancyadapters.EnableDelegatedServing(true)
	t.Cleanup(func() { tenancyadapters.EnableDelegatedServing(false) })
	store, err := mediaadapters.OpenFileStore(t.TempDir())
	w.must(err)
	a := &workspaceAPI{w: w}
	inbox := inboxadapters.NewInboxAPIHandler(w.app).WithMediaReader(mediaadapters.NewReader(w.app, store))
	contacts := contactsadapters.NewContactsAPIHandler(w.app)
	dw := adapters.NewDelegatedWrites(w.app)
	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
	session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
	who := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
				r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
			}
			next.ServeHTTP(rw, r)
		})
	}
	orig := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) { a.original++; rw.WriteHeader(http.StatusNoContent) })
	const t0 = "/api/v1/tenants/{tenant_id}"
	const c0 = t0 + "/inbox/conversations/{conversation_id}"
	mux := http.NewServeMux()
	mux.Handle("GET "+t0+"/inbox/conversations", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(inbox.ListConversations)))))
	mux.Handle("GET "+c0, tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(inbox.GetConversation)))))
	mux.Handle("GET "+c0+"/messages", tenancyadapters.Delegable("conversation.read", who(session(http.HandlerFunc(inbox.ListMessages)))))
	mux.Handle("GET "+t0+"/messages/{message_id}/media", tenancyadapters.Delegable("media.read", who(session(http.HandlerFunc(inbox.GetMedia)))))
	mux.Handle("GET "+t0+"/contacts/{contact_id}", tenancyadapters.Delegable("contact.read", who(session(http.HandlerFunc(contacts.GetContact)))))
	mux.Handle("POST "+c0+"/assign", tenancyadapters.Delegable("conversation.claim", who(session(dw.Claim(orig)))))
	mux.Handle("POST "+c0+"/messages", tenancyadapters.Delegable("conversation.reply", who(session(dw.Reply(orig)))))
	mux.Handle("POST "+c0+"/transfer", tenancyadapters.Delegable("conversation.transfer", who(session(dw.Transfer(orig)))))
	mux.Handle("GET "+c0+"/transfer-candidates", tenancyadapters.Delegable("conversation.transfer", who(session(dw.TransferCandidates()))))
	mux.Handle("POST "+c0+"/finalize", tenancyadapters.Delegable("conversation.finalize", who(session(dw.Finalize(orig)))))
	a.h = mux
	return a
}

func (a *workspaceAPI) do(method string, user uuid.UUID, path, body string, hdr map[string]string) (int, string) {
	req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	req.Header.Set("X-Test-User", user.String())
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Omnira-Acting-As", "hub:"+a.w.hub.String())
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	a.h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

func (a *workspaceAPI) conv(tenantKey, convKey string) string {
	return "/api/v1/tenants/" + a.w.tenant[tenantKey].String() + "/inbox/conversations/" + a.w.conv[convKey].String()
}

func (a *workspaceAPI) list(user uuid.UUID, tenantKey string) (int, string) {
	return a.do(http.MethodGet, user, "/api/v1/tenants/"+a.w.tenant[tenantKey].String()+"/inbox/conversations?status=all", "", nil)
}

func (w *world) markInternal(convKey string) uuid.UUID {
	var contact uuid.UUID
	w.must(w.owner.QueryRow(w.ctx, `SELECT contact_id FROM conversations WHERE id = $1`, w.conv[convKey]).Scan(&contact))
	w.exec(`UPDATE contacts SET kind = 'internal', internal_role = 'team' WHERE id = $1`, contact)
	return contact
}

// The Hub inbox never projected a contact declared internal; the Workspace hid it by reading contacts.kind under the caller's RLS, which a delegate
// with conversation.read alone (what the backfill writes for "ler") cannot read. The conversation must stay out of the list, the routes and the stream.
func TestADelegateWithoutContactKeysNeverSeesInternalContacts(t *testing.T) {
	w := newWorld(t)
	api := w.workspaceAPI(t)
	w.connect("A") // one contact per conversation
	w.markInternal("A2")
	reader := w.hubAgent("reader")
	g := w.grant(reader, "A")
	w.ceiling("A", "conversation.read")
	w.grantKeys(g, "conversation.read")

	code, body := api.list(reader, "A")
	if code != 200 || !strings.Contains(body, w.conv["A"].String()) {
		t.Fatalf("list: %d %s", code, body)
	}
	if strings.Contains(body, w.conv["A2"].String()) {
		t.Error("the list shows the conversation of a contact declared internal to a delegate without contact keys")
	}
	if code, _ := api.do(http.MethodGet, reader, api.conv("A", "A2"), "", nil); code != 404 {
		t.Errorf("open an internal contact's conversation: %d, want 404", code)
	}
	if code, _ := api.do(http.MethodGet, reader, api.conv("A", "A2")+"/messages", "", nil); code != 404 {
		t.Errorf("messages of an internal contact's conversation: %d, want 404", code)
	}
	visible, err := tenancyadapters.ServingConversationVisible(w.ctx, w.app, reader, w.tenant["A"], w.hub, w.conv["A2"])
	w.must(err)
	if visible {
		t.Error("the conversation stream admits an internal contact's conversation")
	}
	if visible, _ := tenancyadapters.ServingConversationVisible(w.ctx, w.app, reader, w.tenant["A"], w.hub, w.conv["A"]); !visible {
		t.Error("an ordinary conversation must stay visible to the stream")
	}
	// the files and the messages of that conversation stay out too, even for a delegate holding media.read (still no contact key)
	w.ceiling("A", "conversation.read", "media.read")
	viewer := w.hubAgent("viewer")
	w.grantKeys(w.grant(viewer, "A"), "conversation.read", "media.read")
	internalMsg, _ := w.mediaOf("A", "A2")
	if code, _ := api.do(http.MethodGet, viewer, "/api/v1/tenants/"+w.tenant["A"].String()+"/messages/"+internalMsg.String()+"/media", "", nil); code != 404 {
		t.Errorf("a file of an internal contact's conversation (media.read, no contact key): %d, want 404", code)
	}
	if code, _ := api.do(http.MethodGet, viewer, api.conv("A", "A2")+"/messages", "", nil); code != 404 {
		t.Errorf("messages of an internal contact's conversation (media.read, no contact key): %d, want 404", code)
	}
	ordinaryMsg, _ := w.mediaOf("A", "A")
	if code, _ := api.do(http.MethodGet, viewer, "/api/v1/tenants/"+w.tenant["A"].String()+"/messages/"+ordinaryMsg.String()+"/media", "", nil); code == 404 || code == 403 {
		t.Errorf("a file of an ordinary conversation must pass the internal-contact check: %d", code)
	}
	// the helper answers nobody outside the company: a stranger learns no ids
	stranger := w.user("stranger")
	var ids []uuid.UUID
	w.inSession(stranger, func(ctx context.Context, q platformdb.Querier) {
		w.must(q.QueryRow(ctx, `SELECT tenant_internal_contact_ids($1)`, w.tenant["A"]).Scan(&ids))
	})
	if len(ids) != 0 {
		t.Errorf("tenant_internal_contact_ids answered a person with no relationship: %v", ids)
	}
	// and a delegate of the same hub acting for B learns nothing about A
	other := w.hubAgent("other")
	gb := w.grant(other, "B")
	w.ceiling("B", "conversation.read")
	w.grantKeys(gb, "conversation.read")
	w.inSession(other, func(ctx context.Context, q platformdb.Querier) {
		if !w.enter(ctx, q, other, "B") {
			t.Fatal("enter B")
		}
		w.must(q.QueryRow(ctx, `SELECT tenant_internal_contact_ids($1)`, w.tenant["A"]).Scan(&ids))
	})
	if len(ids) != 0 {
		t.Errorf("a delegate acting for B learned A's internal contacts: %v", ids)
	}
}

func (w *world) keysOf(grant uuid.UUID) (keys, withheld, backfilled []string, pending bool) {
	w.must(w.owner.QueryRow(w.ctx, `SELECT permissions, serving_review_withheld, serving_backfilled_keys, serving_review_pending FROM effective_access_grants WHERE id = $1`, grant).
		Scan(&keys, &withheld, &backfilled, &pending))
	return
}

func eq(got []string, want ...string) bool {
	g := append([]string{}, got...)
	sort.Strings(g)
	sort.Strings(want)
	return slices.Equal(g, want)
}

func TestLegacyGrantsMoveToTheWorkspaceWithExactlyTheLegacyCapability(t *testing.T) {
	w := newWorld(t)
	api := w.workspaceAPI(t)
	w.connect("A")
	w.connect("B")
	// a ceiling far wider than the legacy needs: the backfill must still give only the legacy equivalent
	wide := append(append([]string{}, provisioning.ServingPresets["completo_pleno"]...), "group.read")
	w.ceiling("A", wide...)
	w.ceiling("B") // B's contract delegates nothing to the Workspace

	reader := w.hubAgent("reader")
	gRead := w.grant(reader, "A")
	replier := w.hubAgent("replier")
	gReply := w.grantReply(replier, "A")
	colleague := w.hubAgent("colleague")
	gColl := w.grantReply(colleague, "A")
	keyed := w.hubAgent("keyed") // hubctl gave it keys without reading
	gKeyed := w.grant(keyed, "A")
	w.grantKeys(gKeyed, "service.read")
	revoked := w.hubAgent("revoked")
	gRevoked := w.grant(revoked, "A")
	w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, gRevoked)
	expired := w.hubAgent("expired")
	gExpired := w.grant(expired, "A")
	w.exec(`UPDATE effective_access_grants SET valid_until = now() - interval '1 hour' WHERE id = $1`, gExpired)
	replierB := w.hubAgent("replierB")
	gB := w.grantReply(replierB, "B")

	var back, marked int
	w.must(w.owner.QueryRow(w.ctx, `SELECT backfilled, marked FROM hub_backfill_legacy_serving()`).Scan(&back, &marked))
	t.Logf("backfill: %d grants got keys, %d marked only", back, marked)

	t.Run("the keys written are exactly the legacy capability, and every grant is marked with what was withheld", func(t *testing.T) {
		k, wh, bf, p := w.keysOf(gRead)
		if !eq(k, "conversation.read") || !eq(bf, "conversation.read") || !p || !eq(wh, "contact.read", "media.read") {
			t.Errorf("ler: keys=%v backfilled=%v pending=%v withheld=%v", k, bf, p, wh)
		}
		k, wh, _, p = w.keysOf(gReply)
		if !eq(k, "conversation.read", "conversation.claim", "conversation.reply", "conversation.transfer") || !p || !eq(wh, "contact.read", "media.read") {
			t.Errorf("responder: keys=%v pending=%v withheld=%v", k, p, wh)
		}
		for _, key := range []string{"group.read", "conversation.finalize", "media.read", "contact.read", "ticket.create", "ai.assist"} {
			if k, _, _, _ := w.keysOf(gReply); slices.Contains(k, key) {
				t.Errorf("the backfill granted %s, which the legacy inbox never reached", key)
			}
		}
		k, wh, bf, p = w.keysOf(gKeyed)
		if !eq(k, "service.read") || bf != nil || !p || !eq(wh, "conversation.read") {
			t.Errorf("hubctl keys without reading: keys=%v backfilled=%v pending=%v withheld=%v (keys must stay, grant marked)", k, bf, p, wh)
		}
		for name, g := range map[string]uuid.UUID{"revoked": gRevoked, "expired": gExpired} {
			if k, _, bf, p := w.keysOf(g); len(k) != 0 || bf != nil || p {
				t.Errorf("%s grant was touched: keys=%v backfilled=%v pending=%v", name, k, bf, p)
			}
		}
		k, wh, bf, p = w.keysOf(gB)
		if len(k) != 0 || bf == nil || !p || !eq(wh, "contact.read", "conversation.claim", "conversation.read", "conversation.reply", "conversation.transfer", "media.read") {
			t.Errorf("a contract whose ceiling holds nothing: keys=%v backfilled=%v pending=%v withheld=%v (nothing granted, everything marked)", k, bf, p, wh)
		}
		// the package's database holds other tests' grants too: the counts are at least ours (each of ours is checked above)
		if back < 4 || marked < 1 {
			t.Errorf("counts: backfilled %d (want >= 4: reader, replier, colleague, replierB), marked %d (want >= 1: keyed)", back, marked)
		}
		w.must(w.owner.QueryRow(w.ctx, `SELECT backfilled, marked FROM hub_backfill_legacy_serving()`).Scan(&back, &marked))
		if back != 0 || marked != 0 {
			t.Errorf("a second run changed %d/%d grants (must be idempotent)", back, marked)
		}
		_ = gColl
	})

	t.Run("the Workspace opens the instance for them, as an operation", func(t *testing.T) {
		for _, u := range []uuid.UUID{reader, replier} {
			ops := w.operationsOf(u)
			if !slices.Contains(ops, "h:"+w.hub.String()+":"+w.tenant["A"].String()) {
				t.Errorf("operations of %s: %v (the instance must be a full operation now)", u, ops)
			}
		}
		if ops := w.operationsOf(replierB); slices.Contains(ops, "h:"+w.hub.String()+":"+w.tenant["B"].String()) {
			t.Errorf("an instance whose contract delegates nothing must not become a Workspace operation: %v", ops)
		}
	})

	message, _ := w.mediaOf("A", "A")
	var contactA uuid.UUID
	w.must(w.owner.QueryRow(w.ctx, `SELECT contact_id FROM conversations WHERE id = $1`, w.conv["A"]).Scan(&contactA))

	t.Run("ler: list, open and read; nothing else", func(t *testing.T) {
		code, body := api.list(reader, "A")
		if code != 200 || !strings.Contains(body, w.conv["A"].String()) || !strings.Contains(body, w.conv["A2"].String()) || !strings.Contains(body, w.conv["A0"].String()) {
			t.Fatalf("list: %d %s", code, body)
		}
		if strings.Contains(body, w.conv["B"].String()) {
			t.Error("the list leaked another company's conversation")
		}
		if code, _ := api.do(http.MethodGet, reader, api.conv("A", "A"), "", nil); code != 200 {
			t.Errorf("open: %d", code)
		}
		if code, body := api.do(http.MethodGet, reader, api.conv("A", "A")+"/messages", "", nil); code != 200 || !strings.Contains(body, message.String()) {
			t.Errorf("messages: %d %s", code, body)
		}
		for name, c := range map[string]int{
			"claim":   first(api.do(http.MethodPost, reader, api.conv("A", "A")+"/assign", `{}`, nil)),
			"reply":   first(api.do(http.MethodPost, reader, api.conv("A", "A")+"/messages", `{"text":"x"}`, map[string]string{"Idempotency-Key": "k-reader-reply-1"})),
			"media":   first(api.do(http.MethodGet, reader, "/api/v1/tenants/"+w.tenant["A"].String()+"/messages/"+message.String()+"/media", "", nil)),
			"contact": first(api.do(http.MethodGet, reader, "/api/v1/tenants/"+w.tenant["A"].String()+"/contacts/"+contactA.String(), "", nil)),
		} {
			if c != 403 {
				t.Errorf("ler, %s: %d, want 403 (the key is not held)", name, c)
			}
		}
		if w.outbound("A") != 0 || w.assignee("A") != nil {
			t.Error("a refused request wrote")
		}
	})

	t.Run("responder: claim, reply, hand over to a colleague; no files, no contact card, no finalize", func(t *testing.T) {
		if code, body := api.do(http.MethodPost, replier, api.conv("A", "A")+"/assign", `{}`, nil); code != 200 {
			t.Fatalf("claim: %d %s", code, body)
		}
		if code, body := api.do(http.MethodPost, replier, api.conv("A", "A")+"/messages", `{"text":"Olá"}`, map[string]string{"Idempotency-Key": "k-replier-1"}); code != 202 {
			t.Fatalf("reply: %d %s", code, body)
		}
		if w.outbound("A") != 1 {
			t.Errorf("outbound = %d", w.outbound("A"))
		}
		if code, body := api.do(http.MethodGet, replier, api.conv("A", "A")+"/transfer-candidates", "", nil); code != 200 || !strings.Contains(body, colleague.String()) || strings.Contains(body, reader.String()) {
			t.Errorf("candidates (a reply-capable colleague, never a reader): %d %s", code, body)
		}
		for name, c := range map[string]int{
			"media":    first(api.do(http.MethodGet, replier, "/api/v1/tenants/"+w.tenant["A"].String()+"/messages/"+message.String()+"/media", "", nil)),
			"contact":  first(api.do(http.MethodGet, replier, "/api/v1/tenants/"+w.tenant["A"].String()+"/contacts/"+contactA.String(), "", nil)),
			"finalize": first(api.do(http.MethodPost, replier, api.conv("A", "A")+"/finalize", `{}`, nil)),
		} {
			if c != 403 {
				t.Errorf("responder, %s: %d, want 403", name, c)
			}
		}
		if code, body := api.do(http.MethodPost, replier, api.conv("A", "A")+"/transfer", `{"target_user_id":"`+colleague.String()+`"}`, nil); code != 200 {
			t.Fatalf("transfer: %d %s", code, body)
		}
		if a := w.assignee("A"); a == nil || *a != colleague {
			t.Errorf("assignee after transfer = %v", a)
		}
		if api.original != 0 {
			t.Error("an original (member) handler ran for a delegated request")
		}
	})

	t.Run("what it must not see: another company, a queue outside the contract, contract none, a revoked grant", func(t *testing.T) {
		if code, _ := api.list(reader, "B"); code != 404 {
			t.Errorf("company B: %d, want 404", code)
		}
		if code, _ := api.do(http.MethodGet, reader, "/api/v1/tenants/"+w.tenant["A"].String()+"/inbox/conversations/"+w.conv["B"].String(), "", nil); code != 404 {
			t.Errorf("B's conversation through A: %d, want 404", code)
		}
		w.exec(`UPDATE hub_tenant_service_contracts SET service_scope = jsonb_build_object('queues','listed','queue_ids',jsonb_build_array($2::text)) WHERE id = $1`, w.contract["A"], w.queue2["A"].String())
		code, body := api.list(reader, "A")
		if code != 200 || strings.Contains(body, w.conv["A"].String()) || strings.Contains(body, w.conv["A0"].String()) || !strings.Contains(body, w.conv["A2"].String()) {
			t.Errorf("listed queue 2: %d %s (only A2)", code, body)
		}
		if code, _ := api.do(http.MethodGet, reader, api.conv("A", "A"), "", nil); code != 404 {
			t.Errorf("a conversation in a queue outside the contract: %d, want 404", code)
		}
		w.exec(`UPDATE hub_tenant_service_contracts SET service_scope = '{"queues":"none"}' WHERE id = $1`, w.contract["A"])
		if code, body := api.list(reader, "A"); code == 200 && strings.Contains(body, w.conv["A2"].String()) {
			t.Errorf("contract none still lists: %s", body)
		}
		if code, _ := api.do(http.MethodGet, reader, api.conv("A", "A2"), "", nil); code != 404 {
			t.Errorf("contract none, open: %d, want 404", code)
		}
		w.exec(`UPDATE hub_tenant_service_contracts SET service_scope = '{"queues":"all"}' WHERE id = $1`, w.contract["A"])
		w.exec(`UPDATE effective_access_grants SET status = 'revoked' WHERE id = $1`, gRead)
		if code, _ := api.list(reader, "A"); code != 404 {
			t.Errorf("revoked grant, list: %d, want 404", code)
		}
		if code, _ := api.do(http.MethodGet, reader, api.conv("A", "A"), "", nil); code != 404 {
			t.Errorf("revoked grant, open: %d, want 404", code)
		}
	})
}

func first(code int, _ string) int { return code }
