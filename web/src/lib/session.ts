import { ctxForget, ctxGet, ctxRemove, ctxSet } from './workspaceContext'
import { forgetAllTabs } from './hubTabs'
import { queryClient } from './queryClient'

// Session values for the inbox pages. The JWT lives under "token" (lib/store.ts);
// the tenant comes from the backend login response.
export const TOKEN_KEY = 'token';
export const TENANT_KEY = 'tenantId';
export const USER_KEY = 'user';
export const SESSION_KEY = 'sessionActive';

export function getAuthToken(): string {
  return localStorage.getItem(TOKEN_KEY) || localStorage.getItem('jwtToken') || '';
}

export function getTenantId(): string {
  return ctxGet(TENANT_KEY);
}

export function authHeaders(): Record<string, string> {
  const token = getAuthToken();
  return token ? { Authorization: `Bearer ${token}` } : {};
}

export function saveSession(token: string, tenantId: string | undefined, user: unknown): void {
	// a new session never starts from what another person loaded in this tab (the cache keys do not carry the person)
	queryClient.clear();
	if (token) localStorage.setItem(TOKEN_KEY, token);
	else localStorage.removeItem(TOKEN_KEY);
	// a person with no company of their own (Hub only) must not inherit the company of whoever was here before
	if (tenantId) ctxSet(TENANT_KEY, tenantId);
	else ctxRemove(TENANT_KEY);
	// a new sign-in never starts acting for a hub because an earlier session ended without signing out
	ctxRemove('actingHub');
	ctxRemove('actingName');
	localStorage.setItem(USER_KEY, JSON.stringify(user));
	localStorage.setItem(SESSION_KEY, 'true');
}

export function hasSession(): boolean {
	return !!getAuthToken() || localStorage.getItem(SESSION_KEY) === 'true';
}

// Modules that keep a person's work in MEMORY (unsent drafts) register here to let it go when the session ends.
const sessionEndHooks: Array<() => void> = [];
export function onSessionEnd(fn: () => void): void {
	sessionEndHooks.push(fn);
}

// Things this browser keeps per conversation for the person who worked on them (a ticket being created and its idempotency key): they leave with the sign-out.
const PER_PERSON_PREFIXES = ['omnira.ticket-'];

export function clearSession(): void {
	// 'actingHub'/'actingName': the delegated context (lib/acting.ts) never survives a sign-out
	[TOKEN_KEY, TENANT_KEY, USER_KEY, SESSION_KEY, 'jwtToken', 'actingHub', 'actingName'].forEach((k) => localStorage.removeItem(k));
	// the operation this tab worked in goes too (lib/workspaceContext.ts keeps it per tab)
	ctxForget([TENANT_KEY, 'actingHub', 'actingName']);
	// the attendances open as tabs in the Hub inbox (ids only, lib/hubTabs.ts) do not outlive the sign-in either
	forgetAllTabs();
	try {
		for (let i = localStorage.length - 1; i >= 0; i--) {
			const k = localStorage.key(i);
			if (k && PER_PERSON_PREFIXES.some((p) => k.startsWith(p))) localStorage.removeItem(k);
		}
	} catch {
		/* storage blocked: nothing was kept */
	}
	sessionEndHooks.forEach((fn) => fn());
	// and what the person loaded (hubs, companies, conversations) is not left in memory for whoever signs in next in this tab
	queryClient.clear();
}

// A 401 from the API means the token is missing/expired (the backend keys are per process):
// drop the session and send the user to the login page.
export function handleUnauthorized(): void {
  clearSession();
	void fetch('/api/v1/auth/logout', { method: 'POST', credentials: 'same-origin' }).catch(() => undefined);
  if (!window.location.pathname.includes('/login')) {
    window.location.replace('/login');
  }
}

export function isUnauthorized(err: unknown): boolean {
  return (err as { response?: { status?: number } })?.response?.status === 401;
}

/** The signed-in user's display name as the login response stored it, or '' when unknown (never guessed). */
export function currentUserName(): string {
  try {
    const u = JSON.parse(localStorage.getItem(USER_KEY) || 'null') as { name?: string; display_name?: string } | null
    return (u?.name || u?.display_name || '').trim()
  } catch {
    return ''
  }
}

/** The signed-in user's id as the login response stored it, or '' when unknown (never guessed). */
export function currentUserId(): string {
  try {
    const u = JSON.parse(localStorage.getItem(USER_KEY) || 'null') as { id?: string; user_id?: string } | null
    return u?.id || u?.user_id || ''
  } catch {
    return ''
  }
}
