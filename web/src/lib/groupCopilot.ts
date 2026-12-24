import axios from 'axios';
import { useQuery } from '@tanstack/react-query';
import { API_BASE } from './config';
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from './session';
import { getActingHub } from './acting';

// Group operations F7 (ADR-0062 / ADR-0060, P08): the suggestions of the group's copilot. A suggestion is NEVER an action: it only proposes, and every command here
// (accept, reject) is a person's. The text of a suggestion is generated content: it is rendered as plain text only, never as HTML or markdown.
// The whole feature is behind the company's `group_copilot_subjects` switch: with it off the routes answer 403 and the section does not exist.

export type SuggestionKind = 'assign_message' | 'new_subject' | 'reply_obligation' | 'subject_summary' | 'reply_draft' | 'case_comment_draft';
export type SuggestionStatus = 'proposed' | 'accepted' | 'rejected' | 'superseded' | 'expired';
export type Confidence = 'high' | 'medium' | 'low';

export interface CopilotSuggestion {
  id: string;
  conversation_id: string;
  kind: SuggestionKind;
  status: SuggestionStatus;
  service_case_id?: string;
  external_ticket_id?: string;
  title?: string;
  text?: string;
  evidence_message_ids: string[];
  confidence: Confidence;
  version: number;
  created_at: string;
}

export interface AcceptResult {
  suggestion: CopilotSuggestion;
  applied?: Record<string, unknown>;
  draft?: { kind: 'subject_summary' | 'reply_draft' | 'case_comment_draft'; text: string; service_case_id?: string; external_ticket_id?: string };
}

export const copilotKey = (tenantId: string, conversationId: string) => ['group-copilot-suggestions', tenantId, conversationId] as const;

const base = (conversationId: string) => `${API_BASE}/tenants/${getTenantId()}/inbox/conversations/${conversationId}/copilot/suggestions`;

async function call<T>(run: () => Promise<{ data: T }>): Promise<T> {
  try {
    return (await run()).data;
  } catch (err) {
    if (isUnauthorized(err)) handleUnauthorized();
    throw err;
  }
}

export const copilotAPI = {
  list: async (conversationId: string, signal?: AbortSignal): Promise<CopilotSuggestion[]> => {
    const data = await call<{ items?: CopilotSuggestion[] }>(() => axios.get(base(conversationId), { params: { status: 'proposed' }, headers: authHeaders(), signal }));
    return data.items ?? [];
  },
  accept: (conversationId: string, id: string) => call<AcceptResult>(() => axios.post(`${base(conversationId)}/${id}/accept`, {}, { headers: authHeaders() })),
  reject: (conversationId: string, id: string, reason: string) => call<CopilotSuggestion>(() => axios.post(`${base(conversationId)}/${id}/reject`, { reason: reason.trim() }, { headers: authHeaders() })),
};

/** The composer's draft key of a conversation (the same one the chat uses), so an accepted draft lands in the right composer. */
export const composerKey = (conversationId: string) => `${getTenantId()}:${getActingHub() || 'member'}:${conversationId}`;

export function errorCode(err: unknown): string {
  const data = (err as { response?: { data?: unknown } } | null)?.response?.data as { code?: unknown } | string | undefined;
  return data && typeof data === 'object' && typeof data.code === 'string' ? data.code : '';
}
const httpStatus = (err: unknown) => (err as { response?: { status?: number } } | null)?.response?.status;

export type AcceptFailure = 'superseded' | 'invalid_state' | 'needs_session' | 'forbidden' | 'invalid_reference' | 'error';
export function acceptFailure(err: unknown): AcceptFailure {
  const status = httpStatus(err);
  const code = errorCode(err);
  if (status === 409 && code === 'superseded') return 'superseded';
  if (status === 409 && code === 'invalid_state') return 'invalid_state';
  if (status === 409 && code === 'subject_needs_session') return 'needs_session';
  if (status === 403) return 'forbidden';
  if (status === 422 || status === 404) return 'invalid_reference';
  return 'error';
}

export const ACCEPT_FAILURE_TEXT: Record<AcceptFailure, string> = {
  superseded: 'A situação mudou depois desta sugestão; ela foi arquivada. Nada foi aplicado.',
  invalid_state: 'Esta sugestão já foi decidida por outra pessoa. A lista foi atualizada.',
  needs_session: 'Abrir um assunto novo exige um atendimento ativo neste grupo. Inicie o atendimento para poder aceitar esta sugestão, ou crie o assunto manualmente.',
  forbidden: 'Você não pode aceitar esta sugestão: falta permissão ou o recurso necessário está desligado para esta empresa. Nada foi aplicado.',
  invalid_reference: 'Algo citado por esta sugestão não existe mais nesta conversa. Nada foi aplicado.',
  error: 'Não foi possível aceitar agora. Nada foi aplicado; tente de novo.',
};

/** 403/404/409 on the list: the switch is off (or no access, or not a group): the section is simply absent. */
export function useGroupCopilot(conversationId: string, enabled: boolean) {
  const tenantId = getTenantId();
  const q = useQuery({
    queryKey: copilotKey(tenantId, conversationId),
    queryFn: ({ signal }) => copilotAPI.list(conversationId, signal),
    enabled: enabled && !!conversationId,
    retry: false,
    staleTime: 15_000,
    refetchOnWindowFocus: false,
  });
  const status = httpStatus(q.error);
  const denied = q.isError && (status === 403 || status === 404 || status === 409);
  return { ...q, denied, suggestions: (q.data ?? []).filter((s) => s.status === 'proposed') };
}

export const KIND_LABEL: Record<SuggestionKind, string> = {
  assign_message: 'Vincular mensagens a um assunto', new_subject: 'Novo assunto', reply_obligation: 'Marcar resposta pendente',
  subject_summary: 'Resumo do assunto', reply_draft: 'Rascunho de resposta', case_comment_draft: 'Rascunho de comentário no chamado',
};
export const CONFIDENCE_LABEL: Record<Confidence, string> = { high: 'Confiança alta', medium: 'Confiança média', low: 'Confiança baixa' };

/** What the suggestion proposes, in one sentence of plain text: the first thing the person reads. `subjectLabel` names the subject it is about, when known. */
export function describeSuggestion(s: CopilotSuggestion, subjectLabel?: string): string {
  const n = s.evidence_message_ids.length;
  const msgs = `${n} ${n === 1 ? 'mensagem' : 'mensagens'}`;
  const subj = subjectLabel ? ` ${subjectLabel}` : ' deste grupo';
  switch (s.kind) {
    case 'assign_message': return `Vincular ${msgs} ao assunto${subj}.`;
    case 'new_subject': return `Abrir um novo assunto${s.title ? ` “${s.title}”` : ''} e vincular ${msgs}.`;
    case 'reply_obligation': return `Marcar que ${n === 1 ? 'a mensagem abaixo precisa' : 'as mensagens abaixo precisam'} de resposta${subjectLabel ? ` (assunto ${subjectLabel})` : ''}.`;
    case 'subject_summary': return `Resumo do assunto${subj}, para leitura. Aceitar não altera nada.`;
    case 'reply_draft': return 'Rascunho de resposta ao grupo. Aceitar só coloca o texto no campo de mensagem; nada é enviado.';
    case 'case_comment_draft': return `Rascunho de comentário para o chamado${s.external_ticket_id ? ` #${s.external_ticket_id}` : ''} do assunto${subj}. Aceitar abre a prévia; nada é enviado sem a sua confirmação.`;
    default: return 'Sugestão do Copiloto.';
  }
}

/** Accepting the text kinds writes nothing: it hands the text over. */
export const isDraftKind = (k: SuggestionKind) => k === 'reply_draft' || k === 'case_comment_draft' || k === 'subject_summary';

export function whenShort(iso?: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleString('pt-BR', { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' });
}
