import { useEffect, useMemo, useRef, useState } from 'react';
import { useQuery } from '@tanstack/react-query';
import type { MessageItem } from '../../types/api';
import { formatBytes } from '../../lib/attachments';
import { getTenantId } from '../../lib/session';
import { newKey } from '../../lib/serviceContext';
import { useGroupSubjects } from '../../lib/groupSubjects';
import { groupErpAPI, previewFailure, sendErpFollowup, type ConfirmationCode, type ErpPreview, type ErpSendResult, type ErpWrite } from '../../lib/groupErp';
import {
  FAILURE_TEXT, FOLLOWUP_MAX_ATTACHMENTS, FOLLOWUP_MAX_CHARS, REFUSAL_TEXT, attachmentBlock, buildFollowupText, checkConversationFollowupInCRM, hasAttachment, readVerdictText,
  retryConversationFollowupFiles, type FollowupFile, type FollowupResponse,
} from '../../lib/ticketFollowup';
import { Button, Modal } from '../primitives';

// "Enviar ao chamado" (F6): a comment with messages and files on the ERP ticket of a subject, in three steps. 1) choose the ticket and write; 2) the SERVER's preview of what
// will leave (destination, rendered text with authorship, messages, files) and a confirmation token that lives a few minutes; 3) the result PART BY PART (the comment,
// each file). Nothing leaves without step 2. An answer that may have reached the ERP is "incerto": it is checked in the ERP, never sent again. Nothing goes to WhatsApp.

type Step = 'compose' | 'previewing' | 'preview' | 'sending' | 'result';

const FIELD =
  'w-full min-w-0 rounded-control border border-border-subtle bg-surface px-3 py-2 text-xs text-text-primary placeholder:text-text-tertiary ' +
  'focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary disabled:opacity-50';

const FILE_STATE: Record<FollowupFile['state'], string> = {
  pending: 'Pendente', confirmed: 'Enviado', rejected: 'Recusado pelo ERP', not_associated: 'Enviado, mas não associado ao registro', uncertain: 'Incerto: pendente de conferência',
};

const CONFIRMATION_TEXT: Record<ConfirmationCode, string> = {
  confirmation_expired: 'A confirmação expirou. Atualize a prévia e confira de novo antes de enviar.',
  confirmation_mismatch: 'O conteúdo ou o chamado mudou desde a prévia. Atualize a prévia e confira de novo.',
  confirmation_already_used: 'Esta confirmação já foi usada em outro envio. Confira o chamado no ERP antes de enviar de novo.',
  confirmation_invalid: 'Esta confirmação não vale mais. Atualize a prévia e confira de novo.',
  confirmation_required: 'Falta a confirmação da prévia. Atualize a prévia e confira de novo.',
};

const SEND_ERROR: Record<string, string> = {
  in_progress: 'Este envio ainda está em andamento. Aguarde um instante e confira o resultado.',
  duplicate: 'Este mesmo registro acabou de ser enviado a este chamado. Não foi enviado de novo.',
  company_unresolved: 'O grupo não tem uma empresa única vinculada ao ERP. Nada foi enviado.',
  forbidden: 'Você não tem permissão para comentar neste chamado. Nada foi enviado.',
  error: 'Não foi possível enviar. Nada foi enviado.',
};

const PREVIEW_ERROR: Record<string, string> = {
  company_unresolved: 'O grupo não tem uma empresa única vinculada ao ERP. Nada foi enviado.',
  not_linked: 'Este assunto não tem chamado vinculado no ERP. Vincule um chamado primeiro.',
  not_supported: 'O ERP desta empresa não aceita comentário ou anexo neste chamado.',
  forbidden: 'Você não tem permissão para comentar neste chamado.',
  error: 'Não foi possível montar a prévia. Nada foi enviado.',
};

function fileLabel(m: MessageItem): string {
  const label = ({ image: 'Imagem', audio: 'Áudio', video: 'Vídeo', document: 'Documento', sticker: 'Figurinha' } as Record<string, string>)[(m.message_type || '').toLowerCase()] ?? 'Arquivo';
  return `${label}${m.mime_type ? ` (${m.mime_type})` : ''}${m.size_bytes ? ` · ${formatBytes(m.size_bytes)}` : ''}`;
}

function stamp(iso: string): string {
  const d = new Date(iso);
  return Number.isNaN(d.getTime()) ? '' : d.toLocaleString('pt-BR', { day: '2-digit', month: '2-digit', hour: '2-digit', minute: '2-digit' });
}

export interface GroupErpFollowupDialogProps {
  conversationId: string;
  /** The messages picked in "Selecionar mensagens" (empty when it starts from a subject: comment only). */
  selected: MessageItem[];
  /** The subject whose ticket is meant, when it starts from a subject. */
  initialSubjectId?: string;
  /** A text to start from (the copilot's draft): the person reads and edits it, and it still goes through the preview and the confirmation. */
  initialText?: string;
  /** The company of the group, as the group's own header names it: shown in the destination. */
  companyName?: string | null;
  onClose: () => void;
  onDone?: (text: string) => void;
}

export default function GroupErpFollowupDialog({ conversationId, selected, initialSubjectId, initialText, companyName, onClose, onDone }: GroupErpFollowupDialogProps) {
  const tenantId = getTenantId();
  const subjects = useGroupSubjects(conversationId, true);
  const subjectById = useMemo(() => new Map(subjects.subjects.map((s) => [s.id, s])), [subjects.subjects]);
  // the tickets already tied to this group's subjects: the only ones a comment may go to
  const linked = useQuery({
    queryKey: ['group-erp-linked', tenantId, conversationId],
    queryFn: ({ signal }) => groupErpAPI.tickets(conversationId, { scope: 'group', status: 'all', pageSize: 50 }, signal),
    retry: false,
    staleTime: 0,
  });
  const options = (linked.data?.items ?? []).filter((r) => r.linked && !!r.service_case_id);

  const files = useMemo(() => selected.filter(hasAttachment), [selected]);
  const sendable = useMemo(() => files.filter((m) => attachmentBlock(m) === null), [files]);
  const blocked = files.filter((m) => attachmentBlock(m) !== null);
  const [fileIds, setFileIds] = useState<string[]>(() => sendable.slice(0, FOLLOWUP_MAX_ATTACHMENTS).map((m) => m.id));
  const [caseId, setCaseId] = useState(initialSubjectId ?? '');
  const [isPrivate, setIsPrivate] = useState(true); // internal by default: a public comment is a deliberate choice
  const template = (ids: string[]) => buildFollowupText(selected, selected.filter((m) => ids.includes(m.id) && hasAttachment(m)));
  const [text, setText] = useState(() => initialText ?? template(sendable.slice(0, FOLLOWUP_MAX_ATTACHMENTS).map((m) => m.id)));
  const [includeEvidence, setIncludeEvidence] = useState(false);
  const [dirty, setDirty] = useState(initialText !== undefined);

  const [step, setStep] = useState<Step>('compose');
  const [notice, setNotice] = useState<string | null>(null);
  const [preview, setPreview] = useState<ErpPreview | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const [outcome, setOutcome] = useState<ErpSendResult | null>(null);
  const [resp, setResp] = useState<FollowupResponse | null>(null);
  const [readText, setReadText] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const payloadRef = useRef<ErpWrite | null>(null); // exactly what the preview was made for: the send repeats it, byte for byte
  const keyRef = useRef(newKey());
  const inFlight = useRef(false);

  // with one ticket the choice is made; with none the person is told why
  const subjectWithoutTicket = !!initialSubjectId && !linked.isLoading && !linked.isError && !options.some((r) => r.service_case_id === initialSubjectId);
  useEffect(() => {
    if (subjectWithoutTicket && caseId === initialSubjectId) setCaseId('');
  }, [subjectWithoutTicket, caseId, initialSubjectId]);
  useEffect(() => {
    if (!caseId && options.length === 1 && !subjectWithoutTicket) setCaseId(options[0].service_case_id!);
  }, [options, caseId, subjectWithoutTicket]);
  useEffect(() => {
    if (step !== 'preview') return;
    const t = window.setInterval(() => setNow(Date.now()), 1000);
    return () => window.clearInterval(t);
  }, [step]);

  const chars = [...text].length;
  // the evidence option belongs to a demand the dialog was opened from; the SAME value goes to the preview and to the send (payloadRef is the one object)
  const fromSubject = !!initialSubjectId && caseId === initialSubjectId;
  const payload: ErpWrite = {
    service_case_id: caseId,
    ...(fromSubject ? { subject_id: caseId, ...(includeEvidence ? { include_subject_evidence: true as const } : {}) } : {}),
    content: text,
    private: isPrivate,
    message_ids: selected.map((m) => m.id),
    attachment_ids: fileIds,
  };
  const canReview = !!caseId && !!text.trim() && chars <= FOLLOWUP_MAX_CHARS && step === 'compose';

  const toggleFile = (id: string) => {
    const next = fileIds.includes(id) ? fileIds.filter((x) => x !== id) : [...fileIds, id];
    if (next.length > FOLLOWUP_MAX_ATTACHMENTS) return;
    setFileIds(next);
    if (!dirty) setText(template(next));
  };

  const requestPreview = async (body: ErpWrite, backTo: Step) => {
    setStep('previewing');
    setNotice(null);
    try {
      const p = await groupErpAPI.preview(conversationId, body);
      payloadRef.current = body;
      keyRef.current = newKey(); // a new preview is a new request: a new key
      setPreview(p);
      setNow(Date.now());
      setStep('preview');
      return true;
    } catch (err) {
      const f = previewFailure(err);
      const m = f.messageId ? selected.find((x) => x.id === f.messageId) : undefined;
      setNotice(f.kind === 'refused' ? `Um arquivo não pode ser enviado${m ? ` (${fileLabel(m)})` : ''}: ${REFUSAL_TEXT[f.reason ?? ''] ?? 'não aceito'}. Nada foi enviado. Desmarque-o para continuar.` : PREVIEW_ERROR[f.kind]);
      setStep(backTo);
      return false;
    }
  };

  const review = () => {
    if (!canReview) return;
    void requestPreview(payload, 'compose');
  };

  const expiresAt = preview ? new Date(preview.expires_at).getTime() : 0;
  const left = Math.max(0, Math.floor((expiresAt - now) / 1000));
  const expired = !!preview && left <= 0;
  const stale = step === 'preview' && (expired || !payloadRef.current);

  const confirm = async () => {
    const body = payloadRef.current;
    if (inFlight.current || !preview || !body || expired || step !== 'preview') return; // synchronous double-click guard
    inFlight.current = true;
    setStep('sending');
    setNotice(null);
    const r = await sendErpFollowup(conversationId, body, preview.confirmation_token, keyRef.current);
    inFlight.current = false;
    if (r.kind === 'confirmation') {
      // the token is spent or no longer fits: back to the preview, to be made again and read again
      setPreview({ ...preview, expires_at: new Date(0).toISOString() });
      setNotice(CONFIRMATION_TEXT[r.code]);
      setStep('preview');
    } else if (r.kind === 'sent' || r.kind === 'uncertain' || (r.kind === 'rejected' && r.data)) {
      setOutcome(r);
      setResp((r as { data?: FollowupResponse }).data ?? null);
      setStep('result');
    } else if (r.kind === 'rejected') {
      setOutcome(r);
      setResp(null);
      setStep('result');
    } else if (r.kind === 'refused') {
      const m = r.messageId ? selected.find((x) => x.id === r.messageId) : undefined;
      setNotice(`Um arquivo não pode ser enviado${m ? ` (${fileLabel(m)})` : ''}: ${REFUSAL_TEXT[r.reason ?? ''] ?? 'não aceito'}. Nada foi enviado. Volte e desmarque-o.`);
      setStep('compose');
    } else {
      setNotice(SEND_ERROR[r.kind] ?? SEND_ERROR.error);
      setStep('preview');
    }
  };

  const attemptId = resp?.attempt_id ?? (outcome?.kind === 'uncertain' ? outcome.attemptId : undefined);
  const commentSent = !!resp?.followup_id || outcome?.kind === 'sent';
  const commentUncertain = !commentSent && outcome?.kind === 'uncertain';
  const uncertainFiles = (resp?.files ?? []).filter((f) => f.state === 'uncertain');
  const retryable = resp?.followup_id ? (resp.files ?? []).filter((f) => f.state === 'rejected' || f.state === 'not_associated') : [];

  const verify = async () => {
    if (!attemptId || busy) return;
    setBusy(true);
    const r = await checkConversationFollowupInCRM({ conversationId, attemptId, serviceCaseId: caseId });
    if (r.kind === 'ok') {
      setResp(r.data);
      setReadText(r.data.read ? readVerdictText(r.data.read) : 'Conferido.');
      if (r.data.outcome === 'sent' || r.data.outcome === 'replay_sent') setOutcome({ kind: 'sent', data: r.data });
    } else {
      setReadText('Não foi possível conferir no ERP agora. Nada foi enviado de novo; confira o chamado no ERP.');
    }
    setBusy(false);
  };
  const retryFile = async (f: FollowupFile) => {
    if (!attemptId || busy) return;
    setBusy(true);
    const r = await retryConversationFollowupFiles({ conversationId, attemptId, fileIds: [f.id], serviceCaseId: caseId });
    if (r.kind === 'ok') {
      setResp(r.data);
      setReadText(null);
      setNotice(null);
    } else if (r.kind === 'refused') {
      setNotice(`Este arquivo não pode ser enviado de novo: ${REFUSAL_TEXT[r.reason ?? ''] ?? 'não aceito'}.`);
    } else {
      setNotice('Não foi possível reenviar este arquivo agora. Confira o chamado no ERP antes de tentar de novo.');
    }
    setBusy(false);
  };

  const close = () => {
    if (step === 'sending' || step === 'previewing') return;
    if (step === 'result' && (commentSent || commentUncertain)) onDone?.(commentSent ? 'Comentário enviado ao chamado.' : 'Envio ao chamado precisa de conferência no ERP.');
    onClose();
  };

  const footer =
    step === 'compose' || step === 'previewing' ? (
      <>
        <Button type="button" variant="tertiary" onClick={close} disabled={step === 'previewing'}>Cancelar</Button>
        <Button type="button" disabled={!canReview} onClick={review}>{step === 'previewing' ? 'Montando prévia…' : 'Revisar envio'}</Button>
      </>
    ) : step === 'preview' || step === 'sending' ? (
      <>
        <Button type="button" variant="tertiary" disabled={step === 'sending'} onClick={() => { setNotice(null); setStep('compose'); }}>Voltar e editar</Button>
        {stale ? (
          <Button type="button" onClick={() => payloadRef.current && void requestPreview(payloadRef.current, 'preview')}>Atualizar prévia</Button>
        ) : (
          <Button type="button" disabled={step === 'sending' || expired} onClick={() => void confirm()}>{step === 'sending' ? 'Enviando…' : 'Confirmar envio'}</Button>
        )}
      </>
    ) : (
      <Button type="button" variant="secondary" onClick={close}>Fechar</Button>
    );

  const subjectLabel = (id?: string) => (id && subjectById.get(id) ? `${subjectById.get(id)!.case_number} · ${subjectById.get(id)!.title}` : 'assunto do grupo');

  return (
    <Modal open title="Enviar ao chamado" description="Comentário no chamado do ERP. Nada é enviado ao grupo do WhatsApp." onClose={close} footer={footer}>
      {notice && <p role="alert" className="mb-3 rounded-control bg-status-warning-soft p-2 text-xs text-status-warning">{notice}</p>}

      {(step === 'compose' || step === 'previewing') && (
        <div className="grid gap-3">
          <p className="m-0 text-xs text-text-tertiary">Passo 1 de 3: escolha o chamado e escreva o comentário.</p>
          {linked.isLoading ? (
            <p role="status" className="m-0 text-xs text-text-secondary">Carregando chamados vinculados…</p>
          ) : linked.isError ? (
            <p role="alert" className="m-0 text-xs text-status-danger">Não foi possível carregar os chamados vinculados. <button type="button" className="font-semibold underline" onClick={() => void linked.refetch()}>Tentar de novo</button></p>
          ) : options.length === 0 ? (
            <p role="note" className="m-0 rounded-control bg-surface-muted p-2 text-xs text-text-secondary">Nenhum assunto deste grupo tem chamado vinculado. Vincule um chamado da empresa a um assunto em “Chamados no ERP” e volte aqui.</p>
          ) : (
            <>
            {subjectWithoutTicket && <p role="note" className="m-0 rounded-control bg-surface-muted p-2 text-xs text-text-secondary">O assunto {subjectLabel(initialSubjectId)} ainda não tem chamado vinculado. Escolha outro chamado ou vincule um em “Chamados no ERP”.</p>}
            <label className="grid gap-1 text-xs text-text-secondary">
              <span>Chamado de destino</span>
              <select className={FIELD} value={caseId} onChange={(e) => setCaseId(e.target.value)} disabled={step === 'previewing'}>
                {options.length > 1 && <option value="">Escolha o chamado</option>}
                {options.map((r) => (
                  <option key={r.external_id} value={r.service_case_id}>#{r.external_id} · {r.title} (assunto {subjectLabel(r.service_case_id)})</option>
                ))}
              </select>
            </label>
            </>
          )}

          {selected.length > 0 && <p className="m-0 text-xs text-text-secondary">{selected.length} {selected.length === 1 ? 'mensagem selecionada' : 'mensagens selecionadas'} entram no comentário com a autoria de cada uma.</p>}
          {files.length > 0 && (
            <fieldset className="m-0 grid gap-1 border-0 p-0">
              <legend className="mb-1 text-xs font-medium text-text-primary">Arquivos (no máximo {FOLLOWUP_MAX_ATTACHMENTS})</legend>
              {sendable.map((m) => (
                <label key={m.id} className="flex items-center gap-2 text-xs text-text-primary">
                  <input type="checkbox" checked={fileIds.includes(m.id)} onChange={() => toggleFile(m.id)} disabled={step === 'previewing'} />
                  <span>{fileLabel(m)}</span>
                </label>
              ))}
              {blocked.map((m) => <p key={m.id} className="m-0 text-xs text-text-tertiary">{fileLabel(m)}: não pode ser enviado ({attachmentBlock(m)}).</p>)}
            </fieldset>
          )}

          <label className="grid gap-1 text-xs text-text-secondary">
            <span>Comentário</span>
            <textarea className={FIELD} rows={7} value={text} maxLength={FOLLOWUP_MAX_CHARS + 200} onChange={(e) => { setText(e.target.value); setDirty(true); }} disabled={step === 'previewing'} />
            <span className={chars > FOLLOWUP_MAX_CHARS ? 'text-status-danger' : 'text-text-tertiary'}>{chars}/{FOLLOWUP_MAX_CHARS}</span>
          </label>
          {dirty && selected.length > 0 && <button type="button" className="justify-self-start text-xs font-medium text-accent-primary hover:underline" onClick={() => { setDirty(false); setText(template(fileIds)); }}>Refazer o texto a partir da seleção</button>}

          {fromSubject && (
            <label className="flex items-start gap-2 text-xs text-text-primary">
              <input type="checkbox" className="mt-0.5" checked={includeEvidence} onChange={(e) => setIncludeEvidence(e.target.checked)} disabled={step === 'previewing'} />
              <span>
                Incluir evidências do assunto
                <span className="block text-text-tertiary">O OMNIRA junta as mensagens que já são evidência deste assunto (as privadas ficam de fora). A prévia mostra todas.</span>
              </span>
            </label>
          )}

          <fieldset className="m-0 flex flex-wrap gap-4 border-0 p-0 text-xs text-text-primary">
            <legend className="mb-1 font-medium">Visibilidade</legend>
            <label className="flex items-center gap-1.5"><input type="radio" name="erp-visibility" checked={isPrivate} onChange={() => setIsPrivate(true)} /> Interno (só a equipe)</label>
            <label className="flex items-center gap-1.5"><input type="radio" name="erp-visibility" checked={!isPrivate} onChange={() => setIsPrivate(false)} /> Público (o cliente pode ver)</label>
          </fieldset>
        </div>
      )}

      {(step === 'preview' || step === 'sending') && preview && (
        <div className="grid gap-3 text-xs text-text-primary" aria-busy={step === 'sending'}>
          <p className="m-0 text-text-tertiary">Passo 2 de 3: confira o que será enviado. Só depois de confirmar algo sai do OMNIRA.</p>
          <dl className="m-0 grid gap-1">
            <div><dt className="inline font-medium">Empresa: </dt><dd className="inline m-0">{companyName || 'empresa do grupo'}</dd></div>
            <div><dt className="inline font-medium">Chamado: </dt><dd className="inline m-0">#{preview.destination.external_ticket_id}{preview.destination.status_label ? ` (${preview.destination.status_label})` : ''} · assunto {subjectLabel(preview.destination.service_case_id)}</dd></div>
            <div><dt className="inline font-medium">Visibilidade: </dt><dd className="inline m-0">{preview.comment.visibility === 'public' ? 'Público: o cliente pode ver' : 'Interno: só a equipe'}</dd></div>
            <div><dt className="inline font-medium">Enviado por: </dt><dd className="inline m-0">{preview.comment.author?.name || 'você'}</dd></div>
          </dl>
          <div>
            <p className="m-0 mb-1 font-medium">Texto do comentário ({preview.comment.chars} caracteres)</p>
            <pre className="m-0 max-h-48 overflow-auto whitespace-pre-wrap break-words rounded-control border border-border-subtle bg-surface-muted p-2 font-sans" aria-label="Texto que será enviado">{preview.comment.content}</pre>
          </div>
          <div>
            <p className="m-0 mb-1 font-medium">Mensagens ({preview.messages.length})</p>
            {preview.messages.length === 0 ? <p className="m-0 text-text-secondary">Nenhuma mensagem anexada: só o comentário.</p> : (
              <ul className="m-0 list-none space-y-0.5 p-0">
                {preview.messages.map((m) => <li key={m.message_id}>{m.direction === 'outbound' ? 'Enviada' : 'Recebida'} {stamp(m.created_at)} · {m.kind === 'text' ? `${m.text_chars} caracteres` : m.kind}{m.is_evidence ? ' · evidência do assunto' : ''}</li>)}
              </ul>
            )}
          </div>
          <div>
            <p className="m-0 mb-1 font-medium">Arquivos ({preview.files.length}{preview.files.length > 0 ? ` · ${formatBytes(preview.total_file_bytes)}` : ''})</p>
            {preview.files.length === 0 ? <p className="m-0 text-text-secondary">Nenhum arquivo.</p> : (
              <ul className="m-0 list-none space-y-0.5 p-0">
                {preview.files.map((f) => <li key={f.message_id}>{f.name} · {f.mime} · {formatBytes(f.size_bytes)}</li>)}
              </ul>
            )}
          </div>
          <p role="status" className={expired ? 'm-0 font-medium text-status-warning' : 'm-0 text-text-secondary'}>
            {expired ? 'A confirmação expirou. Atualize a prévia para continuar.' : `A confirmação vale por mais ${String(Math.floor(left / 60)).padStart(2, '0')}:${String(left % 60).padStart(2, '0')}.`}
          </p>
        </div>
      )}

      {step === 'result' && (
        <div className="grid gap-3 text-xs text-text-primary">
          <p className="m-0 text-text-tertiary">Passo 3 de 3: resultado, parte por parte.</p>
          <ul className="m-0 list-none space-y-2 p-0" aria-label="Resultado do envio">
            <li className="rounded-control border border-border-subtle p-2">
              <p className="m-0"><span className="font-medium">Comentário: </span>
                {commentSent ? <span className="text-status-success">enviado ao chamado</span> : commentUncertain ? <span className="font-semibold text-status-warning">incerto</span> : <span className="text-status-danger">recusado pelo ERP, nada foi gravado</span>}
              </p>
              {commentUncertain && (
                <p role="status" className="m-0 mt-1 text-text-secondary">
                  O ERP pode ter recebido este comentário, mas não confirmou. Para não duplicar no chamado, o OMNIRA não envia de novo: confira no ERP.
                  {!attemptId && ' Não foi possível identificar este envio; abra o chamado no ERP e confira a linha do tempo.'}
                </p>
              )}
            </li>
            {(resp?.files ?? []).map((f) => (
              <li key={f.id} className="rounded-control border border-border-subtle p-2">
                <p className="m-0"><span className="font-medium">{f.name}: </span><span className={f.state === 'confirmed' ? 'text-status-success' : f.state === 'uncertain' ? 'font-semibold text-status-warning' : f.state === 'pending' ? '' : 'text-status-danger'}>{FILE_STATE[f.state]}</span>
                  {f.failure_code && f.state !== 'confirmed' ? ` (${FAILURE_TEXT[f.failure_code] ?? 'não aceito'})` : ''}
                </p>
                {retryable.some((x) => x.id === f.id) && (
                  <Button size="sm" variant="secondary" className="mt-1.5" disabled={busy} onClick={() => void retryFile(f)} aria-label={`Tentar de novo só o arquivo ${f.name}`}>Tentar de novo só este arquivo</Button>
                )}
              </li>
            ))}
          </ul>
          {(commentUncertain || uncertainFiles.length > 0) && attemptId && (
            <div className="grid gap-1.5">
              <Button size="sm" variant="secondary" className="justify-self-start" disabled={busy} onClick={() => void verify()}>Verificar no ERP</Button>
              <p className="m-0 text-text-tertiary">A verificação só lê o chamado: nada é enviado.</p>
            </div>
          )}
          {readText && <p role="status" className="m-0 rounded-control bg-surface-muted p-2 text-text-secondary">{readText}</p>}
        </div>
      )}
    </Modal>
  );
}
