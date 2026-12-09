#!/usr/bin/env python3
"""LOCAL SIMULATION of the roteiro in docs/ops/GROUP-ATTENDANCE-WAHA-HOMOLOGATION.md — NOT the real homologation.

Drives the REAL api + worker of this tree (started by sim/stack.sh) against the SIMULATED WAHA (sim/fake-waha.py) and a disposable
Postgres, and runs the homologation scripts (preflight, evidence, reconnect-check) against that stack. Writes one line per step to
$SIM_DIR/result.tsv: step, SIM_PASS/SIM_FAIL/SIM_PARTIAL/NOT_SIMULATED, a short reason. Never contacts anything but 127.0.0.1.

  SIM_DIR=... python3 scripts/waha-homologation/sim/run-roteiro.py
"""
import base64, http.cookiejar, json, os, struct, subprocess, sys, time, urllib.error, urllib.request, uuid, zlib

SIM_DIR = os.environ["SIM_DIR"]
HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPTS = os.path.dirname(HERE)


def load(path):
    out = {}
    for line in open(path):
        line = line.strip()
        if line and not line.startswith("#") and "=" in line:
            k, v = line.split("=", 1)
            out[k] = v.strip("'")
    return out


S = load(os.path.join(SIM_DIR, "state.env"))
API, WAHA, CTL = S["SIM_API"], S["SIM_WAHA"], S["SIM_CONTROL"]
TENANT = "11111111-1111-1111-1111-111111111111"
GROUP = S["SIM_GROUP_JID"]
A_JID, B_JID = S["SIM_PART_A"].lstrip("+") + "@c.us", S["SIM_PART_B"].lstrip("+") + "@c.us"
OUTSIDER = "5511977770000"
SUPERVISOR = "bbbbbbbb-bbbb-bbbb-bbbb-bbbbbbbbbbbb"
HUB, CONTRACT = str(uuid.uuid4()), str(uuid.uuid4())
results = []
T0 = time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime(time.time() - 5))
PGENV = dict(os.environ, PGHOST="127.0.0.1", PGPORT=S["SIM_PG_PORT"], PGUSER="omnira", PGPASSWORD="pw", PGDATABASE="omnira_sim")


def record(step, status, why):
    results.append((step, status, why))
    print("%-4s %-14s %s" % (step, status, why), flush=True)


# ------------------------------------------------------------------------------------------------------------------- helpers
def db(sql, *args):
    """Owner query for fixtures/assertions of the SIMULATION (never used by the scripts under test). Args are psql variables."""
    cmd = ["psql", "-X", "-q", "-A", "-t", "-F", "\t", "-v", "ON_ERROR_STOP=1"]
    for i, a in enumerate(args):
        cmd += ["-v", "a%d=%s" % (i, a)]
    r = subprocess.run(cmd, input=sql, env=PGENV, capture_output=True, text=True)
    if r.returncode:
        raise RuntimeError("psql: " + r.stderr.strip())
    return [l.split("\t") for l in r.stdout.strip().splitlines() if l]


def one(sql, *args):
    rows = db(sql, *args)
    return rows[0][0] if rows and rows[0] else None


class Client:
    def __init__(self, email, acting=None):
        self.jar = http.cookiejar.CookieJar()
        self.op = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.jar))
        self.acting = acting
        self.call("POST", "/api/v1/auth/dev/login", {"email": email})

    def call(self, method, path, body=None, headers=None, raw=None, ctype="application/json"):
        data = raw if raw is not None else (json.dumps(body).encode() if body is not None else None)
        h = {"Origin": API, "Accept": "application/json"}
        if data is not None:
            h["Content-Type"] = ctype
        if self.acting:
            h["X-Omnira-Acting-As"] = self.acting
        h.update(headers or {})
        req = urllib.request.Request(API + path, data=data, method=method, headers=h)
        try:
            with self.op.open(req, timeout=30) as r:
                txt = r.read()
                return r.status, (json.loads(txt) if txt and r.headers.get("Content-Type", "").startswith("application/json") else txt), r.headers
        except urllib.error.HTTPError as e:
            txt = e.read()
            try:
                return e.code, json.loads(txt), e.headers
            except Exception:
                return e.code, txt, e.headers


def fake(method, path, body=None):
    req = urllib.request.Request(WAHA + path, data=json.dumps(body).encode() if body is not None else None, method=method,
                                 headers={"X-Fake-Control": CTL, "Content-Type": "application/json"})
    with urllib.request.urlopen(req, timeout=30) as r:
        return json.loads(r.read())


def inbound(**kw):
    return fake("POST", "/_fake/inbound", kw)


def wait(fn, timeout=40, every=0.5):
    end = time.time() + timeout
    while time.time() < end:
        v = fn()
        if v:
            return v
        time.sleep(every)
    return fn()


def script(name, *args, env_file):
    r = subprocess.run([os.path.join(SCRIPTS, name)] + list(args), env=dict(os.environ, HOMOLOG_ENV_FILE=env_file,
                       HOMOLOG_EVIDENCE_DIR=os.path.join(SIM_DIR, "evidence")), capture_output=True, text=True)
    return r.returncode, r.stdout + r.stderr


def evidence(step):
    rc, out = script("evidence.sh", step, env_file=HOMOLOG_ENV)
    kv = {}
    for line in out.splitlines():
        if "\t" in line:
            k, v = line.split("\t", 1)
            kv[k] = v
    return kv


def png(w=2, h=2):
    raw = b"".join(b"\x00" + b"\xff\x00\x00" * w for _ in range(h))
    def chunk(t, d):
        return struct.pack(">I", len(d)) + t + d + struct.pack(">I", zlib.crc32(t + d) & 0xffffffff)
    return b"\x89PNG\r\n\x1a\n" + chunk(b"IHDR", struct.pack(">IIBBBBB", w, h, 8, 2, 0, 0, 0)) + chunk(b"IDAT", zlib.compress(raw)) + chunk(b"IEND", b"")


PDF = b"%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n2 0 obj<</Type/Pages/Kids[]/Count 0>>endobj\ntrailer<</Root 1 0 R>>\n%%EOF\n"
OGG = b"OggS\x00\x02" + b"\x00" * 20 + b"\x01\x13OpusHead\x01\x01\x38\x01\x80\xbb\x00\x00\x00\x00\x00"


def multipart(name, filename, mime, data):
    b = "----sim" + uuid.uuid4().hex
    body = ("--%s\r\nContent-Disposition: form-data; name=\"%s\"; filename=\"%s\"\r\nContent-Type: %s\r\n\r\n" % (b, name, filename, mime)).encode() + data + ("\r\n--%s--\r\n" % b).encode()
    return body, "multipart/form-data; boundary=" + b


def msg_status(mid):
    return one("SELECT status || '|' || coalesce(failure_reason,'') || '|' || coalesce(provider_message_id,'') FROM messages WHERE id = :'a0'", mid)


def wait_final(mid, timeout=40):
    return wait(lambda: (lambda s: s if s and not s.startswith("queued") else None)(msg_status(mid)), timeout) or msg_status(mid)


def open_group_conversation():
    return one("SELECT c.id FROM conversations c JOIN wa_groups g ON g.tenant_id=c.tenant_id AND g.id=c.wa_group_id "
               "WHERE g.provider_group_id = :'a0' AND c.status <> 'closed' ORDER BY c.created_at DESC LIMIT 1", GROUP)


def sends():
    return fake("GET", "/_fake/sends")


# ------------------------------------------------------------------------------------------------------------------- setup
admin = Client("admin@omnira.local")
st, conn, _ = admin.call("POST", "/api/v1/tenants/%s/channels/waha/connections" % TENANT, {"risk_acknowledged": True})
assert st == 201, (st, conn)
CONN = conn["id"]
st, _, _ = admin.call("POST", "/api/v1/tenants/%s/channels/waha/connections/%s/session/start" % (TENANT, CONN))
st, c, _ = admin.call("GET", "/api/v1/tenants/%s/channels/waha/connections/%s" % (TENANT, CONN))
record("0a", "SIM_PASS" if c.get("status") == "active" else "SIM_FAIL", "conexão WAHA criada e sessão iniciada no WAHA simulado: status=%s" % c.get("status"))
st, av, _ = admin.call("GET", "/api/v1/tenants/%s/groups/available?connection_id=%s" % (TENANT, CONN))
st, g, _ = admin.call("POST", "/api/v1/tenants/%s/groups" % TENANT, {"provider_group_id": GROUP, "connection_id": CONN})
GID = g.get("id") or g.get("group_id")
st2, _, _ = admin.call("PATCH", "/api/v1/tenants/%s/groups/%s" % (TENANT, GID), {"enabled": True})
record("0b", "SIM_PASS" if st in (200, 201) and st2 == 200 else "SIM_FAIL", "grupo de teste listado (%d disponíveis) e classificado enabled (POST %d, PATCH %d)" % (len(av.get("items", [])) if isinstance(av, dict) else -1, st, st2))

# Hub agent fixture (what hubctl does; ADR-0061 G4): contract 'listed' on the default queue, ceiling and grant with group.read.
QUEUE = one("SELECT id FROM queues WHERE tenant_id = :'a0' AND is_default", TENANT)
KEYS = "{conversation.read,conversation.claim,conversation.reply,conversation.finalize,media.read,contact.read,group.read,service.read,service.create,service.update,service.close}"
db("""INSERT INTO users (id, external_subject, email, status) VALUES (:'a0','supervisor@omnira.local','supervisor@omnira.local','active') ON CONFLICT DO NOTHING;
INSERT INTO service_hubs (id, name) VALUES (:'a1','Hub simulado');
INSERT INTO hub_memberships (hub_id, user_id, role_id) SELECT :'a1', :'a0', id FROM roles WHERE tenant_id IS NULL AND key='hub_agent';
INSERT INTO hub_tenant_service_contracts (id, hub_id, tenant_id, valid_from, service_scope, delegable_permissions)
  VALUES (:'a2', :'a1', :'a3', now()-interval '1 day', jsonb_build_object('queues','listed','queue_ids',jsonb_build_array(:'a4'::text)), :'a5'::text[]);
INSERT INTO effective_access_grants (hub_id, user_id, tenant_id, service_contract_id, valid_from, can_reply, permissions)
  VALUES (:'a1', :'a0', :'a3', :'a2', now()-interval '1 day', true, :'a5'::text[]);""", SUPERVISOR, HUB, CONTRACT, TENANT, QUEUE, KEYS)

# homologation env file for the scripts under test (mode 600, outside git)
HOMOLOG_ENV = os.path.join(SIM_DIR, "homolog.env")


def write_homolog_env(extra=""):
    fd = os.open(HOMOLOG_ENV, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, "w") as f:
        f.write("""HOMOLOG_WAHA_URL=%s
HOMOLOG_WAHA_API_KEY=%s
HOMOLOG_WAHA_SESSION=omnira_%s
HOMOLOG_TEST_NUMBER=+5511900000000
HOMOLOG_TENANT_ID=%s
HOMOLOG_CONNECTION_ID=%s
HOMOLOG_EXPECTED_WEBHOOK_PREFIX=%s/webhooks/v1/whatsapp/waha
HOMOLOG_EXPECTED_COMMIT=%s
HOMOLOG_GROUP_JID=%s
HOMOLOG_PARTICIPANTS=%s,%s
HOMOLOG_HUB_AGENT_USER_ID=%s
HOMOLOG_SERVICE_ENV=file
HOMOLOG_API_ENV_FILE=%s/api.env
HOMOLOG_WORKER_ENV_FILE=%s
HOMOLOG_DEPLOYED_TREE=%s
PGHOST=127.0.0.1
PGPORT=%s
PGDATABASE=omnira_sim
PGUSER=omnira
PGPASSWORD=pw
HOMOLOG_DB_MARKER=%s
HOMOLOG_DB_NAME=omnira_sim
HOMOLOG_SINCE=%s
%s""" % (WAHA, S["SIM_WAHA_KEY"], CONN, TENANT, CONN, API, subprocess.check_output(["git", "-C", S["SIM_REPO"], "rev-parse", "HEAD"], text=True).strip(),
         GROUP, S["SIM_PART_A"], S["SIM_PART_B"], SUPERVISOR, SIM_DIR, os.environ.get("SIM_WORKER_ENV", SIM_DIR + "/worker.env"), S["SIM_REPO"],
         S["SIM_PG_PORT"], S["SIM_DB_MARKER"], T0, extra))


write_homolog_env()
rc, out = script("preflight.sh", env_file=HOMOLOG_ENV)
open(os.path.join(SIM_DIR, "preflight.txt"), "w").write(out)
fails = [l for l in out.splitlines() if l.startswith("FAIL")]
record("PF", "SIM_PASS" if rc == 0 else "SIM_FAIL", "preflight.sh exit=%d; FAIL lines=%d %s" % (rc, len(fails), "; ".join(fails)[:300]))
# negative preflight: a worker env whose allowlist has an extra number must abort
bad_worker = os.path.join(SIM_DIR, "worker.bad.env")
fd = os.open(bad_worker, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
with os.fdopen(fd, "w") as f:
    f.write(open(os.path.join(SIM_DIR, "worker.env")).read().replace("OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST=", "OMNIRA_OUTBOUND_RECIPIENT_ALLOWLIST=+5511977770000,"))
os.environ["SIM_WORKER_ENV"] = bad_worker
write_homolog_env()
rc2, out2 = script("preflight.sh", env_file=HOMOLOG_ENV)
os.environ.pop("SIM_WORKER_ENV")
write_homolog_env()
record("PF-", "SIM_PASS" if rc2 != 0 and "not the test group nor an authorized participant" in out2 else "SIM_FAIL",
       "preflight com allowlist contendo número extra aborta (exit=%d)" % rc2)
os.chmod(HOMOLOG_ENV, 0o644)
rc3, out3 = script("preflight.sh", env_file=HOMOLOG_ENV)
os.chmod(HOMOLOG_ENV, 0o600)
record("PF0", "SIM_PASS" if rc3 == 2 and "must be 600" in out3 else "SIM_FAIL", "env file com modo 644 é recusado (exit=%d)" % rc3)

before = evidence("00-before")

# ------------------------------------------------------------------------------------------------------------------- 1
r1 = inbound(chat=GROUP, participant=A_JID, push_name="Participante A", body="Olá, preciso de ajuda (simulado)")
CONV = wait(open_group_conversation)
AUTHOR_SQL = ("SELECT coalesce(nullif(p.display_name,''),'(sem nome)') FROM messages m LEFT JOIN channel_participants p ON p.tenant_id=m.tenant_id "
              "AND p.id=m.sender_channel_participant_id WHERE m.conversation_id = :'a0' AND m.direction='inbound' ")
author = one(AUTHOR_SQL + "ORDER BY m.created_at DESC LIMIT 1", CONV) if CONV else None
e1 = evidence("01-inbound-text")
ok1 = CONV and e1.get("contacts.total") == before.get("contacts.total") and e1.get("messages.inbound.received", e1.get("messages.inbound.delivered")) is not None
record("1", "SIM_PASS" if CONV and e1.get("contacts.total") == before.get("contacts.total") else "SIM_FAIL",
       "conversa do grupo aberta=%s; autor='%s'; contatos antes/depois=%s/%s; webhook=%s" % (bool(CONV), author, before.get("contacts.total"), e1.get("contacts.total"), r1["webhook_status"]))
A_MSG = one("SELECT id FROM messages WHERE conversation_id = :'a0' AND direction='inbound' ORDER BY created_at LIMIT 1", CONV)

# ------------------------------------------------------------------------------------------------------------------- 2
agent = Client("test@omnira.local")
st, asg, _ = agent.call("POST", "/api/v1/tenants/%s/inbox/conversations/%s/assign" % (TENANT, CONV), {})
st, m2, _ = agent.call("POST", "/api/v1/tenants/%s/inbox/conversations/%s/messages" % (TENANT, CONV), {"text": "Olá, sou o agente (simulado)"}, {"Idempotency-Key": "sim-step2-" + uuid.uuid4().hex[:8]})
M2 = m2.get("id") if isinstance(m2, dict) else None
s2 = wait_final(M2) if M2 else "no-id"
time.sleep(2)
s2b = msg_status(M2) if M2 else s2
group_sends = [x for x in sends() if x["chatId"] == GROUP]
record("2", "SIM_PASS" if s2b and s2b.split("|")[0] in ("sent", "delivered", "read") and len(group_sends) == 1 else "SIM_FAIL",
       "assign=%s; envio HTTP %s; estado final=%s; chamadas sendText ao grupo=%d" % (asg.get("changed") if isinstance(asg, dict) else asg, st, s2b.split("|")[0] if s2b else None, len(group_sends)))

# ------------------------------------------------------------------------------------------------------------------- 3
pid = (s2b or "||").split("|")[2]
n = one("SELECT count(*) FROM messages WHERE tenant_id = :'a0' AND provider_message_id = :'a1'", TENANT, pid) if pid else None
record("3", "SIM_PASS" if n == "1" else "SIM_FAIL", "eco fromMe do envio (mesmo id) entregue pelo WAHA simulado; linhas com o provider_message_id=%s" % n)

# ------------------------------------------------------------------------------------------------------------------- 4
st, m4, _ = agent.call("POST", "/api/v1/tenants/%s/inbox/conversations/%s/messages" % (TENANT, CONV), {"text": "Respondendo citando (simulado)", "reply_to_message_id": A_MSG}, {"Idempotency-Key": "sim-step4-" + uuid.uuid4().hex[:8]})
s4 = wait_final(m4.get("id")) if isinstance(m4, dict) and m4.get("id") else None
last = [x for x in sends() if x["chatId"] == GROUP][-1:]
record("4", "SIM_PASS" if last and last[0]["reply_to"] and s4 and s4.startswith(("sent", "delivered")) else "SIM_FAIL",
       "envio com citação: reply_to enviado ao WAHA=%s; estado=%s (citação visível no WhatsApp: só na homologação real)" % (bool(last and last[0]["reply_to"]), (s4 or "").split("|")[0]))

# ------------------------------------------------------------------------------------------------------------------- 5
outs = []
for fname, mime, data, kind in (("foto.png", "image/png", png(), "image"), ("doc.pdf", "application/pdf", PDF, "file"), ("audio.ogg", "audio/ogg", OGG, "voice")):
    body, ct = multipart("file", fname, mime, data)
    st, att, _ = agent.call("POST", "/api/v1/tenants/%s/inbox/conversations/%s/attachments" % (TENANT, CONV), raw=body, ctype=ct)
    if st != 201:
        outs.append("%s upload=%s %s" % (fname, st, str(att)[:80])); continue
    st, mm, _ = agent.call("POST", "/api/v1/tenants/%s/inbox/conversations/%s/messages" % (TENANT, CONV), {"attachment_id": att["id"], "text": "" if kind == "voice" else "legenda", "reply_to_message_id": A_MSG}, {"Idempotency-Key": "sim-step5-" + uuid.uuid4().hex[:8]})
    sm = wait_final(mm.get("id")) if isinstance(mm, dict) and mm.get("id") else str(mm)[:80]
    outs.append("%s->%s" % (fname, (sm or "").split("|")[0]))
media_sends = [x for x in sends() if x["chatId"] == GROUP and x["kind"] != "text"]
record("5", "SIM_PASS" if len(media_sends) == 3 and all(x["reply_to"] for x in media_sends) and all("sent" in o or "delivered" in o for o in outs) else ("SIM_PARTIAL" if media_sends else "SIM_FAIL"),
       "; ".join(outs) + "; chamadas de mídia=%s; reply_to em mídia=%s" % ([x["kind"] for x in media_sends], [bool(x["reply_to"]) for x in media_sends]))

# ------------------------------------------------------------------------------------------------------------------- 6
ids6 = []
for fname, mime, data in (("img.png", "image/png", png(3, 3)), ("voz.ogg", "audio/ogg", OGG), ("contrato.pdf", "application/pdf", PDF)):
    r = inbound(chat=GROUP, participant=B_JID, push_name="Participante B", body="", media={"mimetype": mime, "filename": fname, "b64": base64.b64encode(data).decode()})
    ids6.append(r["id"])
def media6():
    rows = db("SELECT mm.status FROM messages m JOIN message_media mm ON mm.tenant_id=m.tenant_id AND mm.message_id=m.id WHERE m.tenant_id=:'a0' AND m.conversation_id=:'a1' AND m.direction='inbound'", TENANT, CONV)
    st = [r[0] for r in rows]
    return st if len(st) >= 3 and all(s in ("clean", "rejected", "failed", "infected", "source_gone") for s in st) else None
st6 = wait(media6, 60) or [r[0] for r in db("SELECT mm.status FROM messages m JOIN message_media mm ON mm.tenant_id=m.tenant_id AND mm.message_id=m.id WHERE m.tenant_id=:'a0' AND m.conversation_id=:'a1' AND m.direction='inbound'", TENANT, CONV)]
names6 = db(AUTHOR_SQL + "AND m.created_at > now()-interval '2 minutes' AND m.message_type <> 'text' GROUP BY 1", CONV)
record("6", "SIM_PASS" if st6 and len(st6) >= 3 and all(s == "clean" for s in st6) else ("SIM_PARTIAL" if st6 else "SIM_FAIL"),
       "mídia recebida de B (imagem, áudio, PDF): estados do pipeline=%s (antivírus SIMULADO); remetentes=%s" % (st6, [x[0] for x in names6]))

# ------------------------------------------------------------------------------------------------------------------- 7
r7 = inbound(chat=GROUP, participant="5511900000000@c.us", push_name="", body="Digitado no celular do número de teste (simulado)", from_me=True)
def device_row():
    return one("SELECT count(*) FROM messages WHERE conversation_id=:'a0' AND direction='outbound' AND sent_by_user_id IS NULL AND provider_message_id=:'a1'", CONV, r7["id"])
d7 = wait(lambda: device_row() if device_row() == "1" else None, 15)
convs = one("SELECT count(*) FROM conversations c JOIN wa_groups g ON g.id=c.wa_group_id WHERE g.provider_group_id=:'a0'", GROUP)
record("7", "SIM_PASS" if d7 == "1" and convs == "1" else "SIM_FAIL", "mensagem do celular entrou como saída 'device' sem sent_by_user_id=%s; conversas do grupo=%s (nenhuma nova)" % (d7, convs))

# ------------------------------------------------------------------------------------------------------------------- 8
r8 = inbound(chat=GROUP, participant=A_JID, push_name="Participante A", body="Mensagem que será reentregue (simulado)")
time.sleep(1)
red = fake("POST", "/_fake/redeliver", {"event_id": r8["event_id"]})
r8b = inbound(chat=GROUP, participant=A_JID, push_name="Participante A", body="Mesmo id, outro evento (simulado)", id=r8["id"])
time.sleep(2)
n8 = one("SELECT count(*) FROM messages WHERE tenant_id=:'a0' AND provider_message_id=:'a1'", TENANT, r8["id"])
record("8", "SIM_PASS" if n8 == "1" else "SIM_FAIL", "mesmo webhook 2x (HTTP %s) + mesmo id em outro evento (HTTP %s): linhas=%s" % (red.get("status"), r8b["webhook_status"], n8))

# ------------------------------------------------------------------------------------------------------------------- 9
fake("POST", "/_fake/session", {"status": "STOPPED"})
time.sleep(1)
fake("POST", "/_fake/session", {"status": "WORKING"})
r9 = inbound(chat=GROUP, participant=A_JID, push_name="Participante A", body="Mensagem do período desconectado, entregue após religar (simulado)")
fake("POST", "/_fake/redeliver", {"event_id": r8["event_id"]})
time.sleep(2)
rc9, out9 = script("reconnect-check.sh", env_file=HOMOLOG_ENV)
n9 = one("SELECT count(*) FROM messages WHERE tenant_id=:'a0' AND provider_message_id=:'a1'", TENANT, r9["id"])
record("9", "SIM_PARTIAL" if rc9 == 0 and n9 == "1" else "SIM_FAIL",
       "sessão STOPPED->WORKING; mensagem pós-religar entrou %s vez(es); reconnect-check exit=%d. Parcial: o WAHA simulado não reproduz a fila do celular durante a queda" % (n9, rc9))

# ------------------------------------------------------------------------------------------------------------------- 10
fake("POST", "/_fake/session", {"status": "STOPPED", "emit": False})
st, m10, _ = agent.call("POST", "/api/v1/tenants/%s/inbox/conversations/%s/messages" % (TENANT, CONV), {"text": "Envio com sessão caída (simulado)"}, {"Idempotency-Key": "sim-step10-" + uuid.uuid4().hex[:8]})
s10 = wait_final(m10.get("id")) if isinstance(m10, dict) and m10.get("id") else None
fake("POST", "/_fake/session", {"status": "WORKING", "emit": False})
time.sleep(3)
again = [x for x in sends() if x["chatId"] == GROUP and x["answered"] != 201]
record("10", "SIM_PASS" if s10 and s10.split("|")[0] in ("failed", "uncertain") and len(again) == 1 else "SIM_FAIL",
       "WAHA simulado responde 422 com a sessão parada: estado=%s motivo=%s; tentativas ao WAHA=%d (sem reenvio automático)" % ((s10 or "").split("|")[0], (s10 or "||").split("|")[1], len(again)))

# guard: a private contact OUTSIDE the allowlist writes; the agent replies; the worker must refuse before WAHA
before_calls = len(sends())
inbound(chat=OUTSIDER + "@c.us", push_name="Fora da lista", body="Olá (simulado)")
PCONV = wait(lambda: one("SELECT c.id FROM conversations c JOIN contacts ct ON ct.id=c.contact_id WHERE ct.phone_e164=:'a0' ORDER BY c.created_at DESC LIMIT 1", "+" + OUTSIDER))
agent.call("POST", "/api/v1/tenants/%s/inbox/conversations/%s/assign" % (TENANT, PCONV), {})
st, mg, _ = agent.call("POST", "/api/v1/tenants/%s/inbox/conversations/%s/messages" % (TENANT, PCONV), {"text": "Resposta que a guarda deve barrar (simulado)"}, {"Idempotency-Key": "sim-guard-" + uuid.uuid4().hex[:8]})
sg = wait_final(mg.get("id")) if isinstance(mg, dict) and mg.get("id") else str(mg)[:120]
outsider_calls = [x for x in sends()[before_calls:] if x["chatId"].startswith(OUTSIDER)]
record("G", "SIM_PASS" if sg and sg.startswith("failed|recipient_not_allowlisted") and not outsider_calls else "SIM_FAIL",
       "contato fora da allowlist: estado=%s; chamadas ao WAHA para ele=%d" % ("|".join((sg or "").split("|")[:2]), len(outsider_calls)))

# ------------------------------------------------------------------------------------------------------------------- 11
# the tenant agent releases the group conversation so the Hub agent can take it (ADR-0061 G4: one holder at a time)
st_un, _, _ = agent.call("POST", "/api/v1/tenants/%s/inbox/conversations/%s/unassign" % (TENANT, CONV), {})
hub_seen = wait(lambda: one("SELECT count(*) FROM hub_inbox_items WHERE hub_id=:'a0' AND conversation_id=:'a1'", HUB, CONV) not in (None, "0"), 30)
sup = Client("supervisor@omnira.local", acting="hub:" + HUB)
st_r, msgs, _ = sup.call("GET", "/api/v1/tenants/%s/inbox/conversations/%s/messages" % (TENANT, CONV))
st_a, _, _ = sup.call("POST", "/api/v1/tenants/%s/inbox/conversations/%s/assign" % (TENANT, CONV), {})
st_s, m11, _ = sup.call("POST", "/api/v1/tenants/%s/inbox/conversations/%s/messages" % (TENANT, CONV), {"text": "Resposta do agente do Hub (simulado)"}, {"Idempotency-Key": "sim-step11-" + uuid.uuid4().hex[:8]})
s11 = wait_final(m11.get("id")) if isinstance(m11, dict) and m11.get("id") else None
st_ss, ss, _ = sup.call("POST", "/api/v1/tenants/%s/service-sessions" % TENANT, {"conversation_id": CONV})
SS = ss.get("id") if isinstance(ss, dict) else None
st_t, task, th = sup.call("POST", "/api/v1/tenants/%s/service-tasks" % TENANT, {"title": "Demanda do grupo (simulado)", "session_id": SS})
TID = task.get("id") if isinstance(task, dict) else None
st_c = None
if TID:
    st_c, _, _ = sup.call("POST", "/api/v1/tenants/%s/service-tasks/%s/complete" % (TENANT, TID), {}, {"If-Match": th.get("ETag") or '"1"'})
sender11 = one("SELECT sent_by_user_id FROM messages WHERE id=:'a0'", m11.get("id")) if isinstance(m11, dict) and m11.get("id") else None
e11 = evidence("11-hub-agent")
hub_audit = {k: v for k, v in e11.items() if k.startswith("audit.hub_agent.")}
ok11 = st_r == 200 and st_a == 200 and s11 and s11.split("|")[0] in ("sent", "delivered") and sender11 == SUPERVISOR and st_t == 201 and st_c in (200, 204)
record("11", "SIM_PASS" if ok11 else ("SIM_PARTIAL" if st_r == 200 else "SIM_FAIL"),
       "agente do tenant liberou=%s; projeção no Hub=%s; ler=%s assumir=%s responder=%s(%s, autor=agente do Hub:%s); sessão de serviço=%s tarefa=%s concluir=%s; auditoria do agente=%s"
       % (st_un, bool(hub_seen), st_r, st_a, st_s, (s11 or "").split("|")[0], sender11 == SUPERVISOR, st_ss, st_t, st_c, hub_audit))

# ------------------------------------------------------------------------------------------------------------------- 12
st_f, fin, _ = sup.call("POST", "/api/v1/tenants/%s/inbox/conversations/%s/finalize" % (TENANT, CONV), {"reason": "resolved"})
inbound(chat=GROUP, participant=A_JID, push_name="Participante A", body="Nova demanda depois do encerramento (simulado)")
NEW = wait(lambda: (lambda c: c if c and c != CONV else None)(open_group_conversation()), 30)
old_kept = one("SELECT count(*) FROM messages WHERE conversation_id=:'a0'", CONV)
record("12", "SIM_PASS" if st_f == 200 and NEW and int(old_kept or 0) > 0 else "SIM_FAIL",
       "finalizar (agente do Hub)=%s; nova conversa aberta=%s; mensagens preservadas na anterior=%s" % (st_f, bool(NEW), old_kept))

# ------------------------------------------------------------------------------------------------------------------- 13
db("UPDATE effective_access_grants SET status='revoked', grant_version=grant_version+1 WHERE hub_id=:'a0' AND user_id=:'a1'", HUB, SUPERVISOR)
time.sleep(1)
st13, _, _ = sup.call("GET", "/api/v1/tenants/%s/inbox/conversations/%s/messages" % (TENANT, NEW or CONV))
record("13", "SIM_PARTIAL" if st13 in (403, 404) else "SIM_FAIL",
       "grant revogado -> API do agente do Hub responde %s. Parcial: o sumiço sem reload (SSE) só se vê no navegador" % st13)

final = evidence("99-final")
record("DUP", "SIM_PASS" if final.get("duplicates.provider_message_id") == "0" else "SIM_FAIL", "duplicatas por provider_message_id no fim=%s; travadas em queued=%s" % (final.get("duplicates.provider_message_id"), final.get("stuck.queued_over_2min")))

with open(os.path.join(SIM_DIR, "result.tsv"), "w") as f:
    for r in results:
        f.write("\t".join(r) + "\n")
bad = [r for r in results if r[1] == "SIM_FAIL"]
print("\nSIMULATED run: %d steps, %d SIM_FAIL" % (len(results), len(bad)))
sys.exit(1 if bad else 0)
