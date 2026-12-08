#!/usr/bin/env python3
"""SIMULATED WAHA — local validation only. NOT WhatsApp, NOT a real WAHA.

Imitates the subset of the WAHA HTTP API that OMNIRA calls (internal/channels/adapters/waha/client.go) and emits the webhooks OMNIRA
consumes (message.any, message.ack, session.status), signed with HMAC-SHA512 like WAHA. Every response carries `X-Simulated: fake-waha`.
Nothing here can reach WhatsApp: there is no network client other than the webhook POST to the URL OMNIRA itself registered, and the
server refuses to start on a non-loopback bind address.

Env (read from the environment, never argv):
  FAKE_WAHA_API_KEY        key OMNIRA must send in X-Api-Key            (required)
  FAKE_WAHA_CONTROL_TOKEN  token for the /_fake/* control endpoints    (required)
  FAKE_WAHA_LISTEN         host:port (default 127.0.0.1:43000; loopback only)
  FAKE_WAHA_ME             the session's own number (default 5511900000000)
  FAKE_WAHA_GROUPS         JSON list [{"JID": "...@g.us", "Name": "...", "ParticipantCount": 3}]
  FAKE_WAHA_ACK_DELAY      seconds before echo/acks (default 0.3); FAKE_WAHA_GROUP_DEVICE_ACK=1 also sends DEVICE for groups

Control (header X-Fake-Control: <token>):
  POST /_fake/inbound   {"chat","participant","push_name","body","media":{"mimetype","filename","b64"},"reply_to","from_me","id","times"}
  POST /_fake/redeliver {"event_id"}            re-POST the exact same signed body (duplicate delivery)
  POST /_fake/session   {"status": "WORKING"|"STOPPED"|"FAILED", "emit": true}
  POST /_fake/send-failure {"status": 0|422|500} make the next sends answer that status (0 = normal)
  GET  /_fake/sends     what OMNIRA asked WAHA to send (chat id, kind, reply_to, id; text length only)
  GET  /_fake/webhooks  what was delivered to OMNIRA (event, id, http status)
"""
import base64, hashlib, hmac, json, os, secrets, sys, threading, time, urllib.request, urllib.error
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

API_KEY = os.environ.get("FAKE_WAHA_API_KEY", "")
CONTROL = os.environ.get("FAKE_WAHA_CONTROL_TOKEN", "")
LISTEN = os.environ.get("FAKE_WAHA_LISTEN", "127.0.0.1:43000")
ME = os.environ.get("FAKE_WAHA_ME", "5511900000000")
GROUPS = json.loads(os.environ.get("FAKE_WAHA_GROUPS", "[]"))
ACK_DELAY = float(os.environ.get("FAKE_WAHA_ACK_DELAY", "0.3"))
GROUP_DEVICE_ACK = os.environ.get("FAKE_WAHA_GROUP_DEVICE_ACK", "") == "1"
PUBLIC_URL = os.environ.get("FAKE_WAHA_PUBLIC_URL", "http://" + LISTEN).rstrip("/")  # what OMNIRA uses as OMNIRA_WAHA_BASE_URL

if not API_KEY or not CONTROL:
    sys.exit("fake-waha: FAKE_WAHA_API_KEY and FAKE_WAHA_CONTROL_TOKEN are required")
host, port = LISTEN.rsplit(":", 1)
if host not in ("127.0.0.1", "::1", "localhost") and os.environ.get("FAKE_WAHA_ALLOW_DOCKER_BRIDGE") != "1":
    sys.exit("fake-waha: refusing a non-loopback bind")

lock = threading.Lock()
sessions = {}       # name -> {"status", "webhooks": [..]}
sends = []          # recorded outbound calls
webhooks = []       # recorded webhook deliveries
bodies = {}         # event id -> raw signed body + url + key (for redelivery)
media = {}          # file name -> (mimetype, bytes)
send_failure = {"status": 0}


def now():
    return time.time()


def new_id():
    return secrets.token_hex(10).upper()


def deliver(session, event, payload, event_id=None):
    """POST a signed webhook to every URL the session registered. Returns [(url_host, status)]."""
    s = sessions.get(session)
    if not s:
        return []
    event_id = event_id or ("evt_" + new_id())
    body = json.dumps({"id": event_id, "event": event, "session": session, "payload": payload, "engine": "GOWS",
                       "me": {"id": ME + "@c.us"}, "timestamp": int(now() * 1000)}).encode()
    out = []
    for wh in s["webhooks"]:
        if wh.get("events") and event not in wh["events"]:
            continue
        key = (wh.get("hmac") or {}).get("key", "")
        with lock:
            bodies[event_id] = (body, wh["url"], key)
        out.append(post(wh["url"], body, key, event, event_id))
    return out


def post(url, body, key, event, event_id):
    sig = hmac.new(key.encode(), body, hashlib.sha512).hexdigest()
    req = urllib.request.Request(url, data=body, method="POST", headers={
        "Content-Type": "application/json", "X-Webhook-Hmac": sig, "X-Webhook-Hmac-Algorithm": "sha512",
        "X-Webhook-Request-Id": event_id})
    try:
        with urllib.request.urlopen(req, timeout=10) as r:
            status = r.status
    except urllib.error.HTTPError as e:
        status = e.code
    except Exception:
        status = 0
    with lock:
        webhooks.append({"event": event, "id": event_id, "status": status, "at": now()})
    return status


def after(delay, fn, *a):
    t = threading.Timer(delay, fn, a)
    t.daemon = True
    t.start()


def echo_and_ack(session, chat, serialized, short_id, body, kind):
    """What WAHA does after a send: the phone echo (message.any fromMe) and acks."""
    payload = {"id": serialized, "timestamp": now(), "from": chat, "fromMe": True, "body": body if kind == "text" else "",
               "hasMedia": kind != "text", "_data": {"Info": {"PushName": "Teste"}}}
    if chat.endswith("@g.us"):
        payload["participant"] = ME + "@c.us"
    deliver(session, "message.any", payload)
    deliver(session, "message.ack", {"id": serialized, "ack": 1, "ackName": "SERVER", "timestamp": now(), "from": chat})
    if GROUP_DEVICE_ACK or not chat.endswith("@g.us"):
        deliver(session, "message.ack", {"id": serialized, "ack": 2, "ackName": "DEVICE", "timestamp": now(), "from": chat})


class H(BaseHTTPRequestHandler):
    server_version = "fake-waha"

    def log_message(self, fmt, *a):  # no request log with bodies or keys
        sys.stderr.write("fake-waha %s %s\n" % (self.command, self.path.split("?")[0]))

    def reply(self, status, obj=None, ctype="application/json", raw=None):
        data = raw if raw is not None else json.dumps(obj if obj is not None else {}).encode()
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("X-Simulated", "fake-waha")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def body(self):
        n = int(self.headers.get("Content-Length") or 0)
        raw = self.rfile.read(n) if n else b""
        try:
            return json.loads(raw or b"{}")
        except Exception:
            return {}

    def authed(self):
        if self.path.startswith("/_fake/"):
            return hmac.compare_digest(self.headers.get("X-Fake-Control", ""), CONTROL)
        return hmac.compare_digest(self.headers.get("X-Api-Key", ""), API_KEY)

    def session_view(self, name):
        s = sessions[name]
        return {"name": name, "status": s["status"], "engine": {"engine": "GOWS"},
                "config": {"webhooks": [{"url": w["url"], "events": w.get("events", [])} for w in s["webhooks"]]},
                "me": {"id": ME + "@c.us", "pushName": "Teste"} if s["status"] == "WORKING" else None}

    # ------------------------------------------------------------------ GET
    def do_GET(self):
        p = self.path.split("?")[0]
        if p in ("/health", "/ping"):
            return self.reply(200, {"status": "ok", "simulated": True})
        if p.startswith("/api/files/"):  # media download (OMNIRA sends X-Api-Key)
            if not self.authed():
                return self.reply(401, {"error": "unauthorized"})
            f = media.get(p.rsplit("/", 1)[-1])
            return self.reply(200, raw=f[1], ctype=f[0]) if f else self.reply(404, {"error": "gone"})
        if not self.authed():
            return self.reply(401, {"error": "unauthorized"})
        parts = p.strip("/").split("/")
        if p == "/_fake/sends":
            with lock:
                return self.reply(200, sends)
        if p == "/_fake/webhooks":
            with lock:
                return self.reply(200, webhooks)
        if len(parts) == 3 and parts[:2] == ["api", "sessions"] and parts[2] in sessions:
            return self.reply(200, self.session_view(parts[2]))
        if len(parts) == 4 and parts[:2] == ["api", "sessions"] and parts[3] == "me" and parts[2] in sessions:
            return self.reply(200, {"id": ME + "@c.us", "pushName": "Teste"})
        if len(parts) == 3 and parts[0] == "api" and parts[2] == "new-message-id":
            return self.reply(200, {"id": new_id()})
        if len(parts) == 4 and parts[0] == "api" and parts[2:] == ["auth", "qr"]:
            return self.reply(200, {"mimetype": "image/png", "data": base64.b64encode(b"SIMULATED-QR").decode()})
        if len(parts) == 3 and parts[0] == "api" and parts[2] == "groups":
            return self.reply(200, GROUPS)
        return self.reply(404, {"error": "not simulated", "path": p})

    # ------------------------------------------------------------------ POST
    def do_POST(self):
        p = self.path.split("?")[0]
        if not self.authed():
            return self.reply(401, {"error": "unauthorized"})
        b = self.body()
        parts = p.strip("/").split("/")
        if p == "/api/sessions":
            name = b.get("name", "")
            with lock:
                sessions[name] = {"status": "STARTING" if b.get("start") else "STOPPED",
                                  "webhooks": (b.get("config") or {}).get("webhooks") or []}
            return self.reply(201, self.session_view(name))
        if len(parts) == 4 and parts[:2] == ["api", "sessions"] and parts[3] in ("start", "stop", "restart"):
            name = parts[2]
            if name not in sessions:
                return self.reply(404, {"error": "no session"})
            sessions[name]["status"] = "STOPPED" if parts[3] == "stop" else "WORKING"
            after(ACK_DELAY, deliver, name, "session.status", {"status": sessions[name]["status"]})
            return self.reply(201, self.session_view(name))
        if p in ("/api/sendText", "/api/sendImage", "/api/sendFile", "/api/sendVoice", "/api/sendVideo"):
            return self.send_message(p, b)
        if p == "/_fake/inbound":
            return self.fake_inbound(b)
        if p == "/_fake/redeliver":
            with lock:
                item = bodies.get(b.get("event_id", ""))
            if not item:
                return self.reply(404, {"error": "unknown event"})
            return self.reply(200, {"status": post(item[1], item[0], item[2], "redelivery", b["event_id"])})
        if p == "/_fake/session":
            name = b.get("session") or next(iter(sessions), "")
            if name not in sessions:
                return self.reply(404, {"error": "no session"})
            sessions[name]["status"] = b.get("status", "WORKING")
            res = deliver(name, "session.status", {"status": sessions[name]["status"]}) if b.get("emit", True) else []
            return self.reply(200, {"status": sessions[name]["status"], "webhook": res})
        if p == "/_fake/send-failure":
            send_failure["status"] = int(b.get("status", 0))
            return self.reply(200, send_failure)
        return self.reply(404, {"error": "not simulated", "path": p})

    def send_message(self, p, b):
        name, chat = b.get("session", ""), b.get("chatId", "")
        kind = {"/api/sendText": "text", "/api/sendImage": "image", "/api/sendFile": "file", "/api/sendVoice": "voice",
                "/api/sendVideo": "video"}[p]
        s = sessions.get(name)
        status = send_failure["status"] or (0 if s and s["status"] == "WORKING" else 422)
        rec = {"kind": kind, "chatId": chat, "reply_to": b.get("reply_to", ""), "id": b.get("id", ""),
               "text_len": len(b.get("text", "") or b.get("caption", "")),
               "file": {"mimetype": (b.get("file") or {}).get("mimetype", ""), "bytes": len(base64.b64decode((b.get("file") or {}).get("data", "") or ""))} if kind != "text" else None,
               "answered": status or 201, "at": now()}
        with lock:
            sends.append(rec)
        if status:
            return self.reply(status, {"error": "simulated failure", "session_status": s["status"] if s else None})
        short = b.get("id") or new_id()
        serialized = "true_%s_%s" % (chat, short) + ("_%s@c.us" % ME if chat.endswith("@g.us") else "")
        after(ACK_DELAY, echo_and_ack, name, chat, serialized, short, b.get("text", ""), kind)
        return self.reply(201, {"id": serialized})

    def fake_inbound(self, b):
        name = b.get("session") or next(iter(sessions), "")
        if name not in sessions:
            return self.reply(404, {"error": "no session"})
        chat = b["chat"]
        mid = b.get("id") or ("false_%s_%s" % (chat, new_id()) + ("_%s" % b["participant"] if chat.endswith("@g.us") and b.get("participant") else ""))
        payload = {"id": mid, "timestamp": now(), "from": chat, "fromMe": bool(b.get("from_me")), "body": b.get("body", ""),
                   "hasMedia": bool(b.get("media")), "_data": {"Info": {"PushName": b.get("push_name", "")}}}
        if b.get("participant"):
            payload["participant"] = b["participant"]
        if b.get("reply_to"):
            payload["replyTo"] = {"id": b["reply_to"]}
        if b.get("media"):
            fname = new_id() + "." + (b["media"].get("filename", "bin").rsplit(".", 1)[-1])
            media[fname] = (b["media"]["mimetype"], base64.b64decode(b["media"]["b64"]))
            payload["media"] = {"url": "%s/api/files/%s/%s" % (PUBLIC_URL, name, fname), "mimetype": b["media"]["mimetype"],
                                "filename": b["media"].get("filename", "")}
        event_id = "evt_" + new_id()
        statuses = [deliver(name, "message.any", payload, event_id) for _ in range(int(b.get("times", 1)))]
        return self.reply(200, {"id": mid, "event_id": event_id, "webhook_status": statuses})


if __name__ == "__main__":
    srv = ThreadingHTTPServer((host, int(port)), H)
    sys.stderr.write("fake-waha: SIMULATED WAHA listening on %s (not WhatsApp)\n" % LISTEN)
    srv.serve_forever()
