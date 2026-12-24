import { useId, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import clsx from 'clsx';
import { getTenantId } from '../../lib/session';
import { obligationsKey } from '../../lib/groupOps';
import {
  CLASSIFICATION_LABEL, RELATION_LABEL, STATUS_LABEL, buildResolveBody, canReopenSubject, describeEvidenceError, describeSubjectError, isOpenSubject,
  isSubjectConflict, responsibleLabel, scrollToMessage, slaBadge, subjectEvidenceKey, subjectsAPI, subjectsKey, useGroupSubjects,
  type GroupSubject, type SubjectClassification, type SubjectEvidence,
} from '../../lib/groupSubjects';
import { capOn, useGroupErpCapabilities } from '../../lib/groupErp';
import { newKey, serviceAPI } from '../../lib/serviceContext';
import { serviceSessionKey } from '../service/ProtocolTag';
import { Button } from '../primitives';
import { CollapsibleSection } from './CollapsibleSection';
import GroupErpFollowupDialog from './GroupErpFollowupDialog';

const FIELD =
  'w-full min-w-0 rounded-control border border-border-subtle bg-surface px-3 py-2 text-xs text-text-primary placeholder:text-text-tertiary ' +
  'focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary disabled:opacity-50';

const SLA_TONE = {
  ok: 'bg-status-success-soft text-status-success',
  warn: 'bg-status-warning-soft text-status-warning',
  danger: 'bg-status-danger-soft text-status-danger',
} as const;

function when(iso: string): string {
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleString('pt-BR', { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' });
}

/** "Assuntos" of a group (F5): the occurrences as demands. Absent altogether while the company's switch is off (the server answers 403). */
export function GroupSubjectsSection({ conversationId, can, sessionless = false, companyName }: { conversationId: string; can: (permission: string) => boolean; sessionless?: boolean; companyName?: string | null }) {
  const { denied } = useGroupSubjects(conversationId, true);
  if (denied) return null;
  return (
    <CollapsibleSection id="group-subjects" title="Assuntos" icon="tickets" defaultOpen>
      <GroupSubjectsPanel key={conversationId} conversationId={conversationId} can={can} sessionless={sessionless} companyName={companyName} />
    </CollapsibleSection>
  );
}

export default function GroupSubjectsPanel({ conversationId, can, sessionless = false, companyName }: { conversationId: string; can: (permission: string) => boolean; sessionless?: boolean; companyName?: string | null }) {
  const tenantId = getTenantId();
  const qc = useQueryClient();
  const list = useGroupSubjects(conversationId, true);
  const erp = useGroupErpCapabilities(conversationId, true);
  const erpComment = erp.visible && capOn(erp.caps, 'comment');
  const [sendFor, setSendFor] = useState<string | null>(null);
  const [view, setView] = useState<'open' | 'resolved'>('open');
  const [notice, setNotice] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);

  const reload = async () => {
    await qc.invalidateQueries({ queryKey: subjectsKey(tenantId, conversationId) });
    void qc.invalidateQueries({ queryKey: obligationsKey(tenantId, conversationId) });
    void qc.invalidateQueries({ queryKey: ['service-cases'] });
    void qc.invalidateQueries({ queryKey: ['inbox-counts', tenantId] });
    void qc.invalidateQueries({ queryKey: ['inbox-conversations', tenantId] });
  };
  // 409/412: somebody changed it first. Read again and say so; never retry blind.
  const failed = async (err: unknown) => {
    setNotice(null);
    setError(describeSubjectError(err));
    if (isSubjectConflict(err)) await reload();
  };

  const all = list.subjects;
  const open = all.filter(isOpenSubject);
  const done = all.filter((s) => !isOpenSubject(s));
  const shown = view === 'open' ? open : done;

  return (
    <div className="px-4 pb-3" aria-busy={list.isLoading}>
      {error && <p role="alert" className="mb-2 rounded-control bg-status-danger-soft p-2 text-xs text-status-danger">{error}</p>}
      {notice && <p role="status" className="mb-2 rounded-control bg-surface-muted p-2 text-xs text-text-secondary">{notice}</p>}
      {list.isLoading ? (
        <p role="status" className="m-0 text-xs text-text-secondary">Carregando assuntos…</p>
      ) : list.isError ? (
        <div role="alert" className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-status-danger-soft p-2 text-xs text-status-danger">
          <span>Não foi possível carregar os assuntos.</span>
          <button type="button" onClick={() => void list.refetch()} className="font-semibold underline">Tentar de novo</button>
        </div>
      ) : (
        <>
          <div role="group" aria-label="Filtrar assuntos" className="mb-2 flex gap-1.5">
            {([['open', `Abertos (${open.length})`], ['resolved', `Resolvidos (${done.length})`]] as const).map(([key, label]) => (
              <button
                key={key}
                type="button"
                aria-pressed={view === key}
                onClick={() => setView(key)}
                className={clsx('rounded-pill px-3 py-1 text-xs font-medium focus-visible:ring-2 focus-visible:ring-accent-primary', view === key ? 'bg-accent-primary-soft text-accent-primary' : 'bg-surface-muted text-text-secondary hover:text-text-primary')}
              >
                {label}
              </button>
            ))}
          </div>
          {shown.length === 0 ? (
            <p className="m-0 text-xs text-text-secondary">
              {view === 'open' ? 'Nenhum assunto aberto neste grupo.' : 'Nenhum assunto resolvido.'}
              {view === 'open' && can('service.create') ? (sessionless ? ' Use “Novo assunto” para abrir um.' : ' Cada assunto nasce de uma ocorrência; use “Adicionar ocorrência” para abrir uma.') : ''}
            </p>
          ) : (
            <ul className="m-0 list-none space-y-2 p-0" aria-label={view === 'open' ? 'Assuntos abertos' : 'Assuntos resolvidos'}>
              {shown.map((s) => (
                <SubjectItem key={s.id} subject={s} conversationId={conversationId} can={can} reload={reload} failed={failed} setError={setError} setNotice={setNotice} onSendToTicket={erpComment ? () => setSendFor(s.id) : undefined} />
              ))}
            </ul>
          )}
          {sessionless && can('service.create') && <NewSubjectBox conversationId={conversationId} reload={reload} setNotice={setNotice} setError={setError} />}
        </>
      )}
      {sendFor && (
        <GroupErpFollowupDialog
          conversationId={conversationId}
          selected={[]}
          initialSubjectId={sendFor}
          companyName={companyName}
          onClose={() => setSendFor(null)}
          onDone={(t) => { setNotice(t); setError(null); void reload(); }}
        />
      )}
    </div>
  );
}

interface ItemProps {
  subject: GroupSubject;
  conversationId: string;
  can: (permission: string) => boolean;
  reload: () => Promise<void>;
  failed: (err: unknown) => Promise<void>;
  setError: (m: string | null) => void;
  setNotice: (m: string | null) => void;
  /** Present only when the ERP says commenting is allowed here. */
  onSendToTicket?: () => void;
}

function SubjectItem({ subject: s, conversationId, can, reload, failed, setError, setNotice, onSendToTicket }: ItemProps) {
  const id = useId();
  const [mode, setMode] = useState<'none' | 'resolve' | 'reopen'>('none');
  const [showEvidence, setShowEvidence] = useState(false);
  const [text, setText] = useState('');
  const [alsoObligations, setAlsoObligations] = useState(false); // never implied: the person chooses
  const [busy, setBusy] = useState(false);
  const sla = slaBadge(s.sla);
  const open = isOpenSubject(s);
  const mayClose = can('service.close');
  const mayEdit = can('service.update');
  const editable = s.status !== 'closed' && s.status !== 'cancelled';

  const run = async (action: () => Promise<unknown>, done: string) => {
    setBusy(true);
    setError(null);
    try {
      await action();
      setNotice(done);
      setMode('none');
      setText('');
      setAlsoObligations(false);
      await reload();
    } catch (err) {
      await failed(err);
    } finally {
      setBusy(false);
    }
  };

  const submit = (e: React.FormEvent) => {
    e.preventDefault();
    if (mode === 'resolve') {
      void run(async () => {
        await subjectsAPI.resolve(s, buildResolveBody(text, alsoObligations));
      }, alsoObligations ? 'Assunto resolvido e respostas pendentes dele baixadas.' : 'Assunto resolvido. As respostas pendentes continuam abertas.');
    } else if (mode === 'reopen') {
      void run(() => subjectsAPI.reopen(s, text), 'Assunto reaberto.');
    }
  };

  const classify = (value: string) => void run(() => subjectsAPI.classify(s, value as SubjectClassification | ''), value ? `Assunto marcado como ${CLASSIFICATION_LABEL[value as SubjectClassification].toLowerCase()}.` : 'Classificação removida.');
  const textOk = mode === 'resolve' ? text.trim().length > 0 : text.trim().length >= 3;

  return (
    <li className="rounded-control border border-border-subtle bg-surface p-2.5 text-xs">
      <p className="m-0 break-words text-text-primary"><span className="font-medium">{s.case_number}</span> · <span>{s.title}</span></p>
      <p className="m-0 mt-1 flex flex-wrap items-center gap-x-2 gap-y-1">
        <span className="rounded-pill bg-surface-muted px-2 py-0.5 font-medium text-text-secondary">{STATUS_LABEL[s.status]}</span>
        {sla && (
          <span className={clsx('rounded-pill px-2 py-0.5 font-medium', SLA_TONE[sla.tone])} title={sla.detail}>
            SLA: {sla.text}
          </span>
        )}
        {s.classification && <span className="rounded-pill bg-surface-muted px-2 py-0.5 text-text-secondary">{CLASSIFICATION_LABEL[s.classification]}</span>}
        <span className="text-text-tertiary">Responsável: {responsibleLabel(s)}</span>
      </p>
      {sla?.detail && <p className="m-0 mt-0.5 text-text-tertiary">{sla.detail}</p>}
      <p className="m-0 mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 text-text-secondary">
        <button
          type="button"
          aria-expanded={showEvidence}
          aria-controls={`${id}-evidence`}
          onClick={() => setShowEvidence((v) => !v)}
          className="font-medium text-accent-primary underline-offset-2 hover:underline focus-visible:ring-2 focus-visible:ring-accent-primary"
        >
          {s.evidence_count} {s.evidence_count === 1 ? 'evidência' : 'evidências'}
        </button>
        <span>{s.open_reply_obligations} {s.open_reply_obligations === 1 ? 'resposta pendente' : 'respostas pendentes'}</span>
      </p>
      {showEvidence && (
        <div id={`${id}-evidence`}>
          <EvidenceList subject={s} conversationId={conversationId} mayEdit={mayEdit && editable} reload={reload} setError={setError} setNotice={setNotice} />
        </div>
      )}
      {mode === 'none' ? (
        <div className="mt-2 flex flex-wrap items-center gap-2">
          {open && mayClose && <Button size="sm" variant="secondary" disabled={busy} onClick={() => setMode('resolve')} aria-label={`Resolver assunto ${s.case_number}`}>Resolver</Button>}
          {open && onSendToTicket && <Button size="sm" variant="secondary" disabled={busy} onClick={onSendToTicket} aria-label={`Enviar ao chamado do assunto ${s.case_number}`}>Enviar ao chamado</Button>}
          {canReopenSubject(s) && mayClose && <Button size="sm" variant="secondary" disabled={busy} onClick={() => setMode('reopen')} aria-label={`Reabrir assunto ${s.case_number}`}>Reabrir</Button>}
          {editable && mayEdit && (
            <label className="flex items-center gap-1.5 text-text-secondary">
              <span>Classificar</span>
              <select className={clsx(FIELD, 'w-auto py-1')} aria-label={`Classificar assunto ${s.case_number}`} value={s.classification ?? ''} disabled={busy} onChange={(e) => classify(e.target.value)}>
                <option value="">Sem classificação</option>
                <option value="informative">Informativo</option>
                <option value="duplicate">Duplicado</option>
                <option value="no_action">Sem ação</option>
              </select>
            </label>
          )}
        </div>
      ) : (
        <form className="mt-2 grid gap-2" aria-label={mode === 'resolve' ? `Resolver ${s.case_number}` : `Reabrir ${s.case_number}`} onSubmit={submit}>
          <label className="grid gap-1 text-text-secondary">
            <span>{mode === 'resolve' ? 'Como foi resolvido' : 'Motivo da reabertura (mínimo 3 letras)'}</span>
            <textarea className={FIELD} rows={2} maxLength={mode === 'resolve' ? 4000 : 500} value={text} onChange={(e) => setText(e.target.value)} autoFocus />
          </label>
          {mode === 'resolve' && (
            <label className="flex items-start gap-2 text-text-primary">
              <input type="checkbox" className="mt-0.5" checked={alsoObligations} onChange={(e) => setAlsoObligations(e.target.checked)} />
              <span>
                Também dar baixa nas respostas pendentes deste assunto
                <span className="block text-text-tertiary">
                  {s.open_reply_obligations === 0 ? 'Este assunto não tem respostas pendentes agora. ' : `${s.open_reply_obligations} ${s.open_reply_obligations === 1 ? 'será baixada' : 'serão baixadas'}. `}
                  Só as deste assunto; os outros assuntos e o grupo não mudam.
                </span>
              </span>
            </label>
          )}
          <div className="flex gap-2">
            <Button type="submit" size="sm" disabled={busy || !textOk}>{mode === 'resolve' ? 'Confirmar resolução' : 'Confirmar reabertura'}</Button>
            <Button type="button" size="sm" variant="tertiary" disabled={busy} onClick={() => { setMode('none'); setText(''); setAlsoObligations(false); }}>Cancelar</Button>
          </div>
        </form>
      )}
    </li>
  );
}

/**
 * "Novo assunto" for a group WITHOUT a session (the lifecycle policy is on: "Protocolo e tarefas" is hidden, so "Adicionar ocorrência" is not there). The only door today is
 * POST /service-cases with the session of the conversation (`session_id`): a group that still has one (kept as history) can open a subject; one that never had a session has
 * no way to tie a new occurrence to the conversation, and the screen says so instead of offering a button that fails.
 */
function NewSubjectBox({ conversationId, reload, setNotice, setError }: { conversationId: string; reload: () => Promise<void>; setNotice: (m: string | null) => void; setError: (m: string | null) => void }) {
  const session = useQuery({ queryKey: [...serviceSessionKey(conversationId)], queryFn: () => serviceAPI.ofConversation(conversationId), retry: false, staleTime: 30_000 });
  const [open, setOpen] = useState(false);
  const [title, setTitle] = useState('');
  const [busy, setBusy] = useState(false);
  const keyRef = useRef(newKey());
  if (session.isLoading) return null;
  const s = session.data;
  if (!s || s.status === 'closed' || s.status === 'abandoned') {
    return <p role="note" className="m-0 mt-2 text-xs text-text-tertiary">Novo assunto ainda não está disponível neste grupo: ele não tem um protocolo ao qual o assunto possa ser ligado.</p>;
  }
  const submit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (busy || !title.trim()) return;
    setBusy(true);
    setError(null);
    try {
      await serviceAPI.openCase({ title: title.trim(), session_id: s.id }, keyRef.current);
      keyRef.current = newKey();
      setNotice('Assunto criado.');
      setTitle('');
      setOpen(false);
      await reload();
    } catch (err) {
      setError(describeSubjectError(err));
    } finally {
      setBusy(false);
    }
  };
  if (!open) return <div className="mt-2"><Button size="sm" variant="secondary" onClick={() => setOpen(true)}>Novo assunto</Button></div>;
  return (
    <form className="mt-2 grid gap-2 text-xs" aria-label="Novo assunto" onSubmit={(e) => void submit(e)}>
      <label className="grid gap-1 text-text-secondary">
        <span>Título do assunto</span>
        <input className={FIELD} maxLength={200} value={title} onChange={(e) => setTitle(e.target.value)} autoFocus />
      </label>
      <div className="flex gap-2">
        <Button type="submit" size="sm" disabled={busy || !title.trim()}>Criar assunto</Button>
        <Button type="button" size="sm" variant="tertiary" disabled={busy} onClick={() => { setOpen(false); setTitle(''); }}>Cancelar</Button>
      </div>
    </form>
  );
}

function EvidenceList({ subject, conversationId, mayEdit, reload, setError, setNotice }: {
  subject: GroupSubject; conversationId: string; mayEdit: boolean; reload: () => Promise<void>; setError: (m: string | null) => void; setNotice: (m: string | null) => void;
}) {
  const tenantId = getTenantId();
  const qc = useQueryClient();
  const [busy, setBusy] = useState<string | null>(null);
  const q = useQuery({
    queryKey: subjectEvidenceKey(tenantId, conversationId, subject.id),
    queryFn: ({ signal }) => subjectsAPI.evidence(conversationId, subject.id, signal),
    retry: false,
    staleTime: 10_000,
  });

  const go = (e: SubjectEvidence) => {
    setError(null);
    if (scrollToMessage(e.message_id)) setNotice(null);
    else setNotice('Esta mensagem não está carregada na tela. Role a conversa para cima até chegar nela.');
  };
  const remove = async (e: SubjectEvidence) => {
    setBusy(e.message_id);
    setError(null);
    try {
      await subjectsAPI.removeEvidence(conversationId, subject.id, e.message_id);
      setNotice('Evidência removida do assunto. A mensagem continua na conversa.');
    } catch (err) {
      setError(describeEvidenceError(err));
    } finally {
      setBusy(null);
      void qc.invalidateQueries({ queryKey: subjectEvidenceKey(tenantId, conversationId, subject.id) });
      await reload();
    }
  };

  if (q.isLoading) return <p role="status" className="m-0 mt-2 text-text-secondary">Carregando evidências…</p>;
  if (q.isError) {
    return (
      <p role="alert" className="m-0 mt-2 text-status-danger">
        Não foi possível carregar as evidências. <button type="button" className="font-semibold underline" onClick={() => void q.refetch()}>Tentar de novo</button>
      </p>
    );
  }
  const items = q.data ?? [];
  if (items.length === 0) return <p className="m-0 mt-2 text-text-secondary">Nenhuma mensagem vinculada. Use “Vincular a um assunto” numa mensagem da conversa.</p>;
  return (
    <ul className="m-0 mt-2 list-none space-y-1 p-0" aria-label={`Evidências de ${subject.case_number}`}>
      {items.map((e) => (
        <li key={e.message_id} className="flex flex-wrap items-center justify-between gap-2 rounded-control bg-surface-muted px-2 py-1">
          <span className="text-text-primary">
            {RELATION_LABEL[e.relation] ?? 'Evidência'} · {e.direction === 'outbound' ? 'enviada' : 'recebida'} {when(e.message_created_at)}
          </span>
          <span className="flex gap-2">
            <button type="button" onClick={() => go(e)} className="font-medium text-accent-primary hover:underline focus-visible:ring-2 focus-visible:ring-accent-primary" aria-label={`Ver na conversa a mensagem de ${when(e.message_created_at)}`}>Ver na conversa</button>
            {mayEdit && e.relation !== 'origin' && (
              <button type="button" disabled={busy === e.message_id} onClick={() => void remove(e)} className="text-text-secondary hover:text-status-danger hover:underline focus-visible:ring-2 focus-visible:ring-accent-primary disabled:opacity-50" aria-label={`Remover evidência de ${when(e.message_created_at)}`}>Remover</button>
            )}
          </span>
        </li>
      ))}
    </ul>
  );
}
