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
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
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

func sentTo(api *adminAPI, email string) string {
	url := ""
	for _, m := range api.sender.all() {
		if strings.EqualFold(m.To, email) {
			url = m.AcceptURL
		}
	}
	return url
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
		var sent []tenancyadapters.InvitationMessage
		for _, m := range api.sender.all() {
			if m.To == newEmail {
				sent = append(sent, m)
			}
		}
		if len(sent) != 1 || sent[0].To != newEmail || sent[0].TemporaryPassword == "" || !strings.HasPrefix(sent[0].AcceptURL, "https://app.test/invite/") {
			t.Fatalf("exactly one e-mail with the link and the temporary password: %+v", sent)
		}
		if len(api.logins.prepared) != 2 || api.logins.prepared[0].Email != newEmail || api.logins.prepared[0].Password != sent[0].TemporaryPassword {
			t.Errorf("the sign-in account is prepared with the e-mailed password: %+v", api.logins.prepared)
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND actor_id = $2 AND action = 'membership.invitation.created'`, newCo, op) != 1 ||
			w.count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND actor_id = $2 AND action = 'platform.company.created' AND metadata->>'initial_admin' = 'invited'`, newCo, op) != 1 {
			t.Error("the invitation is audited under the operator")
		}
	})
	t.Run("an account: invited exactly like an unknown e-mail (no direct promotion, so no unverified e-mail is trusted and no timing oracle)", func(t *testing.T) {
		if w.count(`SELECT count(*) FROM memberships WHERE tenant_id = $1`, oldCo) != 0 {
			t.Error("an existing account is not made administrator before accepting an invitation")
		}
		if w.count(`SELECT count(*) FROM membership_invitations i JOIN roles r ON r.id = i.role_id
		            WHERE i.tenant_id = $1 AND lower(i.email) = lower($2) AND r.key = 'tenant_admin' AND i.status = 'pending' AND i.first_admin`, oldCo, existingEmail) != 1 {
			t.Error("an existing account gets the same first-administrator invitation")
		}
		if len(api.sender.all()) != 2 {
			t.Errorf("both e-mails are invited the same way: %d e-mails", len(api.sender.all()))
		}
		if w.count(`SELECT count(*) FROM audit_events WHERE tenant_id = $1 AND action = 'platform.company.created' AND metadata->>'initial_admin' = 'invited'`, oldCo) != 1 {
			t.Error("audited as invited")
		}
	})
	t.Run("an existing account whose e-mail the identity provider never verified cannot take the company", func(t *testing.T) {
		var tok string
		for _, m := range api.sender.all() {
			if strings.EqualFold(m.To, existingEmail) {
				tok = acceptToken(m.AcceptURL)
			}
		}
		if code, _, _ := api.call("POST", "/api/v1/invitations/"+tok+"/accept", existing, nil, nil); code != 403 {
			t.Errorf("accepting with an unverified e-mail: %d", code)
		}
		if w.count(`SELECT count(*) FROM memberships WHERE tenant_id = $1`, oldCo) != 0 {
			t.Error("an unverified e-mail became administrator")
		}
	})
	t.Run("the invitee accepts and administers that company, and only that one", func(t *testing.T) {
		invitee := w.verifiedPerson("invitee", newEmail)
		if code, body, _ := api.call("POST", "/api/v1/invitations/"+acceptToken(sentTo(api, newEmail))+"/accept", invitee, nil, nil); code != 200 {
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
		for name, u := range map[string]uuid.UUID{"operator": op, "an account with no membership.manage there": existing} {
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

// Codex HIGH: a company has ONE first-administrator invitation. Asking again for another e-mail revokes the pending one (whatever e-mail), and
// accepting re-checks, under the tenant-admins lock, that the company still has no administrator: Alice and Bob never both become tenant_admin.
func TestHubAdmin_FirstAdministratorIsOnePersonEvenWithTwoEmails(t *testing.T) {
	w := newWorld(t)
	api := newAdminAPI(t, w)
	op := w.operator("op", true, true)
	aliceEmail := "alice-" + uuid.NewString()[:8] + "@example.test"
	bobEmail := "bob-" + uuid.NewString()[:8] + "@example.test"
	code, body := api.createCompany(t, op, "Duas Pessoas Ltda", aliceEmail, "two-emails-0001")
	if code != 201 {
		t.Fatal(code)
	}
	co := body["id"].(string)
	aliceTok := acceptToken(api.sender.all()[len(api.sender.all())-1].AcceptURL)
	if code, b, _ := api.call("POST", "/api/v1/hubs/"+w.hub.String()+"/companies/"+co+"/initial-admin", op, map[string]any{"email": bobEmail}, nil); code != 200 {
		t.Fatalf("ask for Bob: %d %s", code, b)
	}
	bobTok := acceptToken(api.sender.all()[len(api.sender.all())-1].AcceptURL)
	if w.count(`SELECT count(*) FROM membership_invitations WHERE tenant_id = $1 AND status = 'pending'`, co) != 1 ||
		w.count(`SELECT count(*) FROM membership_invitations WHERE tenant_id = $1 AND status = 'pending' AND lower(email) = lower($2)`, co, bobEmail) != 1 {
		t.Fatal("asking for Bob must revoke Alice's pending first-administrator invitation")
	}
	alice := w.verifiedPerson("alice", aliceEmail)
	bob := w.verifiedPerson("bob", bobEmail)
	if code, _, _ := api.call("POST", "/api/v1/invitations/"+aliceTok+"/accept", alice, nil, nil); code != 409 {
		t.Errorf("Alice's replaced link: %d", code)
	}
	if code, b, _ := api.call("POST", "/api/v1/invitations/"+bobTok+"/accept", bob, nil, nil); code != 200 {
		t.Fatalf("Bob accepts: %d %s", code, b)
	}
	admins := `SELECT count(*) FROM memberships m JOIN roles r ON r.id = m.role_id WHERE m.tenant_id = $1 AND m.status = 'active' AND r.key = 'tenant_admin'`
	if w.count(admins, co) != 1 {
		t.Fatalf("exactly one administrator: %d", w.count(admins, co))
	}

	t.Run("a first-administrator invitation still pending when the company already has an administrator is refused and closed", func(t *testing.T) {
		// the pending-row race the lock closes: an old first-administrator invitation that survived (written here as the owner, as if
		// it had been issued before Bob's acceptance committed) must not make a second administrator
		carolEmail := "carol-" + uuid.NewString()[:8] + "@example.test"
		raw := "stale-" + uuid.NewString()
		w.exec(`UPDATE membership_invitations SET status = 'revoked', revoked_at = now() WHERE tenant_id = $1 AND status = 'pending'`, co)
		w.exec(`INSERT INTO membership_invitations (tenant_id, email, role_id, token_hash, temporary_password_hash, created_by, expires_at, first_admin)
		        SELECT $1, $2, id, encode(sha256($3::bytea), 'hex'), '', $4, now() + interval '1 day', true FROM roles WHERE key = 'tenant_admin' AND tenant_id IS NULL`,
			co, carolEmail, raw, op)
		carol := w.verifiedPerson("carol", carolEmail)
		if code, b, _ := api.call("POST", "/api/v1/invitations/"+raw+"/accept", carol, nil, nil); code != 409 {
			t.Errorf("a second first administrator: %d %s", code, b)
		}
		if w.count(admins, co) != 1 || w.count(`SELECT count(*) FROM memberships WHERE tenant_id = $1 AND user_id = $2`, co, carol) != 0 {
			t.Error("the stale invitation made another administrator")
		}
		if w.count(`SELECT count(*) FROM membership_invitations WHERE tenant_id = $1 AND lower(email) = lower($2) AND status = 'revoked'`, co, carolEmail) != 1 {
			t.Error("the refused invitation is closed")
		}
	})
	t.Run("the database keeps one pending first-administrator invitation per company", func(t *testing.T) {
		w.exec(`INSERT INTO membership_invitations (tenant_id, email, role_id, token_hash, created_by, expires_at, first_admin)
		        SELECT $1, 'd1@example.test', id, md5(random()::text), $2, now() + interval '1 day', true FROM roles WHERE key = 'tenant_admin' AND tenant_id IS NULL`, co, op)
		_, err := w.owner.Exec(w.ctx, `INSERT INTO membership_invitations (tenant_id, email, role_id, token_hash, created_by, expires_at, first_admin)
		        SELECT $1, 'd2@example.test', id, md5(random()::text), $2, now() + interval '1 day', true FROM roles WHERE key = 'tenant_admin' AND tenant_id IS NULL`, co, op)
		if err == nil {
			t.Error("two pending first-administrator invitations for one company")
		}
	})
	t.Run("the system session inserts only a first-administrator tenant_admin invitation made by a platform operator", func(t *testing.T) {
		other := w.tenant["B"]
		for name, sql := range map[string]string{
			"not first_admin": `INSERT INTO membership_invitations (tenant_id, email, role_id, token_hash, created_by, expires_at)
				SELECT $1, 'x1@example.test', id, md5(random()::text), $2, now() + interval '1 day' FROM roles WHERE key = 'tenant_admin' AND tenant_id IS NULL`,
			"another role": `INSERT INTO membership_invitations (tenant_id, email, role_id, token_hash, created_by, expires_at, first_admin)
				SELECT $1, 'x2@example.test', id, md5(random()::text), $2, now() + interval '1 day', true FROM roles WHERE key <> 'tenant_admin' AND tenant_id IS NULL LIMIT 1`,
		} {
			err := platformdb.WithTenantSession(w.ctx, w.app, uuid.Nil, true, func(c context.Context) error {
				_, err := platformdb.QuerierFromContext(c, w.app).Exec(c, sql, other, op)
				return err
			})
			if err == nil {
				t.Errorf("%s: the system session inserted it", name)
			}
		}
		err := platformdb.WithTenantSession(w.ctx, w.app, uuid.Nil, true, func(c context.Context) error {
			_, err := platformdb.QuerierFromContext(c, w.app).Exec(c, `INSERT INTO membership_invitations (tenant_id, email, role_id, token_hash, created_by, expires_at, first_admin)
				SELECT $1, 'x3@example.test', id, md5(random()::text), $2, now() + interval '1 day', true FROM roles WHERE key = 'tenant_admin' AND tenant_id IS NULL`, other, alice)
			return err
		})
		if err == nil {
			t.Error("created_by that is no platform operator: the system session inserted it")
		}
	})
}

// The first-administrator invitation keeps the rule the direct promotion had (one active account with this e-mail, no ADR-0039 "works in
// another instance" refusal): a person who already administers other companies (a K3G admin, say) takes a new one. What the direct
// promotion refused stays refused: an inactive account, or an e-mail shared by more than one active account.
func TestHubAdmin_FirstAdministratorMayAlreadyWorkElsewhere(t *testing.T) {
	w := newWorld(t)
	api := newAdminAPI(t, w)
	op := w.operator("op", true, true)
	admins := `SELECT count(*) FROM memberships m JOIN roles r ON r.id = m.role_id WHERE m.tenant_id = $1 AND m.user_id = $2 AND m.status = 'active' AND r.key = 'tenant_admin'`

	t.Run("a member of another company (and of the hub) accepts", func(t *testing.T) {
		email := "multi-" + uuid.NewString()[:8] + "@example.test"
		person := w.verifiedPerson("multi", email)
		w.exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) VALUES ($1, $2, $3, 'active')`, w.tenant["A"], person, w.role("tenant_admin"))
		w.exec(`INSERT INTO hub_memberships (hub_id, user_id, role_id) VALUES ($1, $2, $3)`, w.hub, person, w.roleHubAgent)
		code, body := api.createCompany(t, op, "Mais Uma Ltda", email, "elsewhere-0001")
		if code != 201 {
			t.Fatal(code)
		}
		co := body["id"].(string)
		if c, b, _ := api.call("POST", "/api/v1/invitations/"+acceptToken(sentTo(api, email))+"/accept", person, nil, nil); c != 200 {
			t.Fatalf("accept: %d %s", c, b)
		}
		if w.count(admins, co, person) != 1 || w.count(admins, w.tenant["A"], person) != 1 {
			t.Error("administrator of the new company, and still of the other one")
		}
	})
	t.Run("an inactive account is refused", func(t *testing.T) {
		email := "inactive-" + uuid.NewString()[:8] + "@example.test"
		person := w.verifiedPerson("inactive", email)
		code, body := api.createCompany(t, op, "Inativa Ltda", email, "elsewhere-0002")
		if code != 201 {
			t.Fatal(code)
		}
		w.exec(`UPDATE users SET status = 'inactive' WHERE id = $1`, person)
		if c, _, _ := api.call("POST", "/api/v1/invitations/"+acceptToken(sentTo(api, email))+"/accept", person, nil, nil); c < 400 {
			t.Errorf("an inactive account accepted: %d", c)
		}
		if w.count(`SELECT count(*) FROM memberships WHERE tenant_id = $1`, body["id"].(string)) != 0 {
			t.Error("an inactive account became administrator")
		}
	})
	t.Run("an e-mail shared by two active accounts is refused", func(t *testing.T) {
		email := "twin-" + uuid.NewString()[:8] + "@example.test"
		one := w.verifiedPerson("twin-1", email)
		w.verifiedPerson("twin-2", email)
		code, body := api.createCompany(t, op, "Gemeos Ltda", email, "elsewhere-0003")
		if code != 201 {
			t.Fatal(code)
		}
		if c, _, _ := api.call("POST", "/api/v1/invitations/"+acceptToken(sentTo(api, email))+"/accept", one, nil, nil); c < 400 {
			t.Errorf("an ambiguous e-mail accepted: %d", c)
		}
		if w.count(`SELECT count(*) FROM memberships WHERE tenant_id = $1`, body["id"].(string)) != 0 {
			t.Error("an ambiguous e-mail became administrator")
		}
	})
}

// Only the control plane writes a first-administrator invitation: an administrator of a company, on their own session, can invite people
// (000135) but cannot mark the invitation first_admin, which would skip the ADR-0039 check at acceptance.
func TestHubAdmin_OrdinaryInvitationCannotBeFirstAdmin(t *testing.T) {
	w := newWorld(t)
	admin := w.user("tenant-admin")
	w.exec(`INSERT INTO memberships (tenant_id, user_id, role_id, status) VALUES ($1, $2, $3, 'active')`, w.tenant["A"], admin, w.role("tenant_admin"))
	insert := func(firstAdmin bool) error {
		return platformdb.WithTenantSession(w.ctx, w.app, admin, false, func(c context.Context) error {
			_, err := platformdb.QuerierFromContext(c, w.app).Exec(c, `INSERT INTO membership_invitations (tenant_id, email, role_id, token_hash, created_by, expires_at, first_admin)
				SELECT $1, $3, id, md5(random()::text), $2, now() + interval '1 day', $4 FROM roles WHERE key = 'tenant_admin' AND tenant_id IS NULL`,
				w.tenant["A"], admin, uuid.NewString()[:8]+"@example.test", firstAdmin)
			return err
		})
	}
	if err := insert(false); err != nil {
		t.Fatalf("an ordinary invitation from the company's administrator: %v", err)
	}
	if insert(true) == nil {
		t.Error("the company's administrator wrote a first-administrator invitation")
	}
}
