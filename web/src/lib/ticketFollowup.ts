import axios from 'axios';
import { handleUnauthorized, isUnauthorized } from './session';
import { scopedHeaders, tenantBase, type DelegatedTarget } from './acting';
import type { MessageItem } from '../types/api';

// "Adicionar ao chamado": a follow-up with messages and files on the CRM ticket the conversation is linked to (POST .../ticket/followup). Nothing here goes to
// WhatsApp. One request per click; the CRM has no idempotency, so an answer that does not prove nothing was written is "uncertain" and only a person's
// decision (after looking at the ticket in the CRM) moves it. A failed file is sent again only when the person asks, to the SAME follow-up.

export const FOLLOWUP_MAX_ATTACHMENTS = 10;
export const FOLLOWUP_MAX_CHARS = 8000;

export type FollowupFileState = 'pending' | 'confirmed' | 'rejected' | 'not_associated' | 'uncertain';

export interface FollowupFile {
  id: string;
  position: number;
  message_id: string;
  name: string;
  mime: string;
  size_bytes: number;
  state: FollowupFileState;
  failure_code?: string;
  manual_resolution?: 'exists' | 'missing';
  send_count: number;
}

/** What reading the CRM ticket's timeline concluded ("Conferir no CRM", automatic). Ids, classes and counts; never the text. */
export type FollowupReadResult = 'confirmed' | 'not_found' | 'partial' | 'ambiguous' | 'unreadable';
export interface FollowupRead {
  scope: 'followup' | 'files';
  result: FollowupReadResult;
  reason?: string;
  truncated: boolean;
  candidates: number;
  files: { id: string; result: 'confirmed' | 'probable' | 'not_found' | 'ambiguous' | 'unknown'; match?: 'name' }[];
}

export interface FollowupResponse {
  outcome: string;
  code?: string;
  attempt_id: string;
  external_ticket_id: string;
  followup_id?: string;
  private: boolean;
  message_count: number;
  attachment_count: number;
  manual_resolution?: 'exists' | 'missing';
  failure_code?: string;
  replayed: boolean;
  files: FollowupFile[];
  read?: FollowupRead;
}

export type AddFollowupResult =
  | { kind: 'ok'; data: FollowupResponse } // 200: the follow-up is on the ticket; read each file's own state
  | { kind: 'uncertain'; data?: FollowupResponse } // 409 NOTE_OUTCOME_UNCERTAIN or no HTTP answer: the follow-up may be in the CRM
  | { kind: 'rejected'; data?: FollowupResponse } // 422 NOTE_REJECTED: the CRM refused it, nothing was written
  | { kind: 'in_progress' }
  | { kind: 'duplicate' }
  | { kind: 'refused'; messageId?: string; reason?: string } // 422 ATTACHMENT_REFUSED: a file cannot be sent, nothing was sent
  | { kind: 'key_reused' }
  | { kind: 'invalid' }
  | { kind: 'too_many' }
  | { kind: 'selection_not_found' }
  | { kind: 'forbidden' }
  | { kind: 'not_found' }
  | { kind: 'unavailable' }
  | { kind: 'conflict'; code?: string };

export type FollowupStateResult =
  | { kind: 'ok'; data: FollowupResponse }
  | { kind: 'refused'; reason?: string }
  | { kind: 'forbidden' }
  | { kind: 'not_found' }
  | { kind: 'conflict'; code?: string }
  | { kind: 'unavailable' }
  | { kind: 'network_error' };

const url = (conversationId: string, target: DelegatedTarget | undefined, rest = '') => `${tenantBase(target)}/conversations/${conversationId}/ticket/followup${rest}`;

export async function addConversationTicketFollowup(params: {
  conversationId: string;
  content: string;
  isPrivate: boolean;
  messageIds: string[];
  attachmentIds: string[];
  idempotencyKey: string;
  target?: DelegatedTarget;
}): Promise<AddFollowupResult> {
  const { conversationId, content, isPrivate, messageIds, attachmentIds, idempotencyKey, target } = params;
  try {
    const res = await axios.post(
      url(conversationId, target),
      { content, private: isPrivate, message_ids: messageIds, attachment_ids: attachmentIds },
      { headers: { ...scopedHeaders(target), 'Idempotency-Key': idempotencyKey, 'Content-Type': 'application/json' } },
    );
    return { kind: 'ok', data: res.data };
  } catch (err: any) {
    if (isUnauthorized(err)) {
      handleUnauthorized();
      return { kind: 'forbidden' };
    }
    const status = err?.response?.status;
    const body = err?.response?.data;
    const code = body?.code;
    switch (status) {
      case 400:
        return { kind: code === 'TOO_MANY_ATTACHMENTS' ? 'too_many' : 'invalid' };
      case 403:
        return { kind: 'forbidden' };
      case 404:
        return { kind: code === 'SELECTION_NOT_FOUND' ? 'selection_not_found' : 'not_found' };
      case 409:
        if (code === 'NOTE_OUTCOME_UNCERTAIN') return { kind: 'uncertain', data: body };
        if (code === 'NOTE_IN_PROGRESS') return { kind: 'in_progress' };
        if (code === 'NOTE_DUPLICATE') return { kind: 'duplicate' };
        return { kind: 'conflict', code };
      case 422:
        if (code === 'ATTACHMENT_REFUSED') return { kind: 'refused', messageId: body?.message_id, reason: body?.reason };
        if (code === 'IDEMPOTENCY_KEY_REUSED') return { kind: 'key_reused' };
        return { kind: 'rejected', data: body?.files ? body : undefined };
      case 503:
        return { kind: 'unavailable' };
      default:
        // No HTTP answer (the request may have left) or an unexpected 5xx: uncertain, never "failed".
        return { kind: 'uncertain' };
    }
  }
}

async function stateCall(run: () => Promise<{ data: FollowupResponse }>): Promise<FollowupStateResult> {
  try {
    const res = await run();
    return { kind: 'ok', data: res.data };
  } catch (err: any) {
    if (isUnauthorized(err)) {
      handleUnauthorized();
      return { kind: 'forbidden' };
    }
    const status = err?.response?.status;
    const code = err?.response?.data?.code;
    if (status === 403) return { kind: 'forbidden' };
    if (status === 404) return { kind: 'not_found' };
    if (status === 409) return { kind: 'conflict', code };
    if (status === 422 && code === 'ATTACHMENT_REFUSED') return { kind: 'refused', reason: err?.response?.data?.reason };
    if (status === 503) return { kind: 'unavailable' };
    return { kind: 'network_error' };
  }
}

export const getConversationTicketFollowup = (p: { conversationId: string; attemptId: string; target?: DelegatedTarget }) =>
  stateCall(() => axios.get(url(p.conversationId, p.target, `/${p.attemptId}`), { headers: scopedHeaders(p.target) }));

/** Sends again ONLY the given files (rejected or not associated), to the follow-up that already exists. Never the text, never a second follow-up. */
export const retryConversationFollowupFiles = (p: { conversationId: string; attemptId: string; fileIds: string[]; target?: DelegatedTarget }) =>
  stateCall(() =>
    axios.post(url(p.conversationId, p.target, `/${p.attemptId}/retry-files`), { file_ids: p.fileIds }, { headers: { ...scopedHeaders(p.target), 'Content-Type': 'application/json' } }),
  );

/**
 * "Conferir no CRM", automatic: the server READS the CRM ticket's timeline and settles only what it can prove (the answer's `read` says what it concluded).
 * Nothing is sent. What it cannot prove stays as it was, for the person's own decision (reconcileConversationFollowup).
 */
export const checkConversationFollowupInCRM = (p: { conversationId: string; attemptId: string; target?: DelegatedTarget }) =>
  stateCall(() =>
    axios.post(url(p.conversationId, p.target, `/${p.attemptId}/reconcile`), { decision: 'auto' }, { headers: { ...scopedHeaders(p.target), 'Content-Type': 'application/json' } }),
  );

/** The person's decision after looking at the ticket in the CRM. Nothing is sent: it only records what they found. */
export const reconcileConversationFollowup = (p: {
  conversationId: string;
  attemptId: string;
  scope: 'followup' | 'files';
  decision: 'exists' | 'missing';
  fileIds?: string[];
  target?: DelegatedTarget;
}) =>
  stateCall(() =>
    axios.post(
      url(p.conversationId, p.target, `/${p.attemptId}/reconcile`),
      { scope: p.scope, decision: p.decision, ...(p.fileIds ? { file_ids: p.fileIds } : {}) },
      { headers: { ...scopedHeaders(p.target), 'Content-Type': 'application/json' } },
    ),
  );

// ---- the text of the record, built from a template the person reviews and edits ----

/** Why a file cannot be selected, from the state of the attachment in the media pipeline; null when it can be. */
export function attachmentBlock(m: Pick<MessageItem, 'media_status'>): string | null {
  switch (m.media_status) {
    case 'clean':
      return null;
    case 'pending':
    case 'quarantined':
      return 'em verificação';
    case 'infected':
    case 'rejected':
      return 'bloqueado';
    default:
      return 'indisponível';
  }
}

export const hasAttachment = (m: MessageItem): boolean => !!m.media_status;

/** The name shown for who wrote a message: the participant's display name in a group, otherwise the customer's name or "Cliente"; never a phone number or an address. */
export function speaker(m: MessageItem, customerName?: string): string {
  if (m.direction === 'outbound') return 'Atendente';
  return m.author_name?.trim() || customerName?.trim() || 'Cliente';
}

const stamp = (iso: string): string => {
  const d = new Date(iso);
  const p = (n: number) => String(n).padStart(2, '0');
  return `${p(d.getDate())}/${p(d.getMonth() + 1)} ${p(d.getHours())}:${p(d.getMinutes())}`;
};

/** The review template: the person's own words first, then the selected messages in order, then a line per file (by name only). */
export function buildFollowupText(selected: MessageItem[], files: MessageItem[], customerName?: string): string {
  const parts: string[] = [];
  if (selected.length > 0) {
    parts.push(
      'Mensagens da conversa:\n' +
        selected
          .map((m) => `[${stamp(m.created_at)}] ${speaker(m, customerName)}: ${m.body?.trim() || (hasAttachment(m) ? '(arquivo)' : '')}`)
          .join('\n'),
    );
  }
  if (files.length > 0) parts.push(`Arquivos anexados: ${files.length}`);
  return parts.join('\n\n');
}

export const FAILURE_TEXT: Record<string, string> = {
  REQUEST_REFUSED: 'o CRM recusou o arquivo',
  ATTACHMENT_FAILED: 'o CRM não aceitou este arquivo',
  TOO_LARGE: 'arquivo grande demais para o CRM',
  UNAUTHORIZED: 'o CRM recusou a credencial',
  TICKET_NOT_FOUND: 'o CRM não achou o chamado',
  SOURCE_UNAVAILABLE: 'o arquivo não pôde ser lido',
  NOT_SENT: 'não foi enviado',
  MANUAL_NOT_FOUND: 'conferido no CRM: não está lá',
  EVENT_ID_NULL: 'o CRM não associou o arquivo ao registro',
  EVENT_ID_MISMATCH: 'o CRM associou o arquivo a outro registro',
  NOT_FOUND_IN_CRM: 'conferido no CRM: não está no registro',
};

/** Why a reading of the CRM settled nothing (a stable code from the server, worded here; never the CRM's own words). */
export const READ_REASON_TEXT: Record<string, string> = {
  NOT_SUPPORTED: 'este CRM não permite ler o chamado',
  PROVIDER_UNAVAILABLE: 'o CRM não respondeu',
  UNAUTHORIZED: 'o CRM recusou a credencial',
  NOT_FOUND: 'o CRM não achou o chamado',
  UNEXPECTED_FORMAT: 'o CRM respondeu em um formato que o OMNIRA não reconhece',
  TRUNCATED: 'a lista que o CRM devolveu veio cortada',
  INCONCLUSIVE: 'havia registros que não deu para comparar',
  FOLLOWUP_NOT_IN_TIMELINE: 'o registro não apareceu na lista lida',
  ATTACHMENTS_NOT_LISTED: 'o CRM não listou os anexos do registro',
  SEVERAL_CANDIDATES: 'há mais de um registro igual no CRM',
  ID_HELD_BY_ANOTHER_ATTEMPT: 'o registro achado já pertence a outro envio',
  CONTENT_NOT_VERIFIED_VERBATIM: 'só vale se o CRM guarda o texto exatamente como foi enviado',
  NETWORK: 'não houve resposta',
};

/** The sentence the person reads for a reading's verdict. */
export function readVerdictText(read: FollowupRead): string {
  const why = read.reason ? READ_REASON_TEXT[read.reason] ?? read.reason : '';
  switch (read.result) {
    case 'confirmed':
      return read.scope === 'followup'
        ? 'Conferido: o registro está no chamado. Nada foi enviado de novo.'
        : 'Conferido: os arquivos estão no registro do chamado. Nada foi enviado de novo.';
    case 'not_found':
      return read.scope === 'followup'
        ? 'Não encontrei este registro no chamado do CRM. A comparação é pelo texto exato, então só vale se o CRM guarda o texto como foi enviado: confirme abaixo antes de enviar de novo.'
        : 'Estes arquivos não estão no registro do CRM. Você pode enviar de novo só eles, ao mesmo registro.';
    case 'partial':
      return 'Alguns arquivos estão no CRM e outros não (veja a lista). Nada foi enviado de novo.';
    case 'ambiguous':
      return `Não deu para decidir sozinho${why ? `: ${why}` : ''}. Confira no CRM.`;
    default:
      return `Não foi possível ler o chamado no CRM${why ? `: ${why}` : ''}. Confira no CRM.`;
  }
}

export const REFUSAL_TEXT: Record<string, string> = {
  no_file: 'a mensagem não tem arquivo',
  being_checked: 'o arquivo ainda está em verificação',
  blocked: 'o arquivo foi bloqueado pela verificação',
  unavailable: 'o arquivo não está mais disponível',
  type_not_allowed: 'este tipo de arquivo não é aceito',
  too_large: 'o arquivo é grande demais',
};
