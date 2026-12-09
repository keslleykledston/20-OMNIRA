import { describe, it, expect } from 'vitest';
import { render, screen } from '@testing-library/react';
import MessageBubble from '../components/inbox/MessageBubble';
import { MessageItem } from '../types/api';

// PILOT.4A2: 'uncertain' must be visually and textually distinct from
// 'failed' — OMNIRA cannot prove the provider rejected the message, so it
// must never say "failed" for this status.
function outboundMessage(status: MessageItem['status']): MessageItem {
  return {
    id: 'msg-1',
    conversation_id: 'conv-1',
    body: 'oi',
    direction: 'outbound',
    status,
    created_at: new Date().toISOString(),
  };
}

describe('MessageBubble', () => {
  it('shows a distinct affordance for uncertain, not the failed treatment', () => {
    render(<MessageBubble message={outboundMessage('uncertain')} />);
    const status = screen.getByTitle('A entrega não pôde ser confirmada');
    expect(status).toBeInTheDocument();
    expect(status.textContent).toBe('?');
    expect(status.textContent).not.toBe('⚠');
    expect(status.className).not.toContain('text-status-danger');
  });

  it('still renders failed with its own distinct treatment', () => {
    render(<MessageBubble message={outboundMessage('failed')} />);
    const bubble = document.querySelector('.text-status-danger');
    expect(bubble).not.toBeNull();
    expect(bubble?.textContent).toBe('⚠');
    expect(bubble?.getAttribute('title')).toBeFalsy();
  });

  it('still renders sent unaffected', () => {
    render(<MessageBubble message={outboundMessage('sent')} />);
    expect(screen.getByText('✓')).toBeInTheDocument();
  });
});

describe('MessageBubble — who sent it', () => {
  it('marks automation apart from a person', () => {
    const { rerender } = render(<MessageBubble message={{ ...outboundMessage('sent'), sender_kind: 'automation' }} sender="Automação" />);
    expect(screen.getByText('Automação')).toHaveClass('text-accent-primary');
    rerender(<MessageBubble message={{ ...outboundMessage('sent'), sender_kind: 'agent' }} sender="Equipe" />);
    expect(screen.getByText('Equipe')).not.toHaveClass('text-accent-primary');
  });
});

describe('MessageBubble — failed delivery', () => {
  it('says why a message was not delivered when the provider gave a reason', () => {
    render(<MessageBubble message={{ id: 'm', conversation_id: 'c', direction: 'outbound', status: 'failed', body: 'oi', created_at: '2026-10-07T06:43:00Z', failure_reason: 'provider:131026: Message undeliverable' }} />)
    expect(screen.getByRole('status')).toHaveTextContent('Não foi entregue: Mensagem não entregável')
  })

  it('keeps the failure notice clear of the absolute-positioned time (it must not run under it)', () => {
    render(<MessageBubble message={{ id: 'm', conversation_id: 'c', direction: 'outbound', status: 'failed', body: 'oi', created_at: '2026-10-07T06:43:00Z', failure_reason: 'recipient_not_allowlisted' } as never} />)
    expect(screen.getByRole('status').className).toMatch(/\bpr-14\b/)
  })
})

describe('explainFailure', () => {
  it('explains the payment problem in Portuguese and keeps the code; unknown codes keep the provider title', async () => {
    const { explainFailure } = await import('../lib/providerErrors')
    expect(explainFailure('provider:131042: Business eligibility payment issue')).toEqual({
      code: '131042',
      text: expect.stringContaining('forma de pagamento'),
    })
    expect(explainFailure('provider:139999: Something new')).toEqual({ code: '139999', text: 'Recusada pela Meta: Something new.' })
    expect(explainFailure('rejected')?.text).toBe('A Meta recusou a mensagem.')
    expect(explainFailure('')).toBeNull()
  })
})

// Audit "Perdas silenciosas": content without text or media is shown with what it is, never as bare text the agent could
// mistake for something the customer typed. The body is plain text from the server; only the map link becomes a link.
describe('MessageBubble — location, contact, poll, unsupported', () => {
  const inbound = (message_type: string, body: string): MessageItem => ({
    id: 'm-' + message_type, conversation_id: 'c', direction: 'inbound', status: 'received', created_at: '2026-12-08T10:00:00Z', message_type, body,
  })

  it('labels a location and links only the map URL', () => {
    const body = 'MASP\nAv. Paulista, 1578\n-23.561414,-46.655881\nhttps://www.google.com/maps/search/?api=1&query=-23.561414%2C-46.655881'
    render(<MessageBubble message={inbound('location', body)} />)
    expect(screen.getByText('O cliente enviou uma localização')).toBeInTheDocument()
    const link = screen.getByRole('link', { name: 'Abrir no mapa' })
    expect(link).toHaveAttribute('href', 'https://www.google.com/maps/search/?api=1&query=-23.561414%2C-46.655881')
    expect(link).toHaveAttribute('target', '_blank')
    expect(link).toHaveAttribute('rel', expect.stringContaining('noopener'))
    expect(screen.getByText(/Av\. Paulista, 1578/)).toBeInTheDocument()
  })

  it('never links a location line that is not the map URL it expects', () => {
    render(<MessageBubble message={inbound('location', 'Loja\njavascript:alert(1)\nhttps://evil.example/maps')} />)
    expect(screen.queryByRole('link')).toBeNull()
  })

  it('labels a shared contact, a poll and the unsupported placeholder', () => {
    const { rerender } = render(<MessageBubble message={inbound('contact', 'Maria Silva\nTelefone: +55 92 99111-0000')} />)
    expect(screen.getByText('O cliente enviou um contato')).toBeInTheDocument()
    expect(screen.getByText(/Telefone: \+55 92 99111-0000/)).toBeInTheDocument()
    rerender(<MessageBubble message={inbound('poll', 'Qual o melhor horário?\n• Manhã\n• Tarde')} />)
    expect(screen.getByText('O cliente enviou uma enquete')).toBeInTheDocument()
    rerender(<MessageBubble message={inbound('unsupported', 'O cliente enviou um conteúdo não suportado — veja no celular.')} />)
    expect(screen.getByRole('note')).toHaveTextContent('veja no celular')
  })

  it('a plain text message has no such label', () => {
    render(<MessageBubble message={inbound('text', 'oi')} />)
    expect(screen.queryByText(/O cliente enviou/)).toBeNull()
  })
})
