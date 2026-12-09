"""Scenarios of docs/ops/KEYCLOAK-2FA.md against a DISPOSABLE Keycloak (and, with --omnira, the real OMNIRA API pointed at it).
Driven by scripts/test-keycloak-2fa.sh, which starts everything and removes it at the end. Prints one line per check; exit 1 on failure.

  keycloak  realm level: agent password only; administrator registers an authenticator at the first sign-in, then always gives the code;
            wrong code refused; SSO keeps amr; lost authenticator (admin removes it) -> registers again; logout of every session;
            agent opt-in (CONFIGURE_TOTP); password change (UPDATE_PASSWORD) with the code; rollback leaves nobody locked out
  omnira    the real API in enforce mode: agent signs in; administrator not yet in the group is put there and sent once through a fresh
            sign-in that registers the authenticator; next sign-in asks the code; a new administrator (pending invitation, temporary
            password) does update password + authenticator at the first access; action=password and action=totp; the platform
            operator deactivates a person (OMNIRA sessions revoked + Keycloak account off)
"""
import argparse
import importlib.util
import json
import os
import subprocess
import sys
import urllib.parse
import urllib.request
import uuid

spec = importlib.util.spec_from_file_location("kb", os.path.join(os.path.dirname(os.path.abspath(__file__)), "keycloak-2fa-browser.py"))
kb = importlib.util.module_from_spec(spec)
spec.loader.exec_module(kb)

ap = argparse.ArgumentParser()
ap.add_argument("--kc", required=True)  # http://localhost:PORT
ap.add_argument("--admin-user", required=True)
ap.add_argument("--admin-pw-file", required=True)
ap.add_argument("--client-secret-file", required=True)  # omnira-web
ap.add_argument("--configure", required=True)  # command prefix to run configure-2fa.sh (shell string)
ap.add_argument("--omnira", default="")  # http://127.0.0.1:APIPORT
ap.add_argument("--psql", default="")  # shell command prefix that runs SQL from stdin against the disposable OMNIRA DB (owner, fixtures)
args = ap.parse_args()
KC, REALM = args.kc.rstrip("/"), "omnira"
ISSUER = f"{KC}/realms/{REALM}"
CLIENT_SECRET = open(args.client_secret_file).read().strip()
FAILS = []


def check(name, ok, detail=""):
    print(("PASS " if ok else "FAIL ") + name + (f"  [{detail}]" if detail else ""), flush=True)
    if not ok:
        FAILS.append(name)


def admin_token():
    form = urllib.parse.urlencode({"grant_type": "password", "client_id": "admin-cli", "username": args.admin_user,
                                   "password": open(args.admin_pw_file).read().strip()}).encode()
    with urllib.request.urlopen(f"{KC}/realms/master/protocol/openid-connect/token", form, timeout=30) as r:
        return json.load(r)["access_token"]


def adm(method, path, body=None):
    req = urllib.request.Request(f"{KC}/admin/realms/{REALM}{path}", method=method,
                                 data=json.dumps(body).encode() if body is not None else None,
                                 headers={"Authorization": "Bearer " + admin_token(), "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=30) as r:
            raw = r.read()
            return r.status, (json.loads(raw) if raw else None), r.headers
    except urllib.error.HTTPError as e:
        return e.code, None, e.headers


def new_user(prefix, password, *, temporary=False, group=False):
    email = f"{prefix}-{uuid.uuid4().hex[:8]}@lab.test"
    st, _, h = adm("POST", "/users", {"username": email, "email": email, "emailVerified": True, "enabled": True, "firstName": prefix,
                                      "lastName": "Lab", "requiredActions": ["UPDATE_PASSWORD"] if temporary else [],
                                      "credentials": [{"type": "password", "value": password, "temporary": temporary}]})
    assert st == 201, st
    uid = h["Location"].rsplit("/", 1)[1]
    if group:
        join_group(uid)
    return email, uid


def group_id():
    _, gs, _ = adm("GET", "/groups?search=omnira-mfa-required&exact=true")
    return next(g["id"] for g in gs if g["name"] == "omnira-mfa-required")


def join_group(uid):
    st, _, _ = adm("PUT", f"/users/{uid}/groups/{group_id()}")
    assert st == 204, st


def in_group(uid):
    _, gs, _ = adm("GET", f"/users/{uid}/groups")
    return any(g["name"] == "omnira-mfa-required" for g in gs)


def otp_credentials(uid):
    _, cs, _ = adm("GET", f"/users/{uid}/credentials")
    return [c for c in cs if c["type"] == "otp"]


REDIRECT = "http://localhost:28080/api/v1/auth/oidc/callback"


def kc_sign_in(b, email, password, *, secret=None, new_password=None, kc_action=None, wrong_code=False, prompt=None):
    """Sign-in to the client omnira-web directly (no OMNIRA); exchanges the code and returns (result, id_token claims or None)."""
    q = {"response_type": "code", "client_id": "omnira-web", "redirect_uri": REDIRECT, "scope": "openid email profile", "state": "s",
         "nonce": "n"}
    if kc_action:
        q["kc_action"] = kc_action
    if prompt:
        q["prompt"] = prompt
    res = b.sign_in(f"{ISSUER}/protocol/openid-connect/auth?" + urllib.parse.urlencode(q), email, password, secret=secret,
                    new_password=new_password, stop_prefix=REDIRECT, wrong_code=wrong_code)
    if not res["final"]:
        return res, None
    code = urllib.parse.parse_qs(urllib.parse.urlparse(res["final"]).query).get("code", [""])[0]
    form = urllib.parse.urlencode({"grant_type": "authorization_code", "code": code, "redirect_uri": REDIRECT, "client_id": "omnira-web",
                                   "client_secret": CLIENT_SECRET}).encode()
    with urllib.request.urlopen(f"{ISSUER}/protocol/openid-connect/token", form, timeout=30) as r:
        res["id_token"] = json.load(r)["id_token"]
        return res, kb.jwt_claims(res["id_token"])


def configure(action):
    # the script is idempotent: on a loaded host kcadm itself can time out (unknown_error); run it again, as an operator would
    for attempt in range(3):
        out = subprocess.run(args.configure + " " + action, shell=True, capture_output=True, text=True)
        if out.returncode == 0:
            break
        print(f"  configure-2fa.sh {action} attempt {attempt + 1} failed: {(out.stdout + out.stderr).strip().splitlines()[-1:]}", flush=True)
    return out.returncode, out.stdout + out.stderr


def realm():
    return adm("GET", "")[1]


def configure_once(action):
    out = subprocess.run(args.configure + " " + action, shell=True, capture_output=True, text=True)
    return out.returncode, out.stdout + out.stderr


PREVIOUS_ATTR = "omnira2faPreviousBrowserFlow"
CUSTOM_FLOW = "lab-browser-custom"


def keycloak_scenarios():
    pw = "Lab1" + uuid.uuid4().hex[:10]
    # the realm runs a browser flow of its own before 2FA: rollback must give THAT one back, not the built-in "browser"
    if not any(f["alias"] == CUSTOM_FLOW for f in adm("GET", "/authentication/flows")[1]):
        st, _, _ = adm("POST", "/authentication/flows/browser/copy", {"newName": CUSTOM_FLOW})
        assert st == 201, st
    st, _, _ = adm("PUT", "", {"browserFlow": CUSTOM_FLOW})
    assert st == 204, st
    rc, out = configure("enforce")
    check("configure-2fa.sh enforce", rc == 0 and "browserFlow=omnira-browser-mfa" in out, out.strip().splitlines()[-1] if out.strip() else "")
    check("enforce recorded the browser flow it replaced", (realm().get("attributes") or {}).get(PREVIOUS_ATTR) == CUSTOM_FLOW,
          str((realm().get("attributes") or {}).get(PREVIOUS_ATTR)))

    agent, agent_id = new_user("agent", pw)
    res, claims = kc_sign_in(kb.Browser(), agent, pw)
    check("agent: password only", res["pages"] == ["login"] and claims and claims.get("amr") == ["pwd"], f"{res['pages']} amr={claims and claims.get('amr')}")

    admin, admin_id = new_user("admin", pw, group=True)
    b = kb.Browser()
    res, claims = kc_sign_in(b, admin, pw)
    secret = res["secret"]
    # registering (CONFIGURE_TOTP) is a required action, not the OTP step: Keycloak 25 does not put "otp" in amr for it
    check("admin first sign-in: registers the authenticator right there (amr pwd only)", res["pages"] == ["login", "configure-totp"]
          and secret and (claims or {}).get("amr") == ["pwd"], f"{res['pages']} amr={claims and claims.get('amr')}")
    check("admin: one OTP credential stored", len(otp_credentials(admin_id)) == 1)

    res, claims = kc_sign_in(kb.Browser(), admin, pw, secret=secret)
    check("admin next sign-in: password + code", res["pages"] == ["login", "otp"] and "otp" in (claims or {}).get("amr", []),
          f"{res['pages']} amr={claims and claims.get('amr')}")
    res, claims = kc_sign_in(kb.Browser(), admin, pw, secret=secret, wrong_code=True)
    check("admin: a wrong code is refused (then the right one works)", res["pages"] == ["login", "otp", "wrong-code-sent", "otp"] and claims,
          str(res["pages"]))
    res, _ = kc_sign_in(kb.Browser(), admin, "Wrong1password", secret=secret)
    check("admin: a wrong password never reaches the code", res["pages"] == ["login", "login-refused"], str(res["pages"]))

    res, claims = kc_sign_in(b, admin, pw, secret=secret)  # b's SSO session began with the registration: amr pwd only
    check("admin: SSO from a session that began without a code keeps amr pwd (OMNIRA enforce would ask a fresh sign-in)",
          res["pages"] == [] and (claims or {}).get("amr") == ["pwd"], f"{res['pages']} amr={claims and claims.get('amr')}")
    b = kb.Browser()
    kc_sign_in(b, admin, pw, secret=secret)  # a session that began with the code
    res, claims = kc_sign_in(b, admin, pw, secret=secret)  # same browser: SSO cookie
    check("admin: SSO sign-in without forms keeps amr pwd+otp (acr would be 0)", res["pages"] == [] and "otp" in (claims or {}).get("amr", [])
          and str((claims or {}).get("acr")) == "0", f"{res['pages']} amr={claims and claims.get('amr')} acr={claims and claims.get('acr')}")

    # lost authenticator: an administrator removes the credential (console > Users > Credentials > Delete, or this REST call)
    for c in otp_credentials(admin_id):
        st, _, _ = adm("DELETE", f"/users/{admin_id}/credentials/{c['id']}")
    check("lost authenticator: credential removed by an administrator", otp_credentials(admin_id) == [])
    st, _, _ = adm("POST", f"/users/{admin_id}/logout")
    check("logout of every Keycloak session of the person", st == 204, str(st))
    res, _ = kc_sign_in(b, admin, pw, secret=secret)
    check("after the logout the old browser must sign in again (no SSO)", res["pages"][:1] == ["login"], str(res["pages"]))
    check("after the loss: password, then a NEW authenticator is registered (no bypass)", res["pages"] == ["login", "configure-totp"]
          and res["secret"] and res["secret"] != secret, str(res["pages"]))
    secret = res["secret"]

    # password change (OMNIRA "Trocar senha" = kc_action UPDATE_PASSWORD) for an administrator: the code is still asked
    newpw = "Lab2" + uuid.uuid4().hex[:10]
    res, claims = kc_sign_in(kb.Browser(), admin, pw, secret=secret, new_password=newpw, kc_action="UPDATE_PASSWORD")
    check("admin password change: password + code + new password", res["pages"] == ["login", "otp", "update-password"] and claims,
          str(res["pages"]))
    res, claims = kc_sign_in(kb.Browser(), admin, newpw, secret=secret)
    check("admin: the new password + code work", res["pages"] == ["login", "otp"] and claims, str(res["pages"]))
    pw_admin = newpw

    # agent opt-in (OMNIRA action=totp = kc_action CONFIGURE_TOTP)
    res, claims = kc_sign_in(kb.Browser(), agent, pw, kc_action="CONFIGURE_TOTP")
    agent_secret = res["secret"]
    check("agent opt-in: registers an authenticator", res["pages"] == ["login", "configure-totp"] and agent_secret, str(res["pages"]))
    res, claims = kc_sign_in(kb.Browser(), agent, pw, secret=agent_secret)
    check("agent who opted in: code asked from then on", res["pages"] == ["login", "otp"] and "otp" in (claims or {}).get("amr", []),
          str(res["pages"]))

    # new administrator with a temporary password (what an invitation creates): first access = new password + authenticator
    newadmin, newadmin_id = new_user("newadmin", pw, temporary=True, group=True)
    res, claims = kc_sign_in(kb.Browser(), newadmin, pw, new_password=pw + "x")
    check("new administrator first access: login, authenticator, new password", sorted(res["pages"]) == sorted(["login", "configure-totp", "update-password"])
          and claims, str(res["pages"]))

    # rollback: nobody locked out; a group member who never registered signs in with the password alone
    late, late_id = new_user("late-admin", pw, group=True)
    rc, out = configure("rollback")
    check("configure-2fa.sh rollback gives back the recorded flow", rc == 0 and f"browserFlow={CUSTOM_FLOW}" in out
          and realm().get("browserFlow") == CUSTOM_FLOW, out.strip().splitlines()[-1] if out.strip() else "")
    res, claims = kc_sign_in(kb.Browser(), late, pw)
    check("after rollback: an administrator without an authenticator signs in with the password", res["pages"] == ["login"] and claims,
          str(res["pages"]))
    res, claims = kc_sign_in(kb.Browser(), admin, pw_admin, secret=secret)
    check("after rollback: who registered an authenticator still gives the code (built-in flow)", res["pages"] == ["login", "otp"],
          str(res["pages"]))
    rc, out = configure("enforce")
    check("configure-2fa.sh enforce again (idempotent)", rc == 0 and "browserFlow=omnira-browser-mfa" in out)
    # without the record, rollback refuses and changes nothing
    adm("PUT", "", {"attributes": {PREVIOUS_ATTR: ""}})
    rc, out = configure_once("rollback")
    check("rollback without the recorded flow: STOP, nothing changed", rc != 0 and "STOP" in out
          and realm().get("browserFlow") == "omnira-browser-mfa", out.strip().splitlines()[-1] if out.strip() else "")
    # a recorded flow that was deleted: same refusal
    adm("PUT", "", {"attributes": {PREVIOUS_ATTR: "lab-flow-that-was-deleted"}})
    rc, out = configure_once("rollback")
    check("rollback to a flow that no longer exists: STOP, nothing changed", rc != 0 and "STOP" in out
          and realm().get("browserFlow") == "omnira-browser-mfa", out.strip().splitlines()[-1] if out.strip() else "")
    adm("PUT", "", {"attributes": {PREVIOUS_ATTR: CUSTOM_FLOW}})


# ---------------------------------------------------------------- OMNIRA (real API) ----------------------------------------------------------------
def sql(statement):
    out = subprocess.run(args.psql, shell=True, input=statement, capture_output=True, text=True)
    if out.returncode != 0:
        raise RuntimeError(out.stderr)
    return out.stdout.strip()


def omnira_sign_in(b, email, password, *, secret=None, new_password=None, action=None, return_to=None):
    q = {}
    if action:
        q["action"] = action
    if return_to:
        q["return_to"] = return_to
    url = f"{args.omnira}/api/v1/auth/oidc/start" + ("?" + urllib.parse.urlencode(q) if q else "")
    # stop at the web application's /login (not running here): the API's callback is followed, the post-login page is not. A refused
    # callback lands there too: the session check that follows tells them apart.
    return b.sign_in(url, email, password, secret=secret, new_password=new_password, stop_prefix=f"{args.omnira}/login")


def omnira_session(b):
    st, _, body, _ = b.request(f"{args.omnira}/api/v1/auth/session")
    return st, body


def omnira_scenarios():
    pw = "Lab3" + uuid.uuid4().hex[:10]
    tenant = str(uuid.uuid4())
    sql(f"INSERT INTO tenants(id,legal_name,status) VALUES('{tenant}','Lab 2FA','active');")

    def membership(email, role):
        sql(f"""INSERT INTO memberships(tenant_id,user_id,role_id,status)
                SELECT '{tenant}', u.id, r.id, 'active' FROM users u, roles r WHERE lower(u.email)=lower('{email}') AND r.key='{role}' AND r.tenant_id IS NULL;""")

    # agent: password only, session works
    agent, agent_id = new_user("o-agent", pw)
    b = kb.Browser()
    res = omnira_sign_in(b, agent, pw)
    membership(agent, "tenant_agent")
    st, body = omnira_session(b)
    check("OMNIRA agent: signs in with the password, session works", res["pages"] == ["login"] and st == 200, f"{res['pages']} session={st}")
    check("OMNIRA agent: not put in the 2FA group", not in_group(agent_id))

    # existing administrator, not in the group, no authenticator: first sign-in -> group + fresh sign-in that registers it
    admin, admin_id = new_user("o-admin", pw)
    b0 = kb.Browser()
    omnira_sign_in(b0, admin, pw)  # creates the OMNIRA user (agent-level so far)
    membership(admin, "tenant_admin")
    b = kb.Browser()
    res = omnira_sign_in(b, admin, pw)
    st, _ = omnira_session(b)
    secret = res["secret"]
    norm = [("login" if p == "relogin" else p) for p in res["pages"]]
    check("OMNIRA admin (enforce): put in the group, a fresh sign-in registers the authenticator, a second one takes its code",
          norm == ["login", "login", "configure-totp", "login", "otp"], str(res["pages"]))
    check("OMNIRA admin: session after the code", st == 200 and in_group(admin_id), f"session={st}")
    b = kb.Browser()
    res = omnira_sign_in(b, admin, pw, secret=secret)
    st, _ = omnira_session(b)
    check("OMNIRA admin next sign-in: password + code", res["pages"] == ["login", "otp"] and st == 200, f"{res['pages']} session={st}")

    # the old session without the code (made before the promotion) still exists until it ends: logout of every OMNIRA session = deactivate
    st, _ = omnira_session(b0)
    check("session from before the promotion is still open (known gap, ends at its lifetime or by revocation)", st == 200, str(st))

    # Bearer: a Keycloak ID token (audience omnira-web) presented to the API. The same rule as the callback.
    def bearer_me(token):
        req = urllib.request.Request(f"{args.omnira}/api/v1/me", headers={"Authorization": "Bearer " + token})
        try:
            with urllib.request.urlopen(req, timeout=30) as r:
                return r.status, r.read().decode()
        except urllib.error.HTTPError as e:
            return e.code, e.read().decode()

    bagent, _ = new_user("o-bearer", pw)
    omnira_sign_in(kb.Browser(), bagent, pw)
    membership(bagent, "tenant_agent")
    res, claims = kc_sign_in(kb.Browser(), bagent, pw)
    st, body = bearer_me(res["id_token"])
    check("OMNIRA Bearer: agent token without a code is accepted", st == 200 and claims.get("amr") == ["pwd"], f"{st} amr={claims.get('amr')}")
    sql(f"""UPDATE memberships SET role_id=(SELECT id FROM roles WHERE key='tenant_admin' AND tenant_id IS NULL)
            WHERE tenant_id='{tenant}' AND user_id=(SELECT id FROM users WHERE lower(email)=lower('{bagent}'));""")  # promoted, token in hand
    st, body = bearer_me(res["id_token"])
    check("OMNIRA Bearer: the same token after a promotion to administrator is refused (403 admin_mfa_required)",
          st == 403 and "admin_mfa_required" in body, f"{st} {body[:120]}")
    res, claims = kc_sign_in(kb.Browser(), admin, pw, secret=secret)
    st, body = bearer_me(res["id_token"])
    check("OMNIRA Bearer: administrator token with the code is accepted", st == 200 and "otp" in (claims.get("amr") or []),
          f"{st} amr={claims.get('amr')}")

    # new administrator: pending invitation + temporary password (what the invitation prepares at Keycloak)
    newadmin, newadmin_id = new_user("o-newadmin", pw, temporary=True)
    creator = sql(f"SELECT u.id FROM users u WHERE lower(u.email)=lower('{admin}');")
    sql(f"""INSERT INTO membership_invitations(tenant_id,email,role_id,token_hash,status,created_by,expires_at)
            SELECT '{tenant}', '{newadmin}', r.id, md5(random()::text), 'pending', '{creator}', now() + interval '72 hours'
            FROM roles r WHERE r.key='tenant_admin' AND r.tenant_id IS NULL;""")
    b = kb.Browser()
    newpw = pw + "N"
    res = omnira_sign_in(b, newadmin, pw, new_password=newpw)
    st, _ = omnira_session(b)
    norm = [("login" if p == "relogin" else p) for p in res["pages"]]
    check("OMNIRA new administrator (pending invitation): new password, then fresh sign-ins that register the authenticator and take its code",
          norm == ["login", "update-password", "login", "configure-totp", "login", "otp"] and in_group(newadmin_id), str(res["pages"]))
    # session answers 403 here (no membership yet: the invitation is accepted on /invite/<token>), but the sign-in completed
    check("OMNIRA new administrator: signed in (session cookie set; accepting the invitation is the next screen)", st in (200, 403), str(st))

    # action=password (Trocar senha) for an administrator, and action=totp opt-in for the agent
    b = kb.Browser()
    res = omnira_sign_in(b, admin, pw, secret=secret, new_password=pw + "P", action="password")
    st, _ = omnira_session(b)
    check("OMNIRA action=password (administrator): password + code + new password", res["pages"] == ["login", "otp", "update-password"] and st == 200,
          f"{res['pages']} session={st}")
    pw_admin = pw + "P"
    b = kb.Browser()
    res = omnira_sign_in(b, agent, pw, action="totp")
    agent_secret = res["secret"]
    check("OMNIRA action=totp (agent opt-in)", res["pages"] == ["login", "configure-totp"] and agent_secret, str(res["pages"]))
    b = kb.Browser()
    res = omnira_sign_in(b, agent, pw, secret=agent_secret)
    check("OMNIRA agent who opted in: code asked", res["pages"] == ["login", "otp"], str(res["pages"]))

    # platform operator deactivates the agent: every OMNIRA session revoked and the Keycloak account off
    sql(f"INSERT INTO platform_operators(user_id,granted_by) SELECT id,'lab' FROM users WHERE lower(email)=lower('{admin}');")
    ops = kb.Browser()
    omnira_sign_in(ops, admin, pw_admin, secret=secret)
    agent_b = kb.Browser()
    omnira_sign_in(agent_b, agent, pw, secret=agent_secret)
    check("agent session open before the deactivation", omnira_session(agent_b)[0] == 200)
    req = urllib.request.Request(f"{args.omnira}/api/v1/platform/people/deactivate", method="POST", data=json.dumps({"email": agent}).encode(),
                                 headers={"Content-Type": "application/json", "Origin": "http://localhost:3000"})
    try:
        with ops.opener.open(req, timeout=30) as r:
            st, body = r.status, r.read().decode()
    except urllib.error.HTTPError as e:
        st, body = e.code, e.read().decode()
    check("platform operator deactivates the agent", st == 200 and '"sign_in":"disabled"' in body.replace(" ", ""), f"{st} {body[:200]}")
    check("the agent's OMNIRA session is revoked at once", omnira_session(agent_b)[0] == 401)
    res = omnira_sign_in(kb.Browser(), agent, pw, secret=agent_secret)
    check("the agent can no longer sign in at Keycloak", res["final"] is None or "login" not in res["pages"][-1:], str(res["pages"]))


# ------------------------------------------------- break-glass (docs/ops/KEYCLOAK-2FA.md) -------------------------------------------------
def master(method, path, body=None):
    req = urllib.request.Request(f"{KC}/admin/realms/master{path}", method=method, data=json.dumps(body).encode() if body is not None else None,
                                 headers={"Authorization": "Bearer " + admin_token(), "Content-Type": "application/json"})
    try:
        with urllib.request.urlopen(req, timeout=30) as r:
            raw = r.read()
            return r.status, (json.loads(raw) if raw else None), r.headers
    except urllib.error.HTTPError as e:
        return e.code, None, e.headers


def master_grant(user, password):
    form = urllib.parse.urlencode({"grant_type": "password", "client_id": "admin-cli", "username": user, "password": password}).encode()
    try:
        with urllib.request.urlopen(f"{KC}/realms/master/protocol/openid-connect/token", form, timeout=30) as r:
            return r.status
    except urllib.error.HTTPError as e:
        return e.code


def break_glass_scenario():
    """The emergency account exists DISABLED; enable -> use -> disable + rotate, every step in the master realm's events."""
    st, _, _ = master("PUT", "", {"eventsEnabled": True, "eventsExpiration": 7776000, "adminEventsEnabled": True,
                                  "adminEventsDetailsEnabled": True,
                                  "enabledEventTypes": ["LOGIN", "LOGIN_ERROR", "CODE_TO_TOKEN", "LOGOUT", "UPDATE_TOTP", "REMOVE_TOTP",
                                                        "UPDATE_PASSWORD", "RESET_PASSWORD"]})
    check("master realm: login and admin events on", st == 204, str(st))
    name, pw1, pw2 = "breakglass-lab-" + uuid.uuid4().hex[:6], "Bg1" + uuid.uuid4().hex, "Bg2" + uuid.uuid4().hex
    st, _, h = master("POST", "/users", {"username": name, "enabled": False, "credentials": [{"type": "password", "value": pw1, "temporary": False}]})
    assert st == 201, st
    uid = h["Location"].rsplit("/", 1)[1]
    _, role, _ = master("GET", "/roles/admin")
    master("POST", f"/users/{uid}/role-mappings/realm", [role])
    check("break-glass created disabled: its password opens nothing", master_grant(name, pw1) in (400, 401))
    master("PUT", f"/users/{uid}", {"enabled": True})
    check("break-glass enabled: it works", master_grant(name, pw1) == 200)
    master("PUT", f"/users/{uid}", {"enabled": False})
    master("PUT", f"/users/{uid}/reset-password", {"type": "password", "value": pw2, "temporary": False})
    check("break-glass disabled and rotated: neither the old nor the new password opens anything",
          master_grant(name, pw1) in (400, 401) and master_grant(name, pw2) in (400, 401))
    _, events, _ = master("GET", f"/events?user={uid}&max=50")
    types = sorted({e["type"] for e in events or []})
    check("login events of the break-glass account recorded (LOGIN, LOGIN_ERROR)", {"LOGIN", "LOGIN_ERROR"} <= set(types), str(types))
    _, admin_events, _ = master("GET", "/admin-events?max=200")
    mine = [e for e in admin_events or [] if e.get("resourcePath", "").startswith(f"users/{uid}")]
    ops = sorted({(e["operationType"], e["resourcePath"].replace(uid, "<id>")) for e in mine})
    check("admin events: creation, enabling/disabling and password reset of the account recorded",
          ("CREATE", "users/<id>") in ops and ("UPDATE", "users/<id>") in ops and ("ACTION", "users/<id>/reset-password") in ops, str(ops))
    master("DELETE", f"/users/{uid}")


keycloak_scenarios()
break_glass_scenario()
if args.omnira:
    omnira_scenarios()
print(f"\n{'FAILED: ' + ', '.join(FAILS) if FAILS else 'ALL PASS'}")
sys.exit(1 if FAILS else 0)
