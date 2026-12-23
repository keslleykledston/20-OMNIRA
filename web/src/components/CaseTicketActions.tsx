import { useRef, useState } from 'react';
import { providerStatusOptions, updateConversationTicketStatus, type CRMContextTicket, type UpdateExternalTicketStatusResponse } from '../lib/tickets';
import { getTenantId } from '../lib/session';
import { newKey } from '../lib/serviceContext';
import { Button, ConfirmDialog } from './primitives';
import { TicketNoteBox } from './TicketNoteBox';

const FIELD =
  'w-full min-w-0 rounded-control border border-border-subtle bg-surface px-3 py-2 text-xs text-text-primary ' +
  'focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary disabled:opacity-50 disabled:cursor-not-allowed';

// A status change whose answer is not known, kept in this browser BEFORE the request leaves: after a reload, checking repeats the very same change
// (same Idempotency-Key, same status), never a new one.
interface Intent {
  key: string;
  status: string;
  externalId: string;
}

const intentKey = (conversationId: string, caseId: string) => `omnira.ticket-status.${getTenantId()}.${conversationId}.${caseId}`;

function loadIntent(storageKey: string, externalId: string): Intent | null {
  try {
    const intent = JSON.parse(localStorage.getItem(storageKey) ?? 'null') as Intent | null;
    return intent?.externalId === externalId ? intent : null;
  } catch {
    return null; // the server's own idempotency remains the real safety net
  }
}

function storeIntent(storageKey: string, intent: Intent | null) {
  try {
    if (intent) localStorage.setItem(storageKey, JSON.stringify(intent));
    else localStorage.removeItem(storageKey);
  } catch {
    // best effort
  }
}

const REFUSED: Record<string, string> = {
  unprocessable: 'O CRM não aceitou esta mudança de situação. Confira a situação atual e tente de novo.',
  invalid: 'O CRM não aceitou esta mudança de situação. Confira a situação atual e tente de novo.',
  forbidden: 'Só quem abriu o chamado, quem está com a conversa ou um supervisor pode mudar a situação.',
  not_found: 'Este chamado não está mais ativo nesta conversa. Recarregue a página.',
  unavailable: 'A integração com o CRM está indisponível. Nada foi alterado agora.',
};

interface Props {
  conversationId: string;
  caseId: string;
  ticket: CRMContextTicket;
  /** Whoever opened the ticket, holds the conversation or supervises; a colleague only comments. The server decides. */
  mayChangeStatus: boolean;
  onStatus: (changed: UpdateExternalTicketStatusResponse) => void;
}

// What can be done on the ticket of ONE occurrence of a group (ADR-0062): change its status, close it, add a note or messages and files. Every request names the
// occurrence (service_case_id), never the ticket: the server finds that occurrence's own ticket and checks it belongs to this conversation.
export default function CaseTicketActions({ conversationId, caseId, ticket, mayChangeStatus, onStatus }: Props) {
  const externalId = ticket.external_ticket_id ?? '';
  const storageKey = intentKey(conversationId, caseId);
  const [intent, setIntent] = useState<Intent | null>(() => loadIntent(storageKey, externalId));
  const [choosing, setChoosing] = useState(false);
  const [selected, setSelected] = useState('');
  const [confirming, setConfirming] = useState<string | null>(null); // the status the open dialog asks about
  const [sending, setSending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [done, setDone] = useState<string | null>(null);
  const inFlight = useRef(false); // synchronous: two clicks in the same tick send one request

  const options = providerStatusOptions(ticket.provider);
  const labelOf = (code: string) => options?.find((o) => o.code === code)?.label ?? code;
  const closing = options?.find((o) => o.closes);

  const keep = (next: Intent | null) => {
    setIntent(next);
    storeIntent(storageKey, next);
  };

  const send = async (request: Intent, checking: boolean) => {
    if (inFlight.current) return;
    inFlight.current = true;
    setSending(true);
    setError(null);
    setDone(null);
    storeIntent(storageKey, request);
    const result = await updateConversationTicketStatus({ conversationId, targetStatus: request.status, idempotencyKey: request.key, serviceCaseId: caseId });
    inFlight.current = false;
    setSending(false);
    setConfirming(null);
    switch (result.kind) {
      case 'ok':
        keep(null);
        setChoosing(false);
        setSelected('');
        setDone(`Situação do chamado: ${result.data.external_status_label || labelOf(request.status)}.`);
        onStatus(result.data);
        return;
      case 'reconciliation_required':
      case 'network_error':
        keep(request); // the change may have reached the CRM: only checking it is offered
        return;
      case 'unprocessable':
      case 'invalid':
        keep(null);
        setError(REFUSED[result.kind]);
        return;
      default:
        // refused before the CRM; while checking an unknown answer that says nothing about the first request, so it stays pending
        keep(checking ? request : null);
        setError(REFUSED[result.kind]);
    }
  };

  return (
    <div role="group" aria-label={`Ações do chamado ${externalId}`}>
      {intent ? (
        <div className="mt-2 rounded-control border border-status-warning-border bg-status-warning-soft p-2 text-xs text-status-warning">
          <p className="m-0 font-semibold">Mudança de situação não confirmada</p>
          <p className="m-0 mt-1">O chamado pode ou não ter passado para “{labelOf(intent.status)}”. Verificar repete o mesmo pedido, sem criar outro.</p>
          <Button size="sm" variant="secondary" className="mt-2" isLoading={sending} disabled={sending} onClick={() => void send(intent, true)}>Verificar alteração</Button>
        </div>
      ) : (
        mayChangeStatus && options && (
          <>
            <div className="mt-2 flex flex-wrap items-center gap-x-4 gap-y-1">
              <button type="button" className="text-xs text-accent-primary hover:underline" aria-expanded={choosing} onClick={() => setChoosing((v) => !v)}>
                Alterar situação
              </button>
              {closing && ticket.external_status !== closing.code && (
                <button type="button" className="text-xs text-accent-primary hover:underline" onClick={() => setConfirming(closing.code)}>
                  Encerrar chamado
                </button>
              )}
            </div>
            {choosing && (
              <div className="mt-2 flex items-center gap-2">
                <select className={FIELD} aria-label="Nova situação" value={selected} disabled={sending} onChange={(e) => setSelected(e.target.value)}>
                  <option value="">Selecionar situação</option>
                  {options.filter((o) => o.code !== ticket.external_status).map((o) => <option key={o.code} value={o.code}>{o.label}</option>)}
                </select>
                <Button size="sm" disabled={!selected || sending} onClick={() => setConfirming(selected)}>Alterar</Button>
              </div>
            )}
          </>
        )
      )}
      <div aria-live="polite">
        {error && <p className="m-0 mt-2 text-xs text-status-danger">{error}</p>}
        {done && <p className="m-0 mt-2 text-xs text-status-success">{done}</p>}
      </div>

      <TicketNoteBox conversationId={conversationId} externalTicketId={externalId} serviceCaseId={caseId} />

      <ConfirmDialog
        open={!!confirming}
        title={confirming === closing?.code ? 'Encerrar chamado' : 'Alterar situação do chamado'}
        message={
          confirming === closing?.code
            ? `Encerrar o chamado ${externalId} no CRM? A ocorrência e o atendimento continuam abertos no OMNIRA.`
            : `Passar o chamado ${externalId} para “${labelOf(confirming ?? '')}” no CRM?`
        }
        confirmLabel={confirming === closing?.code ? 'Encerrar no CRM' : 'Confirmar alteração'}
        isPending={sending}
        onCancel={() => setConfirming(null)}
        onConfirm={() => confirming && void send({ key: newKey(), status: confirming, externalId }, false)}
      />
    </div>
  );
}
