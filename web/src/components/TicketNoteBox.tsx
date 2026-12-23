import { useRef, useState } from 'react';
import { addConversationTicketNote } from '../lib/tickets';
import { checkConversationFollowupInCRM, confirmConversationFollowupCandidate, readVerdictText, type FollowupPending, type FollowupRead } from '../lib/ticketFollowup';
import type { DelegatedTarget } from '../lib/acting';
import { Button } from './primitives';
import { TicketFollowupDialog } from './TicketFollowupDialog';
import { CrmProbableMatch } from './CrmProbableMatch';

// "Adicionar nota ao chamado": registers a note on the CRM ticket the conversation is linked to (POST .../ticket/note). One request per click, never repeated by
// this screen. The CRM gives no way to tell whether a note that timed out arrived, so that case is its own state (uncertain) with its own words, and the only
// way out of it is the person's decision to send again after checking the ticket in the CRM.

export const NOTE_MAX_CHARS = 8000;

type Phase = 'idle' | 'sending' | 'sent' | 'rejected' | 'uncertain' | 'in_progress' | 'duplicate' | 'error';

const FIELD =
  'w-full min-w-0 rounded-control border border-border-subtle bg-surface px-3 py-2 text-xs text-text-primary ' +
  'placeholder:text-text-tertiary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary ' +
  'disabled:opacity-50 disabled:cursor-not-allowed';

const ERROR_TEXT: Record<string, string> = {
  invalid: 'A nota está vazia, é longa demais ou tem caracteres não permitidos.',
  forbidden: 'Sem permissão para adicionar nota a este chamado.',
  not_found: 'Esta conversa não tem um chamado ativo.',
  unavailable: 'A integração com o CRM não está disponível agora. A nota não foi enviada.',
  conflict: 'O chamado precisa de verificação antes de receber notas. A nota não foi enviada.',
};

interface TicketNoteBoxProps {
  conversationId: string;
  externalTicketId?: string;
  target?: DelegatedTarget;
  /** The occurrence whose ticket this is (a group has one ticket per occurrence); without it, the conversation's own ticket. */
  serviceCaseId?: string;
}

export function TicketNoteBox({ conversationId, externalTicketId, target, serviceCaseId }: TicketNoteBoxProps) {
  const [open, setOpen] = useState(false);
  const [followupOpen, setFollowupOpen] = useState(false);
  const [text, setText] = useState('');
  const [isPrivate, setIsPrivate] = useState(true); // internal by default: a public note is a deliberate choice
  const [phase, setPhase] = useState<Phase>('idle');
  const [errorKey, setErrorKey] = useState<string | null>(null);
  // the uncertain note's record, so "Conferir no CRM" can READ the ticket for it (nothing is sent by that)
  const [attemptId, setAttemptId] = useState<string | null>(null);
  const [checking, setChecking] = useState(false);
  const [readInfo, setReadInfo] = useState<FollowupRead | null>(null);
  const [checkFailed, setCheckFailed] = useState(false);
  // the CRM item that LOOKS like the note (a probable match, never confirmed by the system) and whether the person confirmed it
  const [pending, setPending] = useState<FollowupPending | null>(null);
  const [confirming, setConfirming] = useState(false);
  const [confirmedByPerson, setConfirmedByPerson] = useState(false);
  // One key per note being written: a double click (or a re-click after an uncertain answer) is the SAME attempt, so the server answers instead of sending again.
  const keyRef = useRef<string>(crypto.randomUUID());
  const inFlightRef = useRef(false);

  const trimmed = text.trim();
  const tooLong = [...text].length > NOTE_MAX_CHARS;
  const sending = phase === 'sending';

  const send = async () => {
    if (inFlightRef.current || !trimmed || tooLong) return; // synchronous double-click guard
    inFlightRef.current = true;
    setPhase('sending');
    setErrorKey(null);
    setAttemptId(null);
    setReadInfo(null);
    setPending(null);
    setConfirmedByPerson(false);
    setCheckFailed(false);
    const result = await addConversationTicketNote({ conversationId, content: text, isPrivate, idempotencyKey: keyRef.current, target, serviceCaseId });
    inFlightRef.current = false;
    switch (result.kind) {
      case 'ok':
        setPhase('sent');
        setText('');
        keyRef.current = crypto.randomUUID();
        break;
      case 'uncertain':
        setAttemptId(result.attemptId ?? null);
        setPhase('uncertain');
        break;
      case 'rejected':
      case 'in_progress':
      case 'duplicate':
        setPhase(result.kind);
        break;
      default:
        // nothing was sent: the same key may be reused for the same text
        setPhase('error');
        setErrorKey(result.kind);
    }
  };

  // Editing after an answer makes it a different note: a new key, and the previous result no longer applies.
  const onEdit = (value: string) => {
    if (phase !== 'idle' && phase !== 'sending') {
      keyRef.current = crypto.randomUUID();
      setPhase('idle');
      setErrorKey(null);
    }
    setText(value);
  };

  // "Conferir no CRM": the server READS the ticket's timeline and answers a verdict. A note that merely looks like one in the CRM is only a PROBABLE match: it stays
  // "pendente de reconciliação" and the person confirms it (below) or decides otherwise. Nothing is sent.
  const checkInCRM = async () => {
    if (!attemptId || checking) return;
    setChecking(true);
    setCheckFailed(false);
    const r = await checkConversationFollowupInCRM({ conversationId, attemptId, target, serviceCaseId });
    setChecking(false);
    if (r.kind !== 'ok') {
      setReadInfo(null);
      setCheckFailed(true);
      return;
    }
    setReadInfo(r.data.read ?? null);
    setPending(r.data.pending_reconciliation ?? null);
    if (r.data.outcome === 'sent' || r.data.outcome === 'replay_sent') {
      setPhase('sent'); // proven in the CRM: it is on the ticket, there is nothing to send again
      setText('');
      keyRef.current = crypto.randomUUID();
    }
  };

  // "Confirmo que é este": the person's explicit decision about the probable match (recorded with who and when). Nothing is sent.
  const confirmCandidate = async () => {
    if (!attemptId || confirming || !pending?.candidate_id) return;
    setConfirming(true);
    const r = await confirmConversationFollowupCandidate({ conversationId, attemptId, scope: 'followup', candidateId: pending.candidate_id, target });
    setConfirming(false);
    if (r.kind === 'ok' && (r.data.outcome === 'sent' || r.data.outcome === 'replay_sent')) {
      setConfirmedByPerson(true);
      setPhase('sent');
      setText('');
      keyRef.current = crypto.randomUUID();
      return;
    }
    setPending(null);
    setReadInfo(null);
    setCheckFailed(true); // the candidate is not the current one (or the CRM state changed): read again
  };

  // The person checked the ticket in the CRM and wants it sent again: an explicit new attempt.
  const sendAgainAfterChecking = () => {
    keyRef.current = crypto.randomUUID();
    void send();
  };

  // "Adicionar ao chamado": a follow-up with selected messages and files (its own dialog; nothing goes to WhatsApp).
  const followup = (
    <TicketFollowupDialog open={followupOpen} onClose={() => setFollowupOpen(false)} conversationId={conversationId} externalTicketId={externalTicketId} target={target} serviceCaseId={serviceCaseId} />
  );

  if (!open) {
    return (
      <div className="mt-3 flex flex-wrap items-center gap-x-4 gap-y-1 border-t border-border-subtle pt-3">
        <button type="button" className="text-xs text-accent-primary hover:underline" onClick={() => setOpen(true)}>
          Adicionar nota ao chamado
        </button>
        <button type="button" className="text-xs text-accent-primary hover:underline" onClick={() => setFollowupOpen(true)}>
          Adicionar ao chamado (mensagens e arquivos)
        </button>
        {followup}
      </div>
    );
  }

  return (
    <div className="mt-3 border-t border-border-subtle pt-3" data-testid="ticket-note-box">
      {followup}
      <p className="mb-2 text-xs font-bold uppercase text-text-tertiary">Nota no chamado{externalTicketId ? ` ${externalTicketId}` : ''}</p>
      <textarea
        className={FIELD}
        rows={3}
        aria-label="Texto da nota"
        placeholder="Escreva a nota para o chamado no CRM"
        value={text}
        onChange={(e) => onEdit(e.target.value)}
        disabled={sending}
      />
      <div className="mt-1 flex items-center justify-between text-[11px] text-text-tertiary">
        <fieldset className="flex items-center gap-3" disabled={sending}>
          <legend className="sr-only">Visibilidade da nota</legend>
          <label className="flex items-center gap-1">
            <input type="radio" name={`note-visibility-${serviceCaseId ?? conversationId}`} checked={isPrivate} onChange={() => { setIsPrivate(true); onEdit(text); }} />
            Interna (só a equipe)
          </label>
          <label className="flex items-center gap-1">
            <input type="radio" name={`note-visibility-${serviceCaseId ?? conversationId}`} checked={!isPrivate} onChange={() => { setIsPrivate(false); onEdit(text); }} />
            Pública
          </label>
        </fieldset>
        <span className={tooLong ? 'text-status-danger' : ''}>{[...text].length}/{NOTE_MAX_CHARS}</span>
      </div>
      {!isPrivate && <p className="mt-1 text-[11px] text-status-warning">Nota pública: fica visível para o cliente no CRM.</p>}

      <div className="mt-2 flex items-center gap-2">
        <Button type="button" size="sm" isLoading={sending} disabled={sending || !trimmed || tooLong || phase === 'uncertain'} onClick={() => void send()}>
          <span>Enviar</span>
        </Button>
        <Button type="button" size="sm" variant="tertiary" disabled={sending} onClick={() => setOpen(false)}>
          Fechar
        </Button>
        <Button type="button" size="sm" variant="tertiary" disabled={sending} onClick={() => setFollowupOpen(true)}>
          Adicionar ao chamado (mensagens e arquivos)
        </Button>
      </div>

      <div aria-live="polite">
        {sending && <p className="mt-2 text-xs text-text-secondary">Enviando nota ao CRM…</p>}
        {phase === 'sent' && confirmedByPerson && <p className="mt-2 text-xs text-status-success">Você confirmou que a nota está no chamado. Nada foi enviado de novo.</p>}
        {phase === 'sent' && !confirmedByPerson && !readInfo && <p className="mt-2 text-xs text-status-success">Nota enviada ao chamado.</p>}
        {phase === 'sent' && !confirmedByPerson && readInfo && <p className="mt-2 text-xs text-status-success">{readVerdictText(readInfo)}</p>}
        {phase === 'rejected' && <p className="mt-2 text-xs text-status-danger">O CRM recusou a nota. Nada foi gravado no chamado.</p>}
        {phase === 'in_progress' && <p className="mt-2 text-xs text-status-warning">Esta nota ainda está sendo enviada. Aguarde um instante.</p>}
        {phase === 'duplicate' && <p className="mt-2 text-xs text-status-warning">Esta mesma nota acabou de ser enviada a este chamado. Não foi enviada de novo.</p>}
        {phase === 'error' && errorKey && <p className="mt-2 text-xs text-status-danger">{ERROR_TEXT[errorKey] ?? 'Não foi possível enviar a nota.'}</p>}
        {phase === 'uncertain' && (
          <div className="mt-2 rounded-control border border-status-warning-border bg-status-warning-soft p-2 text-xs text-status-warning" role="alert">
            <p className="font-semibold">Pendente de reconciliação (resultado incerto)</p>
            <p className="mt-1">Não foi possível confirmar se a nota chegou. Confira o chamado no CRM antes de reenviar.</p>
            {readInfo && <p className="mt-1" data-testid="note-read-verdict">{readVerdictText(readInfo)}</p>}
            {pending?.verdict === 'probable_match' && pending.candidate_id && (
              <CrmProbableMatch
                candidateAt={pending.candidate_at}
                candidateChars={pending.candidate_chars}
                busy={confirming || checking}
                onConfirm={() => void confirmCandidate()}
                noun="registro"
              />
            )}
            {checkFailed && <p className="mt-1">Não foi possível concluir a conferência agora. Confira o chamado no CRM antes de reenviar.</p>}
            <div className="mt-2 flex flex-wrap gap-2">
              {attemptId && (
                <Button type="button" size="sm" variant="secondary" isLoading={checking} disabled={checking} onClick={() => void checkInCRM()}>
                  <span>Conferir no CRM</span>
                </Button>
              )}
              <Button type="button" size="sm" disabled={checking} onClick={sendAgainAfterChecking}>
                Já conferi, enviar de novo
              </Button>
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
