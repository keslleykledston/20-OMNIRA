import json, sys
c = json.load(sys.stdin)
sv, bad = c["services"], []
for n, s in sv.items():
    if s.get("container_name"):
        bad.append(f"{n}: fixed container_name {s['container_name']}")
    for p in s.get("ports") or []:
        if p.get("host_ip") != "127.0.0.1":
            bad.append(f"{n}: port {p.get('published')} not bound to 127.0.0.1")
for kind in ("networks", "volumes"):
    for n, o in (c.get(kind) or {}).items():
        o = o or {}
        if o.get("external"):
            bad.append(f"{kind[:-1]} {n} is external (shared with another project)")
        if not str(o.get("name", "")).startswith("omnira-hml"):
            bad.append(f"{kind[:-1]} {n}: name {o.get('name')} is not prefixed omnira-hml")
env = lambda svc, k: ((sv.get(svc) or {}).get("environment") or {}).get(k)
want = {"OMNIRA_ENV": "staging", "OMNIRA_AUTH_MODE": "oidc", "OMNIRA_AI_ENABLED": "false",
        "OMNIRA_DEV_AUTH_ENABLED": "false", "OMNIRA_META_ENABLED": "false"}
if env("api", "OMNIRA_AUTH_ADMIN_MFA") != "enforce":
    bad.append(f"api OMNIRA_AUTH_ADMIN_MFA={env('api', 'OMNIRA_AUTH_ADMIN_MFA')!r} (expected enforce in homologation)")
for svc in ("api", "worker"):
    for k, v in want.items():
        if env(svc, k) != v:
            bad.append(f"{svc} {k}={env(svc, k)!r} (expected {v})")
    if (env(svc, "OMNIRA_CRM_ALLOW_HTTP") or "") == "true":
        bad.append(f"{svc} OMNIRA_CRM_ALLOW_HTTP=true (the CRM is called only over https)")
    if (env(svc, "OMNIRA_CRM_PRIVATE_ALLOW") or "").strip():
        bad.append(f"{svc} OMNIRA_CRM_PRIVATE_ALLOW is set (the CRM network policy stays public https 443/8443)")
for line in bad:
    print("FAIL", line)
if not bad:
    print("OK", f"{len(sv)} services: no fixed container names, every published port on 127.0.0.1, own network and volumes, staging + oidc + admin MFA enforce + AI off")
