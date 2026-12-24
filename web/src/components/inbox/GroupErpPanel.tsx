import { useEffect, useId, useMemo, useState } from 'react';
import { useInfiniteQuery, useQueryClient } from '@tanstack/react-query';
import clsx from 'clsx';
import { getTenantId } from '../../lib/session';
import { isOpenSubject, subjectsKey, useGroupSubjects, type GroupSubject } from '../../lib/groupSubjects';
import {
  SCOPE_LABEL, capOn, capReason, describeLinkError, erpCapsKey, erpTicketsKey, groupErpAPI, isCompanyUnresolved, isStale, reasonText, safeErpUrl, syncedAgo, unavailableActions,
  useGroupErpCapabilities, type ErpScope, type ErpTicketRow,
} from '../../lib/groupErp';
import { Button, Modal } from '../primitives';
import { CollapsibleSection } from './CollapsibleSection';

const FIELD =
  'min-w-0 rounded-control border border-border-subtle bg-surface px-2 py-1 text-xs text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary disabled:opacity-50';
const NOTE = 'm-0 rounded-control border border-border-subtle bg-surface-muted p-2 text-xs text-text-secondary';

/** "Chamados no ERP" of a group (F6). Absent while the company's switch is off (the capabilities say everything is disabled) or the answer is not understood. */
export function GroupErpSection({ conversationId }: { conversationId: string; can?: (permission: string) => boolean }) {
  const erp = useGroupErpCapabilities(conversationId, true);
  if (!erp.visible) return null;
  return (
    <CollapsibleSection id="group-erp" title="Chamados no ERP" icon="tickets" defaultOpen>
      <GroupErpPanel key={conversationId} conversationId={conversationId} />
    </CollapsibleSection>
  );
}

export default function GroupErpPanel({ conversationId }: { conversationId: string }) {
  const tenantId = getTenantId();
  const qc = useQueryClient();
  const erp = useGroupErpCapabilities(conversationId, true);
  const caps = erp.caps;
  const subjectsQ = useGroupSubjects(conversationId, true);
  const openSubjects = subjectsQ.subjects.filter(isOpenSubject);
  const byId = useMemo(() => new Map(subjectsQ.subjects.map((s) => [s.id, s])), [subjectsQ.subjects]);

  const companyUnresolved = caps?.company?.state === 'unresolved';
  const scopeOk = (s: ErpScope) => capOn(caps, 'list') && (caps?.list_scopes?.[s]?.enabled ?? true) && !(s === 'company' && companyUnresolved) && (s !== 'subject' || subjectsQ.subjects.length > 0);
  const [scope, setScope] = useState<ErpScope>('company');
  const [subjectId, setSubjectId] = useState('');
  const [status, setStatus] = useState<'open' | 'history'>('open');
  const [linkRow, setLinkRow] = useState<ErpTicketRow | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const selectId = useId();

  // the clock behind "Atualizado há X": a minute is the finest thing said
  useEffect(() => {
    const t = window.setInterval(() => setNow(Date.now()), 30_000);
    return () => window.clearInterval(t);
  }, []);
  // a scope the server does not allow here (or a subject that no longer exists) is never kept selected
  useEffect(() => {
    if (!caps) return;
    if (!scopeOk(scope)) setScope((['company', 'group', 'subject'] as ErpScope[]).find(scopeOk) ?? 'company');
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [caps, companyUnresolved, subjectsQ.subjects.length]);
  useEffect(() => {
    if (scope === 'subject' && !byId.has(subjectId)) setSubjectId(subjectsQ.subjects[0]?.id ?? '');
  }, [scope, subjectId, byId, subjectsQ.subjects]);

  const ready = !!caps && capOn(caps, 'list') && scopeOk(scope) && (scope !== 'subject' || !!subjectId);
  const list = useInfiniteQuery({
    queryKey: erpTicketsKey(tenantId, conversationId, scope, scope === 'subject' ? subjectId : '', status),
    queryFn: ({ pageParam, signal }) => groupErpAPI.tickets(conversationId, { scope, subjectId, status, cursor: pageParam || undefined }, signal),
    initialPageParam: '',
    getNextPageParam: (last) => (last.has_more && last.next_cursor ? last.next_cursor : undefined),
    enabled: ready,
    retry: false,
    staleTime: 20_000,
    refetchOnWindowFocus: false,
  });

  const pages = list.data?.pages ?? [];
  const rows = pages.flatMap((p) => p.items ?? []);
  const lastSynced = pages[0]?.last_synced_at;
  const pageState = pages[0]?.state ?? 'ok';
  const unresolved = companyUnresolved || (list.isError && isCompanyUnresolved(list.error));
  const errStatus = (list.error as { response?: { status?: number } } | null)?.response?.status;
  const unavailable = caps ? unavailableActions(caps) : [];
  const listOff = caps && !capOn(caps, 'list');

  const afterLink = async (text: string) => {
    setLinkRow(null);
    setNotice(text);
    await Promise.all([
      qc.invalidateQueries({ queryKey: ['group-erp-tickets', tenantId, conversationId] }),
      qc.invalidateQueries({ queryKey: subjectsKey(tenantId, conversationId) }),
      qc.invalidateQueries({ queryKey: erpCapsKey(tenantId, conversationId) }),
    ]);
  };

  return (
    <div className="grid gap-2 px-4 pb-3" aria-busy={list.isLoading}>
      {notice && <p role="status" className={NOTE}>{notice}</p>}
      {unresolved && (
        <p role="note" className="m-0 rounded-control border border-status-warning-border bg-status-warning-soft p-2 text-xs text-status-warning">
          Este grupo não tem uma empresa única vinculada ao ERP, então os chamados da empresa não podem ser consultados. A conversa segue normalmente; vincule a empresa em Configuração de grupos.
        </p>
      )}
      {!unresolved && listOff && <p role="note" className={NOTE}>Consulta de chamados indisponível: {capReason(caps, 'list')}</p>}

      {!listOff && (
        <div className="flex flex-wrap items-center gap-2">
          <div role="group" aria-label="Escopo dos chamados" className="flex flex-wrap gap-1.5">
            {(['company', 'group', 'subject'] as ErpScope[]).map((s) => {
              const on = scopeOk(s);
              const why = !on ? (s === 'subject' && subjectsQ.subjects.length === 0 ? 'Sem assuntos neste grupo.' : s === 'company' && companyUnresolved ? reasonText(caps?.company?.reason ?? 'no_company') : reasonText(caps?.list_scopes?.[s]?.reason)) : undefined;
              return (
                <button
                  key={s}
                  type="button"
                  aria-pressed={scope === s}
                  disabled={!on}
                  title={why}
                  onClick={() => { setScope(s); setNotice(null); }}
                  className={clsx('rounded-pill px-3 py-1 text-xs font-medium focus-visible:ring-2 focus-visible:ring-accent-primary disabled:opacity-50', scope === s ? 'bg-accent-primary-soft text-accent-primary' : 'bg-surface-muted text-text-secondary hover:text-text-primary')}
                >
                  {SCOPE_LABEL[s]}
                </button>
              );
            })}
          </div>
          <label className="ml-auto flex items-center gap-1 text-xs text-text-secondary">
            <span className="sr-only">Situação dos chamados</span>
            <select className={FIELD} aria-label="Situação dos chamados" value={status} onChange={(e) => setStatus(e.target.value as 'open' | 'history')}>
              <option value="open">Abertos</option>
              <option value="history">Histórico</option>
            </select>
          </label>
        </div>
      )}
      {!listOff && scope === 'subject' && subjectsQ.subjects.length > 0 && (
        <label className="grid gap-1 text-xs text-text-secondary" htmlFor={selectId}>
          <span>Assunto</span>
          <select id={selectId} className={FIELD} value={subjectId} onChange={(e) => setSubjectId(e.target.value)}>
            {subjectsQ.subjects.map((s) => <option key={s.id} value={s.id}>{s.case_number} · {s.title}</option>)}
          </select>
        </label>
      )}

      {ready && (
        <p className="m-0 flex flex-wrap items-center gap-x-2 gap-y-1 text-xs text-text-tertiary">
          <span>{list.isFetching && !list.isLoading ? 'Atualizando…' : syncedAgo(lastSynced, now)}</span>
          {!list.isLoading && !list.isError && isStale(lastSynced, now) && lastSynced && <span className="rounded-pill bg-status-warning-soft px-2 py-0.5 font-medium text-status-warning">Desatualizado</span>}
          <button type="button" disabled={list.isFetching} onClick={() => void list.refetch()} className="font-medium text-accent-primary hover:underline focus-visible:ring-2 focus-visible:ring-accent-primary disabled:opacity-50" aria-label="Atualizar lista de chamados">Atualizar</button>
        </p>
      )}

      {ready && list.isLoading && <p role="status" className="m-0 text-xs text-text-secondary">Carregando chamados…</p>}
      {ready && list.isError && !unresolved && (
        <div role="alert" className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-status-danger-soft p-2 text-xs text-status-danger">
          <span>{errStatus === 403 ? 'Você não tem permissão para consultar os chamados deste grupo.' : errStatus === 404 ? 'Assunto não encontrado neste grupo.' : 'Não foi possível carregar os chamados.'}</span>
          {errStatus !== 403 && <button type="button" onClick={() => void list.refetch()} className="font-semibold underline">Tentar de novo</button>}
        </div>
      )}
      {ready && !list.isLoading && !list.isError && pageState !== 'ok' && (
        <p role="alert" className="m-0 rounded-control bg-status-warning-soft p-2 text-xs text-status-warning">
          {pageState === 'not_configured' ? 'A integração com o ERP não está configurada.' : pageState === 'credential_invalid' ? 'A credencial do ERP precisa ser revisada.' : 'O ERP não respondeu agora. O que aparece pode estar desatualizado.'}
        </p>
      )}
      {ready && !list.isLoading && !list.isError && rows.length === 0 && (
        <p className="m-0 text-xs text-text-secondary">
          {scope === 'company' ? (status === 'open' ? 'Nenhum chamado aberto desta empresa.' : 'Nenhum chamado no histórico desta empresa.') : scope === 'group' ? 'Nenhum chamado vinculado aos assuntos deste grupo.' : 'Este assunto não tem chamado vinculado.'}
        </p>
      )}
      {rows.length > 0 && (
        <ul className="m-0 list-none space-y-2 p-0" aria-label={`Chamados: ${SCOPE_LABEL[scope]}`}>
          {rows.map((r) => {
            const url = capOn(caps, 'open_in_erp') ? safeErpUrl(r.crm_url) : null;
            const subj = r.service_case_id ? byId.get(r.service_case_id) : undefined;
            const canLink = scope === 'company' && capOn(caps, 'link_existing') && !r.linked && !r.linked_elsewhere && openSubjects.length > 0;
            return (
              <li key={r.external_id} className="rounded-control border border-border-subtle bg-surface p-2.5 text-xs">
                <p className="m-0 break-words text-text-primary"><span className="font-medium">#{r.external_id}</span> · <span>{r.title}</span></p>
                <p className="m-0 mt-1 flex flex-wrap items-center gap-x-2 gap-y-1">
                  <span className="rounded-pill bg-surface-muted px-2 py-0.5 font-medium text-text-secondary">{r.status_label}</span>
                  {r.linked && <span className="rounded-pill bg-accent-primary-soft px-2 py-0.5 text-accent-primary">{subj ? `Vinculado a ${subj.case_number}` : 'Vinculado a um assunto deste grupo'}</span>}
                  {!r.linked && r.linked_elsewhere && <span className="rounded-pill bg-surface-muted px-2 py-0.5 text-text-tertiary">Já vinculado a outro assunto</span>}
                  {r.assignee && <span className="text-text-tertiary">Responsável: {r.assignee}</span>}
                </p>
                {(canLink || url) && (
                  <div className="mt-2 flex flex-wrap items-center gap-3">
                    {canLink && <Button size="sm" variant="secondary" onClick={() => setLinkRow(r)} aria-label={`Vincular o chamado ${r.external_id} a um assunto`}>Vincular a um assunto</Button>}
                    {url && <a href={url} target="_blank" rel="noreferrer noopener" className="font-medium text-accent-primary hover:underline focus-visible:ring-2 focus-visible:ring-accent-primary" aria-label={`Abrir o chamado ${r.external_id} no ERP (nova aba)`}>Abrir no ERP</a>}
                  </div>
                )}
              </li>
            );
          })}
        </ul>
      )}
      {list.hasNextPage && (
        <Button size="sm" variant="secondary" disabled={list.isFetchingNextPage} onClick={() => void list.fetchNextPage()}>
          {list.isFetchingNextPage ? 'Carregando…' : 'Carregar mais'}
        </Button>
      )}

      {scope === 'company' && caps && !capOn(caps, 'link_existing') && !listOff && (
        <p className="m-0 text-xs text-text-tertiary">Vincular a um assunto indisponível: {capReason(caps, 'link_existing')}</p>
      )}
      {scope === 'company' && capOn(caps, 'link_existing') && rows.length > 0 && openSubjects.length === 0 && (
        <p className="m-0 text-xs text-text-tertiary">Para vincular um chamado, abra antes um assunto neste grupo.</p>
      )}
      {unavailable.length > 0 && (
        <details className="text-xs text-text-secondary">
          <summary className="cursor-pointer font-medium focus-visible:ring-2 focus-visible:ring-accent-primary">Ações indisponíveis ({unavailable.length})</summary>
          <ul className="m-0 mt-1 list-none space-y-0.5 p-0">
            {unavailable.map((u) => <li key={u.key}><span className="font-medium text-text-primary">{u.label}:</span> {u.reason}</li>)}
          </ul>
        </details>
      )}

      {linkRow && <ErpLinkDialog conversationId={conversationId} row={linkRow} subjects={openSubjects} onClose={() => setLinkRow(null)} onLinked={(t) => void afterLink(t)} />}
    </div>
  );
}

/** "Vincular a um assunto": an existing ERP ticket of the company to an open subject. The server checks the company and the one-ticket-per-demand rule; a refusal is said neutrally. */
function ErpLinkDialog({ conversationId, row, subjects, onClose, onLinked }: {
  conversationId: string; row: ErpTicketRow; subjects: GroupSubject[]; onClose: () => void; onLinked: (text: string) => void;
}) {
  const [picked, setPicked] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const confirm = async () => {
    if (!picked || busy) return;
    setBusy(true);
    setError(null);
    try {
      await groupErpAPI.link(conversationId, picked, row.external_id);
      onLinked(`Chamado #${row.external_id} vinculado ao assunto. Nada foi criado nem alterado no ERP.`);
    } catch (err) {
      setError(describeLinkError(err));
      setBusy(false);
    }
  };
  return (
    <Modal
      open
      title="Vincular a um assunto"
      description={`Chamado #${row.external_id}: ${row.title}. Nada é criado nem alterado no ERP.`}
      onClose={onClose}
      size="sm"
      footer={
        <>
          <Button variant="tertiary" onClick={onClose} disabled={busy}>Cancelar</Button>
          <Button onClick={() => void confirm()} disabled={busy || !picked}>Vincular</Button>
        </>
      }
    >
      {error && <p role="alert" className="mb-3 rounded-control bg-status-danger-soft p-2 text-xs text-status-danger">{error}</p>}
      <fieldset className="m-0 grid gap-2 border-0 p-0">
        <legend className="mb-2 text-sm font-medium text-text-primary">Assuntos abertos</legend>
        {subjects.map((s) => (
          <label key={s.id} className="flex items-start gap-2 text-sm text-text-primary">
            <input type="radio" name="erp-link-subject" className="mt-1" checked={picked === s.id} disabled={busy} onChange={() => setPicked(s.id)} />
            <span className="min-w-0 break-words"><span className="font-medium">{s.case_number}</span> · {s.title}</span>
          </label>
        ))}
      </fieldset>
    </Modal>
  );
}
