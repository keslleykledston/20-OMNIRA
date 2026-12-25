import React, { useState, useEffect, useRef } from 'react';
import { useSearchParams } from 'react-router-dom';
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query';
import axios from 'axios';
import clsx from 'clsx';
import { API_BASE } from '../lib/config';
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from '../lib/session';
import { useRealtimeEvents } from '../hooks/useRealtimeEvents';
import { useActingAccessGuard } from '../hooks/useActingAccessGuard';
import ConversationListPanel from '../components/inbox/ConversationListPanel';
import ChatPane from '../components/inbox/ChatPane';
import ContextPane from '../components/inbox/ContextPane';
import { InboxSegment, InboxView, viewParam } from '../lib/inboxModel';
import { communitiesSummaryKey, groupOpsAPI } from '../lib/groupOps';
import { useInboxSettings } from '../hooks/useInboxSettings';
import { useDebounced } from '../hooks/useDebounced';
import { useMediaQuery } from '../hooks/useMediaQuery';
import { Drawer } from '../components/primitives';
import type { ConversationItem, InboxCommunitiesSummary, InboxCounts } from '../types/api';
import { useChannelLines } from '../lib/channelLines';
import { getActingHub, getActingName, isActing } from '../lib/acting';
import { useAccess } from '../lib/useAccess';
import DelegatedContextPane from '../components/inbox/DelegatedContextPane';
import type { RealtimeEvent } from '../types/api';
import { showToast } from '../lib/toast';
import CopilotPanel from '../components/copilot/CopilotPanel';
import { copilotAPI } from '../lib/copilot';
import WorkspaceShell from '../components/workspace/WorkspaceShell';
import { useMyTenants } from '../hooks/useMyTenants';
import { tenantDisplayName } from '../lib/tenants';

// ADR-0057: SLA alerts reuse the realtime_emit() the message/conversation triggers already use (migration
// 000026) — no new transport. Broadcast to the whole tenant (every agent, not just supervisors — explicit
// product decision), toast only, no persistence: whoever has this screen open right now sees it, whoever
// does not simply misses it, same as any other realtime event in this app.
const SLA_METRIC_LABEL: Record<string, string> = {
  first_response: 'primeira resposta',
  queue_wait: 'espera na fila',
  assignment: 'atribuição',
  resolution: 'resolução',
};

function slaToast(event: RealtimeEvent) {
  const metric = (event.data as { metric?: string } | undefined)?.metric ?? ''
  const label = SLA_METRIC_LABEL[metric] ?? (metric || 'SLA')
  if (event.type === 'sla_breach') {
    showToast(`SLA de ${label} estourado numa conversa.`, 'error')
  } else if (event.type === 'sla_at_risk') {
    showToast(`SLA de ${label} em risco numa conversa.`, 'info')
  }
}

// PRODUCT.6-O2D2: the frozen deep-link contract is /inbox?conversation_id=
// <uuid> — never /inbox/:id (that path pattern is dead, see InboxPage.tsx/
// ConversationPage.tsx, neither routed in App.tsx). A malformed value is
// treated exactly like an absent one: ignored client-side before ever
// reaching the network, never forwarded as a request.
const UUID_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

type DeepLinkState = 'idle' | 'resolving' | 'not_found';

/**
 * InboxWorkspace — workspace 3-painel
 * Desktop: ConversationList (~350px) | ChatPane (flex) | ContextPane (~320px)
 * Tablet: ConversationList + ChatPane; context em sheet
 * Mobile: ConversationList → ChatPane; context em sheet
 */
export default function InboxWorkspace() {
  const tenantId = getTenantId();
  const tenantRows = useMyTenants().data;
  const operationRow = Array.isArray(tenantRows) ? tenantRows.find((item) => item.id === tenantId) : undefined;
  const operationName = isActing() ? getActingName() || 'Operação' : operationRow ? tenantDisplayName(operationRow) || 'Operação' : 'Operação';
  const queryClient = useQueryClient();
  const [selectedConversationId, setSelectedConversationId] = useState<string | null>(null);
  const [segment, setSegment] = useState<InboxSegment>('all');
  // Group operations F2: Todos | Individuais | Grupos. Only offered (and only sent to the API) while the server says views_enabled.
  const [view, setView] = useState<InboxView>('all');
  // F8: '' = every group, 'none' = the groups in no community, else a community id. Only used while the Grupos tab is on AND the server answered the summary.
  const [communityId, setCommunityId] = useState('');
  const [search, setSearch] = useState('');
  const debouncedSearch = useDebounced(search.trim(), 300);
  const viewsEnabledRef = useRef(false);
  const { thresholds: waitThresholds } = useInboxSettings();
  const { can } = useAccess();
  const [showContext, setShowContext] = useState(true);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [rowNarrow, setRowNarrow] = useState(false);
  const [copilotSize, setCopilotSize] = useState<'collapsed' | 'normal' | 'expanded'>(() => (localStorage.getItem('omnira.copilot.size') as 'collapsed' | 'normal' | 'expanded') || 'normal');
  const changeCopilotSize = (size: 'collapsed' | 'normal' | 'expanded') => { setCopilotSize(size); try { localStorage.setItem('omnira.copilot.size', size); } catch { /* keep the current in-memory preference */ } };
  // Three panes only when the space left AFTER the app sidebar can hold them (the sidebar takes ~224px): below 1440px the
  // details open in a drawer instead of squeezing the conversation.
  const desktop = useMediaQuery('(min-width: 1024px)', true);
  const channelLines = useChannelLines();

  // PRODUCT.6-O2D2 deep link: conversation_id is UNTRUSTED navigation
  // input, never authority. It is resolved through the exact same
  // tenant-scoped, RLS-backed read ChatPane already uses
  // (GET /inbox/conversations/{id}) — reusing its query key so react-query
  // dedupes the request once ChatPane mounts, rather than adding a second
  // implementation or a new backend endpoint.
  const [searchParams] = useSearchParams();
  const rawDeepLinkId = searchParams.get('conversation_id');
  const deepLinkId = rawDeepLinkId && UUID_RE.test(rawDeepLinkId) ? rawDeepLinkId : null;
  const [deepLinkState, setDeepLinkState] = useState<DeepLinkState>('idle');
  const deepLinkRequestIdRef = useRef(0);

  const [viewsEnabled, setViewsEnabled] = useState(false);
  // F8: the communities summary of the Grupos tab. 403/404/any error = the flat view, with no filter and no message (the server decides who has communities).
  const groupTab = viewsEnabled && view === 'group';
  const communitiesQuery = useQuery<InboxCommunitiesSummary>({
    queryKey: communitiesSummaryKey(tenantId),
    queryFn: ({ signal }) => groupOpsAPI.communitiesSummary(signal),
    enabled: !!tenantId && groupTab,
    retry: false,
    staleTime: 15_000,
    refetchInterval: groupTab && !isActing() ? 300_000 : false,
  });
  const communitySummary = groupTab && communitiesQuery.isSuccess && Array.isArray(communitiesQuery.data?.communities) ? communitiesQuery.data : undefined;
  const knownCommunity = communityId === '' || communityId === 'none' || !!communitySummary?.communities.some((c) => c.community_id === communityId);
  const effectiveCommunity = communitySummary && knownCommunity ? communityId : '';

  // Conversation list: most recent activity first, paged WITHOUT a cap — the panel asks for the
  // next page as the user scrolls, so nothing is ever unreachable. Search and the "Aguardando" /
  // "Minhas" filters run on the server so they cover every conversation, not just the loaded ones.
  const {
    data: conversationsData,
    isLoading: listLoading,
    isError: listError,
    refetch: refetchList,
    hasNextPage,
    isFetchingNextPage,
    fetchNextPage,
  } = useInfiniteQuery({
    // the view is part of the key: an answer for another tab/search can never be shown under this one (react-query drops it, and the signal cancels the request)
    queryKey: ['inbox-conversations', tenantId, segment, debouncedSearch, view, effectiveCommunity],
    initialPageParam: '' as string,
    queryFn: async ({ pageParam, signal }) => {
      try {
        const res = await axios.get(`${API_BASE}/tenants/${tenantId}/inbox/conversations`, {
          params: {
            limit: 100,
            cursor: pageParam || undefined,
            q: debouncedSearch || undefined,
            assigned: segment === 'mine' ? 'me' : undefined,
            // ADR-0043: view filter - the groups I belong to (plus what is assigned to me)
            queue: segment === 'my_groups' ? 'mine' : undefined,
            waiting: segment === 'waiting' ? true : undefined,
            kind: segment === 'spam' ? 'spam' : undefined,
            // finalized attendances (ADR-0020) are out of the default list; this segment asks for them
            status: segment === 'closed' ? 'closed' : undefined,
            conversation_kind: segment === 'unclassified' || segment === 'internal' ? segment : undefined,
            view: viewParam(view, viewsEnabledRef.current),
            // F8: only with the Grupos tab and a summary the server answered; the server ignores it when communities are off
            community_id: effectiveCommunity || undefined,
          },
          headers: authHeaders(),
          signal,
        });
        return res.data as { items?: ConversationItem[]; has_more?: boolean; next_cursor?: string; views_enabled?: boolean };
      } catch (err) {
        if (isUnauthorized(err)) handleUnauthorized();
        throw err;
      }
    },
    getNextPageParam: (last) => (last.has_more && last.next_cursor ? last.next_cursor : undefined),
    enabled: !!tenantId,
    // attending through a Hub there is no realtime stream yet (ADR-0040 phase 05): the list is refreshed by polling
    // attending through a Hub there is no realtime stream yet (ADR-0040 phase 05): the list is refreshed by polling. With the tabs on, a light
    // revalidation every 5 minutes also brings in/out the groups the 24 h window moves, even with no event (the tab must be visible: no background polling).
    refetchInterval: isActing() ? 15_000 : viewsEnabledRef.current ? 300_000 : false,
  });

  // Remembered across tabs/searches: while another view loads there is no data yet, and the tabs must not vanish (focus would be lost) meanwhile.
  const answeredViews = conversationsData?.pages[0]?.views_enabled;
  useEffect(() => {
    if (answeredViews !== undefined) setViewsEnabled(answeredViews === true);
    else if (conversationsData?.pages.length) setViewsEnabled(false); // an answer without the field: an older backend
  }, [answeredViews, conversationsData]);
  useEffect(() => {
    setViewsEnabled(false);
    setView('all');
    setCommunityId('');
  }, [tenantId]);
  // a community the server no longer lists (archived, access changed) is forgotten: back to every group
  useEffect(() => {
    if (communitySummary && !knownCommunity) setCommunityId('');
  }, [communitySummary, knownCommunity]);
  viewsEnabledRef.current = viewsEnabled;
  const activeView: InboxView = viewsEnabled ? view : 'all';
  // the first answer is what tells the tabs exist: the list read before knowing is read again once, now with the view
  const viewsSeenRef = useRef(false);
  useEffect(() => {
    if (viewsEnabled && !viewsSeenRef.current) {
      viewsSeenRef.current = true;
      void queryClient.invalidateQueries({ queryKey: ['inbox-conversations', tenantId] });
    }
    if (!viewsEnabled) viewsSeenRef.current = false;
  }, [viewsEnabled, queryClient, tenantId]);

  // Aggregates of the tabs: distinct conversations computed by the server (never from the loaded rows). A failure only hides the numbers.
  const countsQuery = useQuery<InboxCounts>({
    queryKey: ['inbox-counts', tenantId],
    queryFn: ({ signal }) => groupOpsAPI.counts(signal),
    enabled: !!tenantId && viewsEnabled,
    retry: false,
    staleTime: 15_000,
    refetchInterval: viewsEnabled && !isActing() ? 300_000 : false,
  });

  const conversations: ConversationItem[] = conversationsData?.pages.flatMap((page) => page.items ?? []) ?? [];

  // New conversations / assignment / status changes anywhere in the tenant:
  // refetch the list. Without this the list only ever updates on manual
  // reload — confirmed missing by a real E2E run (proven regression against
  // the previous InboxPage, which had this wired via the same hook).
  useRealtimeEvents({
    tenantId,
    onEvent: (event) => {
      if (event.type === 'sla_at_risk' || event.type === 'sla_breach') {
        slaToast(event);
        return;
      }
      void queryClient.invalidateQueries({ queryKey: ['inbox-conversations', tenantId] });
      if (viewsEnabledRef.current) void queryClient.invalidateQueries({ queryKey: ['inbox-counts', tenantId] });
      if (viewsEnabledRef.current) void queryClient.invalidateQueries({ queryKey: communitiesSummaryKey(tenantId) });
      // F7: the copilot proposed, or somebody decided, a suggestion of this group: read the group's suggestions again (references only in the event)
      if (event.type === 'conversation_updated' && event.data?.reason === 'copilot_suggestion') {
        void queryClient.invalidateQueries({ queryKey: event.id ? ['group-copilot-suggestions', tenantId, event.id] : ['group-copilot-suggestions', tenantId] });
      }
    },
    onReconnect: () => {
      void queryClient.invalidateQueries({ queryKey: ['inbox-conversations', tenantId] });
      void queryClient.invalidateQueries({ queryKey: ['group-copilot-suggestions', tenantId] });
      if (viewsEnabledRef.current) void queryClient.invalidateQueries({ queryKey: ['inbox-counts', tenantId] });
      if (viewsEnabledRef.current) void queryClient.invalidateQueries({ queryKey: communitiesSummaryKey(tenantId) });
    },
  });

  // Auto-select the first conversation once, on initial load only — not every
  // time selection clears. Without the "only once" guard, pressing Back
  // (which sets selectedConversationId to null) got immediately overridden by
  // this same effect re-selecting conversations[0], making Back a no-op on
  // tablet/mobile (confirmed by a real browser E2E run, not a hypothetical).
  // A present deep-link id suppresses this entirely (section 5/10 of
  // PRODUCT.6-O2D2): a deep link must never be silently replaced by
  // "whatever happens to be first in the list", including while it is
  // still resolving or if it ultimately fails.
  const autoSelectedRef = useRef(false);
  useEffect(() => {
    if (!autoSelectedRef.current && !selectedConversationId && !deepLinkId && conversations.length > 0) {
      autoSelectedRef.current = true;
      setSelectedConversationId(conversations[0].id);
    }
  }, [conversations, selectedConversationId, deepLinkId]);

  // PRODUCT.6-O2D2: resolve the deep-link id against the real backend
  // BEFORE ever selecting it — never construct a fake Conversation object
  // from the URL alone. tenantID + RLS on the backend remain the only
  // authorization authority; an unknown id and a cross-tenant id are
  // deliberately indistinguishable here, exactly mirroring
  // InboxAPIHandler.GetConversation's own documented 404 contract.
  useEffect(() => {
    if (!deepLinkId || !tenantId) {
      setDeepLinkState('idle');
      return;
    }
    let cancelled = false;
    const requestId = (deepLinkRequestIdRef.current += 1);
    setDeepLinkState('resolving');
    void (async () => {
      try {
        await axios.get(`${API_BASE}/tenants/${tenantId}/inbox/conversations/${deepLinkId}`, {
          headers: authHeaders(),
        });
        if (cancelled || requestId !== deepLinkRequestIdRef.current) return; // superseded by a newer deep link or unmount
        autoSelectedRef.current = true; // a resolved deep link counts as an explicit selection
        setSelectedConversationId(deepLinkId);
        setDeepLinkState('idle');
      } catch (err) {
        if (cancelled || requestId !== deepLinkRequestIdRef.current) return;
        if (isUnauthorized(err)) {
          handleUnauthorized();
          return;
        }
        // 404 covers both "unknown" and "another tenant's conversation" —
        // never distinguished, never leaked, never a constructed fallback.
        setDeepLinkState('not_found');
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [deepLinkId, tenantId]);

  // Single mount per panel: visibility toggles via Tailwind breakpoint classes
  // instead of two parallel JSX trees. A duplicated tree (one hidden by CSS,
  // one shown) still runs its data hooks — duplicate API calls, duplicate SSE
  // subscriptions, and duplicate accessible text that breaks any query keyed
  // by role/text (getByText('Maria Souza') would match both copies at once).
  const hasSelection = !!selectedConversationId;
  // Attending through a Hub the full context pane (tickets, topics, notes, memory...) is not available yet: a small read-only card takes its place.
  // CP.03: the SAME assistant for a Hub agent, behind a second flag and only when the server admits it for this conversation (the Copilot status answers 200 only when
  // the Hub contract, the person's grant and the copilot.use key all allow it and the server switch is on); anything else keeps the delegated context card.
  const copilotFlag = localStorage.getItem('omnira.copilot.panel') === '1' || import.meta.env.VITE_COPILOT_PANEL === '1';
  const delegatedCopilotFlag = localStorage.getItem('omnira.copilot.delegated') === '1' || import.meta.env.VITE_COPILOT_DELEGATED === '1';
  const delegatedCopilot = useQuery({
    queryKey: ['copilot-delegated-admission', tenantId, getActingHub(), selectedConversationId],
    queryFn: () => copilotAPI.status(selectedConversationId as string),
    enabled: isActing() && copilotFlag && delegatedCopilotFlag && !!selectedConversationId,
    retry: false,
    staleTime: 60_000,
    refetchInterval: 15_000, // the contingency: the Hub's access signal (useActingAccessGuard) normally closes the panel within seconds
  });
  useActingAccessGuard(getActingHub(), isActing() && copilotFlag && delegatedCopilotFlag);
  const copilotEnabled = copilotFlag && (!isActing() || (delegatedCopilotFlag && delegatedCopilot.isSuccess));
  // the plain details pane has no rail: when the row cannot hold it, it opens in the drawer, like below 1024 px
  const contextInRow = desktop && (copilotEnabled || !rowNarrow);
  const Context = isActing() ? DelegatedContextPane : ContextPane;
  const navigateToMessage = (messageId: string) => {
    const target = document.getElementById(`message-${messageId}`);
    if (!target) return;
    target.scrollIntoView({ behavior: 'smooth', block: 'center' });
    target.focus({ preventScroll: true });
    target.classList.add('bg-accent-primary-soft', 'ring-2', 'ring-accent-primary');
    window.setTimeout(() => target.classList.remove('bg-accent-primary-soft', 'ring-2', 'ring-accent-primary'), 1800);
  };
  return (
    <div className="inbox-workspace">
      <WorkspaceShell
        copilotVisible={showContext && !!selectedConversationId && desktop}
        copilotSize={copilotSize}
        onCopilotSizeChange={changeCopilotSize}
        collapsible={copilotEnabled}
        onNarrowChange={setRowNarrow}
        list={(
        <div
          className={clsx(
            'h-full min-h-0 min-w-0 md:border-r md:border-border-subtle md:flex md:flex-col overflow-hidden',
            hasSelection ? 'hidden' : 'flex flex-col'
          )}
        >
          <ConversationListPanel
            conversations={conversations}
            selectedId={selectedConversationId}
            onSelect={setSelectedConversationId}
            segment={segment}
            onSegmentChange={setSegment}
            search={search}
            onSearchChange={setSearch}
            isLoading={listLoading}
            hasMore={!!hasNextPage}
            isFetchingMore={isFetchingNextPage}
            onLoadMore={() => void fetchNextPage()}
            waitThresholds={waitThresholds}
            channels={channelLines.data ?? []}
            canReadInternal={can('conversation.read_internal')}
            viewsEnabled={viewsEnabled}
            view={activeView}
            onViewChange={setView}
            counts={countsQuery.data}
            countsError={countsQuery.isError}
            isError={viewsEnabled && listError}
            onRetry={() => void refetchList()}
            communitySummary={communitySummary}
            communitiesLoading={communitiesQuery.isLoading}
            communityId={effectiveCommunity}
            onCommunityChange={setCommunityId}
          />
        </div>
        )}

        chat={<div className={clsx('h-full min-h-0 min-w-0 lg:flex lg:flex-col', hasSelection ? 'flex flex-col' : 'hidden lg:flex')}>
          {selectedConversationId ? (
            <ChatPane
              key={selectedConversationId}
              conversationId={selectedConversationId}
              markReadEnabled={viewsEnabled}
              onBack={() => setSelectedConversationId(null)}
              onToggleContext={() => (contextInRow ? setShowContext(!showContext) : setDrawerOpen(true))}
              onNavigateToMessage={navigateToMessage}
            />
          ) : deepLinkState === 'resolving' ? (
            <div className="flex-1 flex items-center justify-center text-text-secondary">
              Abrindo conversa…
            </div>
          ) : deepLinkState === 'not_found' ? (
            <div className="flex-1 flex items-center justify-center text-text-secondary">
              Conversa não encontrada ou sem acesso.
            </div>
          ) : (
            <div className="flex-1 flex items-center justify-center text-text-secondary">
              Selecione uma conversa
            </div>
          )}
        </div>}

        copilot={selectedConversationId && showContext ? (
          <div className="flex h-full min-h-0 min-w-0 flex-col overflow-hidden">
            {copilotEnabled ? (
              <CopilotPanel conversationId={selectedConversationId} operationName={operationName} onOpenConversation={setSelectedConversationId} onSentToQueue={() => setSelectedConversationId(null)} draftKey={`${tenantId}:${getActingHub() || 'member'}:${selectedConversationId}`} onSizeChange={changeCopilotSize} sizeOverride={copilotSize} onNavigateToMessage={navigateToMessage} />
            ) : (
              <Context key={selectedConversationId} conversationId={selectedConversationId} onOpenConversation={setSelectedConversationId} onSentToQueue={() => setSelectedConversationId(null)} />
            )}
          </div>
        ) : null}
      />

      {!contextInRow && (
        <Drawer open={drawerOpen && !!selectedConversationId} title={copilotEnabled ? 'OMNIRA Copilot' : 'Detalhes do atendimento'} onClose={() => setDrawerOpen(false)} size={copilotEnabled ? 'lg' : 'sm'}>
          {selectedConversationId && (
            copilotEnabled ? (
              <CopilotPanel inDrawer conversationId={selectedConversationId} operationName={operationName} draftKey={`${tenantId}:${getActingHub() || 'member'}:${selectedConversationId}`} onSizeChange={changeCopilotSize} onNavigateToMessage={navigateToMessage} onSentToQueue={() => { setSelectedConversationId(null); setDrawerOpen(false); }} onOpenConversation={(id) => { setSelectedConversationId(id); setDrawerOpen(false); }} />
            ) : (
              <Context key={selectedConversationId} conversationId={selectedConversationId} onSentToQueue={() => { setSelectedConversationId(null); setDrawerOpen(false); }} onOpenConversation={(id) => { setSelectedConversationId(id); setDrawerOpen(false); }} />
            )
          )}
        </Drawer>
      )}

      <style>{`
        .inbox-workspace {
          height: 100%;
          width: 100%;
          display: flex;
          flex-direction: column;
        }
      `}</style>
    </div>
  );
}
