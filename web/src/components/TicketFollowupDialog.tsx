import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import axios from 'axios';
import type { MessageItem } from '../types/api';
import { scopedHeaders, tenantBase, type DelegatedTarget } from '../lib/acting';
import { handleUnauthorized, isUnauthorized } from '../lib/session';
import { sortChronological } from '../lib/inboxModel';
import { formatBytes } from '../lib/attachments';
import {
  FAILURE_TEXT,
  FOLLOWUP_MAX_ATTACHMENTS,
  FOLLOWUP_MAX_CHARS,
  REFUSAL_TEXT,
  addConversationTicketFollowup,
  attachmentBlock,
  buildFollowupText,
  checkConversationFollowupInCRM,
  confirmConversationFollowupCandidate,
  hasAttachment,
  reconcileConversationFollowup,
  retryConversationFollowupFiles,
  readVerdictText,
  speaker,
  type AddFollowupResult,
  type FollowupFile,
  type FollowupRead,
  type FollowupResponse,
  type FollowupStateResult,
} from '../lib/ticketFollowup';
import { Button, Modal } from './primitives';
import { CrmProbableMatch } from './CrmProbableMatch';

// "Adicionar ao chamado": a follow-up with selected messages and files on the CRM ticket this conversation is linked to. NOTHING is sent to WhatsApp.
// Flow: choose -> review -> confirm -> result per file. One request per confirmation; a file that failed is sent again only by an explicit click, to the
// same follow-up; an answer that may have reached the CRM is "incerto" and only the person's look at the ticket in the CRM moves it.

type Phase = 'compose' | 'sending' | 'result';

const FIELD =
  'w-full min-w-0 rounded-control border border-border-subtle bg-surface px-3 py-2 text-xs text-text-primary ' +
  'placeholder:text-text-tertiary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary disabled:opacity-50';

const ERROR_TEXT: Record<string, string> = {
  invalid: 'O texto está vazio, é longo demais ou tem caracteres não permitidos.',
  too_many: `No máximo ${FOLLOWUP_MAX_ATTACHMENTS} arquivos por vez.`,
  selection_not_found: 'Uma das mensagens escolhidas não pertence a esta conversa. Nada foi enviado.',
  forbidden: 'Sem permissão para adicionar ao chamado (ou a conversa não está com você). Nada foi enviado.',
  not_found: 'Esta conversa não tem um chamado ativo. Nada foi enviado.',
  unavailable: 'A integração com o CRM não está disponível agora. Nada foi enviado.',
  conflict: 'O chamado precisa de verificação antes de receber registros. Nada foi enviado.',
  in_progress: 'Este registro ainda está sendo enviado. Aguarde um instante.',
  duplicate: 'Este mesmo registro acabou de ser enviado a este chamado. Não foi enviado de novo.',
  key_reused: 'Esta tentativa já foi usada com outro conteúdo. Revise e envie de novo.',
};

const STATE_LABEL: Record<FollowupFile['state'], string> = {
  pending: 'Pendente',
  confirmed: 'Enviado',
  rejected: 'Rejeitado',
  not_associated: 'Não associado',
  uncertain: 'Pendente de reconciliação',
};
const STATE_CLASS: Record<FollowupFile['state'], string> = {
  pending: 'text-text-secondary',
  confirmed: 'text-status-success',
  rejected: 'text-status-danger',
  not_associated: 'text-status-warning',
  uncertain: 'text-status-warning font-semibold',
};

function fileName(m: MessageItem): string {
  const kind = (m.message_type || '').toLowerCase();
  const label = { image: 'Imagem', audio: 'Áudio', video: 'Vídeo', document: 'Documento', sticker: 'Figurinha' }[kind] ?? 'Arquivo';
  return `${label}${m.mime_type ? ` (${m.mime_type})` : ''}${m.size_bytes ? ` · ${formatBytes(m.size_bytes)}` : ''}`;
}

export interface TicketFollowupDialogProps {
  open: boolean;
  onClose: () => void;
  conversationId: string;
  externalTicketId?: string;
  target?: DelegatedTarget;
  customerName?: string;
  /** The occurrence whose ticket this is (a group has one ticket per occurrence); without it, the conversation's own ticket. */
  serviceCaseId?: string;
}

export function TicketFollowupDialog({ open, onClose, conversationId, externalTicketId, target, customerName, serviceCaseId }: TicketFollowupDialogProps) {
  const [messages, setMessages] = useState<MessageItem[] | null>(null);
  const [loadError, setLoadError] = useState(false);
  const [hasMore, setHasMore] = useState(false);
  const cursorRef = useRef<string>('');
  const [quoted, setQuoted] = useState<string[]>([]); // message ids whose text is quoted
  const [files, setFiles] = useState<string[]>([]); // message ids whose file is attached
  const [text, setText] = useState('');
  const [dirty, setDirty] = useState(false);
  const [isPrivate, setIsPrivate] = useState(true); // internal by default: a public record is a deliberate choice
  const [phase, setPhase] = useState<Phase>('compose');
  const [notice, setNotice] = useState<string | null>(null);
  const [result, setResult] = useState<AddFollowupResult | null>(null);
  const [resp, setResp] = useState<FollowupResponse | null>(null);
  const [checking, setChecking] = useState(false); // the "Conferir no CRM" panel is open (opens after the CRM was read)
  const [readInfo, setReadInfo] = useState<FollowupRead | null>(null); // what the last reading of the CRM concluded
  const [busy, setBusy] = useState(false);
  const keyRef = useRef<string>(crypto.randomUUID());
  const answeredRef = useRef(false);
  const inFlightRef = useRef(false);
  const ticketLabel = externalTicketId ? `chamado ${externalTicketId}` : 'chamado';

  const loadMessages = useCallback(
    async (more: boolean) => {
      try {
        const res = await axios.get(`${tenantBase(target)}/inbox/conversations/${conversationId}/messages`, {
          params: { limit: 100, cursor: more ? cursorRef.current || undefined : undefined },
          headers: scopedHeaders(target),
        });
        const data = res.data as { items?: MessageItem[]; has_more?: boolean; next_cursor?: string };
        const items = (data.items ?? []).filter((m) => !(m as { private?: boolean }).private);
        setMessages((prev) => {
          const merged = more ? [...(prev ?? []), ...items] : items;
          return sortChronological(Array.from(new Map(merged.map((m) => [m.id, m])).values()));
        });
        setHasMore(!!data.has_more && !!data.next_cursor);
        cursorRef.current = data.next_cursor ?? '';
        setLoadError(false);
      } catch (err) {
        if (isUnauthorized(err)) handleUnauthorized();
        setLoadError(true);
      }
    },
    [conversationId, target],
  );

  useEffect(() => {
    if (open) void loadMessages(false);
  }, [open, loadMessages]);

  const byId = useMemo(() => new Map((messages ?? []).map((m) => [m.id, m])), [messages]);
  const textMessages = useMemo(() => (messages ?? []).filter((m) => !!m.body?.trim()), [messages]);
  const fileMessages = useMemo(() => (messages ?? []).filter(hasAttachment), [messages]);

  const template = useCallback(
    (q: string[], f: string[]) =>
      buildFollowupText(
        (messages ?? []).filter((m) => q.includes(m.id)),
        (messages ?? []).filter((m) => f.includes(m.id)),
        customerName,
      ),
    [messages, customerName],
  );

  // Any change after an answer makes it a different request: a new key, and the previous result no longer applies.
  const touch = () => {
    if (answeredRef.current) {
      keyRef.current = crypto.randomUUID();
      answeredRef.current = false;
    }
    setNotice(null);
  };

  const toggleQuoted = (id: string) => {
    touch();
    const next = quoted.includes(id) ? quoted.filter((x) => x !== id) : [...quoted, id];
    setQuoted(next);
    if (!dirty) setText(template(next, files));
  };
  const toggleFile = (id: string) => {
    touch();
    const next = files.includes(id) ? files.filter((x) => x !== id) : [...files, id];
    if (next.length > FOLLOWUP_MAX_ATTACHMENTS) return;
    setFiles(next);
    if (!dirty) setText(template(quoted, next));
  };
  const redoText = () => {
    touch();
    setDirty(false);
    setText(template(quoted, files));
  };

  const chars = [...text].length;
  const tooLong = chars > FOLLOWUP_MAX_CHARS;
  const canConfirm = phase === 'compose' && !!text.trim() && !tooLong && !inFlightRef.current;

  const confirm = async () => {
    if (inFlightRef.current || !text.trim() || tooLong) return; // synchronous double-click guard
    inFlightRef.current = true;
    setPhase('sending');
    setNotice(null);
    setChecking(false);
    const r = await addConversationTicketFollowup({
      conversationId,
      content: text,
      isPrivate,
      messageIds: quoted,
      attachmentIds: files,
      idempotencyKey: keyRef.current,
      target,
      serviceCaseId,
    });
    inFlightRef.current = false;
    answeredRef.current = true;
    setResult(r);
    if (r.kind === 'ok' || ((r.kind === 'uncertain' || r.kind === 'rejected') && r.data)) {
      setResp((r as { data: FollowupResponse }).data);
      setPhase('result');
    } else if (r.kind === 'uncertain' || r.kind === 'rejected') {
      setResp(null);
      setPhase('result');
    } else {
      // nothing was sent: back to the form with the reason (the same key stays for the same content)
      setPhase('compose');
      if (r.kind === 'refused') {
        const m = r.messageId ? byId.get(r.messageId) : undefined;
        setNotice(`Um arquivo não pode ser enviado${m ? ` (${fileName(m)})` : ''}: ${REFUSAL_TEXT[r.reason ?? ''] ?? 'não aceito'}. Nada foi enviado. Desmarque-o para continuar.`);
      } else {
        setNotice(ERROR_TEXT[r.kind] ?? 'Não foi possível enviar. Nada foi enviado.');
      }
    }
  };

  const applyState = (r: FollowupStateResult) => {
    if (r.kind === 'ok') {
      setResp(r.data);
      setNotice(null);
    } else if (r.kind === 'refused') {
      setNotice(`Um arquivo não pode ser enviado de novo: ${REFUSAL_TEXT[r.reason ?? ''] ?? 'não aceito'}.`);
    } else if (r.kind === 'conflict') {
      setNotice('Este arquivo não está em um estado que permita enviar de novo. Atualizado: veja o resultado abaixo.');
    } else {
      setNotice('Não foi possível concluir agora. Confira o chamado no CRM antes de tentar de novo.');
    }
  };

  const retry = async (ids: string[]) => {
    if (!resp || busy || ids.length === 0) return;
    setBusy(true);
    applyState(await retryConversationFollowupFiles({ conversationId, attemptId: resp.attempt_id, fileIds: ids, target, serviceCaseId }));
    setBusy(false);
  };
  // "Conferir no CRM": the server READS the ticket's timeline first and settles what it can prove (nothing is sent). What it cannot prove stays as it was and
  // the panel below offers the person's own decision.
  const checkByRead = async () => {
    if (!resp || busy) return;
    setBusy(true);
    const r = await checkConversationFollowupInCRM({ conversationId, attemptId: resp.attempt_id, target, serviceCaseId });
    if (r.kind === 'ok') {
      setReadInfo(r.data.read ?? null);
      setResp(r.data);
      setNotice(null);
      if (r.data.outcome === 'sent' || r.data.outcome === 'replay_sent') setResult({ kind: 'ok', data: r.data }); // the follow-up was found: it is on the ticket
    } else {
      setReadInfo(null);
      applyState(r);
    }
    setBusy(false);
    setChecking(true);
  };
  // "Confirmo que é este": the person's explicit decision about a PROBABLE match (recorded with who and when; nothing is sent). The server refuses a candidate that is no
  // longer the one of the last reading.
  const confirmCandidate = async (scope: 'followup' | 'files') => {
    if (!resp || busy) return;
    setBusy(true);
    const fileCandidates: Record<string, string> = {};
    for (const f of uncertainFiles) if (f.read_verdict === 'probable_match' && f.candidate_id) fileCandidates[f.id] = f.candidate_id;
    const r = await confirmConversationFollowupCandidate({
      conversationId,
      attemptId: resp.attempt_id,
      scope,
      candidateId: resp.pending_reconciliation?.candidate_id,
      fileCandidates,
      target,
    });
    if (r.kind === 'conflict') {
      setNotice('O item que você viu não é mais o candidato atual. Confira no CRM e use "Conferir no CRM" de novo.');
    } else {
      applyState(r);
      if (r.kind === 'ok' && scope === 'followup' && (r.data.outcome === 'sent' || r.data.outcome === 'replay_sent')) setResult({ kind: 'ok', data: r.data });
    }
    setBusy(false);
    setChecking(false);
    setReadInfo(null);
  };
  const reconcile = async (scope: 'followup' | 'files', decision: 'exists' | 'missing', fileIds?: string[]) => {
    if (!resp || busy) return;
    setBusy(true);
    applyState(await reconcileConversationFollowup({ conversationId, attemptId: resp.attempt_id, scope, decision, fileIds, target }));
    setBusy(false);
    setChecking(false);
    setReadInfo(null);
  };

  // An explicit new attempt, after the person looked at the ticket: a new key, the form again with the same selection.
  const startOver = () => {
    keyRef.current = crypto.randomUUID();
    answeredRef.current = false;
    setResult(null);
    setResp(null);
    setNotice(null);
    setChecking(false);
    setReadInfo(null);
    setPhase('compose');
  };

  const selectedFiles = fileMessages.filter((m) => files.includes(m.id));
  const uncertainFiles = (resp?.files ?? []).filter((f) => f.state === 'uncertain');
  // the verdict of a reading is written inside the "Conferir" panel while a decision is still open; otherwise it stands alone
  const verdictInPanel =
    !!readInfo &&
    checking &&
    ((readInfo.scope === 'followup' && result?.kind === 'uncertain' && !!resp && !resp.manual_resolution) || (readInfo.scope === 'files' && uncertainFiles.length > 0));
  const probableFiles = uncertainFiles.filter((f) => f.read_verdict === 'probable_match' && !!f.candidate_id);
  const retryable = resp?.followup_id ? (resp.files ?? []).filter((f) => f.state === 'rejected' || f.state === 'not_associated') : [];

  const footer =
    phase === 'compose' ? (
      <>
        <Button type="button" variant="tertiary" onClick={onClose}>
          Cancelar
        </Button>
        <Button type="button" disabled={!canConfirm} onClick={() => void confirm()}>
          Confirmar e enviar ao chamado
        </Button>
      </>
    ) : (
      <Button type="button" variant="secondary" disabled={phase === 'sending'} onClick={onClose}>
        Fechar
      </Button>
    );

  return (
    <Modal open={open} onClose={() => (phase === 'sending' ? undefined : onClose())} title="Adicionar ao chamado" description={`Registro no ${ticketLabel} do CRM. Nada é enviado ao WhatsApp.`} footer={footer}>
      <div className="max-h-[60vh] space-y-4 overflow-y-auto pr-1 text-xs" data-testid="followup-dialog">
        {phase === 'compose' && (
          <>
            <p className="rounded-control border border-border-subtle bg-surface-subtle px-3 py-2 text-text-secondary">
              Chamado vinculado a esta {serviceCaseId ? 'ocorrência' : 'conversa'}: <strong>{externalTicketId ?? 'sem número'}</strong>
            </p>

            {loadError && (
              <p role="alert" className="text-status-danger">
                Não foi possível carregar as mensagens.{' '}
                <button type="button" className="underline" onClick={() => void loadMessages(false)}>
                  Tentar de novo
                </button>
              </p>
            )}
            {messages === null && !loadError && <p className="text-text-secondary">Carregando mensagens…</p>}

            {messages !== null && (
              <>
                <fieldset>
                  <legend className="mb-1 font-bold uppercase text-text-tertiary">Mensagens para citar no texto</legend>
                  {textMessages.length === 0 ? (
                    <p className="text-text-secondary">Esta conversa não tem mensagens de texto.</p>
                  ) : (
                    <ul className="space-y-1">
                      {textMessages.map((m) => (
                        <li key={m.id}>
                          <label className="flex items-start gap-2">
                            <input type="checkbox" className="mt-0.5" checked={quoted.includes(m.id)} onChange={() => toggleQuoted(m.id)} />
                            <span className="min-w-0 break-words">
                              <span className="text-text-tertiary">{speaker(m, customerName)}: </span>
                              {m.body}
                            </span>
                          </label>
                        </li>
                      ))}
                    </ul>
                  )}
                  {hasMore && (
                    <button type="button" className="mt-1 text-accent-primary hover:underline" onClick={() => void loadMessages(true)}>
                      Carregar mensagens anteriores
                    </button>
                  )}
                </fieldset>

                <fieldset>
                  <legend className="mb-1 font-bold uppercase text-text-tertiary">
                    Arquivos para anexar ({files.length}/{FOLLOWUP_MAX_ATTACHMENTS})
                  </legend>
                  {fileMessages.length === 0 ? (
                    <p className="text-text-secondary">Nenhum arquivo nas mensagens carregadas.</p>
                  ) : (
                    <ul className="space-y-1">
                      {fileMessages.map((m) => {
                        const block = attachmentBlock(m);
                        const full = files.length >= FOLLOWUP_MAX_ATTACHMENTS && !files.includes(m.id);
                        return (
                          <li key={m.id}>
                            <label className="flex items-start gap-2">
                              <input type="checkbox" className="mt-0.5" checked={files.includes(m.id)} disabled={!!block || full} onChange={() => toggleFile(m.id)} />
                              <span className="min-w-0 break-words">
                                {fileName(m)}
                                {block && <span className="ml-1 text-status-warning">({block}: não pode ser anexado)</span>}
                                {!block && full && <span className="ml-1 text-text-tertiary">(limite de {FOLLOWUP_MAX_ATTACHMENTS})</span>}
                              </span>
                            </label>
                          </li>
                        );
                      })}
                    </ul>
                  )}
                </fieldset>
              </>
            )}

            <div>
              <label htmlFor="followup-text" className="mb-1 block font-bold uppercase text-text-tertiary">
                Texto do registro (revise antes de enviar)
              </label>
              <textarea
                id="followup-text"
                className={FIELD}
                rows={6}
                value={text}
                placeholder="Escreva o registro para o chamado no CRM"
                onChange={(e) => {
                  touch();
                  setDirty(true);
                  setText(e.target.value);
                }}
              />
              <div className="mt-1 flex items-center justify-between text-[11px] text-text-tertiary">
                {dirty ? (
                  <button type="button" className="text-accent-primary hover:underline" onClick={redoText}>
                    Refazer o texto pela seleção
                  </button>
                ) : (
                  <span>O texto usa só o nome de exibição, nunca telefone.</span>
                )}
                <span className={tooLong ? 'text-status-danger' : ''}>
                  {chars}/{FOLLOWUP_MAX_CHARS}
                </span>
              </div>
            </div>

            <fieldset>
              <legend className="mb-1 font-bold uppercase text-text-tertiary">Visibilidade no CRM</legend>
              <div className="flex flex-wrap items-center gap-4">
                <label className="flex items-center gap-1">
                  <input type="radio" name={`followup-visibility-${serviceCaseId ?? conversationId}`} checked={isPrivate} onChange={() => { touch(); setIsPrivate(true); }} />
                  Interna (só a equipe)
                </label>
                <label className="flex items-center gap-1">
                  <input type="radio" name={`followup-visibility-${serviceCaseId ?? conversationId}`} checked={!isPrivate} onChange={() => { touch(); setIsPrivate(false); }} />
                  Pública
                </label>
              </div>
              {!isPrivate && <p className="mt-1 text-status-warning">Registro público: fica visível para o cliente no CRM.</p>}
            </fieldset>

            <section aria-label="Resumo da revisão" className="rounded-control border border-border-subtle bg-surface-subtle px-3 py-2 text-text-secondary" data-testid="followup-summary">
              <p>
                Será criado no {ticketLabel} um registro <strong>{isPrivate ? 'interno' : 'público'}</strong>, com {quoted.length} mensagem(ns) citada(s) e{' '}
                {selectedFiles.length} arquivo(s) anexado(s). Nada é enviado ao WhatsApp.
              </p>
            </section>

            <p role="status" aria-live="polite" className="text-status-danger empty:hidden">
              {notice}
            </p>
          </>
        )}

        {phase === 'sending' && (
          <div role="status" aria-live="polite" aria-busy="true">
            <p className="text-text-secondary">Enviando o registro ao CRM… Não feche esta janela.</p>
            {selectedFiles.length > 0 && (
              <ul className="mt-2 space-y-1">
                {selectedFiles.map((m) => (
                  <li key={m.id} className="flex justify-between gap-2">
                    <span className="min-w-0 break-words">{fileName(m)}</span>
                    <span className="text-text-secondary">Enviando…</span>
                  </li>
                ))}
              </ul>
            )}
          </div>
        )}

        {phase === 'result' && result && (
          <div aria-live="polite" data-testid="followup-result">
            {result.kind === 'ok' && resp && (
              <p className="text-status-success">
                Registro {resp.private ? 'interno' : 'público'} criado no chamado.
                {resp.manual_resolution === 'exists' ? ' Você confirmou que é o item do CRM: nada foi enviado de novo.' : ''}
              </p>
            )}
            {result.kind === 'rejected' && (
              <p className="text-status-danger">
                O CRM recusou o registro. Nada foi gravado no chamado e nenhum arquivo foi enviado.{' '}
                <button type="button" className="underline" onClick={startOver}>
                  Voltar e revisar
                </button>
              </p>
            )}
            {result.kind === 'uncertain' && (
              <div role="alert" className="rounded-control border border-status-warning-border bg-status-warning-soft p-2 text-status-warning">
                <p className="font-semibold">Pendente de reconciliação (resultado incerto)</p>
                <p className="mt-1">
                  Não foi possível confirmar se o registro chegou ao {ticketLabel}. Os arquivos não foram enviados. Confira o chamado no CRM antes de enviar de novo.
                </p>
                {resp?.manual_resolution === 'exists' && <p className="mt-1">Conferido: o registro está no CRM. Anexe os arquivos que faltarem diretamente no CRM.</p>}
                {resp?.manual_resolution === 'missing' && <p className="mt-1">Conferido: o registro não está no CRM.</p>}
                <div className="mt-2 flex flex-wrap gap-2">
                  {resp && !resp.manual_resolution && (
                    <Button type="button" size="sm" variant="secondary" isLoading={busy} disabled={busy} onClick={() => void checkByRead()}>
                      <span>Conferir no CRM</span>
                    </Button>
                  )}
                  {(!resp || resp.manual_resolution === 'missing') && (
                    <Button type="button" size="sm" onClick={startOver}>
                      Já conferi, enviar de novo
                    </Button>
                  )}
                </div>
                {resp && !resp.manual_resolution && resp.pending_reconciliation?.verdict === 'probable_match' && resp.pending_reconciliation.candidate_id && (
                  <CrmProbableMatch
                    candidateAt={resp.pending_reconciliation.candidate_at}
                    candidateChars={resp.pending_reconciliation.candidate_chars}
                    busy={busy}
                    onConfirm={() => void confirmCandidate('followup')}
                  />
                )}
                {checking && resp && (
                  <div className="mt-2" role="group" aria-label="Conferir no CRM">
                    {readInfo && <p data-testid="read-verdict">{readVerdictText(readInfo)}</p>}
                    <p className="mt-1">{readInfo ? 'Se quiser decidir por conta própria: abra' : 'Abra'} o {ticketLabel} no CRM. O registro apareceu na linha do tempo?</p>
                    <div className="mt-1 flex flex-wrap gap-2">
                      <Button type="button" size="sm" disabled={busy} onClick={() => void reconcile('followup', 'exists')}>
                        Sim, está no CRM
                      </Button>
                      <Button type="button" size="sm" variant="secondary" disabled={busy} onClick={() => void reconcile('followup', 'missing')}>
                        Não está no CRM
                      </Button>
                    </div>
                  </div>
                )}
              </div>
            )}

            {resp && resp.files.length > 0 && (
              <ul className="mt-3 space-y-1" aria-label="Resultado por arquivo">
                {resp.files.map((f) => (
                  <li key={f.id} className="flex flex-wrap items-baseline justify-between gap-2">
                    <span className="min-w-0 break-all">{f.name}</span>
                    <span className={STATE_CLASS[f.state]}>
                      {STATE_LABEL[f.state]}
                      {f.failure_code && f.state !== 'confirmed' ? ` — ${FAILURE_TEXT[f.failure_code] ?? f.failure_code}` : ''}
                      {f.send_count > 1 ? ` (${f.send_count} envios)` : ''}
                      {f.state === 'uncertain' && f.read_verdict === 'probable_match' ? ' (provável: só o nome confere, não comprovado)' : ''}
                      {f.state === 'uncertain' && f.read_verdict === 'not_found' ? ' (não apareceu no CRM)' : ''}
                      {f.state === 'uncertain' && f.read_verdict === 'ambiguous' ? ' (mais de uma possibilidade no CRM)' : ''}
                      {f.state === 'confirmed' && f.manual_resolution === 'exists' ? ' (confirmado por você)' : ''}
                    </span>
                  </li>
                ))}
              </ul>
            )}

            {notice && (
              <p role="status" className="mt-2 text-status-warning">
                {notice}
              </p>
            )}

            {readInfo && !verdictInPanel && (
              <p data-testid="read-verdict" className="mt-2 text-text-secondary">
                {readVerdictText(readInfo)}
              </p>
            )}

            {uncertainFiles.length > 0 && (
              <div role="alert" className="mt-3 rounded-control border border-status-warning-border bg-status-warning-soft p-2 text-status-warning">
                <p className="font-semibold">{uncertainFiles.length} arquivo(s) pendente(s) de reconciliação</p>
                <p className="mt-1">Não foi possível confirmar se chegaram ao CRM. Eles não serão enviados de novo sozinhos. Confira o chamado no CRM.</p>
                {probableFiles.length > 0 && (
                  <div className="mt-2 rounded-control border border-border-subtle bg-surface p-2 text-text-primary" role="group" aria-label="Arquivos prováveis no CRM" data-testid="probable-files">
                    <p className="font-semibold">Parece que {probableFiles.length === 1 ? 'este arquivo do CRM é o seu' : 'estes arquivos do CRM são os seus'} (provável, não comprovado)</p>
                    <p className="mt-1 text-text-secondary">
                      {probableFiles.length === 1 ? 'Um arquivo' : 'Arquivos'} do registro do {ticketLabel} {probableFiles.length === 1 ? 'tem' : 'têm'} o mesmo nome gerado. O nome não prova que é o seu: abra o chamado no CRM e confirme só se for.
                    </p>
                    <ul className="mt-1 list-disc pl-4">
                      {probableFiles.map((f) => (
                        <li key={f.id} className="break-all">
                          {f.name} ({formatBytes(f.size_bytes)})
                        </li>
                      ))}
                    </ul>
                    <Button type="button" size="sm" className="mt-2" disabled={busy} onClick={() => void confirmCandidate('files')}>
                      {probableFiles.length === 1 ? 'Confirmo que é este' : 'Confirmo que são estes'}
                    </Button>
                  </div>
                )}
                <Button type="button" size="sm" variant="secondary" className="mt-2" isLoading={busy} disabled={busy} onClick={() => void checkByRead()}>
                  <span>Conferir no CRM</span>
                </Button>
                {checking && (
                  <div className="mt-2" role="group" aria-label="Conferir arquivos no CRM">
                    {readInfo && <p data-testid="read-verdict">{readVerdictText(readInfo)}</p>}
                    <p className="mt-1">{readInfo ? 'Se quiser decidir por conta própria: esses' : 'Esses'} arquivos aparecem no registro do {ticketLabel}?</p>
                    <div className="mt-1 flex flex-wrap gap-2">
                      <Button type="button" size="sm" disabled={busy} onClick={() => void reconcile('files', 'exists', uncertainFiles.map((f) => f.id))}>
                        Estão no CRM
                      </Button>
                      <Button type="button" size="sm" variant="secondary" disabled={busy} onClick={() => void reconcile('files', 'missing', uncertainFiles.map((f) => f.id))}>
                        Não estão no CRM
                      </Button>
                    </div>
                  </div>
                )}
              </div>
            )}

            {retryable.length > 0 && (
              <div className="mt-3">
                <Button type="button" size="sm" isLoading={busy} disabled={busy} onClick={() => void retry(retryable.map((f) => f.id))}>
                  <span>Tentar de novo estes arquivos ({retryable.length})</span>
                </Button>
                <p className="mt-1 text-[11px] text-text-tertiary">Só estes arquivos, no mesmo registro. O texto não é enviado de novo.</p>
              </div>
            )}
          </div>
        )}
      </div>
    </Modal>
  );
}
