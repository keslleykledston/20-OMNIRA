import React, { useEffect, useMemo, useRef, useState } from 'react';
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query';
import clsx from 'clsx';
import { hubAPI, type HubCompanyOption, type HubInboxItem, type HubItemDetail, type HubSegmentCounts } from '../lib/hub';
import { enterDelegatedInstance, switchTenant } from '../lib/tenants';
import { useDebounced } from '../hooks/useDebounced';
import { handleUnauthorized, isUnauthorized } from '../lib/session';
import { loadTabs, saveTabs, MAX_TABS } from '../lib/hubTabs';
import { useMyHubs } from '../hooks/useMyHubs';
import { useMyTenants } from '../hooks/useMyTenants';
import { useMediaQuery } from '../hooks/useMediaQuery';
import { useHubEvents } from '../hooks/useHubEvents';
import { dropCopilotStateOfHub } from '../lib/accessRevocation';
import { Drawer, EmptyState, ErrorState, LoadingState } from '../components/primitives';
import HubInboxList from '../components/hub/HubInboxList';
import HubItemView from '../components/hub/HubItemView';
import HubInboxToolbar, { segmentOf, type HubView } from '../components/hub/HubInboxToolbar';
import HubContextPane from '../components/hub/HubContextPane';
import CopilotPanel from '../components/copilot/CopilotPanel';
import { useHubCopilot } from '../hooks/useHubCopilot';
import HubOpenTabs, { type OpenAttendance } from '../components/hub/HubOpenTabs';
import { Icon } from '../components/primitives';
import WorkspaceShell from '../components/workspace/WorkspaceShell';

// The Hub's text view of ONE instance (ADR-0039/0040): what "Conversas" shows for an instance the person reaches through the Hub WITHOUT the full context
// (a grant without serving keys, such as the Access panel's read/reply, or delegated serving off). What appears here is decided by the server from their
// live grants; nothing in this page chooses a tenant (`onlyCompany` only narrows the authorized view). Replying needs a reply-capable grant.
// W5/W6: the aggregated inbox of every instance of a Hub ("Todas") is retired; the Workspace's operations panel says what waits in each operation.
// It is chosen by ConversationsEntry, never by a menu entry of its own. `notice` is a line shown above the list.
function emptyText(view: HubView, search: string): string {
  if (search) return 'Nada encontrado para esta busca.';
  if (view === 'closed') return 'Aqui ficam os atendimentos finalizados.';
  if (view === 'waiting') return 'Não há conversas na fila desta instância.';
  if (view === 'mine') return 'Você não está com nenhuma conversa agora. Assuma uma da fila de pendentes.';
  return 'Não há conversas nesta instância.';
}

export default function HubInboxPage({ hubId: preferredHub, onlyCompany, notice }: { hubId: string; onlyCompany: string; notice?: React.ReactNode }) {
  const queryClient = useQueryClient();
  const hubs = useMyHubs();
  const myTenants = useMyTenants();
  const list = hubs.data ?? [];
  // The selection remembers which hub it belongs to, so an item id can never be used against another hub (not even for one render).
  const [selection, setSelection] = useState({ hub: '', id: '' });
  const isMobile = useMediaQuery('(max-width: 1023px)');
  const desktop = useMediaQuery('(min-width: 1024px)', true);
  const [showContext, setShowContext] = useState(true);
  const [drawerOpen, setDrawerOpen] = useState(false);
  const [rowNarrow, setRowNarrow] = useState(false);
  const [copilotSize, setCopilotSize] = useState<'collapsed' | 'normal' | 'expanded'>(() => (localStorage.getItem('omnira.copilot.size') as 'collapsed' | 'normal' | 'expanded') || 'normal');
  const changeCopilotSize = (size: 'collapsed' | 'normal' | 'expanded') => { setCopilotSize(size); try { localStorage.setItem('omnira.copilot.size', size); } catch { /* keep the current in-memory preference */ } };
  const [view, setView] = useState<HubView>('all');
  const [search, setSearch] = useState('');
  const debouncedSearch = useDebounced(search.trim(), 300);
  const hub = list.find((h) => h.id === preferredHub);
  const hubId = hub?.id ?? '';
  const selected = selection.hub === hubId ? selection.id : '';
  // The attendances opened as tabs (names the server showed in the list; they authorize nothing). Like the selection they belong to ONE hub.
  const [opened, setOpened] = useState<{ hub: string; tabs: OpenAttendance[] }>({ hub: '', tabs: [] });
  const allOpenTabs = opened.hub === hubId ? opened.tabs : [];
  const setSelected = (id: string, from?: HubInboxItem) => {
    setSelection({ hub: hubId, id });
    if (id && from) {
      setOpened((cur) => {
        const tabs = cur.hub === hubId ? cur.tabs : [];
        if (tabs.some((t) => t.id === id)) return { hub: hubId, tabs };
        // a bounded set: past 8 the oldest tab that is not the one being opened is forgotten
        return { hub: hubId, tabs: [...tabs, { id, name: from.customer_name || 'Sem nome', tenantName: from.tenant_name || 'Operação', tenantId: from.tenant_id }].slice(-MAX_TABS) };
      });
    }
  };
  // Restore the attendances that were open before a reload (ids only were kept, lib/hubTabs.ts): each is asked of the server again, so what comes back is what the
  // person may read NOW (staleTime 0: a cached copy is never trusted here, a revoked access must not come back from memory), with the names the server says; an attendance that cannot be opened any more is simply not brought back. `restored` also keeps the
  // saving below from overwriting what was kept with the empty state of the first render.
  const [restored, setRestored] = useState('');
  useEffect(() => {
    if (!hubId || restored === hubId) return;
    const saved = loadTabs(hubId);
    if (saved.ids.length === 0) {
      setRestored(hubId);
      return;
    }
    let live = true;
    void Promise.allSettled(
      saved.ids.map((id) => queryClient.fetchQuery({ queryKey: ['hub-item', hubId, id], queryFn: () => hubAPI.item(hubId, id), staleTime: 0 })),
    ).then((results) => {
      if (!live) return;
      const back: OpenAttendance[] = [];
      results.forEach((r, i) => {
        if (r.status === 'fulfilled') back.push({ id: saved.ids[i]!, name: r.value.item.customer_name || 'Sem nome', tenantName: r.value.tenant.name || 'Operação', tenantId: r.value.tenant.id });
      });
      setOpened((cur) => {
        const already = cur.hub === hubId ? cur.tabs : [];
        const merged = [...back.filter((b) => !already.some((a) => a.id === b.id)), ...already].slice(-MAX_TABS);
        return { hub: hubId, tabs: merged };
      });
      setSelection((cur) => (cur.hub === hubId && cur.id ? cur : { hub: hubId, id: back.some((b) => b.id === saved.selected) ? saved.selected : '' }));
      setRestored(hubId);
    });
    return () => {
      live = false;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [hubId]);
  const tabKey = allOpenTabs.map((t) => t.id).join(',');
  useEffect(() => {
    if (!hubId || restored !== hubId) return;
    const ids = tabKey ? tabKey.split(',') : [];
    saveTabs(hubId, { ids, selected: ids.includes(selected) ? selected : '' });
  }, [hubId, restored, tabKey, selected]);
  const companyIds = [onlyCompany];
  const openTabs = allOpenTabs.filter((t) => t.tenantId === onlyCompany);
  const closeTab = (id: string) => {
    const idx = openTabs.findIndex((t) => t.id === id);
    const rest = openTabs.filter((t) => t.id !== id);
    setOpened({ hub: hubId, tabs: allOpenTabs.filter((t) => t.id !== id) });
    if (id === selected) setSelection({ hub: hubId, id: rest[Math.min(idx, rest.length - 1)]?.id ?? '' });
  };

  const inbox = useInfiniteQuery({
    queryKey: ['hub-inbox', hubId, companyIds, view, debouncedSearch],
    enabled: !!hubId,
    initialPageParam: undefined as string | undefined,
    queryFn: ({ pageParam }) => hubAPI.inbox(hubId, pageParam, companyIds, 30, segmentOf(view), debouncedSearch, 'counts'),
    getNextPageParam: (last) => (last.has_more ? last.next_cursor : undefined),
    refetchInterval: 30_000,
    retry: false,
  });
  // The offered companies come with every page (the same live grants); the first page is enough. While a narrower request is
  // in flight there is no page yet: keep the last known list so the filter (and its open menu) does not vanish under the user's hand.
  const lastCompanies = useRef<{ hub: string; list: HubCompanyOption[] }>({ hub: '', list: [] });
  const fresh = inbox.data?.pages[0]?.companies;
  if (fresh) lastCompanies.current = { hub: hubId, list: fresh };
  const companies: HubCompanyOption[] = lastCompanies.current.hub === hubId ? lastCompanies.current.list : [];
  // A company the server no longer offers (access revoked, contract ended) takes its attendance tabs with it: the names the tabs hold are not kept past the access.
  useEffect(() => {
    if (!fresh) return;
    const ids = new Set(fresh.map((c) => c.id));
    const gone = allOpenTabs.filter((t) => !ids.has(t.tenantId));
    if (gone.length === 0) return;
    setOpened({ hub: hubId, tabs: allOpenTabs.filter((t) => ids.has(t.tenantId)) });
    // what was loaded of those attendances is not kept either (the cache would keep rendering messages the person may no longer read), nor is the selection
    for (const t of gone) queryClient.removeQueries({ queryKey: ['hub-item', hubId, t.id] });
    if (gone.some((t) => t.id === selected)) setSelection({ hub: hubId, id: '' });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [fresh, hubId]);
  // The tabs' counters come with the first page; keep the last known ones while a narrower request is in flight so they do not blink.
  const lastCounts = useRef<{ hub: string; counts?: HubSegmentCounts }>({ hub: '' });
  const freshCounts = inbox.data?.pages[0]?.counts;
  if (freshCounts) lastCounts.current = { hub: hubId, counts: freshCounts };
  const counts = lastCounts.current.hub === hubId ? lastCounts.current.counts : undefined;
  const items = useMemo(() => {
    const seen = new Set<string>();
    const out: HubInboxItem[] = [];
    for (const page of inbox.data?.pages ?? []) for (const it of page.items) if (!seen.has(it.id)) { seen.add(it.id); out.push(it); }
    return out;
  }, [inbox.data]);

  // F8/B2: which companies of the page have the group views ON (merged over the pages loaded; the newest answer of a company wins).
  const viewsEnabled = useMemo(() => {
    const out: Record<string, boolean> = {};
    for (const page of inbox.data?.pages ?? []) Object.assign(out, page.views_enabled ?? {});
    return out;
  }, [inbox.data]);

  // "Something changed in an instance you serve" (no content): re-read the lists and the open attendance now instead of waiting for the next poll.
  useHubEvents(hubId, () => {
    void queryClient.invalidateQueries({ queryKey: ['hub-inbox', hubId] });
    void queryClient.invalidateQueries({ queryKey: ['hub-item', hubId] });
    void queryClient.invalidateQueries({ queryKey: ['hub-companies-probe', hubId] }); // this Hub's only
  }, true, () => void dropCopilotStateOfHub(queryClient, hubId));

  const detail = useQuery({
    queryKey: ['hub-item', hubId, selected],
    enabled: !!hubId && !!selected,
    queryFn: () => hubAPI.item(hubId, selected),
    refetchInterval: 15_000,
    retry: false,
  });

  // The SAME Copilot panel in the details of the item, for that item's company through the Hub — only with both browser opt-ins, the key the server says the grant holds and
  // the server's own admission of the Copilot for this conversation; otherwise the details stay as they were (hooks/useHubCopilot.ts).
  const copilot = useHubCopilot(selected && !detail.isError ? detail.data : undefined);
  // the plain details pane has no rail: when the row cannot hold it, it opens in the drawer, like below 1024 px
  const contextInRow = desktop && (copilot.enabled || !rowNarrow);

  useEffect(() => {
    if ([hubs.error, inbox.error, detail.error].some(isUnauthorized)) handleUnauthorized();
  }, [hubs.error, inbox.error, detail.error]);
  // an attendance that can no longer be opened (access ended, gone) does not stay as a tab
  useEffect(() => {
    if (detail.isError && !isUnauthorized(detail.error) && selected) {
      setOpened((cur) => (cur.hub === hubId ? { hub: hubId, tabs: cur.tabs.filter((t) => t.id !== selected) } : cur));
    }
  }, [detail.isError, detail.error, selected, hubId]);

  // The full workspace of a company opens only when the server said so (companies[].full_context); the click only navigates, and every request of
  // that workspace is decided again by the server.
  const fullContextOf = (d: HubItemDetail) => !!companies.find((c) => c.id === d.tenant.id)?.full_context;
  const openFull = (d: HubItemDetail) => {
    const target = `/inbox?instancia=${encodeURIComponent(d.tenant.id)}&conversation_id=${encodeURIComponent(d.conversation.id)}`;
    const go = () => window.location.assign(target);
    // an instance of the person's own is entered as themselves; any other only as an agent of this Hub
    if (myTenants.data?.some((t) => t.id === d.tenant.id)) switchTenant(d.tenant.id, go);
    else enterDelegatedInstance(d.tenant.id, hubId, d.tenant.name, go);
  };

  if (hubs.isLoading) return <div className="p-6"><LoadingState message="Carregando o Hub…" /></div>;
  if (hubs.isError) {
    return (
      <div className="p-6">
        <ErrorState message="Não foi possível carregar o Hub." action={{ label: 'Tentar novamente', onClick: () => void hubs.refetch() }} />
      </div>
    );
  }
  if (!hub) {
    return (
      <div className="p-6">
        <EmptyState title="Hub indisponível" description="Você não faz parte de nenhum Hub, ou o recurso não está habilitado neste ambiente." />
      </div>
    );
  }

  // The details of the item: the Copilot panel (Contexto | Chamados | Copiloto, with this pane's own sections inside Contexto) when admitted, else the pane as it was.
  // Keyed by Hub + company + conversation: nothing typed or loaded for one attendance is ever on screen for another.
  const detailsPane = (d: HubItemDetail, inDrawer: boolean) => {
    const pane = <HubContextPane detail={d} fullContext={fullContextOf(d)} onOpenFull={() => openFull(d)} />;
    if (!copilot.enabled || !copilot.target) return pane;
    return (
      <CopilotPanel
        key={`${copilot.target.hubId}:${copilot.target.tenantId}:${d.conversation.id}`}
        inDrawer={inDrawer}
        target={copilot.target}
        can={copilot.can}
        operationName={d.tenant.name || d.item.tenant_name || 'Operação'}
        conversationId={d.conversation.id}
        draftKey={`hub:${d.tenant.id}:${d.conversation.id}`}
        onSizeChange={changeCopilotSize}
        sizeOverride={copilotSize}
        detailsOpen
        renderDetails={() => pane}
      />
    );
  };
  const scopeLabel = companies.find((c) => c.id === onlyCompany)?.name ?? '1 instância';
  const showList = !isMobile || !selected;
  const showDetail = !isMobile || !!selected;
  return (
    <div className="flex h-full min-h-0 flex-col">
      {notice && <div role="note" className="border-b border-border-subtle bg-surface-muted px-4 py-2 text-[12px] text-text-secondary">{notice}</div>}
      {/* Which company the person is acting for, said above the panes like the company tabs of the approved design */}
      <div className="flex min-h-9 shrink-0 items-center gap-2 border-b border-border-subtle bg-surface-muted px-4 py-2 text-xs">
        <Icon name="supervisor" size={14} className="shrink-0 text-accent-primary" />
        <span className="min-w-0 truncate font-medium text-text-primary">
          {detail.data && selected ? `Contexto ativo: ${detail.data.tenant.name || detail.data.item.tenant_name || 'Operação'}` : `Caixa: ${scopeLabel}`}
        </span>
        <span className="ml-auto hidden shrink-0 text-text-secondary sm:inline">{items.length}{inbox.hasNextPage ? '+' : ''} {items.length === 1 ? 'conversa' : 'conversas'}</span>
      </div>
      <WorkspaceShell
        copilotVisible={desktop && showContext && !!selected && !!detail.data && !detail.isError}
        copilotSize={copilotSize}
        onCopilotSizeChange={changeCopilotSize}
        collapsible={copilot.enabled}
        onNarrowChange={setRowNarrow}
        list={showList && (
          <section aria-label="Caixa do Hub" className="flex h-full min-h-0 flex-col border-r border-border-subtle">
            <HubInboxToolbar view={view} onViewChange={setView} search={search} onSearchChange={setSearch} counts={counts} />
            <div className="min-h-0 flex-1">
              {inbox.isLoading && <LoadingState message="Carregando conversas…" />}
              {inbox.isError && <div className="p-4"><ErrorState message="Não foi possível carregar as conversas." action={{ label: 'Tentar novamente', onClick: () => void inbox.refetch() }} /></div>}
              {!inbox.isLoading && !inbox.isError && items.length === 0 && (
                <EmptyState title="Nenhuma conversa" description={emptyText(view, debouncedSearch)} />
              )}
              {items.length > 0 && (
                <HubInboxList viewsEnabled={viewsEnabled} items={items} selectedId={selected} onSelect={(id) => setSelected(id, items.find((i) => i.id === id))} hasMore={!!inbox.hasNextPage} loadingMore={inbox.isFetchingNextPage} onLoadMore={() => void inbox.fetchNextPage()} />
              )}
            </div>
          </section>
        )}
        chat={showDetail && (
          <section aria-label="Conversa selecionada" className="flex h-full min-h-0 min-w-0 flex-col">
            <HubOpenTabs tabs={openTabs} selectedId={selected} onSelect={(id) => setSelected(id)} onClose={closeTab} />
            <div className="min-h-0 flex-1">
            {!selected && <EmptyState title="Selecione uma conversa" description="O nome da instância aparece em cada conversa." />}
            {selected && detail.isLoading && <LoadingState message="Abrindo a conversa…" />}
            {selected && detail.isError && !isUnauthorized(detail.error) && (
              <div className="p-4">
                <ErrorState
                  title="Não foi possível abrir"
                  message="Esta conversa não está disponível: o acesso pode ter sido encerrado ou ela não existe mais."
                  action={{ label: 'Voltar à lista', onClick: () => { setSelected(''); void inbox.refetch(); } }}
                />
              </div>
            )}
            {selected && detail.data && !detail.isError && (
              <HubItemView
                hubId={hubId}
                detail={detail.data}
                capabilities={detail.data.item.capabilities ?? items.find((i) => i.id === selected)?.capabilities}
                onBack={isMobile ? () => setSelected('') : undefined}
                onToggleContext={() => (contextInRow ? setShowContext(!showContext) : setDrawerOpen(true))}
              />
            )}
            </div>
          </section>
        )}
        copilot={showContext && selected && detail.data && !detail.isError ? (
          <div className="flex h-full min-h-0 min-w-0 flex-col overflow-hidden">
            {detailsPane(detail.data, false)}
          </div>
        ) : null}
      />
      {!contextInRow && (
        <Drawer open={drawerOpen && !!selected && !!detail.data && !detail.isError} title={copilot.enabled ? 'OMNIRA Copilot' : 'Detalhes do atendimento'} onClose={() => setDrawerOpen(false)} size={copilot.enabled ? 'lg' : undefined}>
          {detail.data && detailsPane(detail.data, true)}
        </Drawer>
      )}
    </div>
  );
}
