import { WhatsAppName } from '../contacts/WhatsAppName';
import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query';
import axios from 'axios';
import clsx from 'clsx';
import { MessageItem, ConversationItem } from '../../types/api';
import { API_BASE } from '../../lib/config';
import { authHeaders, currentUserId, currentUserName, getTenantId, handleUnauthorized, isUnauthorized } from '../../lib/session';
import { useQuickReplies } from '../../hooks/useQuickReplies';
import { useRealtimeEvents } from '../../hooks/useRealtimeEvents';
import { useThreadScroll } from '../../hooks/useThreadScroll';
import MessageBubble from './MessageBubble';
import MessageComposer from './MessageComposer';
import { windowLeft } from '../../lib/windowLeft';
import { getActingHub, isActing } from '../../lib/acting';
import { uploadAttachment, removeAttachment, describeAttachmentError } from '../../lib/attachments';
import { Icon } from '../primitives';
import { dayLabel, GROUP_SESSION_NOT_ALLOWED_TEXT, isGroupSessionProblem, isSessionlessGroup, lastReadableMessageId, sessionCaps, sortChronological } from '../../lib/inboxModel';
import { describeObligationError, groupOpsAPI, obligationsKey } from '../../lib/groupOps';
import { useGroupSubjects } from '../../lib/groupSubjects';
import SubjectLinkDialog from './SubjectLinkDialog';
import GroupErpFollowupDialog from './GroupErpFollowupDialog';
import { capOn, capReason, useGroupErpCapabilities } from '../../lib/groupErp';
import { useChannelLines, useConversationChannel } from '../../lib/channelLines';
import { ChannelBadge } from './ChannelBadge';
import { ChannelOrigin } from './ChannelOrigin';
import { TemplateSendDialog } from './TemplateSendDialog';
import FinalizeDialog from './FinalizeDialog';
import { finalizedNotice } from '../../lib/attendance';
import { emitInboxNotice, useInboxNotice } from '../../lib/inboxNotice';
import { useAccess } from '../../lib/useAccess';
import TenantContextBar from './TenantContextBar';
import ProtocolTag from '../service/ProtocolTag';
import ExternalHoldPanel, { HOLDER_LABEL, isHeldExternally } from './ExternalHoldPanel';
import { senderLabel, sameSpeaker } from '../../lib/senderLabel';
import { collapseAdjacentEvents, knownEvents, mergeTimeline, type TimelineEvent } from '../../lib/timelineEvents';
import TimelineEventLine from './TimelineEventLine';
import type { MentionCandidate } from '../../lib/mentions';

interface ChatPaneProps {
  conversationId: string;
  onBack?: () => void;
  onToggleContext?: () => void;
  onNavigateToMessage?: (messageId: string) => void;
  /** Group operations F3: the company has the read cursor on (views_enabled); the newest message shown is then reported as read. */
  markReadEnabled?: boolean;
}

export default function ChatPane({ conversationId, onBack, onToggleContext, onNavigateToMessage, markReadEnabled = false }: ChatPaneProps) {
  const tenantId = getTenantId();
  const queryClient = useQueryClient();
  const [sending, setSending] = useState(false);
  const [sendError, setSendError] = useState<string | null>(null);
  // 409/412: the conversation changed under the person (another holder, a close, a transfer); offer to read it again instead of retrying blind
  const [staleHint, setStaleHint] = useState(false);
  // One Idempotency-Key per distinct text: a retry after a network failure or a
  // timeout re-sends the same key, so the backend (required header, 8-128 chars
  // of [A-Za-z0-9._:-] per contracts/openapi/omnira-v1.yaml) never queues a
  // duplicate for the same attempt.
  const pendingSend = useRef<{ text: string; attachmentId?: string; replyTo?: string; mentions?: string; key: string } | null>(null);
  // ADR-0062 G2b: the message a person is answering in a group (quoted at the provider); cleared after a send or on cancel
  const [replyTo, setReplyTo] = useState<MessageItem | null>(null);

  const lines = useChannelLines();
  const channel = useConversationChannel(conversationId);
  const cs = channel.data;
  const windowClosed = !!cs && cs.window_required && !cs.window_open;
  const channelDown = !!cs && !cs.can_send_text;
  // ADR-0062 G2b: a group is answered from here when its line can send to groups (the server says so); otherwise the notice stays
  const groupUnsupported = !!cs && !!cs.group && !cs.group_send_supported;

  // Fetch conversation details
  const { data: conversationData } = useQuery({
    queryKey: ['inbox-conversation-detail', tenantId, conversationId],
    queryFn: async ({ signal }) => {
      try {
        const res = await axios.get(
          `${API_BASE}/tenants/${tenantId}/inbox/conversations/${conversationId}`,
          { headers: authHeaders(), signal }
        );
        return res.data as ConversationItem;
      } catch (err) {
        if (isUnauthorized(err)) handleUnauthorized();
        throw err;
      }
    },
    enabled: !!tenantId && !!conversationId,
    refetchInterval: isActing() ? 15_000 : false, // a slow poll as a net for a dropped stream while attending through a Hub (ADR-0040 phase 05)
  });

  // Fetch messages: the API pages newest-first; older pages load when the user scrolls to the top.
  const {
    data: messagesData,
    hasNextPage,
    isFetchingNextPage,
    fetchNextPage,
  } = useInfiniteQuery({
    queryKey: ['inbox-messages', tenantId, conversationId],
    initialPageParam: '' as string,
    queryFn: async ({ pageParam, signal }) => {
      try {
        const res = await axios.get(
          `${API_BASE}/tenants/${tenantId}/inbox/conversations/${conversationId}/messages`,
          { params: { limit: 100, cursor: pageParam || undefined }, headers: authHeaders(), signal }
        );
        return res.data as { items?: MessageItem[]; has_more?: boolean; next_cursor?: string };
      } catch (err) {
        if (isUnauthorized(err)) handleUnauthorized();
        throw err;
      }
    },
    getNextPageParam: (last) => (last.has_more && last.next_cursor ? last.next_cursor : undefined),
    enabled: !!tenantId && !!conversationId,
    refetchInterval: isActing() ? 15_000 : false,
  });

  // Oldest first, newest at the bottom next to the composer. Pages can overlap after a refetch
  // (a new message shifts the boundary), so de-duplicate by id.
  const messages = useMemo(
    () => sortChronological(messagesData?.pages.flatMap((page) => page.items ?? []) ?? []),
    [messagesData]
  );

  // What happened to the attendance (taken, handed over, protocol, finalized), drawn between the messages. It is an extra: if it cannot be read the thread
  // is just the messages, as before.
  const { data: timelineData } = useQuery({
    queryKey: ['inbox-timeline', tenantId, conversationId],
    queryFn: async () => {
      const res = await axios.get(`${API_BASE}/tenants/${tenantId}/inbox/conversations/${conversationId}/timeline`, { headers: authHeaders() });
      return knownEvents((res.data as { items?: unknown }).items) as TimelineEvent[];
    },
    enabled: !!tenantId && !!conversationId,
    retry: false,
    refetchInterval: isActing() ? 15_000 : false,
  });
  const selfId = currentUserId() || null;
  const thread = useMemo(() => collapseAdjacentEvents(mergeTimeline(messages, timelineData ?? [], !!hasNextPage), selfId), [messages, timelineData, hasNextPage, selfId]);

  // Derived, never copied into state: a copy kept the previous conversation on screen while the next one loaded (data of A under B).
  const conversation: ConversationItem | null = conversationData && conversationData.id === conversationId ? conversationData : null;
  const caps = sessionCaps(conversation?.capabilities);
  const sessionless = isSessionlessGroup(conversation);
  const line = (lines.data ?? []).find((l) => l.id === conversation?.channel_connection_id);
  // respostas rápidas ("/" no campo): as da empresa e as da fila desta conversa
  const quickReplies = useQuickReplies(conversation?.queue_id, undefined, !!conversation);

  // Realtime events
  useRealtimeEvents({
    tenantId,
    conversationId,
    onEvent: () => {
      void queryClient.invalidateQueries({ queryKey: ['inbox-messages', tenantId, conversationId] });
      void queryClient.invalidateQueries({ queryKey: ['inbox-timeline', tenantId, conversationId] });
      void queryClient.invalidateQueries({ queryKey: ['inbox-conversation-detail', tenantId, conversationId] });
      void queryClient.invalidateQueries({ queryKey: ['service-session'] }); // the company or the state of the protocol may have changed on another screen
      // CONTEXT.2C: a new message can turn a caught-up context-view stale again; ContextIntelligencePanel's own
      // polling only runs WHILE already stale, so without this a message arriving after it caught up would never
      // be noticed until a manual refresh or remount (Codex review round 3).
      void queryClient.invalidateQueries({ queryKey: ['inbox-context-view', tenantId, conversationId] });
    },
  });

  // Scrolling (open on the newest, follow what arrives, keep position when older pages load): see
  // useThreadScroll. A message we sent always scrolls into view.
  const followSent = useCallback((m: MessageItem) => m.direction === 'outbound', []);
  const { scrollRef, contentRef, atBottom, onScroll, requestOlder, jumpToBottom } = useThreadScroll({
    threadKey: conversationId,
    messages,
    alwaysFollow: followSent,
    hasMore: !!hasNextPage,
    isFetchingMore: isFetchingNextPage,
    fetchMore: fetchNextPage,
  });

  // Read cursor (F3): after a short pause, tell the server the newest message actually on screen. One cursor per person, forward only; other conversations are
  // never touched and a failure is silent (the screen works without it).
  const lastShownId = lastReadableMessageId(messages.filter((m) => m.conversation_id === conversationId));
  const lastMarkedRef = useRef<string | null>(null);
  useEffect(() => {
    lastMarkedRef.current = null;
  }, [conversationId]);
  useEffect(() => {
    if (!markReadEnabled || !lastShownId || !atBottom || lastMarkedRef.current === lastShownId) return undefined;
    const t = window.setTimeout(() => {
      if (document.visibilityState === 'hidden') return;
      lastMarkedRef.current = lastShownId;
      groupOpsAPI
        .markRead(conversationId, lastShownId)
        .then((r) => {
          if (r.advanced) {
            void queryClient.invalidateQueries({ queryKey: ['inbox-conversations', tenantId] });
            void queryClient.invalidateQueries({ queryKey: ['inbox-counts', tenantId] });
          }
        })
        .catch(() => {
          lastMarkedRef.current = null; // try again with the next change; nothing is shown
        });
    }, 800);
    return () => window.clearTimeout(t);
  }, [markReadEnabled, lastShownId, atBottom, conversationId, queryClient, tenantId]);
  const [triaging, setTriaging] = useState<string | null>(null);
  const markNeedsReply = async (messageId: string) => {
    setTriaging(messageId);
    try {
      await groupOpsAPI.create(conversationId, messageId);
      emitInboxNotice(conversationId, 'Mensagem marcada: precisa de resposta.');
      void queryClient.invalidateQueries({ queryKey: obligationsKey(tenantId, conversationId) });
      void queryClient.invalidateQueries({ queryKey: ['inbox-counts', tenantId] });
    } catch (err) {
      if (isUnauthorized(err)) handleUnauthorized();
      else setSendError(describeObligationError(err));
    } finally {
      setTriaging(null);
    }
  };

  const [claiming, setClaiming] = useState(false);
  const [showTemplates, setShowTemplates] = useState(false);
  const [showFinalize, setShowFinalize] = useState(false);
  const [notice, clearNotice] = useInboxNotice(conversationId);
  // relógio de um minuto: a contagem da janela de 24 h anda sem depender de chegar mensagem nova
  const [windowNow, setWindowNow] = useState(() => Date.now());
  useEffect(() => {
    const t = window.setInterval(() => setWindowNow(Date.now()), 60_000);
    return () => window.clearInterval(t);
  }, []);
  // Ao chegar a hora de a janela fechar, pergunta de novo ao servidor (a fonte da verdade): sem isso a tela diria "a janela fechou"
  // e ainda ofereceria texto livre até alguém recarregar.
  const windowExpiresAt = cs?.window_required && cs.window_open ? cs.window_expires_at : undefined;
  useEffect(() => {
    if (!windowExpiresAt) return undefined;
    const wait = new Date(windowExpiresAt).getTime() - Date.now() + 500;
    if (!Number.isFinite(wait) || wait > 2_147_000_000) return undefined; // fora do alcance de um timer
    const t = window.setTimeout(() => void queryClient.invalidateQueries({ queryKey: ['conversation-channel', tenantId, conversationId] }), Math.max(wait, 0));
    return () => window.clearTimeout(t);
  }, [windowExpiresAt, queryClient, tenantId, conversationId]);
  const { can, data: access } = useAccess();
  const metaLine = !!cs && cs.window_required;
  // Read the conversation, its context and its messages again: what a person does after a 409/412, or when the holder changed.
  const refreshConversation = async () => {
    setSendError(null);
    setStaleHint(false);
    for (const key of ['inbox-conversation-detail', 'inbox-context', 'inbox-messages', 'inbox-timeline', 'conversation-channel']) {
      await queryClient.invalidateQueries({ queryKey: [key, tenantId, conversationId] });
    }
    void queryClient.invalidateQueries({ queryKey: ['inbox-conversations', tenantId] });
  };
  const claim = async () => {
    setClaiming(true);
    setSendError(null);
    try {
      await axios.post(`${API_BASE}/tenants/${tenantId}/inbox/conversations/${conversationId}/assign`, {}, { headers: authHeaders() });
      await queryClient.invalidateQueries({ queryKey: ['inbox-conversation-detail', tenantId, conversationId] });
      await queryClient.invalidateQueries({ queryKey: ['inbox-context', tenantId, conversationId] });
      void queryClient.invalidateQueries({ queryKey: ['inbox-conversations', tenantId] });
      void queryClient.invalidateQueries({ queryKey: ['service-session'] }); // the claim may have opened the protocol
      emitInboxNotice(conversationId, 'Atendimento assumido por você.');
    } catch (err: any) {
      if (isUnauthorized(err)) handleUnauthorized();
      else {
        setStaleHint(err?.response?.status === 409 && !isGroupSessionProblem(err));
        setSendError(isGroupSessionProblem(err) ? GROUP_SESSION_NOT_ALLOWED_TEXT : err?.response?.status === 409 ? 'Este atendimento acabou de ser assumido por outro operador ou por um CRM.' : claimErrorMessage(err));
      }
    } finally {
      setClaiming(false);
    }
  };
  // ADR-0048: an application holds it (assigned_to_user_id is empty for it, which must NOT read as "free to claim")
  const heldByCRM = isHeldExternally(conversation?.control?.kind);
  const unassigned = !!conversation && conversation.status !== 'closed' && !conversation.assigned_to_user_id && !heldByCRM && conversation.conversation_kind !== 'internal';
  const mine = !!conversation?.assigned_to_user_id && conversation.assigned_to_user_id === currentUserId();
  const ownerName = conversation?.assigned_to_name?.trim() || '';
  const isGroup = conversation?.conversation_kind === 'group';
  const owner = heldByCRM
    ? 'Aplicação externa (CRM)'
    : !conversation?.assigned_to_user_id
    ? isGroup ? 'Atendimento compartilhado' : 'Sem responsável'
    : mine
      ? ownerName ? `${ownerName} (você)` : 'Você'
      : ownerName || 'Outro atendente';

  // a group is attended by several people at once: whoever may attend writes, no matter who holds it (ADR-0062). Without the key the server refuses.
  const groupReadOnly = isGroup && !!access && !can('conversation.claim') && !can('conversation.manage');
  // the reply action is offered where the composer is: a group the person can answer from here (open, line supports it)
  const canAnswerGroup = isGroup && !!cs && !!cs.group_send_supported && cs.can_send_text && conversation?.status !== 'closed' &&
    !heldByCRM && !groupReadOnly;

  // a 1:1 conversation: the same action, where the line can quote (the WhatsApp line connected by QR code; the Cloud API sends without the quote)
  const canAnswerDirect = !isGroup && conversation?.conversation_kind !== 'internal' && !!cs && cs.can_send_text && !cs.window_required &&
    conversation?.status !== 'closed' && !heldByCRM && (mine || (!!conversation?.assigned_to_user_id && can('conversation.manage')));
  const canReply = canAnswerGroup || canAnswerDirect;
  // Group operations F5: tie messages to the group's subjects. Offered only when the server has the subjects on (the list answers 403 otherwise) and the person may edit.
  // Which subjects a message already sits in is asked only when its picker opens, never per rendered message.
  const subjectsFeature = useGroupSubjects(conversationId, isGroup);
  const canLinkSubjects = isGroup && subjectsFeature.available && !subjectsFeature.isError && can('service.update') && conversation?.status !== 'closed';
  // F6: "Enviar ao chamado" from the selection. Offered only when the ERP central is on and the capabilities say commenting is allowed; otherwise the reason is said.
  const erpFeature = useGroupErpCapabilities(conversationId, isGroup);
  const erpOn = isGroup && erpFeature.visible && conversation?.status !== 'closed';
  const canSendToTicket = erpOn && capOn(erpFeature.caps, 'comment');
  const [sendTarget, setSendTarget] = useState<string[] | null>(null);
  const [linkTarget, setLinkTarget] = useState<string[] | null>(null);
  const [selecting, setSelecting] = useState(false);
  const [selectedIds, setSelectedIds] = useState<string[]>([]);
  useEffect(() => {
    setLinkTarget(null);
    setSendTarget(null);
    setSelecting(false);
    setSelectedIds([]);
  }, [conversationId]);
  const toggleSelected = (id: string) => setSelectedIds((prev) => (prev.includes(id) ? prev.filter((x) => x !== id) : [...prev, id]));
  // who can be mentioned with "@": the people who wrote in this group. An extra: without it the "@" is just a character.
  const { data: mentionCandidates } = useQuery({
    queryKey: ['inbox-mention-candidates', tenantId, conversationId],
    queryFn: async () => {
      const res = await axios.get(`${API_BASE}/tenants/${tenantId}/inbox/conversations/${conversationId}/mention-candidates`, { headers: authHeaders() });
      const items = (res.data as { items?: unknown }).items;
      return (Array.isArray(items) ? items : []).filter((it): it is MentionCandidate => !!it && typeof it.id === 'string' && typeof it.name === 'string' && it.name !== '');
    },
    enabled: !!tenantId && !!conversationId && canAnswerGroup,
    retry: false,
    staleTime: 60_000,
  });

  const handleSendMessage = async (text: string, attachmentId?: string, mentions?: MentionCandidate[]): Promise<boolean> => {
    // a file may go without a caption; plain text still needs text
    if (!text.trim() && !attachmentId) return false;

    setSending(true);
    setSendError(null);

    // Reuse the key on a retry of the exact same text; a different text is a
    // new attempt and gets its own key.
    const quoted = replyTo?.id;
    const mentioned = (mentions ?? []).map((m) => ({ participant_id: m.id, name: m.name }));
    const mentionKey = mentioned.map((m) => m.participant_id).join(',');
    if (pendingSend.current?.text !== text || pendingSend.current?.attachmentId !== attachmentId || pendingSend.current?.replyTo !== quoted || pendingSend.current?.mentions !== mentionKey) {
      pendingSend.current = { text, attachmentId, replyTo: quoted, mentions: mentionKey, key: crypto.randomUUID() };
    }
    const idempotencyKey = pendingSend.current.key;

    try {
      await axios.post(
        `${API_BASE}/tenants/${tenantId}/inbox/conversations/${conversationId}/messages`,
        { text, ...(attachmentId ? { attachment_id: attachmentId } : {}), ...(quoted ? { reply_to_message_id: quoted } : {}), ...(mentioned.length ? { mentions: mentioned } : {}) },
        { headers: { ...authHeaders(), 'Idempotency-Key': idempotencyKey } }
      );
      pendingSend.current = null;
      setReplyTo(null);
      // Reset and refetch
      void queryClient.invalidateQueries({ queryKey: ['inbox-messages', tenantId, conversationId] });
      return true;
    } catch (err: any) {
      if (isUnauthorized(err)) { handleUnauthorized(); return false; }
      setStaleHint(err?.response?.status === 409 || err?.response?.status === 412);
      setSendError(attachmentId ? describeAttachmentError(err) : describeSendError(err));
      return false;
    } finally {
      setSending(false);
    }
  };

  return (
    <div className="flex flex-col h-full bg-surface">
      {/* Header */}
      <div className="flex items-center justify-between px-4 py-2.5 border-b border-border-subtle">
        <div className="flex items-center gap-3 flex-1 min-w-0">
          {onBack && (
            <button
              onClick={onBack}
              className="md:hidden p-1 hover:bg-surface-muted rounded-control"
              title="Voltar"
            >
              <Icon name="arrow-left" />
            </button>
          )}
          <span className="hidden h-9 w-9 flex-shrink-0 items-center justify-center rounded-full bg-surface-muted text-xs font-semibold text-text-secondary sm:flex">
            {(conversation?.group_name || conversation?.contact_name || '?').split(/\s+/).filter(Boolean).slice(0, 2).map((p) => p[0]).join('').toUpperCase() || '?'}
          </span>
          <div className="min-w-0">
            <h3 className="font-semibold text-text-primary truncate">
              {conversation?.group_name || conversation?.contact_name}
            </h3>
            {conversation?.conversation_kind === 'group' && (
              <p className="truncate text-[11px] text-text-secondary">Grupo{conversation.group_account_name ? ` · ${conversation.group_account_name}` : ''}</p>
            )}
            <WhatsAppName principal={conversation?.contact_name} whatsapp={conversation?.contact_whatsapp_name} />
            <p className="flex items-center gap-1.5 truncate text-[11px] text-text-secondary">
              <ChannelOrigin source={line?.provider ?? 'whatsapp'} detail={line?.label} />
              <span className="truncate">
                {line ? (line.provider_kind === 'official' ? 'WhatsApp oficial' : 'WhatsApp') : 'Canal não informado'} · {conversation?.contact_phone}
              </span>
              {(lines.data ?? []).length > 1 && <ChannelBadge line={line} />}
            </p>
          </div>
        </div>

        {/* Actions */}
        <div className="flex gap-2">
          {onToggleContext && (
            <button
              onClick={onToggleContext}
              className="p-2 hover:bg-surface-muted rounded-control"
              title="Detalhes do atendimento"
              aria-label="Abrir detalhes do atendimento"
            >
              <Icon name="info" />
            </button>
          )}
        </div>
      </div>

      <TenantContextBar />
      {conversation && (
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1 border-b border-border-subtle bg-surface px-4 py-1.5 text-xs">
          {sessionless ? (
            <>
              <span className="rounded-pill bg-accent-primary-soft px-2 py-0.5 font-medium text-accent-primary">Grupo monitorado</span>
              <span className="inline-flex items-center gap-1 text-text-secondary">
                <Icon name="contacts" size={12} />
                {conversation.group_account_name ? conversation.group_account_name : 'Sem empresa vinculada'}
              </span>
            </>
          ) : (
            <>
              <span
                className={clsx(
                  'rounded-pill px-2 py-0.5 font-medium',
                  conversation.status === 'closed' ? 'bg-status-muted text-text-secondary' : 'bg-status-success-soft text-status-success',
                )}
              >
                {conversation.status === 'closed' ? 'Finalizado' : 'Em atendimento'}
              </span>
              <span className="inline-flex items-center gap-1 text-text-secondary">
                <Icon name="contacts" size={12} />
                {owner}
              </span>
            </>
          )}
          {!sessionless && conversation.control && conversation.status !== 'closed' && (
            <span className="rounded-pill bg-surface-muted px-2 py-0.5 text-text-secondary" title="Quem atende esta conversa agora">
              {HOLDER_LABEL[conversation.control.kind] ?? conversation.control.kind}
            </span>
          )}
          {unassigned && !groupReadOnly && caps.canClaim && !sessionless && (
            <button type="button" onClick={() => void claim()} disabled={claiming} title={isGroup ? 'Opcional: em grupo, todos podem responder sem assumir' : undefined} className={clsx('ml-auto inline-flex items-center gap-1.5 rounded-control px-3 py-1 text-xs font-medium transition-colors focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary focus-visible:ring-offset-1 disabled:opacity-60', isGroup ? 'border border-border-strong bg-surface text-text-primary hover:bg-surface-hover' : 'bg-accent-primary text-on-accent hover:bg-accent-primary-hover')}>
              <Icon name="user-plus" size={14} />
              {claiming ? 'Assumindo…' : 'Assumir atendimento'}
            </button>
          )}
          {mine && caps.canFinalize && conversation.status !== 'closed' && conversation.conversation_kind !== 'internal' && (!isActing() || can('conversation.finalize')) && (
            <button type="button" onClick={() => setShowFinalize(true)} className="ml-auto inline-flex items-center gap-1.5 rounded-control border border-border-strong bg-surface px-3 py-1 text-xs font-medium text-text-primary transition-colors hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary focus-visible:ring-offset-1">
              <Icon name="check-circle" size={14} />
              Finalizar
            </button>
          )}
        </div>
      )}
      {notice && (
        <div role="status" className="flex items-center justify-between gap-2 border-b border-border-subtle bg-status-info-soft px-4 py-2 text-xs text-status-info">
          <span>{notice}</span>
          <button type="button" onClick={clearNotice} aria-label="Fechar aviso" className="text-status-info/70 hover:text-status-info">×</button>
        </div>
      )}

      {/* Timeline: oldest at the top, newest at the bottom next to the composer. A short thread
          sits at the bottom too (justify-end), like WhatsApp. */}
      {(canLinkSubjects || erpOn) && (
        <div className="flex flex-wrap items-center justify-end gap-2 border-b border-border-subtle px-3 py-1 text-xs">
          {selecting ? (
            <>
              <span role="status" className="mr-auto text-text-secondary">{selectedIds.length === 0 ? 'Marque as mensagens' : `${selectedIds.length} ${selectedIds.length === 1 ? 'mensagem selecionada' : 'mensagens selecionadas'}`}</span>
              {canSendToTicket && (
                <button
                  type="button"
                  disabled={selectedIds.length === 0}
                  onClick={() => setSendTarget(selectedIds)}
                  className="rounded-control border border-border-strong bg-surface px-2.5 py-1 font-medium text-text-primary hover:bg-surface-hover disabled:opacity-50"
                >
                  Enviar ao chamado
                </button>
              )}
              {erpOn && !canSendToTicket && <span className="text-text-tertiary">Enviar ao chamado indisponível: {capReason(erpFeature.caps, 'comment')}</span>}
              {canLinkSubjects && <button
                type="button"
                disabled={selectedIds.length === 0}
                onClick={() => setLinkTarget(selectedIds)}
                className="rounded-control bg-accent-primary px-2.5 py-1 font-medium text-on-accent hover:bg-accent-primary-hover disabled:opacity-50"
              >
                {selectedIds.length === 1 ? 'Vincular 1 mensagem ao assunto' : `Vincular ${selectedIds.length} mensagens ao assunto`}
              </button>}
              <button type="button" onClick={() => { setSelecting(false); setSelectedIds([]); }} className="text-text-secondary hover:underline">Cancelar</button>
            </>
          ) : (
            <button type="button" onClick={() => setSelecting(true)} className="text-text-secondary hover:text-accent-primary hover:underline">Selecionar mensagens</button>
          )}
        </div>
      )}
      <div className="relative flex-1 min-h-0">
        <div ref={scrollRef} onScroll={onScroll} className="absolute inset-0 overflow-y-auto">
          <div ref={contentRef} className="flex min-h-full flex-col justify-end gap-px px-3 py-2">
            {hasNextPage && (
              <button
                type="button"
                onClick={requestOlder}
                disabled={isFetchingNextPage}
                className="mx-auto mb-1 rounded-pill bg-surface-muted px-3 py-1 text-xs text-text-secondary hover:bg-surface-tertiary disabled:opacity-60"
              >
                {isFetchingNextPage ? 'Carregando mensagens anteriores...' : 'Carregar mensagens anteriores'}
              </button>
            )}
            {!hasNextPage && conversation?.created_at && !sessionless && (
              <p className="mb-1 flex items-center justify-center gap-1.5 text-[11px] text-text-tertiary">
                <Icon name="clock" size={12} />
                Início do atendimento · {new Date(conversation.created_at).toLocaleString('pt-BR', { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' })}
                <ProtocolTag conversationId={conversationId} />
              </p>
            )}
            {thread.length === 0 ? (
              <div className="flex items-center justify-center py-10 text-text-tertiary text-sm">Nenhuma mensagem neste atendimento.</div>
            ) : (
              thread.map((item, idx) => {
                const prevItem = idx > 0 ? thread[idx - 1] : null;
                const label = dayLabel(item.at);
                const showDay = !prevItem || dayLabel(prevItem.at) !== label;
                const dayRule = showDay && (
                  <div className="my-2 flex items-center gap-3 text-[11px] text-text-tertiary">
                    <span className="h-px flex-1 bg-border-subtle" />
                    <span>{label}</span>
                    <span className="h-px flex-1 bg-border-subtle" />
                  </div>
                );
                if (item.type === 'event') {
                  return (
                    <div key={item.event.id}>
                      {dayRule}
                      <TimelineEventLine event={item.event} selfId={selfId} />
                    </div>
                  );
                }
                const msg = item.message;
                // a run is the messages of one speaker with nothing between them: an event line starts a new one
                const prev = prevItem && prevItem.type === 'message' ? prevItem.message : null;
                const turn = prev && prev.direction !== msg.direction && !showDay;
                // the speaker is named once, on the first bubble of a run from the same side
                const firstOfRun = !prev || showDay || !sameSpeaker(prev, msg);
                return (
                  <div id={`message-${msg.id}`} key={msg.id} tabIndex={-1} className={clsx(turn && 'mt-1', 'rounded-control focus:outline-none')} onClick={() => onNavigateToMessage?.(msg.id)}>
                    {dayRule}
                    {msg.reply_to_message_id && (() => {
                      // the quoted message, when it is among the loaded ones (an older one is just "uma mensagem anterior")
                      const quotedMsg = messages.find((m) => m.id === msg.reply_to_message_id);
                      return (
                        <div className={clsx('flex', msg.direction === 'outbound' ? 'justify-end' : 'justify-start')}>
                          <button
                            type="button"
                            onClick={(e) => {
                              e.stopPropagation();
                              document.getElementById(`message-${msg.reply_to_message_id}`)?.scrollIntoView({ block: 'center', behavior: 'smooth' });
                            }}
                            className="mb-0.5 max-w-[70%] truncate rounded-control border-l-2 border-accent-primary bg-surface-muted px-2 py-1 text-left text-[11px] text-text-secondary hover:text-text-primary"
                          >
                            <span className="font-medium">Em resposta a {quotedMsg ? senderLabel(quotedMsg, conversation?.contact_name, isGroup) || 'mensagem' : 'uma mensagem anterior'}</span>
                            {quotedMsg && <span>{`: ${quotedMsg.body || 'Anexo'}`}</span>}
                          </button>
                        </div>
                      );
                    })()}
                    <MessageBubble message={msg} sender={firstOfRun ? senderLabel(msg, conversation?.contact_name, conversation?.conversation_kind === 'group') : undefined} />
                    {canLinkSubjects && (
                      <div className="flex items-center gap-2">
                        {selecting ? (
                          <label className="flex items-center gap-1.5 px-1 text-[11px] text-text-secondary">
                            <input type="checkbox" checked={selectedIds.includes(msg.id)} onChange={() => toggleSelected(msg.id)} onClick={(e) => e.stopPropagation()} aria-label={`Selecionar mensagem${msg.author_name ? ` de ${msg.author_name}` : ''}`} />
                            Selecionar
                          </label>
                        ) : (
                          <button
                            type="button"
                            onClick={(e) => { e.stopPropagation(); setLinkTarget([msg.id]); }}
                            aria-label={`Vincular a um assunto${msg.author_name ? ` (mensagem de ${msg.author_name})` : ''}`}
                            className="px-1 text-[11px] text-text-tertiary hover:text-accent-primary hover:underline"
                          >
                            Vincular a um assunto
                          </button>
                        )}
                      </div>
                    )}
                    {caps.canTriage && isGroup && msg.direction === 'inbound' && (
                      <div className="flex justify-start">
                        <button
                          type="button"
                          onClick={() => void markNeedsReply(msg.id)}
                          disabled={triaging === msg.id}
                          aria-label={`Marcar: precisa de resposta${msg.author_name ? ` (mensagem de ${msg.author_name})` : ''}`}
                          className="px-1 text-[11px] text-text-tertiary hover:text-accent-primary hover:underline disabled:opacity-60"
                        >
                          Precisa de resposta
                        </button>
                      </div>
                    )}
                    {canReply && msg.status !== 'queued' && (
                      <div className={clsx('flex', msg.direction === 'outbound' ? 'justify-end' : 'justify-start')}>
                        <button
                          type="button"
                          onClick={() => setReplyTo(msg)}
                          aria-label={`Responder a esta mensagem${msg.author_name ? ` de ${msg.author_name}` : ''}`}
                          className="px-1 text-[11px] text-text-tertiary hover:text-accent-primary hover:underline"
                        >
                          Responder
                        </button>
                      </div>
                    )}
                  </div>
                );
              })
            )}
            {conversation?.status === 'closed' && (
              <p className="mt-2 rounded-control bg-surface-muted px-3 py-1.5 text-center text-[11px] text-text-secondary">
                Atendimento encerrado · histórico disponível para consulta
              </p>
            )}
          </div>
        </div>
        {!atBottom && (
          <button
            type="button"
            onClick={jumpToBottom}
            aria-label="Ir para a última mensagem"
            className="absolute bottom-3 right-4 flex h-9 w-9 items-center justify-center rounded-full border border-border-subtle bg-surface text-text-secondary shadow-sm hover:bg-surface-muted"
          >
            <Icon name="arrow-left" size={16} className="-rotate-90" />
          </button>
        )}
      </div>

      {/* Composer. Replying to a spam contact is switched off (ADR-0014): restore it first. */}
      {conversation?.status === 'closed' ? (
        <div role="status" className="border-t border-border-subtle bg-surface-muted px-4 py-3 text-xs text-text-secondary">
          Este atendimento está encerrado. O envio está indisponível. Se o contato escrever de novo, abre-se um atendimento novo.
        </div>
      ) : heldByCRM ? (
        <ExternalHoldPanel conversationId={conversationId} onRefresh={() => void refreshConversation()} />
      ) : unassigned && !isGroup && conversation?.contact_kind !== 'spam' ? (
        <div className="flex flex-wrap items-center justify-between gap-2 border-t border-border-subtle bg-surface-muted px-4 py-3 text-xs">
          <span role="status" className="text-text-secondary">Assuma o atendimento para responder.</span>
          {sendError && <span role="alert" className="basis-full text-status-danger">{sendError}</span>}
          <button type="button" onClick={() => void claim()} disabled={claiming} className="rounded-control bg-accent-primary px-3 py-1.5 font-medium text-on-accent hover:bg-accent-primary-hover disabled:opacity-60">
            {claiming ? 'Assumindo…' : 'Assumir'}
          </button>
        </div>
      ) : !isGroup && !!conversation?.assigned_to_user_id && !mine && !can('conversation.manage') && conversation.contact_kind !== 'spam' ? (
        <div role="status" className="border-t border-border-subtle bg-surface-muted px-4 py-3 text-xs text-text-secondary">
          Atendimento com {ownerName || 'outro atendente'}. Resposta indisponível.
        </div>
      ) : groupReadOnly ? (
        <div role="status" className="border-t border-border-subtle bg-surface-muted px-4 py-3 text-xs text-text-secondary">
          Somente leitura: responder não está liberado para o seu acesso.
        </div>
      ) : isGroup && groupUnsupported ? (
        <div role="status" className="border-t border-border-subtle bg-surface-muted px-4 py-3 text-xs text-text-secondary">
          Esta linha (WhatsApp Cloud API) não envia mensagens a grupos. Responda pelo WhatsApp do grupo; a leitura, a fila e o encerramento funcionam aqui.
        </div>
      ) : conversation?.contact_kind === 'spam' ? (
        <div className="border-t border-border-subtle bg-surface-muted px-4 py-3 text-xs text-text-secondary">
          Contato marcado como spam: as respostas ficam desativadas. Use <strong>Não é spam</strong> no painel ao lado para restaurar.
        </div>
      ) : (
      <div className="px-3 py-2 border-t border-border-subtle">
        {sendError && (
          <div role="alert" className="mb-3 flex flex-wrap items-center justify-between gap-2 p-2 bg-status-danger-soft text-status-danger text-xs rounded-control">
            <span>{sendError}</span>
            {staleHint && (
              <button type="button" onClick={() => void refreshConversation()} className="font-semibold underline">
                Atualizar conversa
              </button>
            )}
          </div>
        )}
        {channelDown && (
          <div role="status" className="mb-2 rounded-control bg-status-warning-soft p-2 text-xs text-status-warning">
            O canal desta conversa está desconectado. Reconecte-o em Canais ou fale com a pessoa por outro canal pelo painel ao lado.
          </div>
        )}
        {windowClosed && (
          <div role="status" className="mb-2 rounded-control bg-status-warning-soft p-2 text-xs text-status-warning">
            Janela de 24 h fechada: neste número a Meta só aceita mensagem de template até o cliente escrever de novo.{' '}
            <button type="button" onClick={() => setShowTemplates(true)} className="font-semibold underline">
              Enviar template
            </button>
          </div>
        )}
        {cs?.window_required && cs.window_open && cs.window_expires_at && (() => {
          const w = windowLeft(cs.window_expires_at, windowNow)
          const until = new Date(cs.window_expires_at).toLocaleString('pt-BR', { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' })
          return (
            <div
              role="status"
              className={clsx('mb-2 flex items-center justify-between gap-2 text-xs', w.urgent ? 'rounded-control bg-status-warning-soft p-2 text-status-warning' : 'text-text-tertiary')}
            >
              <span>Resposta livre permitida até {until} · <strong className="font-semibold">{w.text}</strong>.</span>
              <button
                type="button"
                onClick={() => setShowTemplates(true)}
                className={w.urgent ? 'rounded-control border border-status-warning-border bg-surface px-2 py-0.5 font-medium text-text-primary hover:bg-surface-hover' : 'font-medium text-accent-primary hover:underline'}
              >
                Enviar template
              </button>
            </div>
          )
        })()}
        {replyTo && (
          <div className="mb-2 flex items-start gap-2 rounded-control border-l-2 border-accent-primary bg-surface-muted px-2 py-1.5 text-xs">
            <div className="min-w-0 flex-1">
              <p className="font-medium text-text-primary">Respondendo a {senderLabel(replyTo, conversation?.contact_name, conversation?.conversation_kind === 'group') || 'mensagem'}</p>
              <p className="truncate text-text-secondary">{replyTo.body || 'Anexo'}</p>
            </div>
            <button type="button" onClick={() => setReplyTo(null)} aria-label="Cancelar resposta" className="text-text-tertiary hover:text-text-primary">
              ×
            </button>
          </div>
        )}
        <MessageComposer
          draftKey={`${tenantId}:${getActingHub() || 'member'}:${conversationId}`}
          onSend={handleSendMessage}
          onAttach={cs?.can_send_media ? (file) => uploadAttachment(tenantId, conversationId, file) : undefined}
          onRemoveAttachment={(id) => void removeAttachment(tenantId, conversationId, id)}
          describeError={describeAttachmentError}
          label={`${isGroup ? 'Responder ao grupo' : 'Responder ao contato'}${line ? ` · ${line.label}` : ''}`}
          disabled={sending || windowClosed || channelDown || (isGroup && !cs)}
          placeholder="Escreva uma resposta..."
          quickReplies={quickReplies}
          mentionCandidates={canAnswerGroup ? mentionCandidates : undefined}
          quickReplyVars={{ nome_cliente: isGroup ? undefined : conversation?.contact_name, nome_agente: currentUserName() }}
        />
      </div>
      )}
      {sendTarget && canSendToTicket && (
        <GroupErpFollowupDialog
          conversationId={conversationId}
          selected={messages.filter((m) => sendTarget.includes(m.id))}
          companyName={conversation?.group_account_name}
          onClose={() => setSendTarget(null)}
          onDone={(text) => {
            emitInboxNotice(conversationId, text);
            setSelecting(false);
            setSelectedIds([]);
          }}
        />
      )}
      {linkTarget && canLinkSubjects && (
        <SubjectLinkDialog
          conversationId={conversationId}
          messageIds={linkTarget}
          onClose={() => setLinkTarget(null)}
          onLinked={(text) => {
            emitInboxNotice(conversationId, text);
            setLinkTarget(null);
            setSelecting(false);
            setSelectedIds([]);
          }}
        />
      )}
      <FinalizeDialog
        open={showFinalize}
        conversationId={conversationId}
        contactName={conversation?.contact_name}
        onClose={() => setShowFinalize(false)}
        onFinalized={(farewell) => emitInboxNotice(conversationId, finalizedNotice(farewell))}
      />
      {metaLine && (
        <TemplateSendDialog
          open={showTemplates}
          conversationId={conversationId}
          connectionId={conversation?.channel_connection_id}
          contactName={conversation?.contact_name}
          onClose={() => setShowTemplates(false)}
        />
      )}
    </div>
  );
}

// POST .../messages returns a plain-text body on error (internal/messages/adapters/http.go
// fail()), not JSON — err.response.data is the string itself.
function describeSendError(err: any): string {
  const status = err?.response?.status;
  const body = typeof err?.response?.data === 'string' ? err.response.data : '';
  if (status === 409) {
    if (body.includes('external application')) return 'Esta conversa agora é atendida por uma aplicação externa (CRM).';
    if (body.includes('window')) return 'Janela de 24 h da Meta fechada: só mensagem de template até o cliente escrever de novo.';
    if (body.includes('no active text channel')) return 'Esta conversa não tem um canal ativo para enviar (a empresa não tem uma linha conectada).';
    if (body.includes('finalized')) return 'Este atendimento foi finalizado.';
    return body.includes('assigned')
      ? 'Assuma esta conversa antes de responder.'
      : 'A conversa mudou, tente novamente.';
  }
  if (status === 403) return 'Você não pode responder — esta conversa não está atribuída a você.';
  if (status === 422 && body.startsWith('group_send_unsupported')) return 'Esta linha não envia mensagens a grupos: só a linha do WhatsApp conectada por QR code envia.';
  if (status === 422 && body.startsWith('mention_invalid')) return 'Só dá para mencionar quem já escreveu neste grupo. Apague a menção e escolha de novo na lista do "@".';
  if (status === 422 && body.includes('quoted message')) return 'A mensagem respondida não está nesta conversa.';
  if (status === 422) return body || 'Mensagem inválida.';
  if (status === 502 || status === 504) return 'O servidor demorou para responder. Confira se a mensagem aparece na conversa antes de enviar de novo.';
  if (status >= 500) return 'Erro ao enviar mensagem.'; // never the raw body: it can be a proxy's HTML page
  return body || 'Erro ao enviar mensagem.';
}

/** Why a claim was refused, in words the person can act on (a 422 means: not an active agent of this instance; it used to fail without a word). */
function claimErrorMessage(err: any): string {
  switch (err?.response?.status) {
    case 409:
      return 'Este atendimento acabou de ser assumido por outro operador.'
    case 422:
      return 'Você não é atendente desta instância. Peça a um administrador para ativar "Atende" na sua ficha, em Pessoas.'
    case 403:
      return 'Você não tem permissão para assumir atendimentos nesta instância.'
    case 404:
      // through a Hub the claim resolves the item in the unified list, which the worker fills a few seconds after the attendance appears (or the access ended meanwhile)
      return isActing() ? 'Este atendimento ainda está sendo sincronizado na lista da operação, ou seu acesso a ele terminou. Aguarde alguns segundos e tente de novo.' : 'Atendimento não encontrado.'
    default:
      return 'Não foi possível assumir o atendimento.'
  }
}
