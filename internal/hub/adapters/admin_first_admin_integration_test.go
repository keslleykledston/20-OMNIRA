package adapters_test

// The first administrator of a new company (docs/product/AUDIT-AUTH-ONBOARDING-ADMIN.md, priority 1), on a real PostgreSQL: an e-mail with no
// account gets a tenant_admin invitation through the Team screen's own flow (token, temporary password, sign-in account prepared at the
// identity provider, e-mail, audit), and the answer never tells the operator whether the e-mail had an account.

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

func (a *adminAPI) createCompany(t *testing.T, op uuid.UUID, name, email, key string) (int, map[string]any) {
	t.Helper()
	code, body, _ := a.call("POST", "/api/v1/hubs/"+a.w.hub.String()+"/companies", op,
		map[string]any{"legal_name": name, "initial_admin_email": email}, map[string]string{"Idempotency-Key": key})
	out := map[string]any{}
	if code < 300 {
		a.w.must(json.Unmarshal([]byte(body), &out))
	} else {
		t.Logf("create %s: %d %s", name, code, body)
	}
	return code, out
}

func keysOf(m map[string]any) []string {
	var ks []string
	for k := range m {
		ks = append(ks, k)
	}
	sort.Strings(ks)
	return ks
}

// verifiedPerson is someone who signed in with this e-mail, verified by the identity provider.
func (w *world) verifiedPerson(name, email string) uuid.UUID {
	u := w.user(name)
	w.exec(`UPDATE users SET email = $2 WHERE id = $1`, u, email)
	w.exec(`INSERT INTO user_identities (user_id, issuer, subject, email, email_verified) VALUES ($1, 'https://idp.test/realm', $2, $3, true)`, u, "sub-"+u.String(), email)
	return u
}

func acceptToken(acceptURL string) string {
	return acceptURL[strings.LastIndex(acceptURL, "/invite/")+len("/invite/"):]
}

func TestHubAdmin_FirstAdministratorOfANewCompany(t *testing.T) {
	w := newWorld(t)
	api := newAdminAPI(t, w)
	op := w.operator("op", true, true)
	existing := w.user("has-account")
	existingEmail := "has-account-" + existing.String()[:8] + "@example.test"
	w.exec(`UPDATE users SET email = $2 WHERE id = $1`, existing, existingEmail)
	newEmail := "brand-new-" + uuid.NewString()[:8] + "@example.test"

	codeNew, bodyNew := api.createCompany(t, op, "Sem Conta Ltda", "  "+strings.ToUpper(newEmail)+" ", "first-admin-0001")
	codeOld, bodyOld := api.createCompany(t, op, "Com Conta Ltda", existingEmail, "first-admin-0002")
	if codeNew != 201 || codeOld != 201 {
		t.Fatalf("a company is created whether or not its first administrator has an account: %d / %d", codeNew, codeOld)
	}
	if bodyNew["initial_admin"] != "requested" || bodyOld["initial_admin"] != "requested" ||
		strings.Join(keysOf(bodyNew), ",") != strings.Join(keysOf(bodyOld), ",") {
		t.Fatalf("the answer must not tell whether the e-mail had an account: %v / %v", bodyNew, bodyOld)
	}
	newCo, oldCo := uuid.MustParse(bodyNew["id"].(string)), uuid.MustParse(bodyOld["id"].(string))

	t.Run("no account: a pending tenant_admin invitation, prepared and e-mailed, in the operator's name", func(t *testing.T) {
		if w.count(`SELECT count(*) FROM membership_invitations i JOIN roles r ON r.id = i.role_id
		            WHERE i.tenant_id = $1 AND i.email = $2 AND r.key = 'tenant_admin' AND i.status = 'pending' AND i.created_by = $3 AND i.sent_at IS NOT NULL`,
			newCo, newEmail, op) != 1 {
			t.Fatal("no pending, sent tenant_admin invitation for the new company")
		}
		if w.count(`SELECT count(*) FROM memberships WHERE tenant_id = $1`, newCo) != 0 {
			t.Error("nobody is a member before accepting")
		}
		sent := api.sender.all()
		if len(sent) != 1 || sent[0].To != newEmail || sent[0].TemporaryPassword == "" || !strings.HasPrefix(sent[0].AcceptURL, "https://app.test/invite/") {
			t.Fatalf("exactly one e-mail with the link and the temporary password: %+v", sent)
		}
		if len(api.logins.prepared) != 1 || api.logins.prepared[0].Email != newEmail || api.logins.prepared[0].Password != sent[0].TemporaryPassword {
			t.Errorf("the sign-in account is prepared with the e-mailed password: %+v", api.logins.prepared)
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND actor_id = $2 AND action = 'membership.invitation.created'`, newCo, op) != 1 ||
			w.count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND actor_id = $2 AND action = 'platform.company.created' AND metadata->>'initial_admin' = 'invited'`, newCo, op) != 1 {
			t.Error("the invitation is audited under the operator")
		}
	})
	t.Run("an account: made administrator at once, no invitation, no e-mail", func(t *testing.T) {
		if w.count(`SELECT count(*) FROM memberships m JOIN roles r ON r.id = m.role_id WHERE m.tenant_id = $1 AND m.user_id = $2 AND r.key = 'tenant_admin' AND m.status = 'active'`, oldCo, existing) != 1 ||
			w.count(`SELECT count(*) FROM membership_invitations WHERE tenant_id = $1`, oldCo) != 0 {
			t.Error("an existing account is made tenant_admin directly")
		}
	})
	t.Run("the invitee accepts and administers that company, and only that one", func(t *testing.T) {
		invitee := w.verifiedPerson("invitee", newEmail)
		if code, body, _ := api.call("POST", "/api/v1/invitations/"+acceptToken(api.sender.all()[0].AcceptURL)+"/accept", invitee, nil, nil); code != 200 {
			t.Fatalf("accept: %d %s", code, body)
		}
		if w.count(`SELECT count(*) FROM memberships m JOIN roles r ON r.id = m.role_id WHERE m.tenant_id = $1 AND m.user_id = $2 AND r.key = 'tenant_admin' AND m.status = 'active'`, newCo, invitee) != 1 {
			t.Fatal("accepting made no tenant_admin")
		}
		if w.n(invitee, `SELECT count(*) FROM memberships WHERE tenant_id = $1`, newCo) == 0 {
			t.Error("the new administrator cannot read their own company's team")
		}
		if w.n(invitee, `SELECT count(*) FROM memberships WHERE tenant_id = $1`, oldCo) != 0 || w.n(invitee, `SELECT count(*) FROM conversations WHERE tenant_id = $1`, w.tenant["A"]) != 0 {
			t.Error("the new administrator reaches another company")
		}
		if code, _, _ := api.call("POST", "/api/v1/hubs/"+w.hub.String()+"/companies/"+newCo.String()+"/initial-admin", op, map[string]any{"email": "late@example.test"}, nil); code != 422 {
			t.Errorf("a company that has an administrator gets the next people from its own Team screen: %d", code)
		}
	})
	t.Run("sending again replaces the invitation: the old link is revoked, the new one works", func(t *testing.T) {
		third := "third-" + uuid.NewString()[:8] + "@example.test"
		code, body := api.createCompany(t, op, "Terceira Ltda", third, "first-admin-0003")
		if code != 201 {
			t.Fatal(code)
		}
		co := body["id"].(string)
		first := acceptToken(api.sender.all()[len(api.sender.all())-1].AcceptURL)
		code2, body2, _ := api.call("POST", "/api/v1/hubs/"+w.hub.String()+"/companies/"+co+"/initial-admin", op, map[string]any{"email": third}, nil)
		if code2 != 200 || !strings.Contains(body2, `"initial_admin":"requested"`) {
			t.Fatalf("send again: %d %s", code2, body2)
		}
		second := acceptToken(api.sender.all()[len(api.sender.all())-1].AcceptURL)
		if first == second || w.count(`SELECT count(*) FROM membership_invitations WHERE tenant_id = $1 AND status = 'pending'`, co) != 1 ||
			w.count(`SELECT count(*) FROM membership_invitations WHERE tenant_id = $1 AND status = 'revoked'`, co) != 1 {
			t.Fatal("the new invitation must replace the previous one")
		}
		person := w.verifiedPerson("third", third)
		if code, _, _ := api.call("POST", "/api/v1/invitations/"+first+"/accept", person, nil, nil); code != 409 {
			t.Errorf("the replaced link must not work: %d", code)
		}
		if code, _, _ := api.call("POST", "/api/v1/invitations/"+second+"/accept", person, nil, nil); code != 200 {
			t.Errorf("the new link works: %d", code)
		}
	})
	t.Run("only an operator who administers this hub, and only for its own companies", func(t *testing.T) {
		alice := w.hubAgent("alice")
		admin := w.operator("not-operator", true, false)
		for name, u := range map[string]uuid.UUID{"hub agent": alice, "hub admin without operator": admin} {
			if code, _, _ := api.call("POST", "/api/v1/hubs/"+w.hub.String()+"/companies/"+newCo.String()+"/initial-admin", u, map[string]any{"email": "x@example.test"}, nil); code != 404 {
				t.Errorf("%s: %d", name, code)
			}
		}
		otherHub, otherTenant := uuid.New(), uuid.New()
		w.exec(`INSERT INTO service_hubs (id, name) VALUES ($1, 'outro hub')`, otherHub)
		w.exec(`INSERT INTO tenants (id, legal_name, status) VALUES ($1, 'Empresa de outro hub', 'active')`, otherTenant)
		w.exec(`INSERT INTO hub_tenant_service_contracts (hub_id, tenant_id) VALUES ($1, $2)`, otherHub, otherTenant)
		before := w.count(`SELECT count(*) FROM membership_invitations`)
		if code, _, _ := api.call("POST", "/api/v1/hubs/"+w.hub.String()+"/companies/"+otherTenant.String()+"/initial-admin", op, map[string]any{"email": "x@example.test"}, nil); code != 404 {
			t.Errorf("a company of another hub: %d", code)
		}
		if w.count(`SELECT count(*) FROM membership_invitations`) != before {
			t.Error("a refused call wrote an invitation")
		}
		// migration 000222 opens the INSERT to the system session only: on their own session neither the operator nor the company's new
		// administrator can write an invitation into a company where they hold no membership.manage
		for name, u := range map[string]uuid.UUID{"operator": op, "admin of another company": existing} {
			err := platformdb.WithTenantSession(w.ctx, w.app, u, false, func(c context.Context) error {
				_, err := platformdb.QuerierFromContext(c, w.app).Exec(c, `INSERT INTO membership_invitations (tenant_id, email, role_id, token_hash, created_by, expires_at)
					SELECT $1, 'forged@example.test', id, md5(random()::text), $2, now() + interval '1 day' FROM roles WHERE key = 'tenant_admin' AND tenant_id IS NULL`, otherTenant, u)
				return err
			})
			if err == nil {
				t.Errorf("%s inserted an invitation into a company they do not administer", name)
			}
		}
	})
}
