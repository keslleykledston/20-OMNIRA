import { useState } from 'react';
import type { CopilotBlock, CopilotTicketBlock } from '../../lib/copilot';

const record = (value: unknown): value is Record<string, unknown> => typeof value === 'object' && value !== null && !Array.isArray(value);
const string = (value: unknown): value is string => typeof value === 'string';
const ticket = (value: unknown): value is CopilotTicketBlock => record(value) && string(value.external_id) && string(value.number) && string(value.title) && string(value.status_label) && (value.company === undefined || string(value.company));
const trustLabel = (trust: string) => ({ proven: 'Comprovado', reported: 'Relatado', inference: 'Inferência', suggestion: 'Sugestão', unavailable: 'Indisponível' }[trust] ?? 'Contexto informado');
const mediaLabel = (kind: string) => ({ image: 'imagem', audio: 'áudio', document: 'documento', video: 'vídeo' }[kind] ?? 'mídia');
const uncertaintyLabel = (value: string) => ({ none: 'Sem incerteza indicada', partial: 'Análise parcial', insufficient: 'Informações insuficientes' }[value] ?? 'Incerteza indicada');
export function isCopilotBlock(value: unknown): value is CopilotBlock {
  if (!record(value) || !string(value.type)) return false;
  switch (value.type) {
    case 'summary': return string(value.text) && (value.title === undefined || string(value.title));
    case 'ticket': return ticket(value);
    case 'ticket_list': return Array.isArray(value.items) && value.items.every(ticket);
    case 'evidence': return string(value.label) && (value.quote === undefined || string(value.quote)) && string(value.trust) && record(value.source) && ['message', 'ticket', 'media', 'summary'].includes(String(value.source.kind)) && string(value.source.ref);
    case 'pending': return string(value.text) && string(value.status);
    case 'suggestion': return string(value.text) && (value.purpose === undefined || string(value.purpose));
    case 'media_analysis': return ['image', 'audio', 'document', 'video'].includes(String(value.kind)) && string(value.summary) && string(value.uncertainty) && (value.media_id === undefined || string(value.media_id)) && (value.transcript === undefined || string(value.transcript));
    default: return false;
  }
}

interface Props {
  blocks: unknown;
  onNavigateToMessage?: (messageId: string) => void;
  onOpenTicket?: (ticketId: string) => void;
  onCopySuggestion?: (text: string) => void;
}

export default function StructuredBlocks({ blocks, onNavigateToMessage, onOpenTicket, onCopySuggestion }: Props) {
  const [editing, setEditing] = useState<number | null>(null);
  const [editedText, setEditedText] = useState('');
  if (!Array.isArray(blocks)) return null;
  return <div className="space-y-2">{blocks.filter(isCopilotBlock).map((block, index) => {
    const key = `${block.type}-${index}`;
    if (block.type === 'summary') return <section key={key} className="rounded-control bg-surface-muted p-2"><h4 className="text-xs font-semibold text-text-primary">{block.title || 'Resumo'}</h4><p className="mt-1 whitespace-pre-wrap text-sm text-text-secondary">{block.text}</p></section>;
    if (block.type === 'ticket') return <button key={key} type="button" onClick={() => onOpenTicket?.(block.external_id)} className="block w-full rounded-control bg-surface-muted p-2 text-left"><span className="text-sm font-medium text-text-primary">Chamado #{block.number}: {block.title}</span><span className="block text-xs text-text-secondary">{block.status_label}{block.company ? ` · ${block.company}` : ''}</span></button>;
    if (block.type === 'ticket_list') return <ul key={key} className="space-y-1">{block.items.map((item) => <li key={item.external_id}><button type="button" onClick={() => onOpenTicket?.(item.external_id)} className="w-full rounded-control bg-surface-muted p-2 text-left text-sm text-text-primary">#{item.number} · {item.title}<span className="block text-xs text-text-secondary">{item.status_label}</span></button></li>)}</ul>;
    if (block.type === 'evidence') return <button key={key} type="button" onClick={() => block.source.kind === 'message' ? onNavigateToMessage?.(block.source.ref) : block.source.kind === 'ticket' ? onOpenTicket?.(block.source.ref) : undefined} className="rounded-full bg-surface-muted px-2 py-1 text-xs text-text-secondary">{block.label} · {trustLabel(block.trust)}{block.quote ? `: ${block.quote}` : ''}</button>;
    if (block.type === 'pending') return <p key={key} className="rounded-control bg-surface-muted p-2 text-sm text-text-secondary">{block.text} · {block.status}</p>;
    if (block.type === 'suggestion') return <section key={key} className="rounded-control bg-accent-primary-soft p-2"><p className="whitespace-pre-wrap text-sm text-text-primary">{block.text}</p>{block.purpose && <p className="mt-1 text-xs text-text-secondary">{block.purpose}</p>}{editing === index && <label className="mt-2 block text-xs text-text-secondary">Editar resposta<textarea autoFocus value={editedText} onChange={(event) => setEditedText(event.target.value)} rows={3} className="mt-1 w-full rounded-control border border-border-subtle bg-surface p-2 text-sm text-text-primary" /></label>}<div className="mt-2 flex gap-2"><button type="button" onClick={() => onCopySuggestion?.(block.text)} className="rounded-control bg-accent-primary px-2 py-1 text-xs font-medium text-on-accent">Copiar para o compositor</button>{editing === index ? <button type="button" onClick={() => { onCopySuggestion?.(editedText); setEditing(null); }} className="rounded-control bg-surface px-2 py-1 text-xs text-text-primary">Usar edição</button> : <button type="button" onClick={() => { setEditedText(block.text); setEditing(index); }} className="rounded-control bg-surface px-2 py-1 text-xs text-text-primary">Editar antes</button>}</div></section>;
    return <section key={key} className="rounded-control bg-surface-muted p-2"><p className="text-sm font-medium text-text-primary">Análise de {mediaLabel(block.kind)}: {block.summary}</p>{block.transcript && <p className="mt-1 whitespace-pre-wrap text-sm text-text-secondary">{block.transcript}</p>}<p className="mt-1 text-xs text-text-secondary">{uncertaintyLabel(block.uncertainty)}</p></section>;
  })}</div>;
}
