import { beforeEach, describe, expect, it, vi } from 'vitest';
import { fireEvent, screen, waitFor, within } from '@testing-library/react';
import axios from 'axios';
import { TicketFollowupDialog } from '../components/TicketFollowupDialog';
import { TicketPanel } from '../components/TicketPanel';
import { renderAt, setSession } from './testUtils';

// "Adicionar ao chamado" (mensagens e arquivos). FIXTURE: todo HTTP é simulado (axios mockado); nada aqui prova o CRM real.
vi.mock('axios');

const CONV = 'c-1';
const LINKED = { local_ticket_id: 'lt-1', linked: true, provider: 'k3g', external_ticket_id: '28182', external_status: '1', external_status_label: 'Novo', sync_status: 'synced' };
const T0 = '2026-12-01T14:32:00Z';
const MESSAGES = [
  { id: 'm1', conversation_id: CONV, direction: 'inbound', body: 'Meu link caiu', status: 'received', created_at: T0, author_name: 'Maria' },
  { id: 'm2', conversation_id: CONV, direction: 'inbound', body: '', status: 'received', created_at: T0, message_type: 'image', media_status: 'clean', mime_type: 'image/png', size_bytes: 2048 },
  { id: 'm3', conversation_id: CONV, direction: 'inbound', body: '', status: 'received', created_at: T0, message_type: 'document', media_status: 'quarantined', mime_type: 'application/pdf', size_bytes: 100 },
  { id: 'm4', conversation_id: CONV, direction: 'outbound', body: 'Vamos verificar', status: 'sent', created_at: T0 },
];

const file = (id: string, state: string, extra: Record<string, unknown> = {}) => ({ id, position: 1, message_id: 'm2', name: `imagem-${id}.png`, mime: 'image/png', size_bytes: 2048, state, send_count: 1, ...extra });
const answer = (files: unknown[], extra: Record<string, unknown> = {}) => ({
  outcome: 'sent', attempt_id: 'att-1', external_ticket_id: '28182', followup_id: 'fu-1', private: true, message_count: 1, attachment_count: files.length, replayed: false, files, ...extra,
});

type Post = { status: number; data?: unknown } | 'network_error';
const calls = (suffix: string) => vi.mocked(axios.post).mock.calls.filter((c) => String(c[0]).endsWith(suffix));

// reconcile may be a list: one answer per call, the last one repeats (the automatic read first, then the person's decision)
function mockApi(handlers: { followup?: Post; retry?: Post; reconcile?: Post | Post[] }) {
  let reconcileCalls = 0;
  vi.mocked(axios.get).mockImplementation(async (url: string) => {
    if (url.endsWith('/ticket')) return { data: LINKED };
    if (url.endsWith('/messages')) return { data: { items: [...MESSAGES].reverse(), has_more: false } };
    return Promise.reject({ response: { status: 404 } });
  });
  vi.mocked(axios.post).mockImplementation(async (url: string) => {
    const rec = Array.isArray(handlers.reconcile) ? handlers.reconcile[Math.min(reconcileCalls, handlers.reconcile.length - 1)] : handlers.reconcile;
    if (url.endsWith('/reconcile')) reconcileCalls += 1;
    const pick = url.endsWith('/retry-files') ? handlers.retry : url.endsWith('/reconcile') ? rec : url.endsWith('/ticket/followup') ? handlers.followup : undefined;
    if (!pick) return Promise.reject({ response: { status: 404 } });
    if (pick === 'network_error') return Promise.reject({ message: 'Network Error' });
    if (pick.status === 200) return { data: pick.data };
    return Promise.reject({ response: { status: pick.status, data: pick.data } });
  });
}

async function openDialog() {
  fireEvent.click(await screen.findByRole('button', { name: 'Adicionar ao chamado (mensagens e arquivos)' }));
  return screen.findByTestId('followup-dialog');
}
const confirm = () => fireEvent.click(screen.getByRole('button', { name: 'Confirmar e enviar ao chamado' }));

describe('TicketPanel - Adicionar ao chamado (mensagens e arquivos)', () => {
  beforeEach(() => {
    vi.resetAllMocks();
    localStorage.clear();
    setSession();
  });

  it('opens with the linked ticket, internal by default, a template without phone, and a review summary', async () => {
    mockApi({});
    renderAt(<TicketPanel conversationId={CONV} />);
    const dlg = await openDialog();
    expect(within(dlg).getByText('28182')).toBeInTheDocument();
    expect((screen.getByLabelText('Interna (só a equipe)') as HTMLInputElement).checked).toBe(true);
    fireEvent.click(await screen.findByLabelText(/Meu link caiu/));
    const text = (screen.getByLabelText(/Texto do registro/) as HTMLTextAreaElement).value;
    expect(text).toContain('Maria: Meu link caiu');
    expect(text).not.toMatch(/\+?\d{10,}|@s\.whatsapp\.net/);
    expect(screen.getByTestId('followup-summary').textContent).toMatch(/interno.*1 mensagem\(ns\) citada\(s\).*0 arquivo\(s\).*Nada é enviado ao WhatsApp/);
    // nothing leaves until the person confirms
    expect(calls('/ticket/followup')).toHaveLength(0);
  });

  it('a file under verification cannot be selected; at most 10 files; public warns', async () => {
    mockApi({});
    renderAt(<TicketPanel conversationId={CONV} />);
    await openDialog();
    const blocked = (await screen.findByLabelText(/Documento \(application\/pdf\)/)) as HTMLInputElement;
    expect(blocked.disabled).toBe(true);
    expect(screen.getByText(/em verificação: não pode ser anexado/)).toBeInTheDocument();
    expect(screen.getByText('Arquivos para anexar (0/10)')).toBeInTheDocument();
    fireEvent.click(screen.getByLabelText('Pública'));
    expect(screen.getByText(/fica visível para o cliente no CRM/)).toBeInTheDocument();
  });

  it('sends once with the selection and an Idempotency-Key and shows each file as sent; a double click sends once', async () => {
    mockApi({ followup: { status: 200, data: answer([file('f1', 'confirmed', { external_attachment_id: 'a1' })]) } });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openDialog();
    fireEvent.click(await screen.findByLabelText(/Meu link caiu/));
    fireEvent.click(screen.getByLabelText(/Imagem \(image\/png\)/));
    const btn = screen.getByRole('button', { name: 'Confirmar e enviar ao chamado' });
    fireEvent.click(btn);
    fireEvent.click(btn);
    const result = await screen.findByTestId('followup-result');
    expect(within(result).getByText('Enviado')).toBeInTheDocument();
    expect(within(result).getByText(/Registro interno criado no chamado/)).toBeInTheDocument();
    expect(calls('/ticket/followup')).toHaveLength(1);
    const [url, body, config] = calls('/ticket/followup')[0] as [string, any, any];
    expect(url).toContain(`/conversations/${CONV}/ticket/followup`);
    expect(body).toMatchObject({ private: true, message_ids: ['m1'], attachment_ids: ['m2'] });
    expect(body.content).toContain('Meu link caiu');
    expect(config.headers['Idempotency-Key']).toBeTruthy();
    // never anything to WhatsApp
    expect(vi.mocked(axios.post).mock.calls.every((c) => !String(c[0]).includes('/messages'))).toBe(true);
  });

  it('shows a partial failure per file and "Tentar de novo" sends ONLY the failed files to the same follow-up', async () => {
    mockApi({
      followup: { status: 200, data: answer([file('f1', 'confirmed'), file('f2', 'rejected', { failure_code: 'ATTACHMENT_FAILED' }), file('f3', 'not_associated', { failure_code: 'EVENT_ID_NULL' })]) },
      retry: { status: 200, data: answer([file('f1', 'confirmed'), file('f2', 'confirmed', { send_count: 2 }), file('f3', 'confirmed', { send_count: 2 })]) },
    });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openDialog();
    fireEvent.click(await screen.findByLabelText(/Imagem \(image\/png\)/));
    confirm();
    const result = await screen.findByTestId('followup-result');
    expect(within(result).getByText(/Rejeitado — o CRM não aceitou este arquivo/)).toBeInTheDocument();
    expect(within(result).getByText(/Não associado — o CRM não associou o arquivo ao registro/)).toBeInTheDocument();
    fireEvent.click(within(result).getByRole('button', { name: /Tentar de novo estes arquivos \(2\)/ }));
    await waitFor(() => expect(calls('/retry-files')).toHaveLength(1));
    const [url, body] = calls('/retry-files')[0] as [string, any];
    expect(url).toContain('/ticket/followup/att-1/retry-files');
    expect(body).toEqual({ file_ids: ['f2', 'f3'] });
    await waitFor(() => expect(within(screen.getByTestId('followup-result')).getAllByText(/Enviado/).length).toBe(3));
    expect(calls('/ticket/followup')).toHaveLength(1); // no second follow-up
  });

  it('an uncertain file is "Pendente de reconciliação", is never sent again by itself, and "Conferir no CRM" records the person\'s decision', async () => {
    mockApi({
      followup: { status: 200, data: answer([file('f1', 'uncertain', { failure_code: 'TRANSPORT_ERROR' })]) },
      reconcile: [
        { status: 200, data: answer([file('f1', 'uncertain', { failure_code: 'TRANSPORT_ERROR' })], { read: { scope: 'files', result: 'unreadable', reason: 'PROVIDER_UNAVAILABLE', truncated: false, candidates: 0, files: [] } }) },
        { status: 200, data: answer([file('f1', 'rejected', { failure_code: 'MANUAL_NOT_FOUND' })]) },
      ],
    });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openDialog();
    fireEvent.click(await screen.findByLabelText(/Imagem \(image\/png\)/));
    confirm();
    const result = await screen.findByTestId('followup-result');
    expect(within(result).getByText(/Pendente de reconciliação/, { selector: 'span' })).toBeInTheDocument();
    expect(within(result).queryByRole('button', { name: /Tentar de novo/ })).toBeNull(); // not offered for an uncertain file
    fireEvent.click(within(result).getByRole('button', { name: 'Conferir no CRM' }));
    // the CRM is read FIRST, with no decision of the person
    await waitFor(() => expect(calls('/reconcile')).toHaveLength(1));
    expect((calls('/reconcile')[0] as [string, any])[1]).toEqual({ decision: 'auto' });
    expect(await within(result).findByTestId('read-verdict')).toHaveTextContent(/Não foi possível ler o chamado no CRM: o CRM não respondeu/);
    // the read settled nothing: the person's own decision is still there
    fireEvent.click(await within(result).findByRole('button', { name: 'Não estão no CRM' }));
    await waitFor(() => expect(calls('/reconcile')).toHaveLength(2));
    expect((calls('/reconcile')[1] as [string, any])[1]).toEqual({ scope: 'files', decision: 'missing', file_ids: ['f1'] });
    // now it is a rejected file the person may send again
    expect(await within(screen.getByTestId('followup-result')).findByRole('button', { name: /Tentar de novo estes arquivos \(1\)/ })).toBeInTheDocument();
    expect(calls('/retry-files')).toHaveLength(0);
  });

  it('a follow-up that timed out is uncertain: files not sent, no automatic resend, a new attempt is an explicit click with a new key', async () => {
    mockApi({ followup: 'network_error' });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openDialog();
    fireEvent.click(await screen.findByLabelText(/Meu link caiu/));
    confirm();
    const result = await screen.findByTestId('followup-result');
    expect(within(result).getByText(/Não foi possível confirmar se o registro chegou/)).toBeInTheDocument();
    expect(calls('/ticket/followup')).toHaveLength(1);
    const firstKey = (calls('/ticket/followup')[0] as [string, any, any])[2].headers['Idempotency-Key'];
    fireEvent.click(within(result).getByRole('button', { name: 'Já conferi, enviar de novo' }));
    confirm();
    await waitFor(() => expect(calls('/ticket/followup')).toHaveLength(2));
    expect((calls('/ticket/followup')[1] as [string, any, any])[2].headers['Idempotency-Key']).not.toBe(firstKey);
  });

  it('a 409 uncertain answer carries the attempt: "Não está no CRM" is recorded, then a new attempt may be started', async () => {
    mockApi({
      followup: { status: 409, data: answer([file('f1', 'rejected', { failure_code: 'NOT_SENT' })], { outcome: 'outcome_unknown', code: 'NOTE_OUTCOME_UNCERTAIN', followup_id: undefined }) },
      reconcile: [
        { status: 200, data: answer([file('f1', 'rejected', { failure_code: 'NOT_SENT' })], { outcome: 'outcome_unknown', followup_id: undefined, read: { scope: 'followup', result: 'not_found', reason: 'CONTENT_NOT_VERIFIED_VERBATIM', truncated: false, candidates: 0, files: [] } }) },
        { status: 200, data: answer([file('f1', 'rejected', { failure_code: 'NOT_SENT' })], { followup_id: undefined, manual_resolution: 'missing' }) },
      ],
    });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openDialog();
    fireEvent.click(await screen.findByLabelText(/Imagem \(image\/png\)/));
    confirm();
    const result = await screen.findByTestId('followup-result');
    expect(within(result).queryByRole('button', { name: /Tentar de novo/ })).toBeNull(); // no follow-up id: nothing to attach files to
    fireEvent.click(within(result).getByRole('button', { name: 'Conferir no CRM' }));
    // "not found" is only a hint (it compares the exact text): it says so and the person still confirms; sending again is not offered yet
    expect(await within(result).findByTestId('read-verdict')).toHaveTextContent(/Não encontrei este registro no chamado do CRM.*só vale se o CRM guarda o texto como foi enviado.*pendente de reconciliação/);
    expect(within(result).queryByRole('button', { name: 'Já conferi, enviar de novo' })).toBeNull();
    fireEvent.click(within(result).getByRole('button', { name: 'Não está no CRM' }));
    await waitFor(() => expect(calls('/reconcile')).toHaveLength(2));
    expect((calls('/reconcile')[0] as [string, any])[1]).toEqual({ decision: 'auto' });
    expect((calls('/reconcile')[1] as [string, any])[1]).toEqual({ scope: 'followup', decision: 'missing' });
    expect(await screen.findByRole('button', { name: 'Já conferi, enviar de novo' })).toBeInTheDocument();
  });

  it('a refused file keeps the dialog open with the reason and sends nothing', async () => {
    mockApi({ followup: { status: 422, data: { code: 'ATTACHMENT_REFUSED', message_id: 'm2', reason: 'type_not_allowed' } } });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openDialog();
    fireEvent.click(await screen.findByLabelText(/Imagem \(image\/png\)/));
    fireEvent.change(screen.getByLabelText(/Texto do registro/), { target: { value: 'texto' } });
    confirm();
    expect(await screen.findByText(/este tipo de arquivo não é aceito. Nada foi enviado/)).toBeInTheDocument();
    expect(screen.queryByTestId('followup-result')).toBeNull();
  });

  it('the read finds a follow-up that only LOOKS like ours: "Parece que é o seu (provável)", nothing becomes "Enviado" until the person clicks "Confirmo que é este"', async () => {
    const lost = (extra: Record<string, unknown> = {}) =>
      answer([file('f1', 'rejected', { failure_code: 'NOT_SENT' })], { outcome: 'outcome_unknown', followup_id: undefined, ...extra });
    mockApi({
      followup: { status: 409, data: lost({ code: 'NOTE_OUTCOME_UNCERTAIN' }) },
      reconcile: [
        {
          status: 200,
          data: lost({
            pending_reconciliation: { verdict: 'probable_match', reason: 'CONTENT_FINGERPRINT_MATCH', candidate_id: 'fu-77', candidate_at: '2026-12-09T14:31:00Z', candidate_chars: 132 },
            read: { scope: 'followup', result: 'probable_match', reason: 'CONTENT_FINGERPRINT_MATCH', truncated: false, candidates: 1, candidate: { id: 'fu-77', at: '2026-12-09T14:31:00Z', chars: 132 }, files: [] },
          }),
        },
        { status: 200, data: answer([file('f1', 'rejected', { failure_code: 'NOT_SENT' })], { followup_id: 'fu-77', manual_resolution: 'exists' }) },
      ],
    });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openDialog();
    fireEvent.click(await screen.findByLabelText(/Imagem \(image\/png\)/));
    confirm();
    const result = await screen.findByTestId('followup-result');
    fireEvent.click(within(result).getByRole('button', { name: 'Conferir no CRM' }));
    const card = await screen.findByTestId('probable-match');
    expect(card).toHaveTextContent(/Parece que este item do CRM é o seu \(provável, não comprovado\)/);
    expect(card).toHaveTextContent(/texto de 132 caracteres/);
    // nothing is confirmed by the resemblance: still pending, the CRM item was NOT adopted, nothing was sent
    expect(within(screen.getByTestId('followup-result')).getByText('Pendente de reconciliação (resultado incerto)')).toBeInTheDocument();
    expect(screen.queryByText(/Registro interno criado no chamado/)).toBeNull();
    expect(calls('/retry-files')).toHaveLength(0);
    expect(calls('/ticket/followup')).toHaveLength(1);
    expect(calls('/reconcile')).toHaveLength(1); // only the automatic read so far
    // the explicit decision of the person
    fireEvent.click(within(card).getByRole('button', { name: 'Confirmo que é este' }));
    await waitFor(() => expect(calls('/reconcile')).toHaveLength(2));
    expect((calls('/reconcile')[1] as [string, any])[1]).toEqual({ scope: 'followup', decision: 'candidate', candidate_id: 'fu-77' });
    expect(await within(screen.getByTestId('followup-result')).findByText(/Registro interno criado no chamado/)).toBeInTheDocument();
    expect(screen.getByTestId('followup-result')).toHaveTextContent(/Você confirmou que é o item do CRM: nada foi enviado de novo/);
    expect(calls('/ticket/followup')).toHaveLength(1);
    // the files were never sent (there was no id): now that there is one, only an explicit click sends them, to that follow-up
    expect(calls('/retry-files')).toHaveLength(0);
    expect(within(screen.getByTestId('followup-result')).getByRole('button', { name: /Tentar de novo estes arquivos \(1\)/ })).toBeInTheDocument();
  });

  it('a candidate that is no longer the current one is refused by the server: a notice, nothing is confirmed', async () => {
    mockApi({
      followup: {
        status: 409,
        data: answer([file('f1', 'rejected', { failure_code: 'NOT_SENT' })], {
          outcome: 'outcome_unknown', code: 'NOTE_OUTCOME_UNCERTAIN', followup_id: undefined,
          pending_reconciliation: { verdict: 'probable_match', candidate_id: 'fu-77', candidate_chars: 10 },
        }),
      },
      reconcile: { status: 409, data: { code: 'CANDIDATE_NOT_CURRENT' } },
    });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openDialog();
    fireEvent.click(await screen.findByLabelText(/Imagem \(image\/png\)/));
    confirm();
    const card = await screen.findByTestId('probable-match'); // kept by the server: it is there after a reload too
    fireEvent.click(within(card).getByRole('button', { name: 'Confirmo que é este' }));
    expect(await screen.findByText(/não é mais o candidato atual/)).toBeInTheDocument();
    expect(screen.queryByText(/Registro interno criado no chamado/)).toBeNull();
  });

  it('files found only by NAME are "provável" and stay pending; the absent one stays pending too (never rejected by the read); the person confirms explicitly', async () => {
    const pend = (f1: unknown, f2: unknown, extra: Record<string, unknown> = {}) => answer([f1, f2], extra);
    const u1 = file('f1', 'uncertain', { failure_code: 'TRANSPORT_ERROR', read_verdict: 'probable_match', read_reason: 'NAME_MATCH', candidate_id: 'att-1' });
    const u2 = file('f2', 'uncertain', { failure_code: 'TRANSPORT_ERROR', read_verdict: 'not_found' });
    mockApi({
      followup: { status: 200, data: answer([file('f1', 'uncertain', { failure_code: 'TRANSPORT_ERROR' }), file('f2', 'uncertain', { failure_code: 'TRANSPORT_ERROR' })]) },
      reconcile: [
        {
          status: 200,
          data: pend(u1, u2, {
            read: { scope: 'files', result: 'probable_match', truncated: false, candidates: 1, files: [{ id: 'f1', result: 'probable_match', match: 'name', candidate_id: 'att-1' }, { id: 'f2', result: 'not_found' }] },
          }),
        },
        { status: 200, data: pend(file('f1', 'confirmed', { manual_resolution: 'exists' }), u2) },
      ],
    });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openDialog();
    fireEvent.click(await screen.findByLabelText(/Imagem \(image\/png\)/));
    confirm();
    const result = await screen.findByTestId('followup-result');
    fireEvent.click(within(result).getByRole('button', { name: 'Conferir no CRM' }));
    expect(await screen.findByTestId('read-verdict')).toHaveTextContent(/Parece que há arquivos do CRM que são os seus \(provável, não comprovado/);
    expect(screen.getByText(/provável: só o nome confere, não comprovado/)).toBeInTheDocument();
    expect(screen.getByText(/não apareceu no CRM/)).toBeInTheDocument();
    expect(screen.queryByText(/Rejeitado/)).toBeNull(); // the read rejects nothing
    // nothing was sent by the read; the uncertain files are not offered for sending
    expect(calls('/retry-files')).toHaveLength(0);
    expect(screen.queryByRole('button', { name: /Tentar de novo/ })).toBeNull();
    const card = screen.getByTestId('probable-files');
    expect(card).toHaveTextContent(/Parece que este arquivo do CRM é o seu \(provável, não comprovado\)/);
    fireEvent.click(within(card).getByRole('button', { name: 'Confirmo que é este' }));
    await waitFor(() => expect(calls('/reconcile')).toHaveLength(2));
    expect((calls('/reconcile')[1] as [string, any])[1]).toEqual({ scope: 'files', decision: 'candidate', file_candidates: { f1: 'att-1' } });
    expect(await screen.findByText(/Enviado \(confirmado por você\)/)).toBeInTheDocument();
    expect(calls('/ticket/followup')).toHaveLength(1);
    expect(calls('/retry-files')).toHaveLength(0);
  });

  it('a file found by name without an id of its own is probable but cannot be confirmed as a candidate: only the manual decision is offered', async () => {
    mockApi({
      followup: { status: 200, data: answer([file('f1', 'uncertain', { failure_code: 'TRANSPORT_ERROR' })]) },
      reconcile: {
        status: 200,
        data: answer([file('f1', 'uncertain', { failure_code: 'TRANSPORT_ERROR', read_verdict: 'probable_match', read_reason: 'NAME_MATCH_NO_ID' })], {
          read: { scope: 'files', result: 'probable_match', truncated: false, candidates: 1, files: [{ id: 'f1', result: 'probable_match', match: 'name' }] },
        }),
      },
    });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openDialog();
    fireEvent.click(await screen.findByLabelText(/Imagem \(image\/png\)/));
    confirm();
    fireEvent.click(within(await screen.findByTestId('followup-result')).getByRole('button', { name: 'Conferir no CRM' }));
    expect(await screen.findByText(/provável: só o nome confere/)).toBeInTheDocument();
    expect(screen.queryByTestId('probable-files')).toBeNull();
    expect(screen.getByRole('button', { name: 'Estão no CRM' })).toBeInTheDocument(); // the manual decision is still offered
    expect(screen.queryByRole('button', { name: /Tentar de novo/ })).toBeNull();
  });

  it('when the read itself fails (no HTTP answer) nothing is concluded: a notice, and the person\'s decision is still there', async () => {
    mockApi({
      followup: { status: 200, data: answer([file('f1', 'uncertain', { failure_code: 'TRANSPORT_ERROR' })]) },
      reconcile: 'network_error',
    });
    renderAt(<TicketPanel conversationId={CONV} />);
    await openDialog();
    fireEvent.click(await screen.findByLabelText(/Imagem \(image\/png\)/));
    confirm();
    fireEvent.click(within(await screen.findByTestId('followup-result')).getByRole('button', { name: 'Conferir no CRM' }));
    expect(await screen.findByText(/Não foi possível concluir agora/)).toBeInTheDocument();
    expect(await screen.findByRole('button', { name: 'Estão no CRM' })).toBeInTheDocument();
    expect(calls('/ticket/followup')).toHaveLength(1);
    expect(calls('/retry-files')).toHaveLength(0);
  });

  it('for the ticket of an occurrence, the sending, the retry and the reading all name the occurrence', async () => {
    mockApi({
      followup: { status: 200, data: answer([file('f1', 'rejected')]) },
      retry: { status: 200, data: answer([file('f1', 'uncertain')]) },
      reconcile: { status: 200, data: answer([file('f1', 'confirmed')]) },
    });
    renderAt(<TicketFollowupDialog open onClose={() => {}} conversationId={CONV} externalTicketId="28182" serviceCaseId="k-1" />);
    fireEvent.click(await screen.findByLabelText(/Meu link caiu/));
    fireEvent.click(screen.getByLabelText(/Imagem \(image\/png\)/));
    confirm();
    fireEvent.click(await screen.findByRole('button', { name: /Tentar de novo estes arquivos/ }));
    fireEvent.click(await screen.findByRole('button', { name: 'Conferir no CRM' }));
    await waitFor(() => expect(calls('/reconcile')).toHaveLength(1));
    for (const suffix of ['/ticket/followup', '/retry-files', '/reconcile']) expect(calls(suffix)[0][1]).toMatchObject({ service_case_id: 'k-1' });
  });
});
