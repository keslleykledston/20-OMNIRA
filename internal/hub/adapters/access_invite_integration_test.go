package adapters_test

// Authorizing a person BY E-MAIL (ADR-0039 §3.10) on a real PostgreSQL: an existing account becomes an agent at once with
// exactly the access that was picked; an e-mail without an account is kept and takes effect at the first sign-in whose
// address the identity provider VERIFIED, only while the administrator who wrote it is still an admin, never after it
// expired or was cancelled, and exactly once even when two sign-ins race.

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/hub/access"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/testhelpers"
)

type signIn struct {
	w        *world
	resolver *authn.PostgresIdentityResolver
}

// newSignIn is the real sign-in provisioning with the same hook the server wires.
func newSignIn(w *world, svc *access.Service) *signIn {
	r := authn.NewPostgresIdentityResolver(w.app).WithAfterProvision(func(ctx context.Context, user uuid.UUID) {
		if _, err := svc.ApplyPreauthorizations(ctx, user); err != nil {
			w.t.Errorf("applying authorizations at sign-in: %v", err)
		}
	})
	return &signIn{w: w, resolver: r}
}

func (s *signIn) login(subject, email string, verified bool) uuid.UUID {
	s.w.t.Helper()
	id, err := s.resolver.ProvisionIdentity(s.w.ctx, "https://idp.test/realm", subject+"-"+s.w.hub.String()[:8], email, "Pessoa Nova", verified)
	s.w.must(err)
	return id
}

func (a *accessAPI) invite(admin uuid.UUID, email string, access ...map[string]string) (int, string) {
	if access == nil {
		access = []map[string]string{}
	}
	return a.call("POST", a.base()+"/invitations", admin, map[string]any{"email": email, "access": access})
}

func (a *accessAPI) tenantAccess(key, mode string) map[string]string {
	return map[string]string{"tenant_id": a.w.tenant[key].String(), "mode": mode}
}

// e makes an address that cannot collide with the other tests, which share one database (two active accounts with the
// same address read as "no single account", on purpose).
func (w *world) e(name string) string { return name + "-" + w.hub.String()[:8] + "@example.com" }

func (w *world) pending(email string) int {
	return w.count(`SELECT count(*) FROM hub_preauthorizations WHERE hub_id = $1 AND email = $2 AND status = 'pending'`, w.hub, email)
}

func (w *world) preStatus(email string) string {
	var st string
	w.must(w.owner.QueryRow(w.ctx, `SELECT status FROM hub_preauthorizations WHERE hub_id = $1 AND email = $2 ORDER BY created_at DESC LIMIT 1`, w.hub, email).Scan(&st))
	return st
}

func TestAccessInvite_AnExistingAccountBecomesAnAgentNowWithExactlyThePickedAccess(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	person := w.user("person")
	w.email(person, w.e("pessoa"))

	code, body := api.invite(admin, " "+strings.ToUpper(w.e("pessoa"))+" ", api.tenantAccess("A", "reply"), api.tenantAccess("B", "read"))
	var res access.InviteResult
	w.must(json.Unmarshal([]byte(body), &res))
	if code != 200 || res.Status != "applied" {
		t.Fatalf("existing account: %d %s", code, body)
	}
	if w.count(`SELECT count(*) FROM hub_memberships hm JOIN roles r ON r.id = hm.role_id WHERE hm.hub_id = $1 AND hm.user_id = $2 AND r.key = 'hub_agent'`, w.hub, person) != 1 {
		t.Fatal("the person did not become a hub agent")
	}
	if w.count(`SELECT count(*) FROM hub_preauthorizations WHERE hub_id = $1`, w.hub) != 0 {
		t.Fatal("an existing account must not leave a waiting authorization behind")
	}
	// the database itself now lets the person read A and B, and nothing of C
	if w.reads(person, "A").conversations == 0 || w.reads(person, "B").conversations == 0 || w.reads(person, "C").conversations != 0 {
		t.Fatalf("the picked access is not what the database enforces: A=%+v B=%+v C=%+v", w.reads(person, "A"), w.reads(person, "B"), w.reads(person, "C"))
	}
	if w.count(`SELECT count(*) FROM effective_access_grants WHERE user_id = $1 AND tenant_id = $2 AND can_reply AND status = 'active'`, person, w.tenant["A"]) != 1 ||
		w.count(`SELECT count(*) FROM effective_access_grants WHERE user_id = $1 AND tenant_id = $2 AND NOT can_reply AND status = 'active'`, person, w.tenant["B"]) != 1 {
		t.Fatal("reply on A and read on B expected")
	}
	if w.auditActor("hub.member.added", admin) != 1 {
		t.Fatal("the authorization is not attributed to the administrator")
	}
	// the same call again changes nothing and still works
	if code, _ := api.invite(admin, w.e("pessoa"), api.tenantAccess("A", "reply")); code != 200 {
		t.Fatalf("repeating: %d", code)
	}
	if w.count(`SELECT count(*) FROM effective_access_grants WHERE user_id = $1`, person) != 2 {
		t.Fatal("repeating duplicated grants")
	}
}

func TestAccessInvite_AnEmailWithoutAnAccountIsKeptListedAndReplacedByAskingAgain(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")

	before := time.Now()
	code, body := api.invite(admin, strings.ToUpper(w.e("futuro")), api.tenantAccess("A", "reply"))
	var res access.InviteResult
	w.must(json.Unmarshal([]byte(body), &res))
	if code != 200 || res.Status != "pending" || res.ExpiresAt == nil {
		t.Fatalf("unknown account: %d %s", code, body)
	}
	if d := res.ExpiresAt.Sub(before); d < 13*24*time.Hour || d > 15*24*time.Hour {
		t.Fatalf("an authorization waits about 14 days, not %v", d)
	}
	if w.count(`SELECT count(*) FROM hub_memberships WHERE hub_id = $1`, w.hub) != 1 { // only the admin
		t.Fatal("waiting for a sign-in must not create a membership")
	}
	if code, ov := api.overview(admin); code != 200 || len(ov.Invitations) != 1 || ov.Invitations[0].Email != w.e("futuro") || len(ov.Invitations[0].Access) != 1 {
		t.Fatalf("overview: %d %+v", code, ov.Invitations)
	}
	// asking again for the same address replaces it, it does not stack
	if code, _ := api.invite(admin, w.e("futuro"), api.tenantAccess("B", "read")); code != 200 {
		t.Fatal("second ask refused")
	}
	if w.pending(w.e("futuro")) != 1 {
		t.Fatalf("pending: %d, want exactly one", w.pending(w.e("futuro")))
	}
	if _, ov := api.overview(admin); len(ov.Invitations) != 1 || ov.Invitations[0].Access[0].TenantID != w.tenant["B"] {
		t.Fatalf("the replacement is not what is listed: %+v", ov.Invitations)
	}
	if w.auditActor("hub.preauthorization.created", admin) != 2 {
		t.Fatal("creations are not on the audit trail")
	}
}

func TestAccessInvite_TakesEffectAtTheFirstVerifiedSignInAndOnlyOnce(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	in := newSignIn(w, api.svc)
	if code, _ := api.invite(admin, w.e("novata"), api.tenantAccess("A", "reply"), api.tenantAccess("C", "read")); code != 200 {
		t.Fatal("invite refused")
	}

	user := in.login("sub-novata", w.e("novata"), true)
	if w.count(`SELECT count(*) FROM hub_memberships hm JOIN roles r ON r.id = hm.role_id WHERE hm.hub_id = $1 AND hm.user_id = $2 AND r.key = 'hub_agent'`, w.hub, user) != 1 {
		t.Fatal("the first verified sign-in did not make the person a hub agent")
	}
	if w.reads(user, "A").conversations == 0 || w.reads(user, "C").conversations == 0 || w.reads(user, "B").conversations != 0 {
		t.Fatalf("what the database lets the new person read is not what was picked: A=%+v B=%+v C=%+v", w.reads(user, "A"), w.reads(user, "B"), w.reads(user, "C"))
	}
	if w.preStatus(w.e("novata")) != "applied" || w.count(`SELECT count(*) FROM hub_preauthorizations WHERE applied_user_id = $1`, user) != 1 {
		t.Fatal("the authorization was not marked applied to this person")
	}
	if w.auditActor("hub.preauthorization.applied", user) != 1 || w.auditActor("hub.member.added", admin) != 1 {
		t.Fatal("application is not on the audit trail (the person applied it, the administrator's authority is the actor of the writes)")
	}
	if _, ov := api.overview(admin); len(ov.Invitations) != 0 {
		t.Fatalf("an applied authorization is still listed as waiting: %+v", ov.Invitations)
	}

	// the administrator takes the access back; the next sign-in must NOT bring it back
	if code := api.set(admin, user, "A", "none", nil); code != 204 {
		t.Fatalf("revoking: %d", code)
	}
	in.login("sub-novata", w.e("novata"), true)
	if w.reads(user, "A").conversations != 0 {
		t.Fatal("a later sign-in resurrected an authorization that had already been applied")
	}
	if w.auditActor("hub.preauthorization.applied", user) != 1 {
		t.Fatal("applied twice")
	}
}

func TestAccessInvite_NeverTakesEffectWithoutAVerifiedAddress(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	in := newSignIn(w, api.svc)
	if code, _ := api.invite(admin, w.e("naoverificada"), api.tenantAccess("A", "read")); code != 200 {
		t.Fatal("invite refused")
	}
	// someone registers the address at the identity provider without proving they own it
	user := in.login("sub-nv", w.e("naoverificada"), false)
	if w.count(`SELECT count(*) FROM hub_memberships WHERE user_id = $1`, user) != 0 || w.reads(user, "A").conversations != 0 {
		t.Fatal("an unverified address received the authorization")
	}
	if w.pending(w.e("naoverificada")) != 1 {
		t.Fatal("an unverified sign-in must leave the authorization waiting")
	}
	// the same person later verifies it
	in.login("sub-nv", w.e("naoverificada"), true)
	if w.reads(user, "A").conversations == 0 || w.pending(w.e("naoverificada")) != 0 {
		t.Fatal("after verification the authorization must take effect")
	}
}

func TestAccessInvite_ExpiredCancelledAndOrphanedAuthorizationsNeverTakeEffect(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	leaver := w.hubAdmin("leaver")
	in := newSignIn(w, api.svc)

	// expired
	api.invite(admin, w.e("vencida"), api.tenantAccess("A", "read"))
	w.exec(`UPDATE hub_preauthorizations SET expires_at = now() - interval '1 minute' WHERE email = $1`, w.e("vencida"))
	u1 := in.login("sub-venc", w.e("vencida"), true)
	if w.reads(u1, "A").conversations != 0 || w.count(`SELECT count(*) FROM hub_memberships WHERE user_id = $1`, u1) != 0 {
		t.Fatal("an expired authorization took effect")
	}
	if _, ov := api.overview(admin); len(ov.Invitations) != 0 {
		t.Fatalf("an expired authorization is still offered: %+v", ov.Invitations)
	}

	// cancelled by the panel
	api.invite(admin, w.e("cancelada"), api.tenantAccess("A", "read"))
	_, ov := api.overview(admin)
	if len(ov.Invitations) != 1 {
		t.Fatalf("setup: %+v", ov.Invitations)
	}
	id := ov.Invitations[0].ID.String()
	if code, _ := api.call("DELETE", api.base()+"/invitations/"+id, admin, nil); code != 204 {
		t.Fatal("cancel refused")
	}
	if code, _ := api.call("DELETE", api.base()+"/invitations/"+id, admin, nil); code != 404 {
		t.Fatalf("cancelling twice: %d, want 404", code)
	}
	u2 := in.login("sub-canc", w.e("cancelada"), true)
	if w.reads(u2, "A").conversations != 0 {
		t.Fatal("a cancelled authorization took effect")
	}

	// the administrator who wrote it stopped being one before the person ever signed in
	api.invite(leaver, w.e("orfa"), api.tenantAccess("A", "reply"))
	w.exec(`UPDATE hub_memberships SET role_id = $3 WHERE hub_id = $1 AND user_id = $2`, w.hub, leaver, w.roleHubAgent)
	u3 := in.login("sub-orfa", w.e("orfa"), true)
	if w.reads(u3, "A").conversations != 0 || w.count(`SELECT count(*) FROM hub_memberships WHERE user_id = $1`, u3) != 0 {
		t.Fatal("an authorization outlived the administrator who wrote it")
	}
	if w.preStatus(w.e("orfa")) != "void" {
		t.Fatalf("status %q, want void", w.preStatus(w.e("orfa")))
	}
}

func TestAccessInvite_ACompanySuspendedMeanwhileIsSkippedTheRestStillApplies(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	in := newSignIn(w, api.svc)
	api.invite(admin, w.e("parcial"), api.tenantAccess("A", "reply"), api.tenantAccess("B", "read"))
	w.exec(`UPDATE tenants SET status = 'suspended' WHERE id = $1`, w.tenant["B"])
	user := in.login("sub-parcial", w.e("parcial"), true)
	if w.reads(user, "A").conversations == 0 {
		t.Fatal("the healthy company was not applied")
	}
	if w.count(`SELECT count(*) FROM effective_access_grants WHERE user_id = $1 AND tenant_id = $2`, user, w.tenant["B"]) != 0 {
		t.Fatal("a suspended company received a grant")
	}
	if w.count(`SELECT count(*) FROM audit_events WHERE action = 'hub.preauthorization.applied' AND actor_id = $1 AND metadata ->> 'skipped' = '1'`, user) != 1 {
		t.Fatal("the skipped company is not recorded")
	}
}

func TestAccessInvite_TwoSimultaneousSignInsApplyItExactlyOnce(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	api.invite(admin, w.e("corrida"), api.tenantAccess("A", "reply"))
	user := w.user("corrida")
	w.email(user, w.e("corrida"))
	w.exec(`INSERT INTO user_identities (user_id, issuer, subject, email, email_verified) VALUES ($1, 'https://idp.test/realm', $2, $3, true)`, user, "sub-corrida-"+w.hub.String()[:8], w.e("corrida"))
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := api.svc.ApplyPreauthorizations(w.ctx, user); err != nil {
				t.Errorf("apply: %v", err)
			}
		}()
	}
	wg.Wait()
	if n := w.auditActor("hub.preauthorization.applied", user); n != 1 {
		t.Fatalf("applied %d times, want exactly once", n)
	}
	if w.count(`SELECT count(*) FROM effective_access_grants WHERE user_id = $1`, user) != 1 || w.count(`SELECT count(*) FROM hub_memberships WHERE user_id = $1`, user) != 1 {
		t.Fatal("racing sign-ins duplicated rows")
	}
}

func TestAccessInvite_RequestValidationAndWhoMayAsk(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	agent := w.hubAgent("agent")
	tenantAdmin := w.user("tadm")
	w.exec(`INSERT INTO memberships (tenant_id, user_id, role_id) VALUES ($1, $2, $3)`, w.tenant["A"], tenantAdmin, w.role("tenant_admin"))

	for name, u := range map[string]uuid.UUID{"hub agent": agent, "company admin": tenantAdmin, "anonymous": uuid.Nil} {
		want := http.StatusNotFound
		if u == uuid.Nil {
			want = http.StatusUnauthorized
		}
		if code, _ := api.invite(u, w.e("x"), api.tenantAccess("A", "read")); code != want {
			t.Errorf("%s inviting: %d, want %d", name, code, want)
		}
		if code, _ := api.call("DELETE", api.base()+"/invitations/"+uuid.NewString(), u, nil); code != want {
			t.Errorf("%s cancelling: %d, want %d", name, code, want)
		}
	}
	if w.count(`SELECT count(*) FROM hub_preauthorizations WHERE hub_id = $1`, w.hub) != 0 {
		t.Fatal("a refused caller wrote an authorization")
	}

	for name, tc := range map[string]struct {
		email  string
		access []map[string]string
		want   int
	}{
		"no @":               {"semarroba", nil, 422},
		"two @":              {"a@b@c", nil, 422},
		"spaces inside":      {"a b@c.com", nil, 422},
		"empty":              {"  ", nil, 422},
		"mode none":          {w.e("a"), []map[string]string{api.tenantAccess("A", "none")}, 422},
		"unknown mode":       {w.e("a"), []map[string]string{api.tenantAccess("A", "admin")}, 422},
		"same company twice": {w.e("a"), []map[string]string{api.tenantAccess("A", "read"), api.tenantAccess("A", "reply")}, 422},
		"company of nobody":  {w.e("a"), []map[string]string{{"tenant_id": uuid.NewString(), "mode": "read"}}, 404},
	} {
		if code, body := api.invite(admin, tc.email, tc.access...); code != tc.want {
			t.Errorf("%s: %d %s, want %d", name, code, body, tc.want)
		}
	}
	// too many companies
	many := make([]map[string]string, 51)
	for i := range many {
		many[i] = map[string]string{"tenant_id": uuid.NewString(), "mode": "read"}
	}
	if code, _ := api.invite(admin, w.e("a"), many...); code != 422 {
		t.Errorf("51 companies: %d", code)
	}
	// a company of ANOTHER hub is not this hub's to hand out
	otherHub, foreign := uuid.New(), uuid.New()
	w.exec(`INSERT INTO service_hubs (id, name) VALUES ($1, 'Other')`, otherHub)
	w.exec(`INSERT INTO tenants (id, legal_name, status) VALUES ($1, 'Foreign', 'active')`, foreign)
	w.exec(`INSERT INTO hub_tenant_service_contracts (hub_id, tenant_id, valid_from, service_scope) VALUES ($1, $2, now() - interval '1 day', '{"queues":"all"}')`, otherHub, foreign)
	if code, _ := api.invite(admin, w.e("a"), map[string]string{"tenant_id": foreign.String(), "mode": "read"}); code != 404 {
		t.Errorf("a company of another hub: %d, want 404", code)
	}
	// a body with an unknown field or a second JSON value is refused
	if code, _ := api.call("POST", api.base()+"/invitations", admin, map[string]any{"email": w.e("a"), "access": []any{}, "role": "hub_admin"}); code != 400 {
		t.Errorf("unknown field: %d", code)
	}
	if w.count(`SELECT count(*) FROM hub_preauthorizations WHERE hub_id = $1`, w.hub) != 0 {
		t.Fatal("a refused request wrote an authorization")
	}
	// a hub_admin target cannot be demoted by inviting them as an agent
	other := w.hubAdmin("other")
	w.email(other, w.e("chefe"))
	if code, _ := api.invite(admin, w.e("chefe"), api.tenantAccess("A", "read")); code != 200 {
		t.Fatalf("inviting an existing admin to a company: %d", code)
	}
	if w.count(`SELECT count(*) FROM hub_memberships hm JOIN roles r ON r.id = hm.role_id WHERE hm.user_id = $1 AND r.key = 'hub_admin'`, other) != 1 {
		t.Fatal("inviting a hub admin demoted them")
	}
}

func TestAccessInvite_AnInactiveAccountIsTreatedLikeNoAccountAndAnotherHubCannotCancelIt(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	gone := w.user("gone")
	w.email(gone, w.e("inativa"))
	w.exec(`UPDATE users SET status = 'inactive' WHERE id = $1`, gone)

	code, body := api.invite(admin, w.e("inativa"), api.tenantAccess("A", "read"))
	var res access.InviteResult
	w.must(json.Unmarshal([]byte(body), &res))
	if code != 200 || res.Status != "pending" || w.count(`SELECT count(*) FROM hub_memberships WHERE user_id = $1`, gone) != 0 {
		t.Fatalf("an inactive account must not be made an agent: %d %s", code, body)
	}

	// the administrator of ANOTHER hub cannot see or cancel this hub's authorizations
	otherHub := uuid.New()
	w.exec(`INSERT INTO service_hubs (id, name) VALUES ($1, 'Other')`, otherHub)
	otherAdmin := w.user("otheradmin")
	w.exec(`INSERT INTO hub_memberships (hub_id, user_id, role_id) VALUES ($1, $2, $3)`, otherHub, otherAdmin, w.roleHubAdmin)
	var id uuid.UUID
	w.must(w.owner.QueryRow(w.ctx, `SELECT id FROM hub_preauthorizations WHERE hub_id = $1 AND email = $2`, w.hub, w.e("inativa")).Scan(&id))
	if code, _ := api.call("DELETE", "/api/v1/hubs/"+otherHub.String()+"/access/invitations/"+id.String(), otherAdmin, nil); code != 404 {
		t.Fatalf("cancelling another hub's authorization through your own hub: %d", code)
	}
	if code, _ := api.call("DELETE", api.base()+"/invitations/"+id.String(), otherAdmin, nil); code != 404 {
		t.Fatalf("cancelling it through the right hub as a stranger: %d", code)
	}
	if w.pending(w.e("inativa")) != 1 {
		t.Fatal("a stranger cancelled the authorization")
	}
}

// ---- Codex review of 4bfcf4e: the application is atomic, on one connection, and under the locks that matter.

// inFlight runs apply in a goroutine and proves it does NOT finish while the held transaction is still open, then commits it.
func inFlight(t *testing.T, w *world, hold func(tx pgxTx), apply func() error) error {
	t.Helper()
	tx, err := w.owner.Begin(w.ctx)
	w.must(err)
	defer func() { _ = tx.Rollback(context.Background()) }()
	hold(tx)
	done := make(chan error, 1)
	go func() { done <- apply() }()
	select {
	case err := <-done:
		t.Fatalf("the application finished (%v) while a conflicting change was still in flight: it did not wait for it", err)
	case <-time.After(1500 * time.Millisecond):
	}
	w.must(tx.Commit(w.ctx))
	select {
	case err := <-done:
		return err
	case <-time.After(20 * time.Second):
		t.Fatal("the application never finished after the change committed")
		return nil
	}
}

type pgxTx interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

func (w *world) execIn(tx pgxTx, sql string, args ...any) {
	w.t.Helper()
	_, err := tx.Exec(w.ctx, sql, args...)
	w.must(err)
}

func (w *world) verifiedUser(email string) uuid.UUID {
	u := w.user("v")
	w.email(u, email)
	w.exec(`INSERT INTO user_identities (user_id, issuer, subject, email, email_verified) VALUES ($1, 'https://idp.test/realm', $2, $3, true)`, u, "sub-"+u.String(), email)
	return u
}

func TestAccessInvite_ApplyingWaitsForADemotionOfTheAuthorThatIsInFlightAndThenVoids(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	author := w.hubAdmin("author")
	api.invite(author, w.e("atrasada"), api.tenantAccess("A", "reply"))
	user := w.verifiedUser(w.e("atrasada"))

	err := inFlight(t, w, func(tx pgxTx) {
		w.execIn(tx, `UPDATE hub_memberships SET role_id = $3 WHERE hub_id = $1 AND user_id = $2`, w.hub, author, w.roleHubAgent)
	}, func() error { _, err := api.svc.ApplyPreauthorizations(w.ctx, user); return err })
	if err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM hub_memberships WHERE user_id = $1`, user) != 0 || w.reads(user, "A").conversations != 0 {
		t.Fatal("an authorization was applied after its author was demoted")
	}
	if w.preStatus(w.e("atrasada")) != "void" {
		t.Fatalf("status %q, want void", w.preStatus(w.e("atrasada")))
	}
}

func TestAccessInvite_ApplyingWaitsForASuspensionThatIsInFlightAndSkipsTheCompany(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	author := w.hubAdmin("author")
	api.invite(author, w.e("suspensa"), api.tenantAccess("A", "reply"), api.tenantAccess("B", "read"))
	user := w.verifiedUser(w.e("suspensa"))

	err := inFlight(t, w, func(tx pgxTx) {
		w.execIn(tx, `UPDATE tenants SET status = 'suspended' WHERE id = $1`, w.tenant["B"])
	}, func() error { _, err := api.svc.ApplyPreauthorizations(w.ctx, user); return err })
	if err != nil {
		t.Fatal(err)
	}
	if w.count(`SELECT count(*) FROM effective_access_grants WHERE user_id = $1 AND tenant_id = $2`, user, w.tenant["B"]) != 0 {
		t.Fatal("a grant was written for a company whose suspension was in flight")
	}
	if w.reads(user, "A").conversations == 0 {
		t.Fatal("the other company must still be applied")
	}
}

func TestAccessInvite_ManySimultaneousFirstSignInsDoNotExhaustASmallPool(t *testing.T) {
	w := newWorld(t)
	admin := w.hubAdmin("admin")
	_, appURL := testhelpers.RequireIntegrationDatabase(t)
	cfg, err := pgxpool.ParseConfig(appURL)
	w.must(err)
	cfg.MaxConns = 2 // the old design held one connection and asked for another: with 2 connections, 2 sign-ins deadlock each other
	small, err := pgxpool.NewWithConfig(w.ctx, cfg)
	w.must(err)
	defer small.Close()
	svc, err := access.New(small)
	w.must(err)
	api := newAccessAPI(t, w)
	var users []uuid.UUID
	for i := 0; i < 8; i++ {
		email := w.e("pool" + strconv.Itoa(i))
		api.invite(admin, email, api.tenantAccess("A", "read"), api.tenantAccess("B", "reply"))
		users = append(users, w.verifiedUser(email))
	}
	ctx, cancel := context.WithTimeout(w.ctx, 25*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for _, u := range users {
		wg.Add(1)
		go func(u uuid.UUID) {
			defer wg.Done()
			if _, err := svc.ApplyPreauthorizations(ctx, u); err != nil {
				t.Errorf("apply on a 2-connection pool: %v", err)
			}
		}(u)
	}
	wg.Wait()
	for _, u := range users {
		if w.reads(u, "A").conversations == 0 || w.reads(u, "B").conversations == 0 {
			t.Fatal("a sign-in on the small pool was not applied")
		}
	}
}

func TestAccessInvite_ApplyingIsAllOrNothing(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	api.invite(admin, w.e("atomica"), api.tenantAccess("A", "reply"), api.tenantAccess("B", "read"))
	user := w.verifiedUser(w.e("atomica"))
	// a failure at the very last step (the audit row of the application) must undo the membership and both grants
	w.exec(`CREATE OR REPLACE FUNCTION zz_fail_preauth_audit() RETURNS trigger AS $$ BEGIN
	          IF NEW.action = 'hub.preauthorization.applied' AND NEW.actor_id = '` + user.String() + `' THEN RAISE EXCEPTION 'injected failure'; END IF; RETURN NEW; END $$ LANGUAGE plpgsql`)
	w.exec(`CREATE TRIGGER zz_fail_preauth_audit BEFORE INSERT ON audit_events FOR EACH ROW EXECUTE FUNCTION zz_fail_preauth_audit()`)
	t.Cleanup(func() {
		_, _ = w.owner.Exec(context.Background(), `DROP TRIGGER IF EXISTS zz_fail_preauth_audit ON audit_events`)
		_, _ = w.owner.Exec(context.Background(), `DROP FUNCTION IF EXISTS zz_fail_preauth_audit()`)
	})
	if _, err := api.svc.ApplyPreauthorizations(w.ctx, user); err == nil {
		t.Fatal("the injected failure did not surface")
	}
	if w.count(`SELECT count(*) FROM hub_memberships WHERE user_id = $1`, user) != 0 || w.count(`SELECT count(*) FROM effective_access_grants WHERE user_id = $1`, user) != 0 {
		t.Fatal("a failed application left a membership or grants behind")
	}
	if w.pending(w.e("atomica")) != 1 {
		t.Fatal("a failed application must leave the authorization pending (it is retried at the next sign-in)")
	}
	w.exec(`DROP TRIGGER zz_fail_preauth_audit ON audit_events`)
	if n, err := api.svc.ApplyPreauthorizations(w.ctx, user); err != nil || n != 1 || w.reads(user, "A").conversations == 0 {
		t.Fatalf("the retry: n=%d err=%v", n, err)
	}
}

func TestAccessInvite_TheApplicationRoleCannotEraseTheTrail(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	api.invite(admin, w.e("trilha"), api.tenantAccess("A", "read"))
	err := platformdb.WithTenantSession(w.ctx, w.app, uuid.Nil, true, func(c context.Context) error {
		_, err := platformdb.QuerierFromContext(c, w.app).Exec(c, `DELETE FROM hub_preauthorizations WHERE hub_id = $1`, w.hub)
		return err
	})
	if err == nil {
		t.Fatal("the application role (even in a system session) could delete the authorization trail")
	}
	err = platformdb.WithTenantSession(w.ctx, w.app, uuid.Nil, true, func(c context.Context) error {
		_, err := platformdb.QuerierFromContext(c, w.app).Exec(c, `TRUNCATE hub_preauthorizations`)
		return err
	})
	if err == nil {
		t.Fatal("the application role could truncate the authorization trail")
	}
	if w.count(`SELECT count(*) FROM hub_preauthorizations WHERE hub_id = $1`, w.hub) != 1 {
		t.Fatal("the trail changed")
	}
}

// Codex pre-gate: an address authorized for somebody else must not be taken by changing one's own address at the identity provider. What was authorized for an
// e-mail comes along with a NEW identity, or with the same identity whose same address has just been verified; never with an existing identity whose address CHANGED.
func TestAccessInvite_AnExistingIdentityThatChangesItsAddressDoesNotTakeAnotherPersonsAuthorization(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	in := newSignIn(w, api.svc)

	// an ordinary person signs in (no authorization exists for them)
	thief := in.login("sub-editor", w.e("antigo"), true)
	// the administrator authorizes an address that has no account
	if code, _ := api.invite(admin, w.e("alvo"), api.tenantAccess("A", "reply")); code != 200 {
		t.Fatal("invite refused")
	}
	// the person changes their own address at the identity provider to the authorized one and signs in again
	in.login("sub-editor", w.e("alvo"), true)
	if w.preStatus(w.e("alvo")) != "pending" {
		t.Fatalf("the authorization meant for another person was consumed by an existing identity that changed its address: %s", w.preStatus(w.e("alvo")))
	}
	if w.count(`SELECT count(*) FROM hub_memberships WHERE user_id = $1`, thief) != 0 || w.reads(thief, "A").conversations != 0 {
		t.Fatal("the person who changed their address reads company A")
	}
	// the person it was meant for signs in for the first time and receives it
	real := in.login("sub-alvo", w.e("alvo"), true)
	if w.reads(real, "A").conversations == 0 {
		t.Fatal("the intended person did not receive the authorization")
	}
}

// Codex pre-gate: a write that gives tenant-wide access (an instance administrator) or stages delegated management must not land after the contract ended. A
// suspension in flight is waited for, and the write is then refused.
func TestAccess_InstanceAdminAndManageWritesWaitForAContractSuspensionInFlightAndAreRefused(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	person := w.hubAgent("pessoa")
	w.email(person, w.e("pessoa"))
	w.grant(person, "A")

	err := inFlight(t, w, func(tx pgxTx) {
		w.execIn(tx, `UPDATE hub_tenant_service_contracts SET status = 'suspended' WHERE id = $1`, w.contract["A"])
	}, func() error {
		_, err := api.svc.AddInstanceAdmin(w.ctx, admin, w.hub, w.tenant["A"], w.e("pessoa"))
		return err
	})
	if err == nil {
		t.Fatal("an instance administrator was made on a contract that ended while the request was waiting")
	}
	if w.count(`SELECT count(*) FROM memberships WHERE tenant_id = $1 AND user_id = $2`, w.tenant["A"], person) != 0 {
		t.Fatal("a tenant-wide membership was written after the contract ended")
	}

	w.exec(`UPDATE hub_tenant_service_contracts SET status = 'active' WHERE id = $1`, w.contract["A"])
	err = inFlight(t, w, func(tx pgxTx) {
		w.execIn(tx, `UPDATE hub_tenant_service_contracts SET status = 'suspended' WHERE id = $1`, w.contract["A"])
	}, func() error { return api.svc.SetManage(w.ctx, admin, w.hub, person, w.tenant["A"], true) })
	if err == nil {
		t.Fatal("delegated management was staged on a contract that ended while the request was waiting")
	}
	if w.count(`SELECT count(*) FROM effective_access_grants WHERE user_id = $1 AND tenant_id = $2 AND can_manage`, person, w.tenant["A"]) != 0 {
		t.Fatal("can_manage was written after the contract ended")
	}
}

// Codex pre-gate: a contract marked active but outside its validity window delegates nothing, so the management writes refuse it too.
func TestAccess_ManagementWritesRefuseAContractOutsideItsValidityWindow(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	person := w.hubAgent("pessoa")
	w.email(person, w.e("pessoa"))
	w.grant(person, "A")
	for name, set := range map[string]string{
		"ended yesterday":   `UPDATE hub_tenant_service_contracts SET valid_until = now() - interval '1 day' WHERE id = $1`,
		"starts next month": `UPDATE hub_tenant_service_contracts SET valid_from = now() + interval '30 days' WHERE id = $1`,
	} {
		w.exec(`UPDATE hub_tenant_service_contracts SET status = 'active', valid_from = now() - interval '2 days', valid_until = NULL WHERE id = $1`, w.contract["A"])
		w.exec(set, w.contract["A"])
		if _, err := api.svc.AddInstanceAdmin(w.ctx, admin, w.hub, w.tenant["A"], w.e("pessoa")); err == nil {
			t.Errorf("%s: an instance administrator was made on a contract outside its validity window", name)
		}
		if err := api.svc.SetManage(w.ctx, admin, w.hub, person, w.tenant["A"], true); err == nil {
			t.Errorf("%s: delegated management was staged on a contract outside its validity window", name)
		}
	}
	if w.count(`SELECT count(*) FROM memberships WHERE tenant_id = $1 AND user_id = $2`, w.tenant["A"], person) != 0 {
		t.Fatal("a tenant-wide membership was written")
	}
}

// Codex pre-gate: what was authorized for an address is retried at the next sign-in of the SAME address (a failed application must not be lost), and never taken by
// an address change.
func TestAccessInvite_AFailedApplicationIsRetriedAtTheNextSignInOfTheSameAddress(t *testing.T) {
	w := newWorld(t)
	api := newAccessAPI(t, w)
	admin := w.hubAdmin("admin")
	calls := 0
	resolver := authn.NewPostgresIdentityResolver(w.app).WithAfterProvision(func(ctx context.Context, user uuid.UUID) {
		calls++
		if calls == 1 {
			return // the first application "failed": nothing was applied
		}
		if _, err := api.svc.ApplyPreauthorizations(ctx, user); err != nil {
			w.t.Errorf("applying: %v", err)
		}
	})
	if code, _ := api.invite(admin, w.e("retry"), api.tenantAccess("A", "reply")); code != 200 {
		t.Fatal("invite refused")
	}
	sub := "sub-retry-" + w.hub.String()[:8]
	user, err := resolver.ProvisionIdentity(w.ctx, "https://idp.test/realm", sub, w.e("retry"), "Retry", true)
	w.must(err)
	if w.preStatus(w.e("retry")) != "pending" {
		t.Fatal("setup: the first application should have been skipped")
	}
	if _, err := resolver.ProvisionIdentity(w.ctx, "https://idp.test/realm", sub, w.e("retry"), "Retry", true); err != nil {
		t.Fatal(err)
	}
	if w.preStatus(w.e("retry")) != "applied" || w.reads(user, "A").conversations == 0 {
		t.Fatalf("the next sign-in of the same address did not retry the application: %s", w.preStatus(w.e("retry")))
	}
}
