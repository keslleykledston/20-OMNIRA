// SIMULATED external providers for scripts/e2e-journeys.sh. NOTHING here is a real provider: every answer is produced by this file.
//
//   WAHA (WhatsApp, unofficial)  :FAKE_WAHA_PORT   the HTTP surface OMNIRA's WAHA client uses (sessions, me, sendText/sendFile, new-message-id,
//                                                  groups, /api/files). On session creation it keeps the webhook URL and HMAC key OMNIRA gave it,
//                                                  exactly like real WAHA, and later sends inbound events SIGNED with that key (HMAC-SHA512 of the body).
//   K3G CRM / service desk (P0) :FAKE_CRM_PORT    wire shapes of internal/tool/connectors/k3gcrm.go + k3g_ticketing.go: /api/users, /api/companies, /api/crm/contacts, /api/crm/activities, /api/support/tickets (Bearer token)
//   Gemini (platform AI)         :FAKE_GEMINI_PORT (optional) POST /v1beta/models/<model>:generateContent. Answers from a queue the spec scripts through the control port
//                                                  (text and/or functionCall parts, usage tokens, failure modes); records every request (inline media is only measured, never kept).
//   clamd                        :FAKE_AV_PORT     zPING / zINSTREAM over TCP; answers "stream: OK" (or FOUND for the EICAR marker)
//   control                      :FAKE_CTL_PORT    used ONLY by the test specs: inject inbound events, read what the providers received, switch failure modes
//
// Every identifier this server invents carries "fake"/"e2e" so it can never be mistaken for real provider data.
import http from 'node:http';
import net from 'node:net';
import crypto from 'node:crypto';

const WAHA_PORT = Number(process.env.FAKE_WAHA_PORT);
const CRM_PORT = Number(process.env.FAKE_CRM_PORT);
const AV_PORT = Number(process.env.FAKE_AV_PORT);
const CTL_PORT = Number(process.env.FAKE_CTL_PORT);
const GEMINI_PORT = Number(process.env.FAKE_GEMINI_PORT || 0);
const WAHA_KEY = process.env.FAKE_WAHA_KEY ?? '';
const CRM_TOKEN = process.env.FAKE_CRM_TOKEN ?? '';
if (!WAHA_PORT || !CRM_PORT || !AV_PORT || !CTL_PORT || !WAHA_KEY || !CRM_TOKEN) {
  console.error('fake-providers: FAKE_WAHA_PORT, FAKE_CRM_PORT, FAKE_AV_PORT, FAKE_CTL_PORT, FAKE_WAHA_KEY and FAKE_CRM_TOKEN are required');
  process.exit(2);
}

// FAKE_SESSIONS_FILE (optional): the WAHA sessions survive a restart of this simulator (a --keep re-run with a new simulator build)
const SESSIONS_FILE = process.env.FAKE_SESSIONS_FILE ?? '';
import fs from 'node:fs';
const loadSessions = () => { try { return new Map(Object.entries(JSON.parse(fs.readFileSync(SESSIONS_FILE, 'utf8')))); } catch { return new Map(); } };
const saveSessions = () => { if (SESSIONS_FILE) fs.writeFileSync(SESSIONS_FILE, JSON.stringify(Object.fromEntries(state.sessions)), { mode: 0o600 }); };
const state = {
  sessions: SESSIONS_FILE ? loadSessions() : new Map(), // name -> { webhookUrl, hmacKey, status }
  sends: [], // every send request WAHA received
  groups: new Map(), // session -> [{ id, subject }]
  files: new Map(), // file name -> { bytes, mime }
  waha: { failStatus: 0, delayMs: 0, down: false },
  crm: { down: false, delayMs: 0, requests: [], companies: [], contacts: [], tickets: new Map(), nextTicket: 900001 },
  av: { scans: 0 },
  gemini: { script: [], requests: [], down: false, delayMs: 0, status: 0 },
  notes: [], // timeline posts the CRM received
  seq: 0,
};

const json = (res, status, body) => {
  res.writeHead(status, { 'content-type': 'application/json' });
  res.end(JSON.stringify(body));
};
const readBody = (req) => new Promise((resolve) => {
  const chunks = [];
  req.on('data', (c) => chunks.push(c));
  req.on('end', () => resolve(Buffer.concat(chunks)));
});
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const log = (...a) => console.log(new Date().toISOString(), ...a);

// ---------------- WAHA ----------------
const wahaServer = http.createServer(async (req, res) => {
  const url = new URL(req.url, 'http://fake');
  const p = url.pathname;
  const body = await readBody(req);
  if (state.waha.down) { req.socket.destroy(); return; } // connection reset: a provider that is down
  if (p === '/health') return json(res, 200, { status: 'ok', fake: true });
  if (req.headers['x-api-key'] !== WAHA_KEY) return json(res, 401, { error: 'unauthorized' });
  if (state.waha.delayMs) await sleep(state.waha.delayMs);
  let m;
  if (p === '/api/sessions' && req.method === 'POST') {
    const r = JSON.parse(body.toString() || '{}');
    const hook = r.config?.webhooks?.[0];
    state.sessions.set(r.name, { webhookUrl: hook?.url ?? '', hmacKey: hook?.hmac?.key ?? '', status: r.start ? 'WORKING' : 'STOPPED' });
    saveSessions();
    log('waha: session created', r.name, hook?.url);
    return json(res, 201, { name: r.name, status: 'STOPPED', engine: { engine: 'GOWS' } });
  }
  if ((m = p.match(/^\/api\/sessions\/([^/]+)$/)) && req.method === 'GET') {
    const s = state.sessions.get(decodeURIComponent(m[1]));
    if (!s) return json(res, 404, { error: 'session not found' });
    return json(res, 200, { name: decodeURIComponent(m[1]), status: s.status, engine: { engine: 'GOWS' } });
  }
  if ((m = p.match(/^\/api\/sessions\/([^/]+)\/(start|stop|restart)$/)) && req.method === 'POST') {
    const name = decodeURIComponent(m[1]);
    const s = state.sessions.get(name) ?? { webhookUrl: '', hmacKey: '' };
    s.status = m[2] === 'stop' ? 'STOPPED' : 'WORKING';
    state.sessions.set(name, s);
    saveSessions();
    return json(res, 201, { name, status: s.status, engine: { engine: 'GOWS' } });
  }
  if ((m = p.match(/^\/api\/sessions\/([^/]+)\/me$/))) return json(res, 200, { id: '5511900000000@c.us', pushName: 'Linha E2E (fake)' });
  if ((m = p.match(/^\/api\/([^/]+)\/auth\/qr$/))) return json(res, 200, { mimetype: 'image/png', data: 'ZmFrZS1xcg==' });
  if ((m = p.match(/^\/api\/([^/]+)\/new-message-id$/))) return json(res, 200, { id: `fake-reserved-${++state.seq}` });
  if ((m = p.match(/^\/api\/([^/]+)\/groups$/))) return json(res, 200, (state.groups.get(decodeURIComponent(m[1])) ?? []).map((g) => ({ JID: g.id, Name: g.subject, ParticipantCount: 3 }))); // GOWS engine shape (client.go ListGroups)
  if ((m = p.match(/^\/api\/(sendText|sendImage|sendFile|sendVideo|sendVoice)$/)) && req.method === 'POST') {
    const r = JSON.parse(body.toString() || '{}');
    if (state.waha.failStatus) return json(res, state.waha.failStatus, { error: 'fake rejection' });
    const id = r.id || `fake-sent-${++state.seq}`;
    state.sends.push({ endpoint: m[1], session: r.session, chatId: r.chatId, text: r.text ?? r.caption ?? '', id, at: Date.now() });
    log('waha: send', m[1], r.chatId, JSON.stringify(r.text ?? '').slice(0, 60));
    return json(res, 201, { id });
  }
  if ((m = p.match(/^\/api\/files\/(.+)$/))) {
    const f = state.files.get(decodeURIComponent(m[1]));
    if (!f) return json(res, 404, { error: 'no such file' });
    res.writeHead(200, { 'content-type': f.mime, 'content-length': f.bytes.length });
    return res.end(f.bytes);
  }
  json(res, 404, { error: `fake WAHA does not implement ${req.method} ${p}` });
});

// Sends one event to OMNIRA the way WAHA does: POST to the session's webhook URL, X-Webhook-Hmac = hex(HMAC-SHA512(key, raw body)).
async function deliver(session, event, { key } = {}) {
  const s = state.sessions.get(session);
  if (!s || !s.webhookUrl) return { status: 0, body: `no webhook registered for session ${session}` };
  const raw = JSON.stringify(event);
  const mac = crypto.createHmac('sha512', key ?? s.hmacKey).update(raw).digest('hex');
  const r = await fetch(s.webhookUrl, { method: 'POST', headers: { 'content-type': 'application/json', 'X-Webhook-Hmac': mac, 'X-Webhook-Hmac-Algorithm': 'sha512' }, body: raw });
  return { status: r.status, body: (await r.text()).slice(0, 300) };
}

// ---------------- CRM / service desk ----------------
const crmServer = http.createServer(async (req, res) => {
  const url = new URL(req.url, 'http://fake');
  const p = url.pathname;
  const body = await readBody(req);
  state.crm.requests.push({ method: req.method, path: p + url.search, body: body.toString().slice(0, 500), at: Date.now() });
  if (state.crm.down) { req.socket.destroy(); return; }
  if (state.crm.delayMs) await sleep(state.crm.delayMs);
  if (req.headers.authorization !== `Bearer ${CRM_TOKEN}`) return json(res, 401, { error: 'unauthorized' });
  let m;
  if (p === '/api/users') return json(res, 200, { users: [], page: 1, pageSize: 1, total: 0, totalPages: 0 });
  if (p === '/api/companies') return json(res, 200, { companies: state.crm.companies });
  if (p === '/api/crm/contacts' && req.method === 'GET') {
    const phone = (url.searchParams.get('phone') ?? '').replace(/\D/g, '');
    const companyId = url.searchParams.get('companyId') ?? '';
    return json(res, 200, { contacts: state.crm.contacts.filter((c) => (!phone || c.phone.replace(/\D/g, '').endsWith(phone.slice(-8))) && (!companyId || String(c.companyId) === companyId)) });
  }
  if (p === '/api/crm/contacts' && req.method === 'POST') {
    const r = JSON.parse(body.toString() || '{}');
    const c = { id: `fake-contact-${++state.seq}`, name: r.name, phone: r.phone, email: '', companyId: r.companyId };
    state.crm.contacts.push(c);
    return json(res, 201, c); // K3GCRMClient.CreateContact reads the object itself
  }
  if (p === '/api/crm/activities' && req.method === 'POST') {
    const r = JSON.parse(body.toString() || '{}');
    return json(res, 201, { id: `fake-activity-${++state.seq}`, type: r.type, subject: r.subject, contactId: r.contactId, companyId: r.companyId, createdAt: new Date().toISOString() });
  }
  if (p === '/api/support/tickets' && req.method === 'POST') {
    const r = JSON.parse(body.toString() || '{}');
    const id = state.crm.nextTicket++;
    const t = { id, statusId: 1, status: 'new', statusLabel: 'Novo', companyId: r.companyId, crmCompany: { id: String(r.companyId), name: 'Empresa' }, name: r.name, content: r.content, date: new Date().toISOString() };
    state.crm.tickets.set(String(id), t);
    return json(res, 201, { ok: true, ticket: t, source: 'fake-crm' });
  }
  if (p === '/api/support/tickets' && req.method === 'GET') {
    const company = url.searchParams.get('companyId') ?? '';
    const want = url.searchParams.get('status') ?? '';
    const items = [...state.crm.tickets.values()].filter((t) => (!company || String(t.companyId) === company) && (!want || String(t.statusId) === want));
    return json(res, 200, { tickets: items, page: 1, pageSize: 50, total: items.length, totalPages: 1 });
  }
  if ((m = p.match(/^\/api\/support\/tickets\/(\d+)\/timeline$/))) {
    const t = state.crm.tickets.get(m[1]);
    if (!t) return json(res, 404, { error: 'not found', code: 'NOT_FOUND' });
    if (req.method === 'POST') {
      const r = JSON.parse(body.toString() || '{}');
      state.notes.push({ ticket: m[1], ...r, at: Date.now() });
      const n = state.notes.length;
      return json(res, 200, { ok: true, source: 'fake-crm', followup: { id: `fake-fu-${n}`, eventId: `fake-fu-${n}` } });
    }
    // /crm/timeline (control) seeds a realistic history for a ticket (the CP.09 screenshots); without it the one default event below
    const seeded = state.crm.seedEvents?.[m[1]];
    const events = [...(seeded ?? [{ id: 'ev-1', eventId: 'ev-1', type: 'ticket.created', author: 'Sistema', date: '2026-11-30T09:00:00Z', content: 'Chamado aberto.', isPrivate: false, attachments: [] }]),
      ...state.notes.filter((n) => n.ticket === m[1]).map((n, i) => ({ id: `fake-fu-${i + 1}`, eventId: `fake-fu-${i + 1}`, type: 'ITILFollowup', author: 'OMNIRA (fake)', date: new Date(n.at).toISOString(), content: n.content ?? n.text ?? '', isPrivate: Boolean(n.private ?? n.isPrivate), attachments: [] }))];
    return json(res, 200, { source: 'fake-crm', timeline: events });
  }
  if ((m = p.match(/^\/api\/support\/tickets\/(\d+)$/))) {
    const t = state.crm.tickets.get(m[1]);
    return t ? json(res, 200, { ticket: t }) : json(res, 404, { error: 'not found', code: 'NOT_FOUND' });
  }
  if ((m = p.match(/^\/api\/support\/tickets\/(\d+)\/status$/)) && req.method === 'PUT') {
    const t = state.crm.tickets.get(m[1]);
    if (!t) return json(res, 404, { error: 'not found', code: 'NOT_FOUND' });
    const r = JSON.parse(body.toString() || '{}');
    t.statusId = r.status; t.status = String(r.status);
    return json(res, 200, { ok: true, ticket: t, source: 'fake-crm' });
  }
  json(res, 404, { error: `fake CRM does not implement ${req.method} ${p}` });
});

// ---------------- Gemini (platform AI) ----------------
// A reply item: { text?, calls?: [{ name, args }], tokens?: { in, out }, status?: <http status to answer with>, hang?: true }. The queue is consumed in order;
// an empty queue answers a plain text so a stray call is visible in the recorded requests, never silently wrong.
const geminiServer = http.createServer(async (req, res) => {
  const body = await readBody(req);
  let parsed = {};
  try { parsed = JSON.parse(body.toString() || '{}'); } catch { /* keep {} */ }
  const inline = [];
  const strip = (v) => {
    if (Array.isArray(v)) return v.map(strip);
    if (v && typeof v === 'object') {
      if (v.inlineData) { inline.push({ mimeType: v.inlineData.mimeType, b64len: String(v.inlineData.data ?? '').length }); return { inlineData: { mimeType: v.inlineData.mimeType, data: `<${String(v.inlineData.data ?? '').length} base64 chars>` } }; }
      return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, strip(x)]));
    }
    return v;
  };
  state.gemini.requests.push({ at: Date.now(), path: req.url, hasKey: Boolean(req.headers['x-goog-api-key']), body: strip(parsed), inline });
  if (state.gemini.down) { req.socket.destroy(); return; }
  if (state.gemini.delayMs) await sleep(state.gemini.delayMs);
  const item = state.gemini.script.shift() ?? { text: 'Sem resposta roteirizada (fake Gemini).' };
  if (item.hang) { await sleep(120000); return; }
  if (item.status) return json(res, item.status, { error: { code: item.status, message: 'fake gemini refused', status: 'RESOURCE_EXHAUSTED' } });
  const parts = [];
  if (item.text) parts.push({ text: item.text });
  for (const c of item.calls ?? []) parts.push({ functionCall: { name: c.name, args: c.args ?? {} } });
  const tin = item.tokens?.in ?? 400, tout = item.tokens?.out ?? 60;
  json(res, 200, { candidates: [{ content: { role: 'model', parts }, finishReason: 'STOP' }], usageMetadata: { promptTokenCount: tin, candidatesTokenCount: tout, totalTokenCount: tin + tout } });
});

// ---------------- clamd ----------------
const avServer = net.createServer((sock) => {
  let buf = Buffer.alloc(0);
  let inStream = false;
  let data = Buffer.alloc(0);
  sock.on('data', (chunk) => {
    buf = Buffer.concat([buf, chunk]);
    for (;;) {
      if (!inStream) {
        const z = buf.indexOf(0);
        if (z < 0) return;
        const cmd = buf.subarray(0, z).toString();
        buf = buf.subarray(z + 1);
        if (cmd === 'zPING') { sock.end('PONG\0'); return; }
        if (cmd === 'zINSTREAM') { inStream = true; continue; }
        sock.end('UNKNOWN COMMAND\0');
        return;
      }
      if (buf.length < 4) return;
      const n = buf.readUInt32BE(0);
      if (n === 0) {
        state.av.scans++;
        sock.end(data.includes('EICAR-STANDARD-ANTIVIRUS-TEST-FILE') ? 'stream: Eicar-Test-Signature FOUND\0' : 'stream: OK\0');
        return;
      }
      if (buf.length < 4 + n) return;
      data = Buffer.concat([data, buf.subarray(4, 4 + n)]);
      buf = buf.subarray(4 + n);
    }
  });
  sock.on('error', () => {});
});

// ---------------- control (specs only) ----------------
const ctlServer = http.createServer(async (req, res) => {
  const url = new URL(req.url, 'http://fake');
  const p = url.pathname;
  const r = JSON.parse((await readBody(req)).toString() || '{}');
  try {
    if (p === '/health') return json(res, 200, { ok: true });
    if (p === '/waha/sessions') return json(res, 200, [...state.sessions.entries()].map(([name, s]) => ({ name, status: s.status, webhookUrl: s.webhookUrl, hasKey: Boolean(s.hmacKey) })));
    if (p === '/waha/message') {
      // an inbound message as WAHA (GOWS) reports it. from: '55...@c.us' (private) or '...@g.us' (group, with participant)
      const id = r.id ?? `fake_in_${++state.seq}`;
      const payload = { id, timestamp: r.timestamp ?? Math.floor(Date.now() / 1000), from: r.from, fromMe: Boolean(r.fromMe), body: r.body ?? '', hasMedia: false };
      if (r.participant) payload.participant = r.participant;
      if (r.pushName) payload._data = { Info: { PushName: r.pushName } };
      if (r.media) {
        const name = `fake-${id}-${r.media.filename ?? 'file'}`;
        state.files.set(name, { bytes: Buffer.from(r.media.b64, 'base64'), mime: r.media.mimetype });
        const s = state.sessions.get(r.session);
        payload.hasMedia = true;
        payload.media = { url: `http://127.0.0.1:${WAHA_PORT}/api/files/${encodeURIComponent(name)}`, mimetype: r.media.mimetype, filename: r.media.filename ?? '' };
        void s;
      }
      const event = { id: r.eventId ?? `evt-${id}`, event: 'message.any', session: r.session, payload };
      return json(res, 200, { ...(await deliver(r.session, event, { key: r.wrongKey ? 'not-the-key' : undefined })), messageId: id });
    }
    if (p === '/waha/ack') {
      const event = { id: r.eventId ?? `evt-ack-${++state.seq}`, event: 'message.ack', session: r.session, payload: { id: r.messageId, ackName: r.ackName, timestamp: Math.floor(Date.now() / 1000) } };
      return json(res, 200, await deliver(r.session, event));
    }
    if (p === '/waha/sends') return json(res, 200, state.sends);
    if (p === '/waha/mode') { Object.assign(state.waha, r); return json(res, 200, state.waha); }
    if (p === '/waha/groups') { state.groups.set(r.session, r.groups ?? []); return json(res, 200, { ok: true }); }
    if (p === '/crm/seed') { if (r.companies) state.crm.companies = r.companies; if (r.contacts) state.crm.contacts = r.contacts; return json(res, 200, { ok: true }); }
    if (p === '/crm/requests') return json(res, 200, state.crm.requests);
    if (p === '/crm/tickets') return json(res, 200, [...state.crm.tickets.values()]);
    if (p === '/crm/mode') { Object.assign(state.crm, { down: Boolean(r.down), delayMs: r.delayMs ?? 0 }); return json(res, 200, { down: state.crm.down }); }
    if (p === '/av') return json(res, 200, state.av);
    if (p === '/gemini/script') { state.gemini.script = r.replies ?? []; return json(res, 200, { queued: state.gemini.script.length }); }
    if (p === '/gemini/requests') return json(res, 200, state.gemini.requests);
    if (p === '/gemini/reset') { state.gemini.requests = []; state.gemini.script = []; return json(res, 200, { ok: true }); }
    if (p === '/gemini/mode') { Object.assign(state.gemini, { down: Boolean(r.down), delayMs: r.delayMs ?? 0 }); return json(res, 200, { down: state.gemini.down }); }
    if (p === '/crm/timeline') { (state.crm.seedEvents ??= {})[String(r.ticket)] = (r.events ?? []).map((e, i) => ({ id: `seed-${r.ticket}-${i + 1}`, eventId: `seed-${r.ticket}-${i + 1}`, attachments: [], isPrivate: false, ...e })); return json(res, 200, { ok: true }); }
    if (p === '/crm/notes') return json(res, 200, state.notes);
    if (p === '/crm/ticket') { const t = state.crm.tickets.get(String(r.id)); if (t) Object.assign(t, r.patch ?? {}); return json(res, 200, { ok: Boolean(t) }); }
    json(res, 404, { error: 'unknown control path' });
  } catch (e) {
    json(res, 500, { error: String(e) });
  }
});

wahaServer.listen(WAHA_PORT, '127.0.0.1');
crmServer.listen(CRM_PORT, process.env.FAKE_CRM_HOST ?? '127.0.0.1');
avServer.listen(AV_PORT, '127.0.0.1');
if (GEMINI_PORT) geminiServer.listen(GEMINI_PORT, '127.0.0.1');
ctlServer.listen(CTL_PORT, '127.0.0.1', () => log(`fake providers up: waha:${WAHA_PORT} crm:${CRM_PORT} clamd:${AV_PORT} control:${CTL_PORT}`));
