import type { ConversationCapabilities, ConversationItem, InboxCounts, MessageItem } from '../types/api';

// 'unclassified' and 'internal' filter by conversation_kind (ADR-0018); the default list leaves internal conversations out.
export type InboxSegment = 'all' | 'waiting' | 'mine' | 'my_groups' | 'unclassified' | 'internal' | 'spam' | 'closed';

const DAY_MS = 86_400_000;

function startOfDay(d: Date): number {
  return new Date(d.getFullYear(), d.getMonth(), d.getDate()).getTime();
}

/** WhatsApp-style time of the last activity: today HH:mm, "Ontem", weekday within a week, else dd/mm/aa. */
export function inboxTimeLabel(iso: string | undefined, now: Date = new Date()): string {
  if (!iso) return '';
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '';
  const days = Math.round((startOfDay(now) - startOfDay(date)) / DAY_MS);
  if (days <= 0) return date.toLocaleTimeString('pt-BR', { hour: '2-digit', minute: '2-digit' });
  if (days === 1) return 'Ontem';
  if (days < 7) return date.toLocaleDateString('pt-BR', { weekday: 'short' });
  return date.toLocaleDateString('pt-BR', { day: '2-digit', month: '2-digit', year: '2-digit' });
}

export type WaitTone = 'muted' | 'warning' | 'danger';

export interface WaitInfo {
  label: string;
  tone: WaitTone;
}

export interface WaitThresholds {
  warnMinutes: number;
  dangerMinutes: number;
}

// Display thresholds for the list only — not a contractual SLA, just "how long has this customer
// been waiting". Each tenant can change them in Configurações; these are the standard values.
export const DEFAULT_WAIT_THRESHOLDS: WaitThresholds = { warnMinutes: 30, dangerMinutes: 120 };

/** How long the customer has been waiting for an answer; null when nobody is waiting. */
export function waitInfo(
  waitingSince: string | undefined,
  now: Date = new Date(),
  thresholds: WaitThresholds = DEFAULT_WAIT_THRESHOLDS,
): WaitInfo | null {
  if (!waitingSince) return null;
  const since = new Date(waitingSince).getTime();
  if (Number.isNaN(since)) return null;
  const minutes = Math.max(1, Math.floor((now.getTime() - since) / 60_000));
  const label =
    minutes < 60 ? `${minutes} min` : minutes < 1440 ? `${Math.floor(minutes / 60)} h` : `${Math.floor(minutes / 1440)} d`;
  const tone: WaitTone =
    minutes >= thresholds.dangerMinutes ? 'danger' : minutes >= thresholds.warnMinutes ? 'warning' : 'muted';
  return { label, tone };
}

const TYPE_LABEL: Record<string, string> = {
  image: 'Foto',
  video: 'Vídeo',
  audio: 'Áudio',
  ptt: 'Áudio',
  voice: 'Áudio',
  document: 'Documento',
  sticker: 'Figurinha',
  location: 'Localização',
  contact: 'Contato',
  poll: 'Enquete',
  unsupported: 'Conteúdo não suportado',
};

/** One-line preview of the last message ("Você: " when we wrote it; media shown by its kind). */
export function previewText(conv: Pick<ConversationItem, 'last_message_preview' | 'last_message_type' | 'last_message_direction' | 'last_message_at'>): string {
  if (!conv.last_message_at) return 'Sem mensagens';
  const body = (conv.last_message_preview ?? '').replace(/\s+/g, ' ').trim();
  const text = body || TYPE_LABEL[(conv.last_message_type ?? '').toLowerCase()] || 'Mensagem';
  return conv.last_message_direction === 'outbound' ? `Você: ${text}` : text;
}

/** Day separator in a thread: "Hoje", "Ontem", or the full date. */
export function dayLabel(iso: string, now: Date = new Date()): string {
  const date = new Date(iso);
  if (Number.isNaN(date.getTime())) return '';
  const days = Math.round((startOfDay(now) - startOfDay(date)) / DAY_MS);
  if (days === 0) return 'Hoje';
  if (days === 1) return 'Ontem';
  return date.toLocaleDateString('pt-BR', { weekday: 'long', day: 'numeric', month: 'long', year: 'numeric' });
}

/** Messages oldest → newest (what a chat shows), de-duplicated by id: refetching paged results can overlap. */
export function sortChronological(messages: MessageItem[]): MessageItem[] {
  const byId = new Map<string, MessageItem>();
  for (const m of messages) byId.set(m.id, m);
  return [...byId.values()].sort((a, b) => {
    const t = new Date(a.created_at).getTime() - new Date(b.created_at).getTime();
    return t !== 0 ? t : a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
  });
}

// ---- Group operations F3/F4 (ADR-0062): tabs, badges and what the server allows on a conversation ----

/** The inbox tabs Todos | Individuais | Grupos; the value is the `view` the API takes. */
export type InboxView = 'all' | 'private' | 'group';

export const INBOX_VIEWS: { id: InboxView; label: string }[] = [
  { id: 'all', label: 'Todos' },
  { id: 'private', label: 'Individuais' },
  { id: 'group', label: 'Grupos' },
];

/** The `view` query parameter: only sent while the company has the tabs on (the server ignores it otherwise, but a list without tabs stays exactly as it was). */
export function viewParam(view: InboxView, viewsEnabled: boolean): InboxView | undefined {
  return viewsEnabled ? view : undefined;
}

/** Row badge of unread messages: "99+" when the server capped it, nothing for zero/absent. */
export function unreadBadge(count: number | undefined, capped?: boolean): string | null {
  if (!count || count < 0) return null;
  if (capped || count > 99) return '99+';
  return String(count);
}

/** Accessible name of the unread badge. */
export function unreadLabel(count: number | undefined, capped?: boolean): string {
  const badge = unreadBadge(count, capped);
  if (!badge) return '';
  if (badge === '99+') return 'Mais de 99 mensagens não lidas';
  return badge === '1' ? '1 mensagem não lida' : `${badge} mensagens não lidas`;
}

/** Distinct-conversation counters of a tab, from the server (never computed here); null when the server did not send them or the feature is off. */
export function tabCounts(counts: InboxCounts | undefined, view: InboxView): { unread: number | null; pending: number | null } {
  const v = counts?.views?.[view];
  if (!v) return { unread: null, pending: null };
  return {
    unread: counts.features?.unread ? v.unread_conversations : null,
    pending: counts.features?.reply_obligations && view !== 'private' ? v.open_reply_obligation_groups : null,
  };
}

/** Next tab for a keyboard arrow/Home/End on the tablist; null for any other key. */
export function nextViewForKey(current: InboxView, key: string): InboxView | null {
  const ids = INBOX_VIEWS.map((v) => v.id);
  const i = ids.indexOf(current);
  if (key === 'ArrowRight') return ids[(i + 1) % ids.length];
  if (key === 'ArrowLeft') return ids[(i - 1 + ids.length) % ids.length];
  if (key === 'Home') return ids[0];
  if (key === 'End') return ids[ids.length - 1];
  return null;
}

/** What the screen offers on a conversation. Without `capabilities` (switch off, old backend) everything session-related stays on, as before. */
export interface SessionCaps {
  canClaim: boolean;
  canTransfer: boolean;
  canFinalize: boolean;
  sessionLifecycle: boolean;
  canTriage: boolean;
  erpEnabled: boolean;
}

export function sessionCaps(capabilities: ConversationCapabilities | undefined | null): SessionCaps {
  if (!capabilities) {
    return { canClaim: true, canTransfer: true, canFinalize: true, sessionLifecycle: true, canTriage: false, erpEnabled: true };
  }
  return {
    canClaim: capabilities.can_claim !== false,
    canTransfer: capabilities.can_transfer !== false,
    canFinalize: capabilities.can_finalize !== false,
    sessionLifecycle: capabilities.session_lifecycle !== false,
    canTriage: capabilities.can_triage === true,
    erpEnabled: capabilities.erp_enabled !== false,
  };
}

/** A group conversation whose session lifecycle is off (group_lifecycle_policy ON): no claim/transfer/finalize, no protocol age. */
export function isSessionlessGroup(conv: Pick<ConversationItem, 'conversation_kind' | 'capabilities'> | null | undefined): boolean {
  return conv?.conversation_kind === 'group' && conv.capabilities?.session_lifecycle === false;
}

export const GROUP_SESSION_NOT_ALLOWED_TEXT = 'Grupos não têm atendimento com responsável: qualquer pessoa autorizada responde, sem assumir, transferir ou finalizar.';

/** True for the RFC 9457 409 the API answers when a session operation reaches a group with the lifecycle policy on. */
export function isGroupSessionProblem(err: unknown): boolean {
  const e = err as { response?: { status?: number; data?: unknown } } | null;
  if (e?.response?.status !== 409) return false;
  const data = e.response.data;
  if (data && typeof data === 'object') return (data as { code?: string }).code === 'group_session_operation_not_allowed';
  return typeof data === 'string' && data.includes('group_session_operation_not_allowed');
}

/** The newest message a person has actually seen in the loaded thread: the last one that is not still being sent. */
export function lastReadableMessageId(messages: MessageItem[]): string | null {
  for (let i = messages.length - 1; i >= 0; i -= 1) {
    const m = messages[i];
    if (m.status === 'queued' || m.status === 'pending' || m.status === 'failed' || m.id.startsWith('tmp-')) continue;
    return m.id;
  }
  return null;
}
