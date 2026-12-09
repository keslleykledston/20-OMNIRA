package provisioning_test

// Deactivating a person on the whole platform (ADR-0038; docs/product/AUDIT-AUTH-ONBOARDING-ADMIN.md priority 3), on a real PostgreSQL:
// users.status, every browser session and app installation, the sign-in account at the identity provider, the audit trail; only a platform
// operator may do it, and nobody else is touched.

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/hub/provisioning"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

type fakeSignIn struct {
	calls []string
	err   error
}

func (f *fakeSignIn) SetAccountEnabled(_ context.Context, email string, enabled bool) (bool, error) {
	if enabled {
		f.calls = append(f.calls, "on "+email)
	} else {
		f.calls = append(f.calls, "off "+email)
	}
	return f.err == nil, f.err
}

// signedIn gives the user a browser session and an app installation, and returns the two principals the API and the SSE recheck would see.
func (f *fx) signedIn(user uuid.UUID) (cookie, device *authn.Principal) {
	sid, err := authn.NewPostgresSessionStore(f.app).CreateSession(f.ctx, user, "oidc", 3600e9)
	f.must(err)
	pair, err := authn.NewPostgresDeviceStore(f.app).IssueForLogin(f.ctx, user, "Pixel", "android", nil)
	f.must(err)
	cred, err := authn.NewPostgresDeviceStore(f.app).ResolveAccess(f.ctx, pair.AccessToken)
	f.must(err)
	return &authn.Principal{UserID: user, SessionKind: authn.SessionKindCookie, SessionKey: sid},
		&authn.Principal{UserID: user, SessionKind: authn.SessionKindDevice, SessionKey: cred.TokenKey, DeviceID: cred.DeviceID}
}

// live: the next request (the session lookup WebMiddleware makes) AND the periodic recheck of an open SSE stream both still accept the credential.
func (f *fx) live(p *authn.Principal) bool {
	sessions, devices := authn.NewPostgresSessionStore(f.app), authn.NewPostgresDeviceStore(f.app)
	checker := authn.NewSessionChecker(sessions, devices)
	streamOK := checker.StillValid(f.ctx, p) == nil
	var requestOK bool
	if p.SessionKind == authn.SessionKindCookie {
		_, err := sessions.ResolveSession(f.ctx, p.SessionKey)
		requestOK = err == nil
	} else {
		requestOK = streamOK
	}
	if requestOK != streamOK {
		f.t.Fatalf("the request and the stream disagree about %s: %v / %v", p.SessionKind, requestOK, streamOK)
	}
	return requestOK
}

func (f *fx) member(user, tenant uuid.UUID, role string) {
	f.exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) SELECT $1, $2, id, 'active' FROM roles WHERE key = $3 AND tenant_id IS NULL`, tenant, user, role)
}

func (f *fx) status(user uuid.UUID) (s string) {
	f.must(f.owner.QueryRow(f.ctx, `SELECT status FROM users WHERE id = $1`, user).Scan(&s))
	return s
}

func TestPeople_DeactivateAndReactivateOnThePlatform(t *testing.T) {
	f := newFx(t)
	a, b := f.tenant("A"), f.tenant("B")
	op := f.user("op")
	f.must(f.svc.AddPlatformOperator(f.ctx, op))
	victim, bystander, tenantAdmin := f.user("victim"), f.user("bystander"), f.user("tenant-admin")
	f.member(victim, a.id, "tenant_agent")
	f.member(victim, b.id, "tenant_agent")
	f.member(bystander, a.id, "tenant_agent")
	f.member(tenantAdmin, a.id, "tenant_admin")
	vCookie, vDevice := f.signedIn(victim)
	bCookie, bDevice := f.signedIn(bystander)
	if !f.live(vCookie) || !f.live(vDevice) || !f.live(bCookie) {
		t.Fatal("fixture: fresh credentials must be live")
	}
	asOp := provisioning.WithActor(f.ctx, op)

	t.Run("only a platform operator, never on themselves or on another active operator", func(t *testing.T) {
		idp := &fakeSignIn{}
		if _, err := f.svc.SetPersonActive(provisioning.WithActor(f.ctx, tenantAdmin), victim, false, idp); !errors.Is(err, provisioning.ErrForbidden) {
			t.Errorf("a tenant_admin (of the victim's company) is not a platform operator: %v", err)
		}
		if _, err := f.svc.SetPersonActive(provisioning.WithActor(f.ctx, bystander), victim, false, idp); !errors.Is(err, provisioning.ErrForbidden) {
			t.Errorf("an ordinary person: %v", err)
		}
		if _, err := f.svc.SetPersonActive(asOp, op, false, idp); !errors.Is(err, provisioning.ErrInvalid) {
			t.Errorf("an operator cannot deactivate themselves: %v", err)
		}
		other := f.user("other-op")
		f.must(f.svc.AddPlatformOperator(f.ctx, other))
		if _, err := f.svc.SetPersonActive(asOp, other, false, idp); !errors.Is(err, provisioning.ErrInvalid) {
			t.Errorf("an active operator is revoked with hubctl first: %v", err)
		}
		if _, err := f.svc.SetPersonActive(asOp, uuid.New(), false, idp); !errors.Is(err, provisioning.ErrNotFound) {
			t.Errorf("unknown person: %v", err)
		}
		if f.status(victim) != "active" || len(idp.calls) != 0 || !f.live(vCookie) {
			t.Fatal("a refused call changed something")
		}
	})

	t.Run("deactivating ends every credential of that person at once, and nobody else's", func(t *testing.T) {
		idp := &fakeSignIn{}
		res, err := f.svc.SetPersonActive(asOp, victim, false, idp)
		f.must(err)
		if res.Status != "inactive" || res.SessionsRevoked != 1 || res.DevicesRevoked != 1 || res.SignIn != "disabled" {
			t.Fatalf("%+v", res)
		}
		if f.status(victim) != "inactive" {
			t.Fatal("users.status was not changed")
		}
		if f.live(vCookie) || f.live(vDevice) {
			t.Fatal("the deactivated person's session or app still works on the next request / SSE recheck")
		}
		if !f.live(bCookie) || !f.live(bDevice) || f.status(bystander) != "active" {
			t.Fatal("another person of the same company was affected")
		}
		if len(idp.calls) != 1 || idp.calls[0] != "off "+f.email(victim) {
			t.Fatalf("the sign-in account is turned off at the identity provider: %v", idp.calls)
		}
		// a session opened anyway (e.g. a login that was already past the identity provider) does not work: session_account_active (000103)
		late, err := authn.NewPostgresSessionStore(f.app).CreateSession(f.ctx, victim, "oidc", 3600e9)
		f.must(err)
		if f.live(&authn.Principal{UserID: victim, SessionKind: authn.SessionKindCookie, SessionKey: late}) {
			t.Fatal("an inactive account's new session must not resolve")
		}
		// memberships are kept (reactivation restores the same access); nothing in the companies was deleted
		if f.count(`SELECT count(*) FROM memberships WHERE user_id = $1 AND status = 'active'`, victim) != 2 {
			t.Error("deactivation must not rewrite the person's memberships")
		}
		if f.count(`SELECT count(*) FROM audit_events WHERE action = 'platform.person.deactivated' AND resource_id = $1 AND actor_id = $2
		            AND metadata->>'sessions_revoked' = '1' AND metadata->>'devices_revoked' = '1' AND metadata->>'sign_in' = 'disabled'`, victim, op) != 1 {
			t.Error("the deactivation is not audited under the operator")
		}
		again, err := f.svc.SetPersonActive(asOp, victim, false, idp)
		f.must(err)
		if again.SessionsRevoked != 1 || again.DevicesRevoked != 0 || again.Status != "inactive" {
			t.Errorf("a repeat revokes only what appeared since (the late session): %+v", again)
		}
	})

	t.Run("the identity provider failing does not keep the person inside", func(t *testing.T) {
		p := f.user("idp-down")
		f.member(p, a.id, "tenant_agent")
		c, _ := f.signedIn(p)
		res, err := f.svc.SetPersonActive(asOp, p, false, &fakeSignIn{err: errors.New("keycloak: PUT /users answered 500")})
		f.must(err)
		if res.SignIn != "failed" || f.status(p) != "inactive" || f.live(c) {
			t.Fatalf("OMNIRA still shuts the person out; the result says the identity provider failed: %+v", res)
		}
		res, err = f.svc.SetPersonActive(asOp, f.user("no-idp"), false, nil)
		f.must(err)
		if res.SignIn != "not_configured" {
			t.Errorf("without an identity provider adapter the result says so: %+v", res)
		}
	})

	t.Run("reactivating lets the person sign in again; old credentials stay ended", func(t *testing.T) {
		idp := &fakeSignIn{}
		if _, err := f.svc.SetPersonActive(provisioning.WithActor(f.ctx, tenantAdmin), victim, true, idp); !errors.Is(err, provisioning.ErrForbidden) {
			t.Errorf("a tenant_admin cannot reactivate either: %v", err)
		}
		res, err := f.svc.SetPersonActive(asOp, victim, true, idp)
		f.must(err)
		if res.Status != "active" || res.SignIn != "enabled" || f.status(victim) != "active" || len(idp.calls) != 1 || idp.calls[0] != "on "+f.email(victim) {
			t.Fatalf("%+v %v", res, idp.calls)
		}
		if f.live(vCookie) || f.live(vDevice) {
			t.Fatal("the credentials revoked at deactivation must stay revoked")
		}
		fresh, _ := f.signedIn(victim)
		if !f.live(fresh) {
			t.Fatal("after reactivation a new sign-in works")
		}
		if f.count(`SELECT count(*) FROM audit_events WHERE action = 'platform.person.reactivated' AND resource_id = $1 AND actor_id = $2`, victim, op) != 1 {
			t.Error("the reactivation is not audited under the operator")
		}
	})

	t.Run("hubctl (no actor) may do it, audited as the tool", func(t *testing.T) {
		p := f.user("by-tool")
		_, err := f.svc.SetPersonActive(f.ctx, p, false, nil)
		f.must(err)
		if f.audits("platform.person.deactivated", p) != 1 {
			t.Error("not audited with the tool's operator name")
		}
	})

	// the RLS of an ordinary session still forbids the same writes: only the system session of this service makes them
	t.Run("an ordinary session cannot flip users.status", func(t *testing.T) {
		var affected int64
		_ = platformdb.WithTenantSession(f.ctx, f.app, tenantAdmin, false, func(c context.Context) error {
			tag, err := platformdb.QuerierFromContext(c, f.app).Exec(c, `UPDATE users SET status = 'inactive' WHERE id = $1`, bystander)
			affected = tag.RowsAffected()
			return err
		})
		if affected != 0 || f.status(bystander) != "active" {
			t.Fatal("a tenant_admin deactivated somebody through their own session")
		}
	})
}

func (f *fx) email(user uuid.UUID) (e string) {
	f.must(f.owner.QueryRow(f.ctx, `SELECT email FROM users WHERE id = $1`, user).Scan(&e))
	return e
}

func (f *fx) count(sql string, args ...any) (n int) {
	f.must(f.owner.QueryRow(f.ctx, sql, args...).Scan(&n))
	return n
}
