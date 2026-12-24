import axios from 'axios';
import { API_BASE } from './config';
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from './session';
import type { InboxCounts, ReplyObligation } from '../types/api';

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

export const groupOpsAPI = {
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
