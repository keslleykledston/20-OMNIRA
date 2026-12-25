import axios from 'axios';
import { useQuery } from '@tanstack/react-query';
import { API_BASE } from './config';
import { authHeaders, currentUserId, getTenantId, handleUnauthorized, isUnauthorized } from './session';
import type { ReplyObligation } from '../types/api';

// Group operations F5 (ADR-0062): the "subject" of a group is the occurrence (service case) seen as a demand, with its evidence (messages, N:N) and an SLA the
// server computes. Everything here is a client of the server's answers: the SLA, the counts and who may do what are never decided in the browser.
// The whole feature is behind a per-company switch (`group_case_subjects`): with it off the routes answer 403 and the screen simply has no subjects.

export type SubjectStatus = 'open' | 'investigating' | 'waiting' | 'resolved' | 'closed' | 'cancelled';
export type SubjectClassification = 'informative' | 'duplicate' | 'no_action';
export type SlaState = 'ok' | 'at_risk' | 'breached' | 'none';
export type EvidenceRelation = 'origin' | 'evidence' | 'reply';

export interface SubjectSla {
  state: SlaState;
  reason?: 'no_policy' | 'no_queue' | 'cancelled' | 'calendar_unavailable';
  sla_due_at?: string;
  sla_risk_at?: string;
  sla_origin_at?: string;
}

export interface GroupSubject {
  id: string;
  case_number: string;
  title: string;
  status: SubjectStatus;
  priority: 'low' | 'normal' | 'high' | 'urgent';
  classification?: SubjectClassification | null;
  assigned_agent_id?: string | null;
  assigned_team_id?: string | null;
  opened_at: string;
  resolved_at?: string | null;
  reopen_count: number;
  version: number;
  evidence_count: number;
  open_reply_obligations: number;
  sla: SubjectSla;
}

export interface SubjectEvidence {
  service_case_id: string;
  message_id: string;
  relation: EvidenceRelation;
  created_by_user_id?: string;
  created_at: string;
  message_created_at: string;
  direction: string;
}

export const subjectsKey = (tenantId: string, conversationId: string) => ['group-subjects', tenantId, conversationId] as const;
export const subjectEvidenceKey = (tenantId: string, conversationId: string, caseId: string) => ['group-subject-evidence', tenantId, conversationId, caseId] as const;

const convBase = (conversationId: string) => `${API_BASE}/tenants/${getTenantId()}/inbox/conversations/${conversationId}`;
const caseBase = (caseId: string) => `${API_BASE}/tenants/${getTenantId()}/service-cases/${caseId}`;
const ifMatch = (version: number) => `"${version}"`;

async function call<T>(run: () => Promise<{ data: T }>): Promise<T> {
  try {
    return (await run()).data;
  } catch (err) {
    if (isUnauthorized(err)) handleUnauthorized();
    throw err;
  }
}

export const subjectsAPI = {
  /** Every subject (newest first, at most 100): open and resolved ones are split on screen, so one request serves the whole section. */
  list: async (conversationId: string, signal?: AbortSignal): Promise<GroupSubject[]> => {
    const data = await call<{ items?: GroupSubject[] }>(() => axios.get(`${convBase(conversationId)}/subjects`, { params: { status: 'all' }, headers: authHeaders(), signal }));
    return data.items ?? [];
  },
  evidence: async (conversationId: string, caseId: string, signal?: AbortSignal): Promise<SubjectEvidence[]> => {
    const data = await call<{ items?: SubjectEvidence[] }>(() => axios.get(`${convBase(conversationId)}/subjects/${caseId}/evidence`, { headers: authHeaders(), signal }));
    return data.items ?? [];
  },
  /** On demand (opening the picker), never once per rendered message. */
  ofMessage: async (conversationId: string, messageId: string, signal?: AbortSignal): Promise<GroupSubject[]> => {
    const data = await call<{ items?: GroupSubject[] }>(() => axios.get(`${convBase(conversationId)}/messages/${messageId}/subjects`, { headers: authHeaders(), signal }));
    return data.items ?? [];
  },
  addEvidence: (conversationId: string, caseId: string, messageId: string) =>
    call<SubjectEvidence>(() => axios.post(`${convBase(conversationId)}/subjects/${caseId}/evidence`, { message_id: messageId, relation: 'evidence' }, { headers: authHeaders() })),
  removeEvidence: (conversationId: string, caseId: string, messageId: string) =>
    call<void>(() => axios.delete(`${convBase(conversationId)}/subjects/${caseId}/evidence/${messageId}`, { headers: authHeaders() })),

  // The state of the occurrence stays on /service-cases (the same doors the protocol panel uses), each one conditional on the version this screen saw.
  resolve: (s: Pick<GroupSubject, 'id' | 'version'>, body: ResolveBody) =>
    call<unknown>(() => axios.post(`${caseBase(s.id)}/status`, body, { headers: { ...authHeaders(), 'If-Match': ifMatch(s.version) } })),
  reopen: (s: Pick<GroupSubject, 'id' | 'version'>, reason: string) =>
    call<unknown>(() => axios.post(`${caseBase(s.id)}/status`, { status: 'investigating', reason: reason.trim() }, { headers: { ...authHeaders(), 'If-Match': ifMatch(s.version) } })),
  classify: (s: Pick<GroupSubject, 'id' | 'version'>, classification: SubjectClassification | '') =>
    call<unknown>(() => axios.patch(`${caseBase(s.id)}`, { classification }, { headers: { ...authHeaders(), 'If-Match': ifMatch(s.version) } })),

  /**
   * F8/B1: opens a NEW subject of a group WITHOUT a service session (the occurrence is tied straight to the conversation). `key` is the Idempotency-Key: the same key and body
   * is a replay (200 with the same subject), the same key with another body is a 422. The group is named in the path; nothing else about the company is sent.
   */
  create: (conversationId: string, body: CreateSubjectBody, key: string) =>
    call<GroupSubject>(() => axios.post(`${convBase(conversationId)}/subjects`, body, { headers: { ...authHeaders(), 'Idempotency-Key': key } })),

  /** F3 obligation tied to (or freed from) a subject; the obligation's own version is the guard. */
  linkObligation: (conversationId: string, o: Pick<ReplyObligation, 'id' | 'version'>, caseId: string | null) =>
    call<ReplyObligation>(() => axios.patch(`${convBase(conversationId)}/reply-obligations/${o.id}`, { version: o.version, service_case_id: caseId }, { headers: authHeaders() })),
};

export interface CreateSubjectBody {
  title: string;
  origin_message_id?: string;
  evidence_message_ids?: string[];
}

export interface ResolveBody {
  status: 'resolved';
  resolution: string;
  resolve_obligations?: true;
}

/** Payload of "resolver": the obligations go with it ONLY when the person ticked the box; the field is absent otherwise (the server default is "never implied"). */
export function buildResolveBody(resolution: string, alsoResolveObligations: boolean): ResolveBody {
  const body: ResolveBody = { status: 'resolved', resolution: resolution.trim() };
  if (alsoResolveObligations) body.resolve_obligations = true;
  return body;
}

const SLA_LABEL: Record<Exclude<SlaState, 'none'>, { text: string; tone: 'ok' | 'warn' | 'danger' }> = {
  ok: { text: 'No prazo', tone: 'ok' },
  at_risk: { text: 'Em risco', tone: 'warn' },
  breached: { text: 'Vencido', tone: 'danger' },
};

function shortDate(iso?: string): string {
  if (!iso) return '';
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleString('pt-BR', { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' });
}

/** Text of the SLA seal. `none` shows NOTHING: no target exists, so none is made up. A resolved subject is judged by when it was resolved, the server already did that. */
export function slaBadge(sla: SubjectSla | undefined): { text: string; tone: 'ok' | 'warn' | 'danger'; detail?: string } | null {
  if (!sla || sla.state === 'none') return null;
  const base = SLA_LABEL[sla.state];
  if (!base) return null;
  const due = shortDate(sla.sla_due_at);
  return { ...base, detail: due ? `Prazo: ${due}` : undefined };
}

const OPEN: SubjectStatus[] = ['open', 'investigating', 'waiting'];
export const isOpenSubject = (s: Pick<GroupSubject, 'status'>) => OPEN.includes(s.status);
/** resolved can be reopened; closed and cancelled are final. */
export const canReopenSubject = (s: Pick<GroupSubject, 'status'>) => s.status === 'resolved';

export const STATUS_LABEL: Record<SubjectStatus, string> = {
  open: 'Aberto', investigating: 'Em tratamento', waiting: 'Aguardando', resolved: 'Resolvido', closed: 'Encerrado', cancelled: 'Cancelado',
};
export const CLASSIFICATION_LABEL: Record<SubjectClassification, string> = { informative: 'Informativo', duplicate: 'Duplicado', no_action: 'Sem ação' };
export const RELATION_LABEL: Record<EvidenceRelation, string> = { origin: 'Origem do pedido', evidence: 'Evidência', reply: 'Resposta' };

export function responsibleLabel(s: Pick<GroupSubject, 'assigned_agent_id'>): string {
  if (!s.assigned_agent_id) return 'Sem responsável';
  return s.assigned_agent_id === currentUserId() ? 'Você' : 'Outro atendente';
}

/** 409 (state/evidence rule, version_conflict) and 412 (stale If-Match): somebody else changed it first. */
export function isSubjectConflict(err: unknown): boolean {
  const status = (err as { response?: { status?: number } } | null)?.response?.status;
  return status === 409 || status === 412;
}

export function describeSubjectError(err: unknown): string {
  const status = (err as { response?: { status?: number } } | null)?.response?.status;
  if (status === 409 || status === 412) return 'Este assunto foi alterado por outra pessoa. A lista foi atualizada; confira e tente de novo.';
  if (status === 403) return 'Você não tem permissão para esta ação.';
  if (status === 404) return 'Assunto ou mensagem não encontrado.';
  if (status === 422 || status === 400) return 'Não foi possível aplicar esta ação a este assunto.';
  return 'Não foi possível concluir a ação. Tente de novo.';
}

/** Wording for the refusals of "Novo assunto" (403 switch off / no permission, 409 not a group, 422 invalid body or key reused, 503 service off). */
export function describeCreateSubjectError(err: unknown): string {
  const status = (err as { response?: { status?: number } } | null)?.response?.status;
  if (status === 403) return 'Você não tem permissão para abrir assuntos neste grupo, ou o recurso não está liberado para esta empresa.';
  if (status === 404) return 'Grupo não encontrado.';
  if (status === 409) return 'Esta conversa não é um grupo; o assunto não foi criado.';
  if (status === 422 || status === 400) return 'O assunto não foi criado: confira o título (até 200 caracteres) e tente de novo.';
  if (status === 503) return 'O módulo de atendimento não está disponível agora. O assunto não foi criado; tente mais tarde.';
  return 'Não foi possível criar o assunto. Tente de novo.';
}

/** Evidence has its own rules: the message of origin stays, a final subject is not edited. */
export function describeEvidenceError(err: unknown): string {
  const status = (err as { response?: { status?: number } } | null)?.response?.status;
  if (status === 409) return 'Esta evidência não pode ser alterada (mensagem de origem, assunto já encerrado ou outra origem já definida).';
  if (status === 422) return 'Esta mensagem não pertence a esta conversa.';
  return describeSubjectError(err);
}

/** The shared read of the group's subjects. 403 = the company's switch is off (or no access): `available` is false and nothing about subjects is shown. */
export function useGroupSubjects(conversationId: string, enabled: boolean) {
  const tenantId = getTenantId();
  const q = useQuery({
    queryKey: subjectsKey(tenantId, conversationId),
    queryFn: ({ signal }) => subjectsAPI.list(conversationId, signal),
    enabled: enabled && !!conversationId,
    retry: false,
    staleTime: 15_000,
    refetchOnWindowFocus: false,
  });
  const status = (q.error as { response?: { status?: number } } | null)?.response?.status;
  const denied = q.isError && (status === 403 || status === 404 || status === 409);
  return { ...q, denied, available: enabled && !denied, subjects: q.data ?? [] };
}

/** Scrolls the conversation to a message already on screen. An older one that is not loaded is said so, never faked. Returns whether it was found. */
export function scrollToMessage(messageId: string): boolean {
  const el = document.getElementById(`message-${messageId}`);
  if (!el) return false;
  el.scrollIntoView({ block: 'center', behavior: 'smooth' });
  el.focus({ preventScroll: true });
  return true;
}

