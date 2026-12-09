import { useEffect, useMemo } from 'react';
import { useQueries, useQuery, useQueryClient } from '@tanstack/react-query';
import { useNavigate, useSearchParams } from 'react-router-dom';
import { hubAPI, type HubCompanyOption } from '../lib/hub';
import { useMyHubs } from '../hooks/useMyHubs';
import { useMyTenants } from '../hooks/useMyTenants';
import { getTenantId } from '../lib/session';
import { enterDelegatedInstance, leaveDelegatedInstance, switchTenant, tenantDisplayName } from '../lib/tenants';
import { getActingHub, isActing } from '../lib/acting';
import { LoadingState, Tabs } from '../components/primitives';
import AccessLostNotice from '../components/hub/AccessLostNotice';
import HubInboxPage from './HubInboxPage';
import LegacyInboxOffNotice from '../components/hub/LegacyInboxOffNotice';
import InboxWorkspace from './InboxWorkspace';
import { goToContext, softSwitchEnabled } from '../lib/workspaceContext';
import OperationsPanel from '../components/workspace/OperationsPanel';
import AggregateInbox from '../components/workspace/AggregateInbox';
import { AGGREGATE_VIEW } from '../lib/workspaceAggregate';
import { OPS_KEY, openOperation, workspaceOpsAPI } from '../lib/workspaceOps';

// "Conversas" (ADR-0039, ADR-0040). A person who serves ONE company keeps the full workspace of that company, unchanged. A person who can serve TWO OR
// MORE instances (their own memberships plus whatever the Hub authorized) gets one tab per instance (W5/W6: the Hub's aggregated "Todas" tab is
// retired; the operations panel says what waits in each operation). Which instances those are is decided by the server from live access, never by this
// page, and the lists are re-read every few seconds: an instance that disappears from them while its tab is open is replaced by a notice and its cached
// data is dropped.
//   - An instance the person belongs to opens the full workspace of that instance (a full navigation, the way the instance switcher works).
//   - An instance reached only through the Hub opens, when the server says the full context is available (full_context, ADR-0040), the SAME workspace
//     acting as a Hub agent (a full navigation that also marks the session as acting for that hub); otherwise the Hub's text view of that instance
//     (HubInboxPage pinned to it: a grant without serving keys, e.g. the Access panel's read/reply, or delegated serving off).
// If the Hub is off or anything about it fails, the classic workspace is shown: this entry can never make "Conversas" unavailable.
// `?modo=empresa` asks for the classic, single-company workspace (kept for old links).
// Workspace operations (W3/W4, OMNIRA_WORKSPACE_OPS_ENABLED): with 2+ operations (GET /me/operations) the tabs give way, on wide screens, to the
// operations panel (components/workspace/OperationsPanel.tsx), and `?hub=<id>` names the delegated operation of an instance, so a person who is a
// member AND a delegate of the same instance has two operations here too. Flag off (route absent): `hub` is ignored and nothing below changes.
// "Todas as operações" (`?visao=todas`, docs/product/W5-W6-PARITY.md): with the panel (2+ operations) one list of what every operation holds, each
// row labelled with its operation (components/workspace/AggregateInbox.tsx). It reads each operation with its own acting value and needs no session
// change: while it is on screen no navigation runs; opening a row hands the conversation to its operation (openOperation, no reload).
const ALL_TAB = '__todas__';
const REFRESH_MS = 15_000;
// One automatic navigation per target: if storage refuses it the page would otherwise reload forever.
const NAV_TRIED = 'omnira.conversas.navTried';
const LIMITED_NOTICE = 'Você acessa esta instância pelo Hub: aqui há conversas e resposta por texto. Mídia, dados do cliente e chamado no ERP chegam na próxima etapa.';
const targetUrl = (id: string) => `/inbox?instancia=${encodeURIComponent(id)}`;

interface Instance {
  id: string;
  name: string;
  member: boolean;
  hubId?: string;
  fullContext?: boolean;
  /** Conversations of this instance waiting for an answer (the badge of its tab); display only, as the server counted them. */
  unanswered?: number;
}

type Nav = { kind: 'switch'; id: string } | { kind: 'enter'; id: string; hub: string; name: string } | { kind: 'leave' } | null;

export default function ConversationsEntry() {
  const [params, setParams] = useSearchParams();
  const queryClient = useQueryClient();
  const navigate = useNavigate();
  const opsOn = softSwitchEnabled();
  const ops = useQuery({
    queryKey: [OPS_KEY],
    queryFn: workspaceOpsAPI.list,
    enabled: opsOn,
    refetchInterval: REFRESH_MS * 2,
    retry: false,
    retryOnMount: false,
  });
  const hubs = useMyHubs();
  const mine = useMyTenants(REFRESH_MS);
  const list = hubs.data ?? [];
  const wantsClassic = params.get('modo') === 'empresa';
  // Every hub the person belongs to is probed (one cheap request each); the companies come with every page, so the first one is enough.
  const probes = useQueries({
    queries: list.map((h) => ({
      queryKey: ['hub-companies-probe', h.id],
      enabled: !wantsClassic,
      // the counters come from /me/operations where the server offers it (W5/W6); the probe asks for them only where it does not
      queryFn: () => hubAPI.inbox(h.id, undefined, [], 1, undefined, '', opsOn ? undefined : 'company_counts'),
      staleTime: 10_000,
      refetchInterval: REFRESH_MS,
      retry: false,
    })),
  });

  const loading = hubs.isLoading || mine.isLoading || probes.some((p) => p.isLoading) || (opsOn && ops.isLoading);
  // "Lost" is only ever concluded from lists that were read successfully: a failed read is not evidence of anything.
  const listsTrusted = !hubs.isError && !mine.isError && probes.every((p) => !p.isError);

  const operations = useMemo(() => (opsOn && !ops.isError ? (ops.data ?? []) : []), [opsOn, ops.isError, ops.data]);
  const instances = useMemo(() => {
    const byId = new Map<string, Instance>();
    for (const t of mine.data ?? []) byId.set(t.id, { id: t.id, name: tenantDisplayName(t), member: true });
    list.forEach((h, i) => {
      const companies: HubCompanyOption[] = probes[i]?.data?.companies ?? [];
      for (const c of companies) {
        const known = byId.get(c.id);
        if (known) {
          known.hubId = known.hubId ?? h.id;
          // the same instance can be served by two hubs: the FIRST hub keeps both the way in and the number (summing would count the same conversations twice)
          if (known.unanswered === undefined) known.unanswered = c.unanswered;
        } else {
          byId.set(c.id, { id: c.id, name: c.name, member: false, hubId: h.id, fullContext: !!c.full_context, unanswered: c.unanswered });
        }
      }
    });
    // with the operations route, the number of each tab is what the server counted per operation (the first Hub's, like above)
    if (opsOn) {
      for (const inst of byId.values()) inst.unanswered = operations.find((op) => op.tenant_id === inst.id && op.waiting !== undefined)?.waiting;
    }
    return [...byId.values()];
  }, [mine.data, list, probes, opsOn, operations]);
  // (hub, instance) pairs the Hub opens with the full context: the only delegated operations `?hub=` may name.
  const delegable = useMemo(() => {
    const out = new Set<string>();
    list.forEach((h, i) => (probes[i]?.data?.companies ?? []).forEach((c) => c.full_context && out.add(`${h.id}:${c.id}`)));
    return out;
  }, [list, probes]);

  // The Hub's legacy text view of an instance (no serving keys in the grant): shown only while the server keeps it on; otherwise the objective notice.
  const legacyView = (hubId: string, id: string) =>
    list.find((h) => h.id === hubId)?.legacy_inbox_enabled === false ? (
      <LegacyInboxOffNotice />
    ) : (
      <HubInboxPage key={`${id}:${hubId}`} hubId={hubId} onlyCompany={id} notice={LIMITED_NOTICE} />
    );

  const requested = params.get('instancia') ?? '';
  const current = getTenantId();
  const acting = isActing();
  const actingHub = getActingHub();
  const fallbackTab = instances.some((i) => i.id === current) ? current : (instances[0]?.id ?? '');
  const active = requested || fallbackTab;
  const activeInstance = instances.find((i) => i.id === active);
  const wantedHub = opsOn ? (params.get('hub') ?? '') : '';
  const hubOp = !!wantedHub && !!activeInstance && delegable.has(`${wantedHub}:${active}`);
  // a delegated operation named in the URL that the Hub no longer opens is lost too (never silently replaced by the member operation)
  const hubLost = !!wantedHub && !hubOp && !loading && listsTrusted;
  const lost = (!loading && listsTrusted && !!active && !activeInstance) || hubLost;
  const asMember = !!activeInstance?.member && !hubOp;
  const delegated = hubOp || (!!activeInstance && !activeInstance.member && !!activeInstance.fullContext && !!activeInstance.hubId);
  const delegatedHub = hubOp ? wantedHub : activeInstance?.hubId;
  const panelShown = !wantsClassic && !loading && operations.length >= 2;
  const aggregateShown = panelShown && params.get('visao') === AGGREGATE_VIEW;

  // What the session has to be, for the tab on screen, and the one navigation that gets it there (see the header of this file).
  // Tabs for two or more instances; also for a person whose ONLY instance is one they attend through the Hub with the full context (they have no workspace
  // of their own to fall back to, and that instance has to be entered in the delegated context).
  const tabsShown = !wantsClassic && !loading && (instances.length >= 2 || instances.some((i) => !i.member && !!i.fullContext) || panelShown);
  let nav: Nav = null;
  if (!wantsClassic && !loading && listsTrusted && !hubLost && !aggregateShown) {
    if (asMember && (acting || active !== current) && tabsShown) nav = { kind: 'switch', id: active };
    else if (delegated && tabsShown && (!acting || actingHub !== delegatedHub || active !== current)) nav = { kind: 'enter', id: active, hub: delegatedHub!, name: activeInstance!.name };
    else if (!delegated && !(asMember && tabsShown) && acting) nav = { kind: 'leave' };
  }
  const navKey = nav ? (nav.kind === 'leave' ? 'leave' : `${nav.kind}:${nav.id}`) : '';
  const navBlocked = (() => {
    if (!navKey) return false;
    try {
      return sessionStorage.getItem(NAV_TRIED) === navKey;
    } catch {
      return true;
    }
  })();
  const own = mine.data ?? [];
  const run = (n: NonNullable<Nav>) => {
    if (n.kind === 'switch') switchTenant(n.id, () => goToContext(targetUrl(n.id)));
    else if (n.kind === 'enter' && hubOp) enterDelegatedInstance(n.id, n.hub, n.name, () => goToContext(`${window.location.pathname}${window.location.search}`));
    else if (n.kind === 'enter') enterDelegatedInstance(n.id, n.hub, n.name);
    else {
      if (!leaveDelegatedInstance(own)) return;
      goToContext(`${window.location.pathname}${window.location.search}`);
    }
  };
  useEffect(() => {
    try {
      // forgotten only once nothing is left to do (not while loading)
      if (!loading && listsTrusted && !nav) sessionStorage.removeItem(NAV_TRIED);
    } catch {
      /* storage blocked: the button below is the way */
    }
    if (!nav || navBlocked) return;
    try {
      sessionStorage.setItem(NAV_TRIED, navKey);
    } catch {
      return;
    }
    run(nav);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [navKey, navBlocked, loading, listsTrusted]);

  // Access ended while the tab was open: nothing of that instance stays in the client cache.
  useEffect(() => {
    if (!lost) return;
    queryClient.removeQueries({ predicate: (q) => q.queryKey.some((k) => k === active) });
  }, [lost, active, queryClient]);

  if (wantsClassic) return <InboxWorkspace />;
  if (loading) return <div className="p-6"><LoadingState message="Carregando conversas…" /></div>;

  // One instance (or none the Hub knows): no tabs. This is the behaviour before the tabs existed.
  // (unless the person is looking at an instance they just lost: then the notice must be seen, even if one instance is all that is left)
  if (!tabsShown && !lost) {
    if (acting) return <div className="p-6"><LoadingState message="Voltando ao seu ambiente…" /></div>;
    // the only instance is one reached through the Hub without the full context: the Hub's text view of it
    const only = instances.length === 1 && !instances[0]!.member ? instances[0]! : undefined;
    return only?.hubId ? legacyView(only.hubId, only.id) : <InboxWorkspace />;
  }

  // What waits for an answer, per tab.
  const items = [...(panelShown ? [{ id: ALL_TAB, label: 'Todas' }] : []), ...instances.map((i) => ({ id: i.id, label: i.name, count: i.unanswered }))];
  const openAll = () => setParams({ visao: AGGREGATE_VIEW });
  const select = (id: string) => {
    if (id === ALL_TAB) {
      openAll();
      return;
    }
    const target = instances.find((i) => i.id === id);
    if (target?.member && (id !== current || acting)) {
      // another instance of one's own: a full navigation, as the instance switcher does
      switchTenant(id, () => goToContext(targetUrl(id)));
      return;
    }
    if (target && !target.member && target.fullContext && target.hubId && (id !== current || actingHub !== target.hubId)) {
      enterDelegatedInstance(id, target.hubId, target.name);
      return;
    }
    setParams({ instancia: id });
  };

  const stuck = (
    <div className="p-6 text-center text-sm text-text-secondary">
      Esta instância não está ativa nesta sessão.{' '}
      <button type="button" className="font-medium text-accent-primary underline-offset-2 hover:underline" onClick={() => select(active)}>
        Abrir a instância
      </button>
    </div>
  );

  const here = { tenantId: current, actingHub: acting ? actingHub : '' };
  const open = (op: (typeof operations)[number], conversationId?: string) => openOperation(op, conversationId, here, (path) => navigate(path));
  let body: React.ReactNode;
  if (aggregateShown) {
    body = <AggregateInbox operations={operations} onOpen={open} />;
  } else if (lost) {
    body = <AccessLostNotice />;
  } else if (asMember) {
    body = !nav ? <InboxWorkspace key={active} /> : navBlocked ? stuck : <LoadingState message="Abrindo a instância…" />;
  } else if (delegated) {
    body = !nav ? <InboxWorkspace key={`${active}:${actingHub}`} /> : navBlocked ? stuck : <LoadingState message="Abrindo a instância…" />;
  } else if (activeInstance?.hubId) {
    body = nav ? (
      <LoadingState message="Voltando ao seu ambiente…" />
    ) : (
      legacyView(activeInstance.hubId, active)
    );
  }

  const tabs = (
    <Tabs
      aria-label="Instâncias"
      items={items}
      value={aggregateShown ? ALL_TAB : items.some((i) => i.id === active) ? active : ''}
      onChange={select}
      className={`shrink-0 px-2${panelShown ? ' lg:hidden' : ''}`}
    />
  );
  if (!panelShown) {
    return (
      <div className="flex h-full min-h-0 flex-col">
        {tabs}
        <div className="min-h-0 flex-1">{body}</div>
      </div>
    );
  }
  return (
    <div className="flex h-full min-h-0">
      <div className="hidden lg:flex">
        <OperationsPanel
          operations={operations}
          current={here}
          onOpen={open}
          activeLimited={activeInstance && !activeInstance.member && !delegated ? activeInstance.id : undefined}
          onOpenAll={openAll}
          allActive={aggregateShown}
        />
      </div>
      <div className="flex min-h-0 min-w-0 flex-1 flex-col">
        {tabs}
        <div className="min-h-0 flex-1">{body}</div>
      </div>
    </div>
  );
}
