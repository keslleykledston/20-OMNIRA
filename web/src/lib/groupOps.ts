import axios from 'axios';
import { API_BASE } from './config';
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from './session';
import type { InboxCommunitiesSummary, InboxCounts, ReplyObligation } from '../types/api';

// Group operations F3 (ADR-0062) client: aggregates of the inbox tabs, the caller's read cursor and the reply obligations of a group.
// Every call goes to the tenant the session is on; the server decides what the caller may see (RLS), nothing here is authority.

const base = (conversationId: string) => `${API_BASE}/tenants/${getTenantId()}/inbox/conversations/${conversationId}`;

async function call<T>(run: () => Promise<{ data: T }>): Promise<T> {
  try {
    return (await run()).data;
  } catch (err) {
    if (isUnauthorized(err)) handleUnauthorized();
    throw err;
  }
}

export const obligationsKey = (tenantId: string, conversationId: string) => ['reply-obligations', tenantId, conversationId] as const;

export const communitiesSummaryKey = (tenantId: string) => ['inbox-communities-summary', tenantId] as const;

export const groupOpsAPI = {
  /** F8: the per-community summary of the Grupos tab. Members only: 403/404 (switch off, no community.read) means "no community filter", never an error on screen. */
  communitiesSummary: (signal?: AbortSignal) =>
    call<InboxCommunitiesSummary>(() => axios.get(`${API_BASE}/tenants/${getTenantId()}/inbox/communities/summary`, { headers: authHeaders(), signal })),

  counts: (signal?: AbortSignal) =>
    call<InboxCounts>(() => axios.get(`${API_BASE}/tenants/${getTenantId()}/inbox/counts`, { headers: authHeaders(), signal })),

  /** Moves the caller's own cursor forward to the newest message actually shown. */
  markRead: (conversationId: string, upToMessageId: string) =>
    call<{ advanced: boolean }>(() => axios.post(`${base(conversationId)}/read`, { up_to_message_id: upToMessageId }, { headers: authHeaders() })),

  obligations: async (conversationId: string, signal?: AbortSignal): Promise<ReplyObligation[]> => {
    const data = await call<{ items?: ReplyObligation[] }>(() => axios.get(`${base(conversationId)}/reply-obligations`, { params: { status: 'all' }, headers: authHeaders(), signal }));
    return data.items ?? [];
  },

  /** Manual triage: "this message needs an answer". Idempotent per message on the server. */
  create: (conversationId: string, originMessageId: string) =>
    call<ReplyObligation>(() => axios.post(`${base(conversationId)}/reply-obligations`, { origin_message_id: originMessageId }, { headers: authHeaders() })),

  command: (conversationId: string, obligation: Pick<ReplyObligation, 'id' | 'version'>, action: 'resolve' | 'dismiss' | 'reopen') =>
    call<ReplyObligation>(() => axios.post(`${base(conversationId)}/reply-obligations/${obligation.id}/${action}`, { version: obligation.version }, { headers: authHeaders() })),
};

/** 409 version_conflict / invalid_state: somebody else changed it first, so the list is read again. */
export function isObligationConflict(err: unknown): boolean {
  const e = err as { response?: { status?: number } } | null;
  return e?.response?.status === 409;
}

export function describeObligationError(err: unknown): string {
  const status = (err as { response?: { status?: number } } | null)?.response?.status;
  if (status === 409) return 'Esta pendência foi alterada por outra pessoa. A lista foi atualizada; confira e tente de novo.';
  if (status === 403) return 'Você não tem permissão para tratar respostas pendentes neste grupo.';
  if (status === 404) return 'Mensagem ou pendência não encontrada.';
  if (status === 422) return 'Não foi possível marcar esta mensagem.';
  return 'Não foi possível concluir a ação. Tente de novo.';
}

/** Pending-reply marker of a row: the server's count (the team's, capped at 99). Nothing for zero/absent. */
export function obligationsBadge(count: number | undefined | null): { text: string; label: string } | null {
  if (typeof count !== 'number' || !Number.isFinite(count) || count <= 0) return null;
  if (count >= 99) return { text: '99+', label: '99+ respostas pendentes' };
  return { text: String(count), label: count === 1 ? '1 resposta pendente' : `${count} respostas pendentes` };
}

/** Unread badge of a HUB row (the caller's own unread, capped at 20 there): "20+" when the server says it was cut. */
export function hubUnreadBadge(count: number | undefined, capped?: boolean): { text: string; label: string } | null {
  if (!count || count < 0) return null;
  if (capped) return { text: `${count}+`, label: `Mais de ${count} mensagens não lidas` };
  return { text: String(count), label: count === 1 ? '1 mensagem não lida' : `${count} mensagens não lidas` };
}
