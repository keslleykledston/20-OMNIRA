#!/usr/bin/env bash
# Two-step verification (TOTP) for the OMNIRA realm - docs/ops/KEYCLOAK-2FA.md. Idempotent; run it again at will.
#
#   configure-2fa.sh status    what is there now (changes nothing)
#   configure-2fa.sh prepare   creates what 2FA needs WITHOUT changing anyone's sign-in:
#                                realm role + group omnira-mfa-required (the group carries the role; OMNIRA puts administrators in it),
#                                required action CONFIGURE_TOTP enabled, TOTP policy (6 digits, 30 s, SHA1: every authenticator app),
#                                the flow omnira-browser-mfa (NOT bound), the AMR claim ("pwd", "otp") on the client omnira-web and,
#                                when it exists, on the app client omnira-mobile (OMNIRA checks amr on both)
#   configure-2fa.sh enforce   records the realm's current browser flow (realm attribute omnira2faPreviousBrowserFlow), then binds
#                                omnira-browser-mfa as the realm's browser flow (after prepare). From the next sign-in:
#                                members of omnira-mfa-required: password + code; without an authenticator yet, they register one
#                                right there (CONFIGURE_TOTP) - nobody is locked out, the password still opens the way to the setup;
#                                everybody else: password, plus a code only if they chose to register an authenticator
#   configure-2fa.sh rollback  binds again the browser flow enforce recorded (sign-in as before; registered authenticators are kept).
#                                STOPS, changing nothing, when that record is missing or names a flow that no longer exists
#
# Before prepare/enforce/rollback a partial export of the realm (roles, groups, clients, flows; no users, no secrets in clear text
# beyond what Keycloak masks) goes to $KEYCLOAK_BACKUP_DIR. Users and credentials are backed up with the Keycloak database (pg_dump),
# see the doc. The master admin password is read from its 0600 file through stdin (never on a command line); kcadm keeps short-lived
# tokens in a file inside the container, removed at exit.
#
# Environment: KEYCLOAK_CONTAINER (omnira-keycloak), KEYCLOAK_INTERNAL_URL (http://localhost:8888, as seen inside the container),
# KEYCLOAK_ADMIN_PW_FILE (~/.config/omnira/keycloak-master-admin.pw), KEYCLOAK_ADMIN_USER (default: $KEYCLOAK_ADMIN of the container),
# KEYCLOAK_REALM (omnira), KEYCLOAK_BACKUP_DIR (./backups/keycloak), OMNIRA_WEB_CLIENT (omnira-web), OMNIRA_MOBILE_CLIENT (omnira-mobile).
set -euo pipefail
ACTION=${1:-status}
case "$ACTION" in status|prepare|enforce|rollback) ;; *) echo "usage: $0 status|prepare|enforce|rollback" >&2; exit 2;; esac
ROOT=$(cd "$(dirname "$0")/../.." && pwd)
PW_FILE=${KEYCLOAK_ADMIN_PW_FILE:-$HOME/.config/omnira/keycloak-master-admin.pw}
KC=${KEYCLOAK_CONTAINER:-omnira-keycloak}
KC_URL=${KEYCLOAK_INTERNAL_URL:-http://localhost:8888}
REALM=${KEYCLOAK_REALM:-omnira}
BACKUP_DIR=${KEYCLOAK_BACKUP_DIR:-$ROOT/backups/keycloak}
WEB_CLIENT=${OMNIRA_WEB_CLIENT:-omnira-web}
MOBILE_CLIENT=${OMNIRA_MOBILE_CLIENT:-omnira-mobile}
CFG=/tmp/kc-2fa-$$.cfg
cleanup() { docker exec "$KC" rm -f "$CFG" >/dev/null 2>&1 || true; }
trap cleanup EXIT

[ -r "$PW_FILE" ] || { echo "STOP: master admin password file $PW_FILE not readable"; exit 1; }
docker exec -i -e ADMIN_USER="${KEYCLOAK_ADMIN_USER:-}" "$KC" sh -c 'read -r P; KC_CLI_PASSWORD="$P" /opt/keycloak/bin/kcadm.sh config credentials --server '"$KC_URL"' --realm master --user "${ADMIN_USER:-$KEYCLOAK_ADMIN}" --config '"$CFG"' >/dev/null' \
  < "$PW_FILE"

if [ "$ACTION" != status ]; then
  mkdir -p "$BACKUP_DIR"
  BACKUP="$BACKUP_DIR/realm-$REALM-before-2fa-$ACTION-$(date -u +%Y%m%dT%H%M%SZ).json"
  ( umask 077; docker exec "$KC" /opt/keycloak/bin/kcadm.sh create "realms/$REALM/partial-export?exportGroupsAndRoles=true&exportClients=true" \
      -r "$REALM" --config "$CFG" -o > "$BACKUP" )
  echo "realm backup (partial export, no users): $BACKUP"
fi

python3 - "$KC" "$CFG" "$REALM" "$WEB_CLIENT" "$ACTION" "$MOBILE_CLIENT" <<'PY'
import json, subprocess, sys

container, cfg, realm, web_client, action, mobile_client = sys.argv[1:7]
PREVIOUS = "omnira2faPreviousBrowserFlow"  # realm attribute: the browser flow enforce replaced, what rollback binds again
ROLE = GROUP = "omnira-mfa-required"
FLOW = "omnira-browser-mfa"
FORMS, REQUIRED_SUB, OPTIONAL_SUB = "omnira-mfa-forms", "omnira-mfa-admins", "omnira-mfa-optional"


def kc(*args, body=None):
    cmd = ["docker", "exec", "-i", container, "/opt/keycloak/bin/kcadm.sh", *args, "-r", realm, "--config", cfg]
    if body is not None:
        cmd += ["-f", "-"]
    for attempt in range(3):
        res = subprocess.run(cmd, input=json.dumps(body) if body is not None else None, capture_output=True, text=True)
        # the master admin token lives 60 s; on a slow host it can expire between kcadm's own check and the server: kcadm refreshes it
        # on the next call. Only a 401 is retried (every write here is idempotent or checked first).
        if res.returncode == 0 or "401 Unauthorized" not in res.stderr + res.stdout:
            break
    if res.returncode != 0:
        print("STOP: kcadm " + " ".join(args[:2]) + " failed: " + (res.stderr.strip() or res.stdout.strip())[:400])
        sys.exit(1)
    return res.stdout


def get(path):
    out = kc("get", path)
    return json.loads(out) if out.strip() else None


def create(path, body, want_id=False):
    out = kc("create", path, *(["-i"] if want_id else []), body=body)
    return out.strip()


def update(path, body):
    kc("update", path, body=body)


def stop(msg):
    print("STOP: " + msg)
    sys.exit(1)


# ---- what the flow must look like (level, provider or sub-flow alias, requirement, condition config) ----
EXPECTED = [
    (0, "auth-cookie", "ALTERNATIVE", None),
    (0, "identity-provider-redirector", "ALTERNATIVE", None),
    (0, "flow:" + FORMS, "ALTERNATIVE", None),
    (1, "auth-username-password-form", "REQUIRED", None),
    (1, "flow:" + REQUIRED_SUB, "CONDITIONAL", None),
    (2, "conditional-user-role", "REQUIRED", {"condUserRole": ROLE, "negate": "false"}),
    (2, "auth-otp-form", "REQUIRED", None),
    (1, "flow:" + OPTIONAL_SUB, "CONDITIONAL", None),
    (2, "conditional-user-role", "REQUIRED", {"condUserRole": ROLE, "negate": "true"}),
    (2, "conditional-user-configured", "REQUIRED", None),
    (2, "auth-otp-form", "REQUIRED", None),
]
AMR = {"auth-username-password-form": "pwd", "auth-otp-form": "otp"}
# How long a step counts in amr after it was done. Keycloak 25 treats a missing/0 max age as "only in this very second", which drops
# "pwd" (and "otp" on a slower sign-in) from the token: use the realm's SSO maximum, the life of the Keycloak session (set below).
AMR_MAX_AGE_DEFAULT = 36000


def flow_exists(alias):
    return any(f["alias"] == alias for f in get("authentication/flows"))


def executions():
    return get(f"authentication/flows/{FLOW}/executions")


def signature():
    out = []
    for e in executions():
        name = "flow:" + e["displayName"] if e.get("authenticationFlow") else e.get("providerId")
        conf = None
        if e.get("providerId") == "conditional-user-role":
            c = get(f"authentication/config/{e['authenticationConfig']}") if e.get("authenticationConfig") else {}
            conf = {k: (c or {}).get("config", {}).get(k) for k in ("condUserRole", "negate")}
        out.append((e["level"], name, e["requirement"], conf))
    return out


def set_requirement(exec_id, requirement):
    for e in executions():
        if e["id"] == exec_id:
            e["requirement"] = requirement
            update(f"authentication/flows/{FLOW}/executions", e)
            return
    stop("execution vanished while building the flow")


def add_execution(parent, provider, requirement, config=None, alias=None):
    create(f"authentication/flows/{parent}/executions/execution", {"provider": provider})
    new = [e for e in get(f"authentication/flows/{parent}/executions") if e["level"] == 0 and e.get("providerId") == provider][-1]
    set_requirement(new["id"], requirement)
    if config is not None:
        create(f"authentication/executions/{new['id']}/config", {"alias": alias, "config": config})


def add_subflow(parent, alias, requirement, description):
    create(f"authentication/flows/{parent}/executions/flow",
           {"alias": alias, "type": "basic-flow", "provider": "registration-page-form", "description": description})
    new = [e for e in get(f"authentication/flows/{parent}/executions") if e["level"] == 0 and e.get("displayName") == alias][-1]
    set_requirement(new["id"], requirement)


def amr_max_age():
    return str(get(f"realms/{realm}").get("ssoSessionMaxLifespan") or AMR_MAX_AGE_DEFAULT)


def amr_config(ref):
    return {"default.reference.value": ref, "default.reference.maxAge": amr_max_age()}


def ensure_amr_configs():
    """The pwd/otp steps carry their amr reference and max age (also fixes a flow built by an older version of this script)."""
    for e in executions():
        ref = AMR.get(e.get("providerId"))
        if not ref:
            continue
        want = amr_config(ref)
        if not e.get("authenticationConfig"):
            create(f"authentication/executions/{e['id']}/config", {"alias": f"omnira-mfa-amr-{ref}-{e['id'][:8]}", "config": want})
            print(f"amr reference {ref}: added")
            continue
        c = get(f"authentication/config/{e['authenticationConfig']}")
        if any(c.get("config", {}).get(k) != v for k, v in want.items()):
            c.setdefault("config", {}).update(want)
            update(f"authentication/config/{c['id']}", c)
            print(f"amr reference {ref}: max age {want['default.reference.maxAge']} s")


def build_flow():
    for alias in (FORMS, REQUIRED_SUB, OPTIONAL_SUB):
        if flow_exists(alias):
            stop(f"a flow named {alias} exists outside {FLOW}; remove it in the console first")
    create("authentication/flows", {"alias": FLOW, "providerId": "basic-flow", "topLevel": True, "builtIn": False,
                                    "description": "OMNIRA: browser sign-in; code (TOTP) required for omnira-mfa-required, optional for others"})
    add_execution(FLOW, "auth-cookie", "ALTERNATIVE")
    add_execution(FLOW, "identity-provider-redirector", "ALTERNATIVE")
    add_subflow(FLOW, FORMS, "ALTERNATIVE", "username, password and the second step")
    add_execution(FORMS, "auth-username-password-form", "REQUIRED", amr_config("pwd"), "omnira-mfa-amr-pwd")
    add_subflow(FORMS, REQUIRED_SUB, "CONDITIONAL", "administrators: code always (registers one on first use)")
    add_execution(REQUIRED_SUB, "conditional-user-role", "REQUIRED", {"condUserRole": ROLE, "negate": "false"}, "omnira-mfa-is-admin")
    add_execution(REQUIRED_SUB, "auth-otp-form", "REQUIRED", amr_config("otp"), "omnira-mfa-amr-otp-admin")
    add_subflow(FORMS, OPTIONAL_SUB, "CONDITIONAL", "everybody else: code only when they registered one")
    add_execution(OPTIONAL_SUB, "conditional-user-role", "REQUIRED", {"condUserRole": ROLE, "negate": "true"}, "omnira-mfa-not-admin")
    add_execution(OPTIONAL_SUB, "conditional-user-configured", "REQUIRED")
    add_execution(OPTIONAL_SUB, "auth-otp-form", "REQUIRED", amr_config("otp"), "omnira-mfa-amr-otp-optional")


def ensure_role_and_group():
    if not any(r["name"] == ROLE for r in get("roles")):
        create("roles", {"name": ROLE, "description": "OMNIRA: sign-in requires a code (TOTP). Given through the group omnira-mfa-required."})
        print(f"realm role {ROLE}: created")
    role = next(r for r in get("roles") if r["name"] == ROLE)
    group = next((g for g in get(f"groups?search={GROUP}&exact=true") or [] if g["name"] == GROUP), None)
    if group is None:
        gid = create("groups", {"name": GROUP, "attributes": {"omnira_managed": ["true"]}}, want_id=True)
        print(f"group {GROUP}: created")
    else:
        gid = group["id"]
    if not any(r["id"] == role["id"] for r in get(f"groups/{gid}/role-mappings/realm") or []):
        create(f"groups/{gid}/role-mappings/realm", [role])
        print(f"group {GROUP}: carries role {ROLE}")
    return gid


def ensure_totp():
    ra = get("authentication/required-actions/CONFIGURE_TOTP")
    if not ra.get("enabled"):
        ra["enabled"] = True
        update("authentication/required-actions/CONFIGURE_TOTP", ra)
        print("required action CONFIGURE_TOTP: enabled")
    r = get(f"realms/{realm}")
    want = {"otpPolicyType": "totp", "otpPolicyAlgorithm": "HmacSHA1", "otpPolicyDigits": 6, "otpPolicyPeriod": 30, "otpPolicyLookAheadWindow": 1}
    diff = {k: v for k, v in want.items() if r.get(k) != v}
    if diff:
        update(f"realms/{realm}", diff)
        print("TOTP policy set: " + ", ".join(f"{k}={v}" for k, v in diff.items()))


def ensure_amr():
    for client, required in ((web_client, True), (mobile_client, False)):
        clients = get(f"clients?clientId={client}")
        if not clients:
            if required:
                stop(f"client {client} not found")
            print(f"client {client}: not in the realm (app sign-in not configured) - skipped")
            continue
        cid = clients[0]["id"]
        if not any(m.get("protocolMapper") == "oidc-amr-mapper" for m in get(f"clients/{cid}/protocol-mappers/models") or []):
            create(f"clients/{cid}/protocol-mappers/models", {"name": "amr", "protocol": "openid-connect", "protocolMapper": "oidc-amr-mapper",
                   "config": {"id.token.claim": "true", "access.token.claim": "true", "introspection.token.claim": "true"}})
            print(f"client {client}: amr claim added")


def status():
    r = get(f"realms/{realm}")
    role = any(x["name"] == ROLE for x in get("roles"))
    group = next((g for g in get(f"groups?search={GROUP}&exact=true") or [] if g["name"] == GROUP), None)
    members = len(get(f"groups/{group['id']}/members?briefRepresentation=true&max=1000") or []) if group else 0
    fl = flow_exists(FLOW)
    ok = fl and signature() == EXPECTED
    print(f"realm={realm} browserFlow={r.get('browserFlow')} role={role} group={bool(group)} members={members} "
          f"flow={'ok' if ok else ('DIFFERS' if fl else 'missing')} totp={r.get('otpPolicyType')}/{r.get('otpPolicyDigits')}/{r.get('otpPolicyPeriod')}s "
          f"configure_totp={get('authentication/required-actions/CONFIGURE_TOTP').get('enabled')}")
    return r, ok


if action == "status":
    status()
    sys.exit(0)

def previous_flow():
    return ((get(f"realms/{realm}").get("attributes") or {}).get(PREVIOUS) or "").strip()


if action == "rollback":
    current = get(f"realms/{realm}").get("browserFlow")
    if current != FLOW:
        print(f"browser flow: {current} - 2FA flow not bound, nothing to roll back")
        status()
        sys.exit(0)
    prev = previous_flow()
    if not prev or prev == FLOW:
        stop(f"no record of the browser flow enforce replaced (realm attribute {PREVIOUS}); nothing changed. Check the realm backup "
             f"taken before enforce (field browserFlow) and bind it by hand: kcadm.sh update realms/{realm} -s browserFlow=<flow>")
    if not flow_exists(prev):
        stop(f"the recorded browser flow {prev!r} no longer exists; nothing changed. Bind one by hand: "
             f"kcadm.sh update realms/{realm} -s browserFlow=<flow>")
    update(f"realms/{realm}", {"browserFlow": prev})
    update(f"realms/{realm}", {"attributes": {PREVIOUS: ""}})
    print(f"browser flow: {prev} again (2FA no longer asked; registered authenticators kept)")
    status()
    sys.exit(0)

# prepare (and enforce, which prepares first)
ensure_role_and_group()
ensure_totp()
ensure_amr()
if flow_exists(FLOW) and signature() != EXPECTED and get(f"realms/{realm}").get("browserFlow") != FLOW:
    # not in use (a run that stopped half way, or an older shape): nobody signs in through it, so it is rebuilt
    fid = next(f["id"] for f in get("authentication/flows") if f["alias"] == FLOW)
    kc("delete", f"authentication/flows/{fid}")
    print(f"flow {FLOW}: unused and incomplete/different - removed to be rebuilt")
if not flow_exists(FLOW):
    build_flow()
    print(f"flow {FLOW}: created (not bound)")
if signature() != EXPECTED:
    stop(f"flow {FLOW} is the realm's browser flow and differs from what this script builds; run rollback, then prepare again\n"
         + json.dumps(signature(), indent=1))
ensure_amr_configs()
print(f"flow {FLOW}: structure ok")
if action == "enforce":
    current = get(f"realms/{realm}").get("browserFlow")
    if current != FLOW:
        # recorded FIRST, and read back: without it rollback would not know what to bind again
        update(f"realms/{realm}", {"attributes": {PREVIOUS: current}})
        if previous_flow() != current:
            stop(f"could not record the current browser flow {current!r} in realm attribute {PREVIOUS}; nothing bound")
        print(f"previous browser flow recorded: {current} (realm attribute {PREVIOUS})")
        update(f"realms/{realm}", {"browserFlow": FLOW})
        print(f"browser flow: {FLOW} (2FA required for the group {GROUP})")
    elif not previous_flow():
        print(f"WARNING: {FLOW} already bound but no previous browser flow recorded ({PREVIOUS}); rollback will STOP until it is set")
status()
PY
