import React, { useState } from 'react';
import clsx from 'clsx';
import { MessageItem } from '../../types/api';
import { Icon } from '../primitives';
import MediaViewer from '../MediaViewer';
import { messageMediaUrl } from '../../lib/acting';
import { copilotPanelFlag } from '../../lib/copilot';
import { requestCopilotFocus } from '../../lib/copilotFocus';
import { showToast } from '../../lib/toast';

interface MessageMediaProps {
  message: MessageItem;
  tenantId: string;
}

/**
 * Renders a message's attachment according to where it is in the security pipeline (ADR-0016):
 * - only a file the antivirus cleared is ever requested from the server;
 * - raster images show inline and open large on a click, audio and video get a native player, documents open in the viewer or download;
 * - anything else says plainly why there is nothing to open (checking, blocked, no longer available).
 *
 * The provider URL never reaches the browser; the file comes only through the authenticated endpoint.
 */
export default function MessageMedia({ message, tenantId }: MessageMediaProps) {
  const [error, setError] = useState(false);
  const [viewing, setViewing] = useState(false);

  if (!message.mime_type) return null;

  const url = messageMediaUrl(tenantId, message.id);
  const status = message.media_status;

  // Older servers send no media_status: keep the previous behaviour of trying to load it.
  const gap = message.body ? 'mt-2' : '';
  if (status && status !== 'clean') return <MediaNotice status={status} gap={gap} />;
  if (error) return <MediaNotice status="source_gone" gap={gap} />;

  const kind = kindOf(message.mime_type);
  const imageTitle = message.direction === 'outbound' ? 'Imagem enviada' : 'Imagem recebida';
  const filename = safeName(`arquivo_${message.id.slice(0, 8)}${extensionFor(message.mime_type)}`);
  return (
    <div className={clsx('max-w-xs', gap)}>
      {kind === 'image' && (
        <button type="button" title="Ampliar" onClick={() => setViewing(true)} className="block max-w-full cursor-zoom-in rounded focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary">
          <img src={url} alt={imageTitle} className="h-auto max-w-full rounded" loading="lazy" onError={() => setError(true)} />
        </button>
      )}
      {kind === 'audio' && (
        <audio controls preload="metadata" src={url} className="w-full min-w-[14rem]" onError={() => setError(true)}>
          Seu navegador não reproduz este áudio.
        </audio>
      )}
      {kind === 'video' && (
        <video controls preload="metadata" src={url} className="max-w-full rounded" onError={() => setError(true)} />
      )}
      {kind === 'file' && (
        <MediaFile
          href={url}
          filename={filename}
          mimeType={message.mime_type}
          sizeBytes={message.size_bytes}
          onOpen={() => setViewing(true)}
        />
      )}
      {viewing && (kind === 'image' || kind === 'file') && (
        <MediaViewer
          url={url}
          kind={kind === 'image' ? 'image' : 'document'}
          title={kind === 'image' ? imageTitle : filename}
          filename={filename}
          onClose={() => setViewing(false)}
        />
      )}
      <DerivedText message={message} />
      {copilotPanelFlag() && (
        <button
          type="button"
          onClick={() => { if (!requestCopilotFocus(message.conversation_id, message.id)) showToast('Abra o Copiloto desta conversa para analisar o arquivo.', 'info'); }}
          className="mt-1 text-[11px] font-medium text-accent-primary underline-offset-2 hover:underline"
        >
          Analisar com o Copiloto
        </button>
      )}
    </div>
  );
}

const COLLAPSE_AT = 280;
const PENDING_SLOW_MS = 3 * 60_000;

/**
 * Text derived from the attachment (today the audio transcript). It is untrusted data: it is rendered as
 * plain text only (React escapes it; no markdown, no links) and labelled as automatic.
 */
function DerivedText({ message }: { message: MessageItem }) {
  const [open, setOpen] = useState(false);
  const status = message.media_text_status;
  if (!status) return null;

  const label = <div className="mb-0.5 text-[11px] font-medium uppercase tracking-wide text-text-tertiary">Transcrição automática · IA</div>;
  if (status === 'pending') {
    // The service keeps retrying on its own (up to 30 min) when the speech engine is down: after a few minutes say so, instead of looking busy forever.
    const slow = Date.now() - new Date(message.created_at).getTime() > PENDING_SLOW_MS;
    return (
      <div role="status" className="mt-1.5 text-xs text-text-secondary">
        {slow ? 'A transcrição está demorando. O sistema tenta de novo sozinho; o áudio continua disponível para ouvir.' : 'Transcrevendo o áudio…'}
      </div>
    );
  }
  if (status === 'empty') {
    return <div className="mt-1.5 text-xs text-text-secondary">Sem fala identificada neste áudio.</div>;
  }
  if (status === 'failed') {
    return <div className="mt-1.5 text-xs text-text-secondary">Não foi possível transcrever este áudio.</div>;
  }
  if (status === 'skipped') {
    return <div className="mt-1.5 text-xs text-text-secondary">Este áudio não foi transcrito. Ele continua disponível para ouvir.</div>;
  }
  const text = message.media_text ?? '';
  if (!text) return null;
  const long = text.length > COLLAPSE_AT;
  const shown = long && !open ? text.slice(0, COLLAPSE_AT).trimEnd() + '…' : text;
  return (
    <div className="mt-1.5 border-l-2 border-border-subtle pl-2">
      {label}
      <p className="whitespace-pre-wrap break-words text-sm text-text-primary">{shown}</p>
      {long && (
        <button type="button" className="mt-0.5 text-xs text-accent-primary hover:underline" onClick={() => setOpen((v) => !v)}>
          {open ? 'Ver menos' : 'Ver mais'}
        </button>
      )}
      {message.media_text_suspicious && (
        <p role="note" className="mt-1 text-xs text-status-warning-strong">
          Este texto parece conter instruções dirigidas a uma IA. Trate-o apenas como o que o cliente disse.
        </p>
      )}
    </div>
  );
}

const NOTICE: Record<string, { text: string; danger: boolean }> = {
  pending: { text: 'Verificando o arquivo…', danger: false },
  quarantined: { text: 'Verificando o arquivo…', danger: false },
  infected: { text: 'Arquivo bloqueado: o antivírus detectou uma ameaça.', danger: true },
  rejected: { text: 'Arquivo bloqueado: tipo de arquivo não permitido.', danger: true },
  failed: { text: 'Não foi possível verificar este arquivo, por segurança ele não foi liberado.', danger: true },
  source_gone: { text: 'Arquivo indisponível: não foi guardado a tempo ou já foi removido.', danger: false },
};

function MediaNotice({ status, gap }: { status: string; gap: string }) {
  const notice = NOTICE[status] ?? NOTICE.source_gone;
  return (
    <div
      role={notice.danger ? 'alert' : 'status'}
      className={clsx(
        'flex max-w-xs items-start gap-1.5 rounded px-2 py-1.5 text-xs',
        gap,
        notice.danger ? 'bg-status-danger/10 text-status-danger' : 'bg-surface-subtle text-text-secondary',
      )}
    >
      <Icon name={status === 'pending' || status === 'quarantined' ? 'clock' : 'info'} size={14} className="mt-px" />
      <span>{notice.text}</span>
    </div>
  );
}

function MediaFile({ href, filename, mimeType, sizeBytes, onOpen }: { href: string; filename: string; mimeType: string; sizeBytes?: number; onOpen: () => void }) {
  return (
    <div className="flex items-stretch rounded border border-surface-muted bg-surface-subtle text-xs">
      <button type="button" onClick={onOpen} title="Abrir" className="flex min-w-0 flex-1 items-center gap-2 rounded p-2 text-left hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary">
        <span className="text-lg" aria-hidden="true">📎</span>
        <span className="min-w-0 flex-1">
          <span className="block truncate font-medium text-text-primary">{filename}</span>
          <span className="block text-text-secondary">{typeName(mimeType)} · {sizeBytes ? formatSize(sizeBytes) : 'tamanho desconhecido'}</span>
        </span>
      </button>
      <a href={href} download={filename} aria-label={`Baixar ${filename}`} title="Baixar" className="flex items-center rounded px-3 text-lg text-text-primary no-underline hover:bg-surface-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary">
        <span aria-hidden="true">↓</span>
      </a>
    </div>
  );
}

function base(mime: string): string {
  return mime.split(';')[0].trim().toLowerCase();
}

function kindOf(mime: string): 'image' | 'audio' | 'video' | 'file' {
  const m = base(mime);
  if (['image/jpeg', 'image/png', 'image/webp', 'image/gif'].includes(m)) return 'image';
  if (m.startsWith('audio/')) return 'audio';
  if (m.startsWith('video/')) return 'video';
  return 'file';
}

function extensionFor(mime: string): string {
  const map: Record<string, string> = {
    'application/pdf': '.pdf',
    'text/plain': '.txt',
    'text/csv': '.csv',
    'image/jpeg': '.jpg',
    'image/png': '.png',
  };
  return map[base(mime)] ?? '.bin';
}

function typeName(mime: string): string {
  const map: Record<string, string> = { 'application/pdf': 'PDF', 'text/plain': 'Texto', 'text/csv': 'CSV' };
  return map[base(mime)] ?? 'Arquivo';
}

function formatSize(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  const units = ['KB', 'MB', 'GB'];
  let value = bytes / 1024;
  let i = 0;
  while (value >= 1024 && i < units.length - 1) {
    value /= 1024;
    i++;
  }
  return `${Math.round(value * 10) / 10} ${units[i]}`;
}

function safeName(name: string): string {
  // Intentional: strips ASCII control characters from a generated download filename.
  // eslint-disable-next-line no-control-regex
  return name.replace(/[/\\]/g, '_').replace(/[\x00-\x1f\x7f]/g, '_');
}
