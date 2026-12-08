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
import InboxWorkspace from './InboxWorkspace';
import { goToContext, softSwitchEnabled } from '../lib/workspaceContext';
import OperationsPanel from '../components/workspace/OperationsPanel';
import { OPS_KEY, openOperation, workspaceOpsAPI } from '../lib/workspaceOps';

// "Conversas" (ADR-0039, ADR-0040). A person who serves ONE company keeps the full workspace of that company, unchanged. A person who can serve TWO OR
// MORE instances (their own memberships plus whatever the Hub authorized) gets one tab per instance and, when a Hub serves them in 2+ instances, an
// "Todas" tab with every instance's conversations in one inbox. Which instances those are is decided by the server from live access, never by this
// page, and the lists are re-read every few seconds: an instance that disappears from them while its tab is open is replaced by a notice and its cached
// data is dropped.
//   - An instance the person belongs to opens the full workspace of that instance (a full navigation, the way the instance switcher works).
//   - An instance reached only through the Hub opens, when the server says the full context is available (full_context, ADR-0040), the SAME workspace
//     acting as a Hub agent (a full navigation that also marks the session as acting for that hub); otherwise the Hub's text view of that instance.
// If the Hub is off or anything about it fails, the classic workspace is shown: this entry can never make "Conversas" unavailable.
// `?modo=empresa` asks for the classic, single-company workspace (kept for old links).
// Workspace operations (W3/W4, OMNIRA_WORKSPACE_OPS_ENABLED): with 2+ operations (GET /me/operations) the tabs give way, on wide screens, to the
// operations panel (components/workspace/OperationsPanel.tsx), and `?hub=<id>` names the delegated operation of an instance, so a person who is a
// member AND a delegate of the same instance has two operations here too. Flag off (route absent): `hub` is ignored and nothing below changes.
const REFRESH_MS = 15_000;
const ALL = 'all';
// One automatic navigation per target: if storage refuses it the page would otherwise reload forever.
const NAV_TRIED = 'omnira.conversas.navTried';
const targetUrl = (id: string) => `/inbox?instancia=${encodeURIComponent(id)}`;

interface Instance {
  id: string;
  name: string;
  member: boolean;
  hubId?: string;
  fullContext?: boolean;
  /** Conversations of this instance waiting for an answer (the badge of its tab); display only, from the Hub's own list. */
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
      queryFn: () => hubAPI.inbox(h.id, undefined, [], 1, undefined, '', 'company_counts'),
      staleTime: 10_000,
      refetchInterval: REFRESH_MS,
      retry: false,
    })),
  });

  const loading = hubs.isLoading || mine.isLoading || probes.some((p) => p.isLoading) || (opsOn && ops.isLoading);
  // "Lost" is only ever concluded from lists that were read successfully: a failed read is not evidence of anything.
  const listsTrusted = !hubs.isError && !mine.isError && probes.every((p) => !p.isError);

  const { instances, hubWithMany } = useMemo(() => {
    const byId = new Map<string, Instance>();
    for (const t of mine.data ?? []) byId.set(t.id, { id: t.id, name: tenantDisplayName(t), member: true });
    let many = '';
    list.forEach((h, i) => {
      const companies: HubCompanyOption[] = probes[i]?.data?.companies ?? [];
      if (!many && companies.length >= 2) many = h.id;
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
    return { instances: [...byId.values()], hubWithMany: many };
  }, [mine.data, list, probes]);
  // (hub, instance) pairs the Hub opens with the full context: the only delegated operations `?hub=` may name.
  const delegable = useMemo(() => {
    const out = new Set<string>();
    list.forEach((h, i) => (probes[i]?.data?.companies ?? []).forEach((c) => c.full_context && out.add(`${h.id}:${c.id}`)));
    return out;
  }, [list, probes]);

  const requested = params.get('instancia') ?? '';
  const current = getTenantId();
  const acting = isActing();
  const actingHub = getActingHub();
  const hasAllTab = !!hubWithMany;
  const fallbackTab = hasAllTab ? ALL : instances.some((i) => i.id === current) ? current : (instances[0]?.id ?? ALL);
  const active = requested || fallbackTab;
  const activeInstance = active === ALL ? undefined : instances.find((i) => i.id === active);
  const wantedHub = opsOn ? (params.get('hub') ?? '') : '';
  const hubOp = !!wantedHub && !!activeInstance && delegable.has(`${wantedHub}:${active}`);
  // a delegated operation named in the URL that the Hub no longer opens is lost too (never silently replaced by the member operation)
  const hubLost = !!wantedHub && !hubOp && !loading && listsTrusted;
  const lost = (!loading && listsTrusted && active !== ALL && !activeInstance) || hubLost;
  const asMember = !!activeInstance?.member && !hubOp;
  const delegated = hubOp || (!!activeInstance && !activeInstance.member && !!activeInstance.fullContext && !!activeInstance.hubId);
  const delegatedHub = hubOp ? wantedHub : activeInstance?.hubId;
  const operations = opsOn && !ops.isError ? (ops.data ?? []) : [];
  const panelShown = !wantsClassic && !loading && operations.length >= 2;

  // What the session has to be, for the tab on screen, and the one navigation that gets it there (see the header of this file).
  // Tabs for two or more instances; also for a person whose ONLY instance is one they attend through the Hub with the full context (they have no workspace
  // of their own to fall back to, and that instance has to be entered in the delegated context).
  const tabsShown = !wantsClassic && !loading && (instances.length >= 2 || instances.some((i) => !i.member && !!i.fullContext) || panelShown);
  let nav: Nav = null;
  if (!wantsClassic && !loading && listsTrusted && !hubLost) {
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
    const needed = (mine.data?.length ?? 0) === 0 ? 1 : 2;
    const winner = list.findIndex((_, i) => (probes[i]?.data?.companies?.length ?? 0) >= needed);
    if (acting) return <div className="p-6"><LoadingState message="Voltando ao seu ambiente…" /></div>;
    return winner >= 0 ? <HubInboxPage hubId={list[winner].id} /> : <InboxWorkspace />;
  }

  // What waits for an answer, per tab (the tab of an instance, and "Todas" for the instances of the Hub that gathers them).
  const allUnanswered = (probes[list.findIndex((h) => h.id === hubWithMany)]?.data?.companies ?? []).reduce((sum, c) => sum + (c.unanswered ?? 0), 0);
  const items = [
    ...(hasAllTab ? [{ id: ALL, label: 'Todas', count: allUnanswered }] : []),
    ...instances.map((i) => ({ id: i.id, label: i.name, count: i.unanswered })),
  ];
  const select = (id: string) => {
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
    setParams(id === ALL ? {} : { instancia: id });
  };

  const stuck = (
    <div className="p-6 text-center text-sm text-text-secondary">
      Esta instância não está ativa nesta sessão.{' '}
      <button type="button" className="font-medium text-accent-primary underline-offset-2 hover:underline" onClick={() => select(active)}>
        Abrir a instância
      </button>
    </div>
  );

  let body: React.ReactNode;
  if (lost) {
    body = <AccessLostNotice />;
  } else if (active === ALL) {
    body = nav ? <LoadingState message="Voltando ao seu ambiente…" /> : <HubInboxPage key={`all:${hubWithMany}`} hubId={hubWithMany} embedded />;
  } else if (asMember) {
    body = !nav ? <InboxWorkspace key={active} /> : navBlocked ? stuck : <LoadingState message="Abrindo a instância…" />;
  } else if (delegated) {
    body = !nav ? <InboxWorkspace key={`${active}:${actingHub}`} /> : navBlocked ? stuck : <LoadingState message="Abrindo a instância…" />;
  } else if (activeInstance?.hubId) {
    body = nav ? (
      <LoadingState message="Voltando ao seu ambiente…" />
    ) : (
      <HubInboxPage
        key={`${active}:${activeInstance.hubId}`}
        hubId={activeInstance.hubId}
        embedded
        onlyCompany={active}
        notice="Você acessa esta instância pelo Hub: aqui há conversas e resposta por texto. Mídia, dados do cliente e chamado no ERP chegam na próxima etapa."
      />
    );
  }

  const tabs = (
    <Tabs aria-label="Instâncias" items={items} value={items.some((i) => i.id === active) ? active : ''} onChange={select} className={`shrink-0 px-2${panelShown ? ' lg:hidden' : ''}`} />
  );
  if (!panelShown) {
    return (
      <div className="flex h-full min-h-0 flex-col">
        {tabs}
        <div className="min-h-0 flex-1">{body}</div>
      </div>
    );
  }
  const here = { tenantId: current, actingHub: acting ? actingHub : '' };
  return (
    <div className="flex h-full min-h-0">
      <div className="hidden lg:flex">
        <OperationsPanel
          operations={operations}
          current={active === ALL ? { tenantId: '', actingHub: '' } : here}
          onOpen={(op, conversationId) => openOperation(op, conversationId, here, (path) => navigate(path))}
          all={hasAllTab ? { label: 'Todas', count: allUnanswered, active: active === ALL, onSelect: () => select(ALL) } : undefined}
        />
      </div>
      <div className="flex min-h-0 min-w-0 flex-1 flex-col">
        {tabs}
        <div className="min-h-0 flex-1">{body}</div>
      </div>
    </div>
  );
}
