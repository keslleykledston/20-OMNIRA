import { useEffect, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { getTenantId } from '../../lib/session';
import { describeEvidenceError, isOpenSubject, subjectEvidenceKey, subjectsAPI, subjectsKey, useGroupSubjects } from '../../lib/groupSubjects';
import { Button, Modal } from '../primitives';

interface Props {
  conversationId: string;
  /** One message (the per-message action) or several (selection mode). */
  messageIds: string[];
  onClose: () => void;
  onLinked: (message: string) => void;
}

// "Vincular a um assunto": a message may sustain several subjects (N:N). Which ones it already sits in is read ON DEMAND, only for the message being
// linked and only while this dialog is open; the message list never asks per message. Linking only adds: removing is done from the subject.
export default function SubjectLinkDialog({ conversationId, messageIds, onClose, onLinked }: Props) {
  const tenantId = getTenantId();
  const qc = useQueryClient();
  const single = messageIds.length === 1 ? messageIds[0] : null;
  const subjects = useGroupSubjects(conversationId, true);
  const current = useQuery({
    queryKey: ['group-message-subjects', tenantId, conversationId, single],
    queryFn: ({ signal }) => subjectsAPI.ofMessage(conversationId, single!, signal),
    enabled: !!single,
    retry: false,
    staleTime: 0,
  });
  const [picked, setPicked] = useState<Set<string>>(new Set());
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  useEffect(() => setPicked(new Set()), [messageIds.join(',')]);

  const already = new Set((current.data ?? []).map((s) => s.id));
  const open = subjects.subjects.filter(isOpenSubject);
  const loading = subjects.isLoading || (!!single && current.isLoading);
  const toggle = (id: string) => setPicked((prev) => {
    const next = new Set(prev);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    return next;
  });

  const confirm = async () => {
    setBusy(true);
    setError(null);
    let ok = 0;
    let lastErr: unknown = null;
    // sequential and idempotent per (subject, message): a repeat is a 200, never a duplicate
    for (const caseId of picked) {
      for (const messageId of messageIds) {
        try {
          await subjectsAPI.addEvidence(conversationId, caseId, messageId);
          ok += 1;
        } catch (err) {
          lastErr = err;
        }
      }
    }
    const total = picked.size * messageIds.length;
    setBusy(false);
    void qc.invalidateQueries({ queryKey: subjectsKey(tenantId, conversationId) });
    for (const caseId of picked) void qc.invalidateQueries({ queryKey: subjectEvidenceKey(tenantId, conversationId, caseId) });
    void qc.invalidateQueries({ queryKey: ['group-message-subjects', tenantId, conversationId] });
    if (ok === total) {
      onLinked(messageIds.length === 1 ? 'Mensagem vinculada ao assunto.' : `${messageIds.length} mensagens vinculadas ao assunto.`);
      return;
    }
    setError(ok === 0 ? describeEvidenceError(lastErr) : `${ok} de ${total} vínculos feitos. ${describeEvidenceError(lastErr)}`);
  };

  const title = single ? 'Vincular a um assunto' : `Vincular ${messageIds.length} mensagens ao assunto`;
  return (
    <Modal
      open
      title={title}
      description="Uma mensagem pode sustentar mais de um assunto. Isto não cria chamado nem envia nada ao grupo."
      onClose={onClose}
      size="sm"
      footer={
        <>
          <Button variant="tertiary" onClick={onClose} disabled={busy}>Cancelar</Button>
          <Button onClick={() => void confirm()} disabled={busy || picked.size === 0}>
            {single ? 'Vincular' : `Vincular ${messageIds.length} mensagens`}
          </Button>
        </>
      }
    >
      {error && <p role="alert" className="mb-3 rounded-control bg-status-danger-soft p-2 text-xs text-status-danger">{error}</p>}
      {loading ? (
        <p role="status" className="m-0 text-sm text-text-secondary">Carregando assuntos…</p>
      ) : subjects.isError || current.isError ? (
        <p role="alert" className="m-0 text-sm text-status-danger">Não foi possível carregar os assuntos. Feche e tente de novo.</p>
      ) : open.length === 0 ? (
        <p className="m-0 text-sm text-text-secondary">Não há assuntos abertos neste grupo. Abra uma ocorrência primeiro.</p>
      ) : (
        <fieldset className="m-0 grid gap-2 border-0 p-0">
          <legend className="mb-2 text-sm font-medium text-text-primary">Assuntos abertos</legend>
          {open.map((s) => {
            const linked = already.has(s.id);
            return (
              <label key={s.id} className="flex items-start gap-2 text-sm text-text-primary">
                <input type="checkbox" className="mt-1" checked={linked || picked.has(s.id)} disabled={linked || busy} onChange={() => toggle(s.id)} />
                <span className="min-w-0 break-words">
                  <span className="font-medium">{s.case_number}</span> · {s.title}
                  {linked && <span className="ml-1 text-xs text-text-tertiary">(a mensagem já está neste assunto)</span>}
                </span>
              </label>
            );
          })}
        </fieldset>
      )}
    </Modal>
  );
}
