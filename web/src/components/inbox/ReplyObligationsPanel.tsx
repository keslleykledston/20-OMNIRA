import { useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import clsx from 'clsx';
import { getTenantId } from '../../lib/session';
import { describeObligationError, groupOpsAPI, isObligationConflict, obligationsKey } from '../../lib/groupOps';
import type { ReplyObligation } from '../../types/api';
import { describeSubjectError, isOpenSubject, subjectsAPI, subjectsKey, useGroupSubjects } from '../../lib/groupSubjects';
import { Button } from '../primitives';

const STATUS_LABEL: Record<ReplyObligation['status'], string> = { open: 'Aguardando resposta', resolved: 'Resolvida', dismissed: 'Dispensada' };

function when(iso: string): string {
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleString('pt-BR', { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' });
}

// "Respostas pendentes" of a group (F3): the team still owes an answer on a message. A manual fact: replying, reading or a greeting never closes it.
// Every command carries the version read; a 409 reloads the list and says so instead of overwriting what somebody else did.
export default function ReplyObligationsPanel({ conversationId, canTriage }: { conversationId: string; canTriage: boolean }) {
  const tenantId = getTenantId();
  const qc = useQueryClient();
  const [busyId, setBusyId] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  // F5: the subjects of the group (same request the Assuntos section makes). Unavailable (switch off) = the panel is exactly what it was.
  const subjectsQ = useGroupSubjects(conversationId, true);
  const subjects = subjectsQ.available && !subjectsQ.isError ? subjectsQ.subjects : null;

  // the conversation is part of the key and of the request's signal: a slow answer for group A is dropped when B is open
  const list = useQuery({
    queryKey: obligationsKey(tenantId, conversationId),
    queryFn: ({ signal }) => groupOpsAPI.obligations(conversationId, signal),
    retry: false,
    staleTime: 15_000,
  });

  const run = async (o: ReplyObligation, action: 'resolve' | 'dismiss' | 'reopen') => {
    setBusyId(o.id);
    setError(null);
    try {
      await groupOpsAPI.command(conversationId, o, action);
    } catch (err) {
      setError(describeObligationError(err));
      if (!isObligationConflict(err)) setBusyId(null);
    }
    await qc.invalidateQueries({ queryKey: obligationsKey(tenantId, conversationId) });
    void qc.invalidateQueries({ queryKey: subjectsKey(tenantId, conversationId) });
    void qc.invalidateQueries({ queryKey: ['inbox-conversations', tenantId] });
    void qc.invalidateQueries({ queryKey: ['inbox-counts', tenantId] });
    setBusyId(null);
  };

  const link = async (o: ReplyObligation, caseId: string) => {
    setBusyId(o.id);
    setError(null);
    try {
      await subjectsAPI.linkObligation(conversationId, o, caseId || null);
    } catch (err) {
      const st = (err as { response?: { status?: number } } | null)?.response?.status;
      setError(st === 409 ? describeObligationError(err) : describeSubjectError(err));
    }
    await qc.invalidateQueries({ queryKey: obligationsKey(tenantId, conversationId) });
    void qc.invalidateQueries({ queryKey: subjectsKey(tenantId, conversationId) });
    setBusyId(null);
  };

  const status = (list.error as { response?: { status?: number } } | null)?.response?.status;
  const items = list.data ?? [];
  const open = items.filter((o) => o.status === 'open');
  const closed = items.filter((o) => o.status !== 'open');

  return (
    <div className="px-4 pb-3" aria-busy={list.isLoading}>
      {error && <p role="alert" className="mb-2 rounded-control bg-status-danger-soft p-2 text-xs text-status-danger">{error}</p>}
      {list.isLoading ? (
        <p role="status" className="m-0 text-xs text-text-secondary">Carregando respostas pendentes…</p>
      ) : list.isError ? (
        status === 403 ? (
          <p role="note" className="m-0 text-xs text-text-secondary">As respostas pendentes não estão liberadas para este grupo ou para o seu acesso.</p>
        ) : (
          <div role="alert" className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-status-danger-soft p-2 text-xs text-status-danger">
            <span>Não foi possível carregar as respostas pendentes.</span>
            <button type="button" onClick={() => void list.refetch()} className="font-semibold underline">Tentar de novo</button>
          </div>
        )
      ) : items.length === 0 ? (
        <p className="m-0 text-xs text-text-secondary">
          Nenhuma resposta pendente.{canTriage ? ' Use “Precisa de resposta” numa mensagem do grupo para marcar uma.' : ''}
        </p>
      ) : (
        <>
          {list.isFetching && <p role="status" className="mb-1 text-xs text-text-tertiary">Atualizando…</p>}
          <p className="m-0 mb-1 text-xs text-text-secondary" aria-live="polite">{open.length} aguardando resposta</p>
          <ul className="m-0 list-none space-y-2 p-0">
            {[...open, ...closed].map((o) => (
              <li key={o.id} className="rounded-control border border-border-subtle bg-surface p-2.5 text-xs">
                <p className="m-0 flex flex-wrap items-center gap-x-2 gap-y-1">
                  <span className={clsx('inline-flex items-center gap-1 rounded-pill px-2 py-0.5 font-medium', o.status === 'open' ? 'bg-status-warning-soft text-status-warning' : 'bg-surface-muted text-text-secondary')}>
                    <span aria-hidden="true">{o.status === 'open' ? '●' : o.status === 'resolved' ? '✓' : '–'}</span>
                    {STATUS_LABEL[o.status]}
                  </span>
                  <span className="text-text-tertiary">{when(o.created_at)}</span>
                </p>
                {o.note && <p className="m-0 mt-1 break-words text-text-primary">{o.note}</p>}
                {subjects && (o.service_case_id || (canTriage && o.status === 'open')) && (
                  <p className="m-0 mt-1 flex flex-wrap items-center gap-x-2 gap-y-1 text-text-secondary">
                    {canTriage && o.status === 'open' ? (
                      <label className="flex min-w-0 items-center gap-1.5">
                        <span>Assunto</span>
                        <select
                          className="min-w-0 max-w-full rounded-control border border-border-subtle bg-surface px-2 py-1 text-xs text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary disabled:opacity-50"
                          aria-label="Vincular resposta pendente a um assunto"
                          value={o.service_case_id ?? ''}
                          disabled={busyId === o.id}
                          onChange={(e) => void link(o, e.target.value)}
                        >
                          <option value="">Sem assunto</option>
                          {subjects.filter((s) => isOpenSubject(s) || s.id === o.service_case_id).map((s) => (
                            <option key={s.id} value={s.id}>{s.case_number} · {s.title}</option>
                          ))}
                        </select>
                      </label>
                    ) : (
                      <span>Assunto: {subjects.find((s) => s.id === o.service_case_id)?.title ?? 'vinculado'}</span>
                    )}
                  </p>
                )}
                {canTriage && (
                  <div className="mt-2 flex flex-wrap gap-2">
                    {o.status === 'open' ? (
                      <>
                        <Button size="sm" variant="secondary" disabled={busyId === o.id} onClick={() => void run(o, 'resolve')} aria-label="Resolver resposta pendente">Resolver</Button>
                        <Button size="sm" variant="secondary" disabled={busyId === o.id} onClick={() => void run(o, 'dismiss')} aria-label="Dispensar resposta pendente">Dispensar</Button>
                      </>
                    ) : (
                      <Button size="sm" variant="secondary" disabled={busyId === o.id} onClick={() => void run(o, 'reopen')} aria-label="Reabrir resposta pendente">Reabrir</Button>
                    )}
                  </div>
                )}
              </li>
            ))}
          </ul>
        </>
      )}
    </div>
  );
}
