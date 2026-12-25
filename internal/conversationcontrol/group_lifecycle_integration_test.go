package conversationcontrol_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"
	attendanceadapters "github.com/omnira/omnira/internal/attendance/adapters"
	attendanceapp "github.com/omnira/omnira/internal/attendance/application"
	attendancedomain "github.com/omnira/omnira/internal/attendance/domain"
	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	cc "github.com/omnira/omnira/internal/conversationcontrol"
	"github.com/omnira/omnira/internal/entitlements"
	messagesadapters "github.com/omnira/omnira/internal/messages/adapters"
	messagesports "github.com/omnira/omnira/internal/messages/ports"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	routingadapters "github.com/omnira/omnira/internal/routing/adapters"
	routingapp "github.com/omnira/omnira/internal/routing/application"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

// Group-operations F1: the group lifecycle policy (entitlements.GroupLifecyclePolicy), per company, default OFF. Real PostgreSQL as omnira_app under RLS.
// Tenant A switches it on, tenant B never does, tenant C is an isolated bystander.

func (e *env) lifecycle(tenant uuid.UUID, on bool) {
	e.t.Helper()
	e.exec(`INSERT INTO tenant_entitlements(tenant_id, capability, enabled) VALUES ($1,$2,$3)
	        ON CONFLICT (tenant_id, capability) DO UPDATE SET enabled = EXCLUDED.enabled`, tenant, entitlements.GroupLifecyclePolicy, on)
}

// groupConv seeds a WhatsApp group's conversation (no contact; migration 000212) on a line.
func (e *env) groupConv(tenant, conn uuid.UUID, queue *uuid.UUID) uuid.UUID {
	e.t.Helper()
	e.n++
	g, conv := uuid.New(), uuid.New()
	e.exec(`INSERT INTO wa_groups (id, tenant_id, channel_connection_id, provider_group_id, name, enabled) VALUES ($1,$2,$3,$4,'Grupo',true)`, g, tenant, conn, fmt.Sprintf("1203630%010d@g.us", e.n))
	e.exec(`INSERT INTO conversations (id, tenant_id, wa_group_id, channel_connection_id, conversation_kind, title, queue_id, status) VALUES ($1,$2,$3,$4,'group','Grupo',$5,'open')`,
		conv, tenant, g, conn, queue)
	return conv
}

// sameControl compares what the control says (the struct holds pointers).
func sameControl(x, y ctrl) bool {
	str := func(p *string) string {
		if p == nil {
			return "<nil>"
		}
		return *p
	}
	id := func(p *uuid.UUID) string {
		if p == nil {
			return "<nil>"
		}
		return p.String()
	}
	return str(x.Kind) == str(y.Kind) && id(x.Holder) == id(y.Holder) && x.Version == y.Version && str(x.Origin) == str(y.Origin) && id(x.Assigned) == id(y.Assigned) && x.Status == y.Status
}

func isGroupRefusal(err error) bool { return errors.Is(err, cc.ErrGroupSessionOperation) }

func TestGroupLifecycleClaimTransferReleaseTakeoverByApplication(t *testing.T) {
	e := newEnv(t)
	a, b, c := e.tenant(), e.tenant(), e.tenant()
	instA, instB := e.installation(a), e.installation(b)
	connA, connB := e.connection(a), e.connection(b)
	qA, qB := e.queue(a, "manual"), e.queue(b, "manual")
	sup := e.user(a, "tenant_supervisor")
	_ = c

	privA, groupA := e.conversation(a, &qA, &connA), e.groupConv(a, connA, &qA)
	legacyA := e.groupConv(a, connA, &qA) // a group an application already held before the switch existed
	groupB := e.groupConv(b, connB, &qB)
	e.lifecycle(a, false)
	e.lifecycle(b, false)

	// flag OFF: nothing changes, group or private (the behaviour of today)
	for name, conv := range map[string]uuid.UUID{"private": privA, "group": groupA} {
		st, changed, err := e.claim(a, conv, instA, nil)
		if err != nil || !changed || st.Kind == nil {
			t.Fatalf("flag off, %s claim = %v %v %v", name, st, changed, err)
		}
		if err := e.sys(a, func(ctx context.Context, q platformdb.Querier) error {
			_, err := svc.ReleaseByApplication(ctx, q, a, conv, instA, st.Version, actor(instA))
			return err
		}); err != nil {
			t.Fatalf("flag off, %s release = %v", name, err)
		}
	}
	if _, _, err := e.claim(a, legacyA, instA, nil); err != nil { // legacy hold, taken while the switch is off
		t.Fatal(err)
	}
	legacy0 := e.control(legacyA)

	// flag ON in A only
	e.lifecycle(a, true)
	before := cc.GroupRefusals(cc.OpClaim) + cc.GroupRefusals(cc.OpTransfer) + cc.GroupRefusals(cc.OpRelease) + cc.GroupRefusals(cc.OpTakeover)

	t.Run("the private conversation behaves as before", func(t *testing.T) {
		st, changed, err := e.claim(a, privA, instA, nil)
		if err != nil || !changed {
			t.Fatalf("claim = %v %v %v", st, changed, err)
		}
		err = e.sys(a, func(ctx context.Context, q platformdb.Querier) error {
			_, err := svc.TransferByApplication(ctx, q, a, privA, instA, st.Version, cc.Target{QueueID: qA}, actor(instA), nil)
			return err
		})
		if err != nil {
			t.Fatalf("transfer = %v", err)
		}
		if _, _, err := e.claim(a, privA, instA, nil); err != nil {
			t.Fatal(err)
		}
		cur := e.control(privA)
		if err := e.sys(a, func(ctx context.Context, q platformdb.Querier) error {
			_, err := svc.ReleaseByApplication(ctx, q, a, privA, instA, cur.Version, actor(instA))
			return err
		}); err != nil {
			t.Fatalf("release = %v", err)
		}
	})

	t.Run("a new claim of a group is refused and changes nothing", func(t *testing.T) {
		g0 := e.control(groupA)
		_, changed, err := e.claim(a, groupA, instA, nil)
		if !isGroupRefusal(err) || changed {
			t.Fatalf("claim of a group = %v %v, want the group refusal", changed, err)
		}
		var ge *cc.GroupSessionOperationError
		if !errors.As(err, &ge) || ge.Op != cc.OpClaim {
			t.Fatalf("the error names %v", err)
		}
		if g := e.control(groupA); !sameControl(g, g0) {
			t.Fatalf("the refused claim changed the group: %+v -> %+v", g0, g)
		}
	})

	t.Run("a hold that already exists is not altered, and the new operations on it are refused", func(t *testing.T) {
		err := e.sys(a, func(ctx context.Context, q platformdb.Querier) error {
			_, err := svc.TransferByApplication(ctx, q, a, legacyA, instA, legacy0.Version, cc.Target{QueueID: qA}, actor(instA), nil)
			return err
		})
		if !isGroupRefusal(err) {
			t.Fatalf("transfer of a group = %v", err)
		}
		err = e.sys(a, func(ctx context.Context, q platformdb.Querier) error {
			_, err := svc.ReleaseByApplication(ctx, q, a, legacyA, instA, legacy0.Version, actor(instA))
			return err
		})
		if !isGroupRefusal(err) {
			t.Fatalf("release of a group = %v", err)
		}
		err = e.human(a, sup, func(ctx context.Context) error {
			_, err := svc.TakeOver(ctx, platformdb.QuerierFromContext(ctx, e.app), a, legacyA, sup, "pedido do cliente", "req-1")
			return err
		})
		if !isGroupRefusal(err) {
			t.Fatalf("takeover of a group = %v", err)
		}
		if g := e.control(legacyA); !sameControl(g, legacy0) {
			t.Fatalf("the legacy hold changed: %+v -> %+v", legacy0, g)
		}
		// what is not a person's new operation still frees it: the lease/drain/close of the platform (not refused)
		if n, err := func() (int, error) {
			var n int
			err := e.sys(a, func(ctx context.Context, q platformdb.Querier) error {
				var err error
				n, err = svc.DrainInstallation(ctx, q, a, instA, "revoked")
				return err
			})
			return n, err
		}(); err != nil || n != 1 {
			t.Fatalf("the platform's own drain of a legacy hold = %d %v", n, err)
		}
	})

	t.Run("the refusal is counted", func(t *testing.T) {
		after := cc.GroupRefusals(cc.OpClaim) + cc.GroupRefusals(cc.OpTransfer) + cc.GroupRefusals(cc.OpRelease) + cc.GroupRefusals(cc.OpTakeover)
		if after-before != 4 {
			t.Fatalf("refusals counted = %d, want 4", after-before)
		}
	})

	t.Run("tenant B, with the switch off, is not affected by A's", func(t *testing.T) {
		if _, changed, err := e.claim(b, groupB, instB, nil); err != nil || !changed {
			t.Fatalf("B's group claim = %v %v", changed, err)
		}
	})

	t.Run("the supervisor's takeover of a private conversation is as before", func(t *testing.T) {
		if _, _, err := e.claim(a, privA, instA, nil); err != nil {
			t.Fatal(err)
		}
		if err := e.human(a, sup, func(ctx context.Context) error {
			_, err := svc.TakeOver(ctx, platformdb.QuerierFromContext(ctx, e.app), a, privA, sup, "pedido do cliente", "req-2")
			return err
		}); err != nil {
			t.Fatalf("takeover of a private conversation = %v", err)
		}
	})
}

// kinds that are not a group are never one, switch ON or not.
func TestGroupLifecycleUnknownKindsAreNeverGroups(t *testing.T) {
	e := newEnv(t)
	a := e.tenant()
	e.lifecycle(a, true)
	for _, kind := range []string{"", "customer_service", "unclassified", "external_other", "internal", "Group", "groups"} {
		for _, op := range []cc.Operation{cc.OpClaim, cc.OpRelease, cc.OpTransfer, cc.OpTakeover, cc.OpFinalize, cc.OpOpenSession} {
			if err := e.sys(a, func(ctx context.Context, q platformdb.Querier) error { return cc.EnforceKind(ctx, q, a, kind, op) }); err != nil {
				t.Fatalf("kind %q op %s = %v", kind, op, err)
			}
		}
	}
	// a conversation that does not exist is not refused here (the caller answers its own not-found)
	if err := e.sys(a, func(ctx context.Context, q platformdb.Querier) error {
		return cc.Enforce(ctx, q, a, uuid.New(), cc.OpClaim)
	}); err != nil {
		t.Fatalf("unknown conversation = %v", err)
	}
	// the exact kind, switch ON: every session operation is refused, every other one is not
	conn := e.connection(a)
	g := e.groupConv(a, conn, nil)
	for _, op := range []cc.Operation{cc.OpClaim, cc.OpRelease, cc.OpTransfer, cc.OpTakeover, cc.OpFinalize, cc.OpOpenSession, cc.OpSLA} {
		if err := e.sys(a, func(ctx context.Context, q platformdb.Querier) error { return cc.Enforce(ctx, q, a, g, op) }); !isGroupRefusal(err) {
			t.Fatalf("group, op %s = %v, want refusal", op, err)
		}
	}
	for _, op := range []cc.Operation{cc.OpSendMessage, cc.OpReceiveMessage, cc.OpOpenOccurrence} {
		if err := e.sys(a, func(ctx context.Context, q platformdb.Querier) error { return cc.Enforce(ctx, q, a, g, op) }); err != nil {
			t.Fatalf("group, op %s = %v, want allowed", op, err)
		}
	}
}

func TestGroupLifecycleTenantAPI(t *testing.T) {
	e := newEnv(t)
	a, b := e.tenant(), e.tenant()
	connA, connB := e.connection(a), e.connection(b)
	qA, qB := e.queue(a, "manual"), e.queue(b, "manual")
	agent, other := e.user(a, "tenant_agent"), e.user(a, "tenant_agent")
	sup := e.user(a, "tenant_supervisor")
	revoked := e.user(a, "tenant_agent")
	agentB := e.user(b, "tenant_agent")
	for _, u := range []struct{ t, u, q uuid.UUID }{{a, agent, qA}, {a, other, qA}, {a, revoked, qA}, {b, agentB, qB}} {
		e.member(u.t, u.q, u.u)
	}
	e.exec(`UPDATE memberships SET status='revoked' WHERE tenant_id=$1 AND user_id=$2`, a, revoked)

	auditRepo := auditadapters.NewPostgresAuditEventRepository(e.app)
	assigner := routingapp.NewAssigner(routingadapters.NewPostgresConversationAssigner(e.app), routingadapters.NewAuditRecorder(auditRepo))
	participants := routingapp.NewParticipantService(routingadapters.NewPostgresParticipantRepository(e.app), routingadapters.NewPostgresConversationAssigner(e.app), routingadapters.NewAuditRecorder(auditRepo))
	att := attendanceapp.NewService(attendanceadapters.NewPostgresRepository(e.app), attendanceadapters.NewAuthorizer(e.app), attendanceadapters.NewAuditor(auditRepo))
	store := messagesadapters.NewPostgresOutboundStore(e.app)

	assign := func(tenant, user, conv uuid.UUID, target uuid.UUID) error {
		return e.human(tenant, user, func(ctx context.Context) error { _, err := assigner.Assign(ctx, conv, target); return err })
	}
	unassign := func(tenant, user, conv uuid.UUID) error {
		return e.human(tenant, user, func(ctx context.Context) error { _, err := assigner.Unassign(ctx, conv); return err })
	}
	routeQueue := func(tenant, user, conv, q uuid.UUID) error {
		return e.human(tenant, user, func(ctx context.Context) error { _, err := assigner.RouteToQueue(ctx, conv, q); return err })
	}
	transfer := func(tenant, user, conv, to uuid.UUID) error {
		return e.human(tenant, user, func(ctx context.Context) error { _, err := participants.Transfer(ctx, conv, to); return err })
	}
	finalize := func(tenant, user, conv uuid.UUID) error {
		return e.human(tenant, user, func(ctx context.Context) error {
			_, err := att.Finalize(ctx, attendancedomain.FinalizeInput{ConversationID: conv, Reason: attendancedomain.ReasonResolved})
			return err
		})
	}
	send := func(tenant, user, conv, conn uuid.UUID, key string) error {
		return e.human(tenant, user, func(ctx context.Context) error {
			_, _, err := store.InsertQueued(ctx, user, messagesports.SendContext{ConversationID: conv, ConnectionID: &conn, Group: true, AllowGroup: true}, "olá grupo", key, "h", false)
			return err
		})
	}
	assignee := func(conv uuid.UUID) *uuid.UUID { return e.control(conv).Assigned }
	status := func(conv uuid.UUID) string { return e.control(conv).Status }

	privA1, privA2, privA3 := e.conversation(a, &qA, &connA), e.conversation(a, &qA, &connA), e.conversation(a, &qA, &connA)
	gOff1, gOff2 := e.groupConv(a, connA, &qA), e.groupConv(a, connA, &qA)
	gLegacy, gNew := e.groupConv(a, connA, &qA), e.groupConv(a, connA, &qA)
	gB := e.groupConv(b, connB, &qB)
	e.lifecycle(a, false)

	// switch OFF (and ADR-0062 as it stands): the group is assumed, released, finalized and written to like before
	if err := assign(a, agent, gOff1, uuid.Nil); err != nil {
		t.Fatalf("flag off: assume a group = %v", err)
	}
	if err := unassign(a, agent, gOff1); err != nil {
		t.Fatalf("flag off: release a group = %v", err)
	}
	if err := assign(a, agent, gOff2, uuid.Nil); err != nil {
		t.Fatal(err)
	}
	if err := finalize(a, agent, gOff2); err != nil || status(gOff2) != "closed" {
		t.Fatalf("flag off: finalize a group = %v (%s)", err, status(gOff2))
	}
	if err := assign(a, agent, gLegacy, uuid.Nil); err != nil { // legacy: assumed before the switch
		t.Fatal(err)
	}

	// switch ON in A
	e.lifecycle(a, true)

	t.Run("individual conversation: assume, send to a queue, transfer, finalize as before", func(t *testing.T) {
		if err := assign(a, agent, privA1, uuid.Nil); err != nil {
			t.Fatalf("assume = %v", err)
		}
		if err := transfer(a, sup, privA1, other); err != nil {
			t.Fatalf("transfer = %v", err)
		}
		if err := routeQueue(a, other, privA1, qA); err != nil {
			t.Fatalf("route to a queue = %v", err)
		}
		if err := assign(a, agent, privA2, uuid.Nil); err != nil {
			t.Fatal(err)
		}
		if err := unassign(a, agent, privA2); err != nil {
			t.Fatalf("release = %v", err)
		}
		if err := assign(a, agent, privA3, uuid.Nil); err != nil {
			t.Fatal(err)
		}
		if err := finalize(a, agent, privA3); err != nil || status(privA3) != "closed" {
			t.Fatalf("finalize = %v (%s)", err, status(privA3))
		}
	})

	t.Run("a new group: assume, assign, send to queue, transfer and finalize are refused; nothing changes", func(t *testing.T) {
		for name, err := range map[string]error{
			"assume":      assign(a, agent, gNew, uuid.Nil),
			"assign":      assign(a, sup, gNew, other),
			"route-queue": routeQueue(a, agent, gNew, qA),
			"transfer":    transfer(a, sup, gNew, other),
			"finalize":    finalize(a, sup, gNew),
		} {
			if !isGroupRefusal(err) {
				t.Errorf("%s = %v, want the group refusal", name, err)
			}
		}
		if assignee(gNew) != nil || status(gNew) != "open" {
			t.Fatalf("a refused operation changed the group: assignee=%v status=%s", assignee(gNew), status(gNew))
		}
	})

	t.Run("a group that was assumed before keeps its holder and its status; the new operations are refused", func(t *testing.T) {
		held := assignee(gLegacy)
		if held == nil || *held != agent {
			t.Fatalf("fixture: %v", held)
		}
		if err := unassign(a, agent, gLegacy); !isGroupRefusal(err) {
			t.Fatalf("release = %v", err)
		}
		if err := finalize(a, agent, gLegacy); !isGroupRefusal(err) {
			t.Fatalf("finalize = %v", err)
		}
		if err := transfer(a, sup, gLegacy, other); !isGroupRefusal(err) {
			t.Fatalf("transfer = %v", err)
		}
		if h := assignee(gLegacy); h == nil || *h != agent || status(gLegacy) != "open" {
			t.Fatalf("the legacy group changed: %v %s", h, status(gLegacy))
		}
	})

	t.Run("the group still receives people's messages", func(t *testing.T) {
		if err := send(a, agent, gNew, connA, "grp-msg-0001"); err != nil {
			t.Fatalf("a message to a group with the switch on = %v", err)
		}
		if err := send(a, other, gNew, connA, "grp-msg-0002"); err != nil {
			t.Fatalf("a colleague's message without anybody holding the group = %v", err)
		}
		var n int
		_ = e.seed.QueryRow(e.ctx, `SELECT count(*) FROM messages WHERE conversation_id=$1`, gNew).Scan(&n)
		if n != 2 {
			t.Fatalf("messages stored = %d, want 2", n)
		}
	})

	t.Run("a revoked member learns nothing from the policy and tenant B is not affected", func(t *testing.T) {
		if err := assign(a, revoked, gNew, uuid.Nil); err == nil || isGroupRefusal(err) {
			t.Fatalf("a revoked member = %v, want the plain refusal of the permission", err)
		}
		if err := assign(b, agentB, gB, uuid.Nil); err != nil {
			t.Fatalf("tenant B (switch off) assuming its group = %v", err)
		}
		// A's person cannot reach B's group at all
		if err := assign(a, agent, gB, uuid.Nil); err == nil || isGroupRefusal(err) {
			t.Fatalf("cross-tenant assume = %v", err)
		}
		if h := assignee(gB); h == nil || *h != agentB {
			t.Fatalf("B's group holder = %v", h)
		}
	})

	t.Run("the switch off again releases nothing but lets the operations through", func(t *testing.T) {
		e.lifecycle(a, false)
		if err := assign(a, agent, gNew, uuid.Nil); err != nil {
			t.Fatalf("switch off again: assume = %v", err)
		}
	})
}

func TestGroupLifecycleHTTPProblemDetails(t *testing.T) {
	e := newEnv(t)
	a := e.tenant()
	connA := e.connection(a)
	qA := e.queue(a, "manual")
	agent, sup := e.user(a, "tenant_agent"), e.user(a, "tenant_supervisor")
	e.member(a, qA, agent)
	inst := e.installation(a)
	e.lifecycle(a, false)
	gAssign, gTake := e.groupConv(a, connA, &qA), e.groupConv(a, connA, &qA)
	if _, _, err := e.claim(a, gTake, inst, nil); err != nil { // held by an application while the switch is off
		t.Fatal(err)
	}
	e.lifecycle(a, true)

	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(e.app), tenancyadapters.NewPostgresTenantRepository(e.app))
	auth := tenancyadapters.AuthorizationMiddleware(e.app, authz)
	auditRepo := auditadapters.NewPostgresAuditEventRepository(e.app)
	assignH := routingadapters.NewAssignHandler(routingapp.NewAssigner(routingadapters.NewPostgresConversationAssigner(e.app), routingadapters.NewAuditRecorder(auditRepo)))
	takeH := cc.NewTakeoverHandler(e.app, auditRepo)
	att := attendanceadapters.NewHandler(attendanceapp.NewService(attendanceadapters.NewPostgresRepository(e.app), attendanceadapters.NewAuthorizer(e.app), attendanceadapters.NewAuditor(auditRepo)))
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/assign", auth(http.HandlerFunc(assignH.Assign)))
	mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/unassign", auth(http.HandlerFunc(assignH.Unassign)))
	mux.Handle("POST /api/v1/tenants/{tenant_id}/inbox/conversations/{conversation_id}/takeover", auth(http.HandlerFunc(takeH.Takeover)))
	att.Routes(mux, func(h http.HandlerFunc) http.Handler { return auth(h) })

	call := func(user, conv uuid.UUID, op, body string) (int, string, string) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/tenants/"+a.String()+"/inbox/conversations/"+conv.String()+"/"+op, bytes.NewReader([]byte(body)))
		req = req.WithContext(authn.WithPrincipal(req.Context(), &authn.Principal{UserID: user, Subject: user.String()}))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()
	}
	check := func(name string, code int, ct, body, op string) {
		t.Helper()
		var p struct {
			Code, Operation, Type string
			Status                int
		}
		if err := json.Unmarshal([]byte(body), &p); err != nil || code != http.StatusConflict || ct != "application/problem+json" ||
			p.Code != cc.ProblemCode || p.Status != http.StatusConflict || p.Operation != op {
			t.Errorf("%s = %d %s %s", name, code, ct, body)
		}
	}
	code, ct, body := call(agent, gAssign, "assign", "")
	check("assign", code, ct, body, "claim")
	code, ct, body = call(agent, gAssign, "unassign", "")
	check("unassign", code, ct, body, "release")
	code, ct, body = call(sup, gTake, "takeover", `{"reason":"pedido do cliente","confirm":true}`)
	check("takeover", code, ct, body, "takeover")
	code, ct, body = call(sup, gAssign, "finalize", `{"reason":"resolved"}`)
	check("finalize", code, ct, body, "finalize")
	var c ctrl = e.control(gAssign)
	if c.Assigned != nil || c.Status != "open" {
		t.Fatalf("the refused calls changed the group: %+v", c)
	}
}
