import { useEffect, useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { createExternalTicket, readCRMContext, type CRMContextCompany, type CRMContextTicket, type ConversationCRMContext, type UpdateExternalTicketStatusResponse } from '../lib/tickets';
import { newKey, serviceAPI, type ServiceCase } from '../lib/serviceContext';
import { currentUserId, currentUserName, getTenantId } from '../lib/session';
import { serviceSessionKey } from './service/ProtocolTag';
import { Button, Input } from './primitives';
import CaseTicketActions from './CaseTicketActions';
import CompanyOpenTickets from './CompanyOpenTickets';

const FIELD =
  'w-full min-w-0 rounded-control border border-border-subtle bg-surface px-3 py-2 text-xs text-text-primary ' +
  'placeholder:text-text-tertiary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary ' +
  'disabled:opacity-50 disabled:cursor-not-allowed';
const NOTE = 'm-0 rounded-control border border-border-subtle bg-surface-muted p-3 text-xs text-text-secondary';
const WARNING = 'm-0 rounded-control border border-status-warning-border bg-status-warning-soft p-3 text-xs text-status-warning';

interface Props {
  conversationId: string;
  /** The group's own client: an occurrence of another company never gets the group's company chosen for it. */
  groupAccountId?: string | null;
  /** The person holds the conversation. Nobody has to: it only adds changing the status of a colleague's ticket. */
  mine: boolean;
  can: (permission: string) => boolean;
}

const linked = (t: CRMContextTicket) => !!t.external_ticket_id;
const active = (t: CRMContextTicket) => !t.status || ['open', 'in_progress', 'waiting'].includes(t.status);

// Chamado in a WhatsApp group (ADR-0062): the group's conversation has no ticket of its own, so each occurrence of the attendance opens its own ticket
// (service_case_id). What is already open comes from the server; the company is one the group is tied to, by id, and the server checks it again.
export default function GroupTicketPanel({ conversationId, groupAccountId, mine, can }: Props) {
  const tenantId = getTenantId();
  const qc = useQueryClient();
  const contextKey = ['conversation-crm-context', tenantId, conversationId];
  const mayRead = can('ticket.read') || can('ticket.create');

  // each read asks the CRM too: not repeated for every change of window
  const context = useQuery({ queryKey: contextKey, queryFn: () => readCRMContext(conversationId), enabled: mayRead, retry: false, staleTime: 60_000, refetchOnWindowFocus: false });
  // the same queries as "Protocolo e tarefas" (same keys): an occurrence added there appears here at once
  const session = useQuery({ queryKey: [...serviceSessionKey(conversationId)], queryFn: () => serviceAPI.ofConversation(conversationId), enabled: mayRead, retry: false });
  const sessionId = session.data?.id;
  const cases = useQuery({
    queryKey: ['service-cases', `member:${tenantId}`, sessionId],
    queryFn: () => serviceAPI.casesOfSession(sessionId!),
    enabled: !!sessionId,
    retry: false,
  });

  const opened = (caseItem: ServiceCase, externalId: string, provider: string, localId: string) => {
    // on screen at once, from the answer just received; the reload below brings the server's own view
    qc.setQueryData<ConversationCRMContext>(contextKey, (prev) =>
      prev && {
        ...prev,
        local_tickets: [
          { local_ticket_id: localId, service_case_id: caseItem.id, subject: caseItem.title, provider, external_ticket_id: externalId, opened_by_user_id: currentUserId(), opened_by_name: currentUserName() },
          ...prev.local_tickets.filter((t) => t.service_case_id !== caseItem.id),
        ],
      },
    );
    void qc.invalidateQueries({ queryKey: contextKey });
  };

  const statusChanged = (localId: string, changed: UpdateExternalTicketStatusResponse) => {
    qc.setQueryData<ConversationCRMContext>(contextKey, (prev) =>
      prev && {
        ...prev,
        local_tickets: prev.local_tickets.map((t) =>
          t.local_ticket_id === localId ? { ...t, external_status: changed.external_status, external_status_label: changed.external_status_label } : t,
        ),
      },
    );
    void qc.invalidateQueries({ queryKey: contextKey });
    void qc.invalidateQueries({ queryKey: ['crm-open-tickets', tenantId, conversationId] });
  };

  if (!mayRead) return <Frame><p className={NOTE}>Os chamados não estão liberados para o seu acesso.</p></Frame>;
  if (context.isLoading || session.isLoading || cases.isLoading) {
    return <Frame><p className={NOTE} aria-busy="true">Carregando chamados…</p></Frame>;
  }
  if (!context.data || cases.isError) {
    return (
      <Frame>
        <p className={NOTE}>Não foi possível carregar os chamados deste grupo.</p>
        <Button size="sm" variant="tertiary" onClick={() => { void context.refetch(); if (sessionId) void cases.refetch(); }}>Tentar de novo</Button>
      </Frame>
    );
  }

  const ctx = context.data;
  const items = cases.data ?? [];
  const ticketOf = (id: string) => ctx.local_tickets.find((t) => t.service_case_id === id && linked(t));
  // tickets of earlier attendances of this group: still worth showing
  const others = ctx.local_tickets.filter((t) => linked(t) && !items.some((c) => c.id === t.service_case_id));
  const companies = ctx.candidates.filter((c) => c.in_directory);

  // A group is attended by several people at once: anyone comments on any ticket; its status belongs to who opened it, to who holds the conversation or
  // to a supervisor. The server checks again who may write; a ticket without an occurrence cannot be named by one, so it is only shown.
  const actionsOf = (t: CRMContextTicket) =>
    can('ticket.update') && t.service_case_id && active(t) ? (
      <CaseTicketActions
        key={t.local_ticket_id}
        conversationId={conversationId}
        caseId={t.service_case_id}
        ticket={t}
        mayChangeStatus={mine || can('conversation.manage') || (!!t.opened_by_user_id && t.opened_by_user_id === currentUserId())}
        onStatus={(changed) => statusChanged(t.local_ticket_id, changed)}
      />
    ) : null;

  // why no ticket can be opened now; null = it can
  const obstacle = !ctx.crm_configured
    ? 'Esta empresa não tem CRM/ERP ligado, então não há chamado externo a abrir.'
    : !can('ticket.create')
      ? 'Abrir chamado não está liberado para o seu acesso.'
      : ctx.candidates.length === 0
        ? 'O cliente deste grupo não está ligado ao CRM. Vincule o cliente em Configuração de grupos para abrir chamados.'
        : !ctx.crm_available && companies.length === 0
          ? 'O CRM não respondeu agora. Tente novamente em instantes.'
          : companies.length === 0
            ? 'O cliente deste grupo não foi encontrado no CRM. Confira o vínculo em Configuração de grupos.'
            : null;

  return (
    <Frame>
      {items.length > 0 && (
        <ul className="m-0 list-none space-y-2 p-0" aria-label="Chamados por ocorrência">
          {items.map((c) => (
            <li key={c.id} className="rounded-control border border-border-subtle bg-surface p-3 text-xs">
              <p className="m-0 text-text-primary"><span className="font-medium">{c.case_number}</span> · {c.title}</p>
              <CaseTicket
                conversationId={conversationId}
                caseItem={c}
                ticket={ticketOf(c.id)}
                actions={actionsOf}
                companies={companies}
                otherCompany={!!c.customer_id && !!groupAccountId && c.customer_id !== groupAccountId}
                blocked={!!obstacle}
                onOpened={(externalId, provider, localId) => opened(c, externalId, provider, localId)}
                onStale={() => void context.refetch()}
              />
            </li>
          ))}
        </ul>
      )}
      {obstacle ? (
        <p className={NOTE}>{obstacle}</p>
      ) : (
        items.length === 0 && (
          <p className={NOTE}>
            Em grupo, cada chamado nasce de uma ocorrência. {sessionId ? '' : 'Abra o atendimento com protocolo e '}
            {sessionId ? 'Use' : 'use'} “Adicionar ocorrência” em Protocolo e tarefas; o botão “Abrir chamado” aparece aqui.
          </p>
        )
      )}
      {others.length > 0 && (
        <div aria-label="Outros chamados do grupo">
          <h4 className="mb-1 mt-0 text-xs font-semibold text-text-tertiary">Outros chamados do grupo</h4>
          <ul className="m-0 list-none space-y-1 p-0">
            {others.map((t) => (
              <li key={t.local_ticket_id} className="text-xs text-text-primary">{t.subject}<TicketLine ticket={t} />{actionsOf(t)}</li>
            ))}
          </ul>
        </div>
      )}
      <CompanyOpenTickets conversationId={conversationId} companies={companies} />
    </Frame>
  );
}

function Frame({ children }: { children: React.ReactNode }) {
  return <section aria-label="Chamados do grupo" className="space-y-2 border-b border-border-subtle px-4 py-3">{children}</section>;
}

function TicketLine({ ticket }: { ticket: CRMContextTicket }) {
  return (
    <p className="m-0 mt-1 text-xs text-text-secondary">
      Chamado <span className="font-mono text-text-primary">{ticket.external_ticket_id}</span>
      {ticket.external_status_label ? ` · ${ticket.external_status_label}` : ''}
      {ticket.opened_by_user_id ? ` · Aberto por ${ticket.opened_by_user_id === currentUserId() ? 'você' : ticket.opened_by_name || 'outro agente'}` : ''}
    </p>
  );
}

// The intent of one occurrence, kept in this browser BEFORE the request leaves: opening a ticket is a single write in the CRM, so a reload or a lost answer
// must resend the very same request (same Idempotency-Key, same fields), never a new one. The server answers a repeated key without a second ticket.
// draft: being filled. sent: the answer is not known. check: the server says it needs verification.
interface Intent {
  key: string;
  phase: 'draft' | 'sent' | 'check';
  company: string;
  subject: string;
  description: string;
}

const intentKey = (conversationId: string, caseId: string) => `omnira.ticket-create.${getTenantId()}.${conversationId}.${caseId}`;

function loadIntent(storageKey: string): Intent | null {
  try {
    const raw = localStorage.getItem(storageKey);
    return raw ? (JSON.parse(raw) as Intent) : null;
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

interface CaseTicketProps {
  conversationId: string;
  caseItem: ServiceCase;
  ticket?: CRMContextTicket;
  actions: (ticket: CRMContextTicket) => React.ReactNode;
  companies: CRMContextCompany[];
  otherCompany: boolean;
  blocked: boolean;
  onOpened: (externalId: string, provider: string, localId: string) => void;
  onStale: () => void;
}

function CaseTicket({ conversationId, caseItem, ticket, actions, companies, otherCompany, blocked, onOpened, onStale }: CaseTicketProps) {
  const storageKey = intentKey(conversationId, caseItem.id);
  const [intent, setIntent] = useState<Intent | null>(() => loadIntent(storageKey));
  const [sending, setSending] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const inFlight = useRef(false); // synchronous: two clicks in the same tick send one request

  const hasTicket = !!ticket;
  useEffect(() => {
    if (hasTicket) storeIntent(storageKey, null); // the server has the ticket: nothing left to resend
  }, [hasTicket, storageKey]);

  const keep = (next: Intent | null) => {
    setIntent(next);
    storeIntent(storageKey, next);
  };

  if (ticket) return <><TicketLine ticket={ticket} />{actions(ticket)}</>;
  if (caseItem.status === 'closed' || caseItem.status === 'cancelled') return null;

  // One company tied to the group is not a choice; with several, or when the occurrence names another company, the person says which.
  const only = companies.length === 1 && !otherCompany ? companies[0] : undefined;
  const locked = !!intent && intent.phase !== 'draft';

  if (!intent) {
    if (blocked) return null;
    return (
      <Button
        size="sm"
        className="mt-2"
        aria-label={`Abrir chamado: ${caseItem.case_number}`}
        onClick={() => setIntent({ key: newKey(), phase: 'draft', company: only?.external_id ?? '', subject: caseItem.title, description: '' })}
      >
        Abrir chamado
      </Button>
    );
  }

  const company = locked ? intent.company : companies.some((c) => c.external_id === intent.company) ? intent.company : (only?.external_id ?? '');
  const ready = !!company && !!intent.subject.trim() && !!intent.description.trim();
  const nameOf = (id: string) => companies.find((c) => c.external_id === id)?.name || id;

  const send = async () => {
    if (inFlight.current || !ready || blocked) return;
    inFlight.current = true;
    const sent: Intent = { ...intent, company, phase: locked ? intent.phase : 'sent' };
    setSending(true);
    setError(null);
    keep(sent);
    const result = await createExternalTicket(conversationId, sent.key, {
      selected_customer_external_id: sent.company,
      subject: sent.subject.trim(),
      description: sent.description.trim(),
      service_case_id: caseItem.id,
    });
    inFlight.current = false;
    setSending(false);

    // Refused before anything reached the CRM: the fields open again. After an unknown answer they stay as sent, whatever a later refusal says about itself.
    const refused = (message: string) => {
      setError(message);
      keep(locked ? sent : { ...sent, phase: 'draft' });
    };
    switch (result.kind) {
      case 'created':
      case 'replayed':
        keep(null);
        onOpened(result.data.external_ticket_id, result.data.provider, result.data.local_ticket_id);
        return;
      case 'already_linked':
        keep(null);
        if (result.problem.external_ticket_id) onOpened(result.problem.external_ticket_id, result.problem.provider ?? '', result.problem.local_ticket_id ?? '');
        else onStale();
        return;
      case 'reconciliation_required':
        keep({ ...sent, phase: 'check' });
        return;
      case 'definitive_failure':
        setError('O CRM recusou o chamado. Revise os dados e tente de novo.');
        keep({ ...sent, key: newKey(), phase: 'draft' });
        return;
      case 'conflict':
        if (result.code === 'TICKET_DEFINITIVE_FAILURE') {
          // the CRM refused it and nothing was created: a corrected request is a new intent
          setError('O CRM recusou o chamado. Revise os dados e tente de novo.');
          keep({ ...sent, key: newKey(), phase: 'draft' });
        } else if (result.code === 'COMPANY_NOT_LINKED_TO_GROUP') {
          refused('Esta empresa não está mais vinculada ao grupo. Confira o cliente em Configuração de grupos.');
          onStale();
        } else {
          // this key was already used with other fields: what it became is only known by checking
          keep({ ...sent, phase: 'check' });
        }
        return;
      case 'invalid':
        if (result.code === 'TICKET_IN_PROGRESS') setError('O chamado ainda está sendo aberto no CRM. Aguarde um instante e confira de novo.');
        else refused('O chamado não foi aceito. Confira se os campos estão corretos.');
        return;
      case 'forbidden':
        refused('Abrir chamado não está liberado para o seu acesso neste grupo.');
        return;
      case 'not_found':
        refused('Esta ocorrência não foi encontrada nesta conversa. Recarregue a página.');
        return;
      case 'unavailable':
        refused('A integração com o CRM está indisponível. Nada foi enviado agora.');
        return;
      case 'network_error':
        // the request may have been received: stays locked as 'sent'
        return;
    }
  };

  const alert = error && <p role="alert" className="m-0 rounded-control bg-status-danger-soft p-2 text-xs text-status-danger">{error}</p>;

  if (locked) {
    return (
      <div className="mt-2 grid gap-2">
        {sending ? (
          <p className={NOTE} aria-busy="true">Abrindo chamado…</p>
        ) : (
          <div className={WARNING}>
            <p className="m-0 font-semibold">{intent.phase === 'check' ? 'Verificação necessária' : 'Resposta não recebida'}</p>
            <p className="m-0 mt-1">
              {intent.phase === 'check'
                ? 'O chamado pode já existir no CRM. Procure por ele lá antes de abrir outro.'
                : 'O chamado pode ou não ter sido aberto. Conferir repete o mesmo pedido, sem abrir um segundo.'}
            </p>
            <p className="m-0 mt-1">{nameOf(intent.company)} · {intent.subject}</p>
          </div>
        )}
        {alert}
        <Button size="sm" variant="secondary" isLoading={sending} disabled={sending || blocked} onClick={() => void send()}>Conferir de novo</Button>
      </div>
    );
  }

  return (
    <form className="mt-2 grid gap-2" aria-label={`Chamado de ${caseItem.case_number}`} onSubmit={(e) => { e.preventDefault(); void send(); }}>
      {only ? (
        <p className="m-0 flex items-center gap-1.5 text-xs text-text-primary">
          <span className="text-text-tertiary">Empresa</span>
          <span className="min-w-0 truncate font-medium">{nameOf(only.external_id)}</span>
        </p>
      ) : (
        <>
          {otherCompany && <p className="m-0 text-xs text-text-secondary">Esta ocorrência é de outra empresa, não da empresa principal do grupo. Escolha para quem é o chamado.</p>}
          <select className={FIELD} aria-label="Empresa" value={company} onChange={(e) => keep({ ...intent, company: e.target.value })}>
            <option value="">Selecionar empresa</option>
            {companies.map((c) => (
              <option key={c.external_id} value={c.external_id}>{nameOf(c.external_id)}{c.cnpj ? ` (${c.cnpj})` : ''}</option>
            ))}
          </select>
        </>
      )}
      <Input aria-label="Assunto do chamado" placeholder="Assunto do chamado" value={intent.subject} maxLength={200} onChange={(e) => keep({ ...intent, subject: e.target.value })} />
      <textarea className={FIELD} aria-label="Descrição do chamado" placeholder="Descrição do chamado" rows={3} value={intent.description} onChange={(e) => keep({ ...intent, description: e.target.value })} />
      {alert}
      <div className="flex gap-2">
        <Button type="submit" size="sm" disabled={!ready || blocked}>Abrir chamado</Button>
        <Button type="button" size="sm" variant="tertiary" onClick={() => { setError(null); keep(null); }}>Cancelar</Button>
      </div>
    </form>
  );
}
