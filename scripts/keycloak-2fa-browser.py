"""A minimal browser for Keycloak's server-rendered sign-in pages (no JavaScript needed), used by scripts/test-keycloak-2fa.sh.

It follows redirects, keeps cookies, recognises the pages it meets (login, OTP, register authenticator, update password) and fills them.
The TOTP code is computed from the secret Keycloak puts in the "register authenticator" page (RFC 6238, HMAC-SHA1, 6 digits, 30 s),
exactly what an authenticator app does with the QR code. Standard library only. Nothing here talks to production.
"""
import base64
import hashlib
import hmac
import html.parser
import http.cookiejar
import json
import struct
import time
import urllib.error
import urllib.parse
import urllib.request


def totp(secret: str, at: float | None = None, step: int = 30, digits: int = 6) -> tuple[str, int]:
    """Keycloak's HmacOTP uses the secret's bytes as the key (the QR code carries their base32)."""
    counter = int((at if at is not None else time.time()) // step)
    mac = hmac.new(secret.encode(), struct.pack(">Q", counter), hashlib.sha1).digest()
    off = mac[-1] & 0x0F
    code = (struct.unpack(">I", mac[off:off + 4])[0] & 0x7FFFFFFF) % (10 ** digits)
    return str(code).zfill(digits), counter


class _Form(html.parser.HTMLParser):
    def __init__(self):
        super().__init__()
        self.forms, self._cur, self.text = [], None, []

    def handle_starttag(self, tag, attrs):
        a = dict(attrs)
        if tag == "form":
            self._cur = {"action": a.get("action", ""), "id": a.get("id", ""), "inputs": {}}
            self.forms.append(self._cur)
        elif tag in ("input", "button") and self._cur is not None and a.get("name"):
            if a.get("type") in ("checkbox", "radio") and "checked" not in a:
                return
            if tag == "button" or a["name"].startswith("cancel"):  # e.g. "cancel-aia" on application initiated actions: never sent
                return
            self._cur["inputs"].setdefault(a["name"], a.get("value", ""))

    def handle_endtag(self, tag):
        if tag == "form":
            self._cur = None

    def handle_data(self, data):
        if data.strip():
            self.text.append(data.strip())


USED_COUNTERS = set()


class _NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *a, **k):
        return None


class Browser:
    def __init__(self):
        self.jar = http.cookiejar.CookieJar()
        self.opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(self.jar), _NoRedirect)
        self.used_counters = USED_COUNTERS  # Keycloak refuses a code twice (any browser): wait for the next one
        self.pages = []

    def request(self, url, data=None):
        body = urllib.parse.urlencode(data).encode() if data is not None else None
        req = urllib.request.Request(url, data=body)
        try:
            res = self.opener.open(req, timeout=120)
            return res.status, res.headers, res.read().decode("utf-8", "replace"), res.geturl()
        except urllib.error.HTTPError as e:
            return e.code, e.headers, e.read().decode("utf-8", "replace"), url

    def code(self, secret):
        while True:
            c, counter = totp(secret)
            if (secret, counter) not in self.used_counters:
                self.used_counters.add((secret, counter))
                return c
            time.sleep(1)

    def sign_in(self, url, username, password, *, secret=None, new_password=None, stop_prefix, wrong_code=False, max_steps=25):
        """Runs a sign-in from url until a redirect starts with stop_prefix. Returns dict(final=url, pages=[...], secret=...)."""
        pages, data, method_url = [], None, url
        posted_login = False  # the page answering a login POST directly (no redirect) is the login form again only when refused
        for _ in range(max_steps):
            status, headers, body, _ = self.request(method_url, data)
            data = None
            if status in (301, 302, 303, 307, 308):
                posted_login = False
                loc = urllib.parse.urljoin(method_url, headers["Location"])
                if loc.startswith(stop_prefix):
                    self.pages = pages
                    return {"final": loc, "pages": pages, "secret": secret}
                method_url = loc
                continue
            p = _Form()
            p.feed(body)
            form = next((f for f in p.forms if f["action"]), None)
            text = " ".join(p.text)
            if form is None:
                pages.append(f"page-without-form({status})")
                self.pages = pages
                return {"final": None, "pages": pages, "secret": secret, "status": status, "text": text[:400]}
            fields, action = dict(form["inputs"]), urllib.parse.urljoin(method_url, form["action"].replace("&amp;", "&"))
            if "totpSecret" in fields:  # register an authenticator (CONFIGURE_TOTP)
                pages.append("configure-totp")
                secret = fields["totpSecret"]
                fields["totp"] = self.code(secret)
                fields["userLabel"] = "lab"
            elif "otp" in fields:  # code of a registered authenticator
                pages.append("otp")
                if not secret:
                    pages.append("otp-asked-without-secret")
                    self.pages = pages
                    return {"final": None, "pages": pages, "secret": secret, "text": text[:400]}
                fields["otp"] = "000000" if wrong_code else self.code(secret)
                if wrong_code:
                    wrong_code = False  # only the first attempt
                    pages.append("wrong-code-sent")
            elif "password-new" in fields:  # UPDATE_PASSWORD
                pages.append("update-password")
                fields["password-new"] = fields["password-confirm"] = new_password
                password = new_password
            elif "username" in fields or "password" in fields:
                if posted_login:  # the login form again as the direct answer to sending it: refused
                    pages.append("login-refused")
                    self.pages = pages
                    return {"final": None, "pages": pages, "secret": secret, "text": text[:400]}
                pages.append("login" if "username" in fields else "relogin")
                fields["username"] = username
                fields["password"] = password
                posted_login = True
                data, method_url = fields, action
                continue
            else:
                pages.append("unknown-form:" + form["id"])
                self.pages = pages
                return {"final": None, "pages": pages, "secret": secret, "text": text[:400]}
            posted_login = False
            data, method_url = fields, action
        self.pages = pages
        return {"final": None, "pages": pages, "secret": secret, "text": "too many steps"}


def jwt_claims(token: str) -> dict:
    payload = token.split(".")[1]
    return json.loads(base64.urlsafe_b64decode(payload + "=" * (-len(payload) % 4)))
