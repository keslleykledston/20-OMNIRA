import { Component, useEffect, useId, useMemo, useRef, useState, type ReactNode } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import { getTenantId } from '../../lib/session';
import { obligationsKey } from '../../lib/groupOps';
import { scrollToMessage, subjectsKey, useGroupSubjects, type GroupSubject } from '../../lib/groupSubjects';
import {
  ACCEPT_FAILURE_TEXT, CONFIDENCE_LABEL, KIND_LABEL, acceptFailure, composerKey, copilotAPI, copilotKey, describeSuggestion, useGroupCopilot, whenShort,
  type CopilotSuggestion,
} from '../../lib/groupCopilot';
import { getComposerDraft, setComposerDraft } from './MessageComposer';
import type { MessageItem } from '../../types/api';
import { Button } from '../primitives';
import { CollapsibleSection } from './CollapsibleSection';
import GroupErpFollowupDialog from './GroupErpFollowupDialog';

const FIELD =
  'w-full min-w-0 rounded-control border border-border-subtle bg-surface px-3 py-2 text-xs text-text-primary placeholder:text-text-tertiary ' +
  'focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary disabled:opacity-50';
const TEXT_BLOCK = 'm-0 whitespace-pre-wrap break-words rounded-control bg-surface-muted p-2 text-xs text-text-primary';

/** A failure of the copilot's section stays in the section: the subjects, the pending replies and the ERP never depend on it. */
class SectionBoundary extends Component<{ children: ReactNode }, { failed: boolean }> {
  state = { failed: false };
  static getDerivedStateFromError() { return { failed: true }; }
  render() {
    if (this.state.failed) return <p role="note" className="m-0 px-4 pb-3 text-xs text-text-tertiary">As sugestões do Copiloto estão indisponíveis agora. O restante do painel segue normal.</p>;
    return this.props.children;
  }
}

/** "Sugestões do Copiloto" of a group (F7). Absent while the company's switch is off (the list answers 403). */
export function GroupCopilotSection({ conversationId, can }: { conversationId: string; can: (permission: string) => boolean }) {
  return (
    <SectionBoundary key={conversationId}>
      <GroupCopilotGate conversationId={conversationId} can={can} />
    </SectionBoundary>
  );
}

function GroupCopilotGate({ conversationId, can }: { conversationId: string; can: (permission: string) => boolean }) {
  const { denied } = useGroupCopilot(conversationId, true);
  if (denied) return null;
  return (
    <CollapsibleSection id="group-copilot" title="Sugestões do Copiloto" icon="sparkles" defaultOpen>
      <GroupCopilotPanel key={conversationId} conversationId={conversationId} mayDecide={can('service.update')} />
    </CollapsibleSection>
  );
}

/** The messages the chat already loaded (its own cache): evidence is shown from them, nothing is fetched per message. */
function useLoadedMessages(conversationId: string): Map<string, MessageItem> {
  const qc = useQueryClient();
  const key = ['inbox-messages', getTenantId(), conversationId];
  const read = () => {
    const data = qc.getQueryData<{ pages?: { items?: MessageItem[] }[] }>(key);
    return new Map((data?.pages ?? []).flatMap((p) => p.items ?? []).map((m) => [m.id, m] as const));
  };
  const [map, setMap] = useState(read);
  useEffect(() => {
    setMap(read());
    return qc.getQueryCache().subscribe((e) => {
      const k = e.query.queryKey;
      if (k[0] === 'inbox-messages' && k[1] === key[1] && k[2] === conversationId) setMap(read());
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [qc, conversationId]);
  return map;
}

function authorOf(m: MessageItem): string {
  if (m.direction === 'outbound') return m.sent_as_name || 'Equipe';
  return m.author_name || m.author_phone || 'Participante';
}
function excerpt(m: MessageItem): string {
  const body = (m.body || '').trim();
  if (!body) return m.message_type && m.message_type !== 'text' ? `[${m.message_type}]` : '[sem texto]';
  return body.length > 200 ? `${body.slice(0, 200)}…` : body;
}

export default function GroupCopilotPanel({ conversationId, mayDecide }: { conversationId: string; mayDecide: boolean }) {
  const tenantId = getTenantId();
  const qc = useQueryClient();
  const list = useGroupCopilot(conversationId, true);
  const subjectsQ = useGroupSubjects(conversationId, true);
  const loaded = useLoadedMessages(conversationId);
  const subjectById = useMemo(() => new Map(subjectsQ.subjects.map((s) => [s.id, s])), [subjectsQ.subjects]);
  const [busy, setBusy] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [rejecting, setRejecting] = useState<string | null>(null);
  const [blocked, setBlocked] = useState<Record<string, string>>({}); // suggestions whose accept cannot work now: said in words, no button
  const [summary, setSummary] = useState<string | null>(null);
  const [comment, setComment] = useState<{ text: string; caseId: string } | null>(null);
  const inFlight = useRef(false);

  const reload = async () => {
    await qc.invalidateQueries({ queryKey: copilotKey(tenantId, conversationId) });
    void qc.invalidateQueries({ queryKey: subjectsKey(tenantId, conversationId) });
    void qc.invalidateQueries({ queryKey: obligationsKey(tenantId, conversationId) });
    void qc.invalidateQueries({ queryKey: ['inbox-counts', tenantId] });
  };

  const accept = async (s: CopilotSuggestion) => {
    if (inFlight.current) return;
    inFlight.current = true;
    setBusy(s.id);
    setNotice(null);
    try {
      const r = await copilotAPI.accept(conversationId, s.id);
      const draft = r.draft;
      if (s.kind === 'reply_draft' && draft) {
        // never over what the person is already writing, and never sent: it only lands in the composer
        const key = composerKey(conversationId);
        const current = getComposerDraft(key);
        setComposerDraft(key, current.trim() ? `${current}\n\n${draft.text}` : draft.text);
        setNotice('Rascunho colocado no campo de mensagem. Revise e envie você mesmo; nada foi enviado.');
      } else if (s.kind === 'case_comment_draft' && draft) {
        setComment({ text: draft.text, caseId: draft.service_case_id ?? s.service_case_id ?? '' });
      } else if (s.kind === 'subject_summary' && draft) {
        setSummary(draft.text);
        setNotice('Resumo aceito. Ele não alterou nenhum assunto.');
      } else {
        setNotice('Sugestão aplicada por você.');
      }
    } catch (err) {
      const f = acceptFailure(err);
      setNotice(ACCEPT_FAILURE_TEXT[f]);
      if (f === 'needs_session' || f === 'forbidden') setBlocked((b) => ({ ...b, [s.id]: ACCEPT_FAILURE_TEXT[f] }));
    } finally {
      inFlight.current = false;
      setBusy(null);
      await reload();
    }
  };

  const groups = useMemo(() => {
    const by = new Map<string, CopilotSuggestion[]>();
    for (const s of list.suggestions) {
      const k = s.service_case_id && subjectById.has(s.service_case_id) ? s.service_case_id : s.kind === 'new_subject' ? 'new' : s.service_case_id ? 'unknown' : 'none';
      by.set(k, [...(by.get(k) ?? []), s]);
    }
    const order = [...by.keys()].sort((a, b) => (rank(a) - rank(b)));
    return order.map((k) => ({ key: k, items: by.get(k)! }));
  }, [list.suggestions, subjectById]);

  const labelOf = (s: CopilotSuggestion) => { const subj = s.service_case_id ? subjectById.get(s.service_case_id) : undefined; return subj ? `${subj.case_number} · ${subj.title}` : undefined; };
  const heading = (k: string) => (k === 'new' ? 'Novos assuntos propostos' : k === 'none' || k === 'unknown' ? 'Sobre o grupo' : subjectTitle(subjectById.get(k)));

  return (
    <div className="grid gap-2 px-4 pb-3" aria-busy={list.isLoading}>
      <p className="m-0 rounded-control border border-border-subtle bg-surface-muted p-2 text-xs text-text-secondary">
        Sugestões geradas por IA. Nada foi feito ainda: só acontece se você aceitar, e nada é enviado ao grupo ou ao ERP sem a sua confirmação.
      </p>
      {notice && <p role="status" className="m-0 rounded-control border border-border-subtle bg-surface p-2 text-xs text-text-primary">{notice}</p>}
      {summary && (
        <div className="grid gap-1">
          <p className="m-0 text-xs font-medium text-text-primary">Resumo aceito (somente leitura)</p>
          <p className={TEXT_BLOCK}>{summary}</p>
          <div className="flex gap-2">
            <Button size="sm" variant="secondary" onClick={() => { const key = composerKey(conversationId); const cur = getComposerDraft(key); setComposerDraft(key, cur.trim() ? `${cur}\n\n${summary}` : summary); setNotice('Texto colocado no campo de mensagem; nada foi enviado.'); }}>Colocar no campo de mensagem</Button>
            <Button size="sm" variant="tertiary" onClick={() => setSummary(null)}>Fechar</Button>
          </div>
        </div>
      )}

      {list.isLoading && <p role="status" className="m-0 text-xs text-text-secondary">Carregando sugestões…</p>}
      {list.isError && !list.denied && (
        <p role="note" className="m-0 flex flex-wrap items-center gap-2 text-xs text-text-tertiary">
          Não foi possível carregar as sugestões agora. Assuntos, respostas pendentes e chamados seguem funcionando.
          <button type="button" onClick={() => void list.refetch()} className="font-semibold underline focus-visible:ring-2 focus-visible:ring-accent-primary">Tentar de novo</button>
        </p>
      )}
      {!list.isLoading && !list.isError && list.suggestions.length === 0 && <p className="m-0 text-xs text-text-secondary">Nenhuma sugestão no momento.</p>}

      {groups.map((g) => (
        <section key={g.key} aria-label={heading(g.key)} className="grid gap-2">
          <h4 className="m-0 break-words text-xs font-semibold text-text-primary">{heading(g.key)}</h4>
          <ul className="m-0 list-none space-y-2 p-0">
            {g.items.map((s) => (
              <SuggestionItem
                key={s.id}
                s={s}
                label={labelOf(s)}
                loaded={loaded}
                busy={busy === s.id}
                anyBusy={!!busy}
                mayDecide={mayDecide}
                blockedText={blocked[s.id]}
                rejecting={rejecting === s.id}
                onAccept={() => void accept(s)}
                onStartReject={() => { setRejecting(s.id); setNotice(null); }}
                onCancelReject={() => setRejecting(null)}
                onRejected={async () => { setRejecting(null); setNotice('Sugestão descartada. Nada foi alterado.'); await reload(); }}
                conversationId={conversationId}
                onConflict={async (text) => { setRejecting(null); setNotice(text); await reload(); }}
              />
            ))}
          </ul>
        </section>
      ))}

      {comment && (
        <GroupErpFollowupDialog
          conversationId={conversationId}
          selected={[]}
          initialSubjectId={comment.caseId || undefined}
          initialText={comment.text}
          onClose={() => setComment(null)}
          onDone={(t) => { setComment(null); setNotice(t); }}
        />
      )}
    </div>
  );
}

const rank = (k: string) => (k === 'none' || k === 'unknown' ? 2 : k === 'new' ? 1 : 0);
const subjectTitle = (s?: GroupSubject) => (s ? `${s.case_number} · ${s.title}` : 'Assunto');

function SuggestionItem({ s, label, loaded, busy, anyBusy, mayDecide, blockedText, rejecting, onAccept, onStartReject, onCancelReject, onRejected, onConflict, conversationId }: {
  s: CopilotSuggestion; label?: string; loaded: Map<string, MessageItem>; busy: boolean; anyBusy: boolean; mayDecide: boolean; blockedText?: string; rejecting: boolean;
  onAccept: () => void; onStartReject: () => void; onCancelReject: () => void; onRejected: () => Promise<void>; onConflict: (text: string) => Promise<void>; conversationId: string;
}) {
  const id = useId();
  const [reason, setReason] = useState('');
  const [rejBusy, setRejBusy] = useState(false);
  const [err, setErr] = useState<string | null>(null);
  const [hint, setHint] = useState<string | null>(null);
  const reasonRef = useRef<HTMLInputElement>(null);
  const startRef = useRef<HTMLButtonElement>(null);
  useEffect(() => { if (rejecting) reasonRef.current?.focus(); }, [rejecting]);

  const reject = async () => {
    if (!reason.trim() || rejBusy) return;
    setRejBusy(true);
    setErr(null);
    try {
      await copilotAPI.reject(conversationId, s.id, reason);
      await onRejected();
    } catch (e) {
      const f = acceptFailure(e);
      if (f === 'invalid_state' || f === 'superseded') await onConflict(ACCEPT_FAILURE_TEXT.invalid_state);
      else { setErr(f === 'forbidden' ? 'Você não tem permissão para descartar sugestões.' : 'Não foi possível descartar agora. Tente de novo.'); setRejBusy(false); }
    }
  };
  const go = (messageId: string) => setHint(scrollToMessage(messageId) ? null : 'Esta mensagem não está carregada na tela. Role a conversa para cima até chegar nela.');

  const cancel = () => { setReason(''); setErr(null); onCancelReject(); window.setTimeout(() => startRef.current?.focus(), 0); };

  return (
    <li className="rounded-control border border-border-subtle bg-surface p-2.5 text-xs" aria-label={`${KIND_LABEL[s.kind]}: sugestão do Copiloto`}>
      <p className="m-0 flex flex-wrap items-center gap-x-2 gap-y-1">
        <span className="rounded-pill bg-accent-primary-soft px-2 py-0.5 font-medium text-accent-primary">Sugestão de IA</span>
        <span className="font-medium text-text-primary">{KIND_LABEL[s.kind] ?? 'Sugestão'}</span>
        <span className="text-text-tertiary">{CONFIDENCE_LABEL[s.confidence] ?? ''}</span>
      </p>
      <p className="m-0 mt-1.5 break-words text-text-primary">{describeSuggestion(s, label)}</p>
      {s.text && <p className={`${TEXT_BLOCK} mt-1.5`}>{s.text}</p>}

      {s.evidence_message_ids.length > 0 && (
        <div className="mt-2">
          <p id={`${id}-ev`} className="m-0 font-medium text-text-secondary">Baseada em:</p>
          <ul aria-labelledby={`${id}-ev`} className="m-0 mt-1 list-none space-y-1 p-0">
            {s.evidence_message_ids.map((mid) => {
              const m = loaded.get(mid);
              return (
                <li key={mid} className="flex flex-wrap items-start justify-between gap-2 rounded-control bg-surface-muted px-2 py-1">
                  <span className="min-w-0 break-words text-text-primary">
                    {m ? (
                      <><span className="font-medium">{authorOf(m)}</span> <span className="text-text-tertiary">{whenShort(m.created_at)}</span>: <span className="whitespace-pre-wrap">“{excerpt(m)}”</span></>
                    ) : <span className="text-text-secondary">Mensagem fora da tela (mais antiga).</span>}
                  </span>
                  <button type="button" onClick={() => go(mid)} className="shrink-0 font-medium text-accent-primary hover:underline focus-visible:ring-2 focus-visible:ring-accent-primary" aria-label={m ? `Ver na conversa a mensagem de ${authorOf(m)}` : 'Ver na conversa a mensagem citada'}>Ver na conversa</button>
                </li>
              );
            })}
          </ul>
          {hint && <p role="status" className="m-0 mt-1 text-text-secondary">{hint}</p>}
        </div>
      )}

      {blockedText && <p role="note" className="m-0 mt-2 rounded-control bg-status-warning-soft p-2 text-status-warning">{blockedText}</p>}
      {!mayDecide && <p className="m-0 mt-2 text-text-tertiary">Você não tem permissão para decidir sobre esta sugestão.</p>}

      {mayDecide && !rejecting && (
        <div className="mt-2 flex flex-wrap items-center gap-2">
          {!blockedText && <Button size="sm" onClick={onAccept} disabled={anyBusy} aria-label={`Aceitar: ${KIND_LABEL[s.kind]}`}>{busy ? 'Aplicando…' : 'Aceitar'}</Button>}
          <button ref={startRef} type="button" onClick={onStartReject} disabled={anyBusy} className="rounded-control px-2 py-1 font-medium text-text-secondary hover:text-status-danger hover:underline focus-visible:ring-2 focus-visible:ring-accent-primary disabled:opacity-50" aria-label={`Descartar: ${KIND_LABEL[s.kind]}`}>Descartar</button>
        </div>
      )}
      {mayDecide && rejecting && (
        <form className="mt-2 grid gap-2" onSubmit={(e) => { e.preventDefault(); void reject(); }} onKeyDown={(e) => { if (e.key === 'Escape') { e.stopPropagation(); cancel(); } }}>
          <label className="grid gap-1 text-text-secondary" htmlFor={`${id}-reason`}>
            <span>Motivo do descarte (obrigatório)</span>
            <input ref={reasonRef} id={`${id}-reason`} className={FIELD} maxLength={300} value={reason} onChange={(e) => setReason(e.target.value)} placeholder="Ex.: não é sobre este assunto" disabled={rejBusy} />
          </label>
          {err && <p role="alert" className="m-0 text-status-danger">{err}</p>}
          <div className="flex gap-2">
            <Button type="submit" size="sm" variant="secondary" disabled={rejBusy || !reason.trim()}>Descartar sugestão</Button>
            <Button type="button" size="sm" variant="tertiary" disabled={rejBusy} onClick={cancel}>Cancelar</Button>
          </div>
        </form>
      )}
    </li>
  );
}
