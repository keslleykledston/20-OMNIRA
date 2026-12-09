import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor } from '@testing-library/react';
import axios from 'axios';
import { TicketPanel } from '../components/TicketPanel';
import { renderAt, setSession } from './testUtils';

// "Adicionar nota ao chamado" no TicketPanel. FIXTURE: todo HTTP é simulado (axios mockado); nada aqui prova o CRM real.
vi.mock('axios');

const CONV = 'c-1';
const LINKED = { local_ticket_id: 'lt-1', linked: true, provider: 'k3g', external_ticket_id: '28182', external_status: '1', external_status_label: 'Novo', sync_status: 'synced' };

function mockRead(data: unknown = LINKED) {
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith('/ticket')) return { data };
    return Promise.reject({ response: { status: 404 } });
  });
}

type Outcome = { status: number; data?: unknown } | 'network_error' | 'hang';
let release: (() => void) | null = null;
function mockNote(outcome: Outcome) {
  vi.mocked(axios.post).mockImplementation(async (url: string) => {
    if (!url.endsWith('/ticket/note')) return Promise.reject({ response: { status: 404 } });
    if (outcome === 'hang') {
      await new Promise<void>((r) => { release = r; });
      return { data: { outcome: 'sent', followup_id: 'f1', private: true, replayed: false } };
    }
    if (outcome === 'network_error') return Promise.reject({ message: 'Network Error' });
    if (outcome.status === 200) return { data: outcome.data };
    return Promise.reject({ response: { status: outcome.status, data: outcome.data } });
  });
}
const noteCalls = () => vi.mocked(axios.post).mock.calls.filter((c) => String(c[0]).endsWith('/ticket/note'));

async function openAndType(text = 'Cliente confirmou o horário') {
  fireEvent.click(await screen.findByRole('button', { name: 'Adicionar nota ao chamado' }));
  fireEvent.change(screen.getByLabelText('Texto da nota'), { target: { value: text } });
}

describe('TicketPanel - nota no chamado do CRM', () => {
  beforeEach(() => {
    vi.resetAllMocks();
    localStorage.clear();
    setSession();
    mockRead();
  });

  it('sends the note as internal by default, with an Idempotency-Key, and says it was sent', async () => {
    mockNote({ status: 200, data: { outcome: 'sent', followup_id: 'f1', private: true, replayed: false } });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openAndType();
    fireEvent.click(screen.getByRole('button', { name: 'Enviar' }));
    expect(await screen.findByText('Nota enviada ao chamado.')).toBeInTheDocument();
    const [url, body, config] = noteCalls()[0] as [string, any, any];
    expect(url).toContain(`/conversations/${CONV}/ticket/note`);
    expect(body).toEqual({ content: 'Cliente confirmou o horário', private: true });
    expect(config.headers['Idempotency-Key']).toBeTruthy();
    expect((screen.getByLabelText('Texto da nota') as HTMLTextAreaElement).value).toBe('');
  });

  it('public is a deliberate choice, announced on screen and sent as private=false', async () => {
    mockNote({ status: 200, data: { outcome: 'sent', followup_id: 'f1', private: false, replayed: false } });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openAndType();
    fireEvent.click(screen.getByLabelText('Pública'));
    expect(screen.getByText(/fica visível para o cliente/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Enviar' }));
    await screen.findByText('Nota enviada ao chamado.');
    expect((noteCalls()[0][1] as any).private).toBe(false);
  });

  it('a double click sends ONE request and disables the button while sending', async () => {
    mockNote('hang');
    renderAt(<TicketPanel conversationId={CONV} />);
    await openAndType();
    const send = screen.getByRole('button', { name: 'Enviar' });
    fireEvent.click(send);
    fireEvent.click(send);
    await screen.findByText(/Enviando nota ao CRM/);
    expect(screen.getByRole('button', { name: 'Enviar' })).toBeDisabled();
    expect(noteCalls()).toHaveLength(1);
    release?.();
    await screen.findByText('Nota enviada ao chamado.');
    expect(noteCalls()).toHaveLength(1);
  });

  it('an empty note cannot be sent', async () => {
    mockNote({ status: 200, data: {} });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openAndType('   ');
    expect(screen.getByRole('button', { name: 'Enviar' })).toBeDisabled();
    expect(noteCalls()).toHaveLength(0);
  });

  it('too long a note cannot be sent', async () => {
    renderAt(<TicketPanel conversationId={CONV} />);
    await openAndType('a'.repeat(8001));
    expect(screen.getByRole('button', { name: 'Enviar' })).toBeDisabled();
  });

  it.each([
    ['no HTTP answer', 'network_error' as const],
    ['409 NOTE_OUTCOME_UNCERTAIN', { status: 409, data: { code: 'NOTE_OUTCOME_UNCERTAIN' } }],
    ['an unexpected 500', { status: 500, data: { code: 'INTERNAL' } }],
  ])('%s is UNCERTAIN: asks to check the CRM, never says failed, and does not offer a plain retry', async (_name, outcome) => {
    mockNote(outcome);
    renderAt(<TicketPanel conversationId={CONV} />);
    await openAndType();
    fireEvent.click(screen.getByRole('button', { name: 'Enviar' }));
    expect(await screen.findByText('Não foi possível confirmar se a nota chegou. Confira o chamado no CRM antes de reenviar.')).toBeInTheDocument();
    expect(screen.queryByText('Nota enviada ao chamado.')).not.toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Enviar' })).toBeDisabled();
    expect((screen.getByLabelText('Texto da nota') as HTMLTextAreaElement).value).toBe('Cliente confirmou o horário');
    expect(noteCalls()).toHaveLength(1);
  });

  it('after an uncertain answer, sending again is an explicit decision with a NEW key', async () => {
    mockNote({ status: 409, data: { code: 'NOTE_OUTCOME_UNCERTAIN' } });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openAndType();
    fireEvent.click(screen.getByRole('button', { name: 'Enviar' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Já conferi, enviar de novo' }));
    await waitFor(() => expect(noteCalls()).toHaveLength(2));
    expect((noteCalls()[0][2] as any).headers['Idempotency-Key']).not.toBe((noteCalls()[1][2] as any).headers['Idempotency-Key']);
  });

  // "Conferir no CRM" for a note whose answer was lost: the server READS the ticket; nothing is sent by it. FIXTURE (HTTP mocked).
  function mockNoteAndRead(read: { status: number; data?: unknown } | 'network_error') {
    vi.mocked(axios.post).mockImplementation(async (url: string) => {
      if (url.endsWith('/ticket/note')) return Promise.reject({ response: { status: 409, data: { code: 'NOTE_OUTCOME_UNCERTAIN', attempt_id: 'att-9' } } });
      if (url.endsWith('/ticket/followup/att-9/reconcile')) {
        if (read === 'network_error') return Promise.reject({ message: 'Network Error' });
        if (read.status === 200) return { data: read.data };
        return Promise.reject({ response: { status: read.status, data: read.data } });
      }
      return Promise.reject({ response: { status: 404 } });
    });
  }
  const reconcileCalls = () => vi.mocked(axios.post).mock.calls.filter((c) => String(c[0]).endsWith('/reconcile'));

  it('an uncertain note offers "Conferir no CRM": the CRM is read, a note found once becomes sent and nothing is sent again', async () => {
    mockNoteAndRead({ status: 200, data: { outcome: 'sent', attempt_id: 'att-9', followup_id: 'fu-5', private: true, replayed: false, files: [], read: { scope: 'followup', result: 'confirmed', truncated: false, candidates: 1, files: [] } } });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openAndType();
    fireEvent.click(screen.getByRole('button', { name: 'Enviar' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Conferir no CRM' }));
    expect(await screen.findByText(/Conferido: o registro está no chamado. Nada foi enviado de novo./)).toBeInTheDocument();
    expect(reconcileCalls()).toHaveLength(1);
    expect((reconcileCalls()[0] as [string, any])[1]).toEqual({ decision: 'auto' });
    expect(noteCalls()).toHaveLength(1);
    expect(screen.queryByRole('button', { name: 'Já conferi, enviar de novo' })).not.toBeInTheDocument();
  });

  it.each([
    ['not found', { status: 200, data: { outcome: 'outcome_unknown', attempt_id: 'att-9', private: true, replayed: false, files: [], read: { scope: 'followup', result: 'not_found', reason: 'CONTENT_NOT_VERIFIED_VERBATIM', truncated: false, candidates: 0, files: [] } } }, /Não encontrei este registro no chamado do CRM/],
    ['ambiguous', { status: 200, data: { outcome: 'outcome_unknown', attempt_id: 'att-9', private: true, replayed: false, files: [], read: { scope: 'followup', result: 'ambiguous', reason: 'SEVERAL_CANDIDATES', truncated: false, candidates: 2, files: [] } } }, /há mais de um registro igual no CRM/],
    ['unreadable', { status: 200, data: { outcome: 'outcome_unknown', attempt_id: 'att-9', private: true, replayed: false, files: [], read: { scope: 'followup', result: 'unreadable', reason: 'UNEXPECTED_FORMAT', truncated: false, candidates: 0, files: [] } } }, /formato que o OMNIRA não reconhece/],
    ['no HTTP answer', 'network_error' as const, /Não foi possível ler o chamado no CRM agora/],
  ])('"Conferir no CRM" %s: says so, keeps the note uncertain and never sends it again by itself', async (_n, read, text) => {
    mockNoteAndRead(read as any);
    renderAt(<TicketPanel conversationId={CONV} />);
    await openAndType();
    fireEvent.click(screen.getByRole('button', { name: 'Enviar' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Conferir no CRM' }));
    expect(await screen.findByText(text)).toBeInTheDocument();
    expect(screen.queryByText('Nota enviada ao chamado.')).not.toBeInTheDocument();
    expect(noteCalls()).toHaveLength(1);
    expect(screen.getByRole('button', { name: 'Já conferi, enviar de novo' })).toBeInTheDocument(); // the person's decision is untouched
  });

  it('a CRM refusal (422) is an error that says nothing was written', async () => {
    mockNote({ status: 422, data: { code: 'NOTE_REJECTED' } });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openAndType();
    fireEvent.click(screen.getByRole('button', { name: 'Enviar' }));
    expect(await screen.findByText(/O CRM recusou a nota\. Nada foi gravado/)).toBeInTheDocument();
  });

  it('503 means nothing was sent, and the same key may be reused for the same text', async () => {
    mockNote({ status: 503 });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openAndType();
    fireEvent.click(screen.getByRole('button', { name: 'Enviar' }));
    expect(await screen.findByText(/A nota não foi enviada/)).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Enviar' }));
    await waitFor(() => expect(noteCalls()).toHaveLength(2));
    expect((noteCalls()[0][2] as any).headers['Idempotency-Key']).toBe((noteCalls()[1][2] as any).headers['Idempotency-Key']);
  });

  it('a duplicate (409 NOTE_DUPLICATE) says it was not sent again', async () => {
    mockNote({ status: 409, data: { code: 'NOTE_DUPLICATE' } });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openAndType();
    fireEvent.click(screen.getByRole('button', { name: 'Enviar' }));
    expect(await screen.findByText(/acabou de ser enviada/)).toBeInTheDocument();
  });

  it('is not offered when the ticket is not linked to the CRM', async () => {
    mockRead({ local_ticket_id: 'lt-1', linked: false });
    vi.mocked(axios.get).mockImplementation(async (url: string) => {
      if (url.endsWith('/crm/companies')) return { data: { items: [] } };
      return { data: { local_ticket_id: 'lt-1', linked: false } };
    });
    renderAt(<TicketPanel conversationId={CONV} />);
    await waitFor(() => expect(vi.mocked(axios.get)).toHaveBeenCalled());
    expect(screen.queryByRole('button', { name: 'Adicionar nota ao chamado' })).not.toBeInTheDocument();
  });

  it('through the Hub it needs ticket.update, and the request names the company and the Hub', async () => {
    const target = { tenantId: 'company-k3g', hubId: 'hub-1' };
    const { unmount } = renderAt(<TicketPanel conversationId={CONV} target={target} />);
    await screen.findByText('Chamado vinculado');
    expect(screen.queryByRole('button', { name: 'Adicionar nota ao chamado' })).not.toBeInTheDocument();
    unmount();

    mockNote({ status: 200, data: { outcome: 'sent', followup_id: 'f1', private: true, replayed: false } });
    renderAt(<TicketPanel conversationId={CONV} target={target} canChangeStatus />);
    await openAndType();
    fireEvent.click(screen.getByRole('button', { name: 'Enviar' }));
    await screen.findByText('Nota enviada ao chamado.');
    const [url, , config] = noteCalls()[0] as [string, unknown, any];
    expect(url).toContain(`/tenants/company-k3g/conversations/${CONV}/ticket/note`);
    expect(config.headers['X-Omnira-Acting-As']).toBe('hub:hub-1');
  });
});
