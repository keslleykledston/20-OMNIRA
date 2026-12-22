import { useEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { Icon, Modal } from './primitives';
import { openPdf, type PdfDocument } from '../lib/pdfDocument';

interface Props {
  /** The authenticated media endpoint: the only place a file is ever read from. */
  url: string;
  kind: 'image' | 'document';
  title: string;
  /** Suggested name for "Baixar"; without one the server's own name applies. */
  filename?: string;
  onClose: () => void;
}

const ZOOM = [1, 1.5, 2, 3];
const TEXT_LIMIT = 500_000;
const CONTROL =
  'inline-flex h-9 min-w-9 items-center justify-center gap-1.5 rounded-control px-2 text-sm text-text-secondary transition-colors hover:bg-surface-hover ' +
  'hover:text-text-primary focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary disabled:cursor-not-allowed disabled:opacity-40';

// A message's image or document, large enough to read, over the conversation. Used by the 1:1 and the group bubbles alike.
export default function MediaViewer({ url, kind, title, filename, onClose }: Props) {
  const [step, setStep] = useState(0);
  const [zoomable, setZoomable] = useState(kind === 'image');
  const zoom = ZOOM[step];

  // on <body>: inside a bubble the overlay would inherit its text styles and stacking
  return createPortal(
    <Modal
      open
      size="xl"
      title={title}
      onClose={onClose}
      footer={
        <>
          {zoomable && (
            <div className="mr-auto flex items-center gap-1">
              <button type="button" className={CONTROL} aria-label="Diminuir" disabled={step === 0} onClick={() => setStep(step - 1)}>−</button>
              <span aria-live="polite" className="w-12 text-center text-xs text-text-secondary">{zoom * 100}%</span>
              <button type="button" className={CONTROL} aria-label="Aumentar" disabled={step === ZOOM.length - 1} onClick={() => setStep(step + 1)}>+</button>
            </div>
          )}
          <a href={url} download={filename ?? ''} className={CONTROL}><Icon name="arrow-down" size={16} />Baixar</a>
        </>
      }
    >
      {kind === 'image' ? (
        <ImageView url={url} title={title} zoom={zoom} onFailed={() => setZoomable(false)} />
      ) : (
        <DocumentView url={url} zoom={zoom} onPages={() => setZoomable(true)} />
      )}
    </Modal>,
    document.body,
  );
}

function Notice({ children, busy }: { children: React.ReactNode; busy?: boolean }) {
  return <p role="status" aria-busy={busy} className="m-0 py-10 text-center text-sm text-text-secondary">{children}</p>;
}

function ImageView({ url, title, zoom, onFailed }: { url: string; title: string; zoom: number; onFailed: () => void }) {
  const [failed, setFailed] = useState(false);
  if (failed) return <Notice>Não foi possível carregar esta imagem.</Notice>;
  return (
    <img
      src={url}
      alt={title}
      className={zoom === 1 ? 'mx-auto block max-h-[70dvh] max-w-full object-contain' : 'block max-w-none'}
      style={zoom === 1 ? undefined : { width: `${zoom * 100}%` }}
      onError={() => { setFailed(true); onFailed(); }}
    />
  );
}

type Content =
  | { is: 'loading' }
  | { is: 'pdf'; doc: PdfDocument; ratio: number }
  | { is: 'text'; text: string; cut: boolean }
  | { is: 'none'; reason: string };

// What the file is comes from its own bytes: the endpoint answers every document as octet-stream, and a group message does not say its type.
function DocumentView({ url, zoom, onPages }: { url: string; zoom: number; onPages: () => void }) {
  const [content, setContent] = useState<Content>({ is: 'loading' });
  const onPagesRef = useRef(onPages);
  onPagesRef.current = onPages;

  useEffect(() => {
    const abort = new AbortController();
    let close: (() => void) | undefined;
    const show = (next: Content) => { if (!abort.signal.aborted) setContent(next); };

    (async () => {
      let data: ArrayBuffer;
      try {
        const res = await fetch(url, { credentials: 'same-origin', signal: abort.signal });
        if (!res.ok) return show({ is: 'none', reason: refusal(res.status) });
        data = await res.arrayBuffer();
      } catch {
        return show({ is: 'none', reason: 'Não foi possível carregar este arquivo. Verifique a conexão e abra de novo.' });
      }
      if (abort.signal.aborted) return;

      const bytes = new Uint8Array(data);
      if (String.fromCharCode(...bytes.subarray(0, 5)) !== '%PDF-') {
        const text = asText(bytes);
        return show(text === null
          ? { is: 'none', reason: 'Este tipo de arquivo não tem visualização aqui. Baixe para abrir.' }
          : { is: 'text', text: text.slice(0, TEXT_LIMIT), cut: text.length > TEXT_LIMIT });
      }
      try {
        const opened = await openPdf(data);
        if (abort.signal.aborted) return opened.close();
        close = opened.close;
        const view = (await opened.doc.getPage(1)).getViewport({ scale: 1 });
        show({ is: 'pdf', doc: opened.doc, ratio: view.width / view.height });
        if (!abort.signal.aborted) onPagesRef.current();
      } catch (err) {
        show({
          is: 'none',
          reason: (err as Error)?.name === 'PasswordException'
            ? 'Este PDF é protegido por senha. Baixe para abrir.'
            : 'Não foi possível mostrar este PDF. Baixe para abrir.',
        });
      }
    })();

    return () => {
      abort.abort();
      close?.();
    };
  }, [url]);

  switch (content.is) {
    case 'loading':
      return <Notice busy>Carregando arquivo…</Notice>;
    case 'none':
      return <Notice>{content.reason}</Notice>;
    case 'text':
      return (
        <>
          <pre className="m-0 whitespace-pre-wrap break-words font-mono text-sm text-text-primary">{content.text}</pre>
          {content.cut && <Notice>O arquivo continua. Baixe para ver tudo.</Notice>}
        </>
      );
    case 'pdf':
      return (
        // wider than the dialog when zoomed: the dialog's body scrolls both ways
        <div className="space-y-3" style={{ width: `${zoom * 100}%` }}>
          {Array.from({ length: content.doc.numPages }, (_, i) => (
            <PdfPage key={i} doc={content.doc} number={i + 1} zoom={zoom} ratio={content.ratio} />
          ))}
        </div>
      );
  }
}

// One page, drawn only while near the screen: a long document must not hold a bitmap per page.
function PdfPage({ doc, number, zoom, ratio }: { doc: PdfDocument; number: number; zoom: number; ratio: number }) {
  const box = useRef<HTMLDivElement>(null);
  const canvas = useRef<HTMLCanvasElement>(null);
  const [near, setNear] = useState(typeof IntersectionObserver === 'undefined');
  const [shape, setShape] = useState(ratio);
  const [failed, setFailed] = useState(false);

  useEffect(() => {
    if (typeof IntersectionObserver === 'undefined' || !box.current) return;
    const seen = new IntersectionObserver((entries) => setNear(entries[entries.length - 1].isIntersecting), { rootMargin: '600px' });
    seen.observe(box.current);
    return () => seen.disconnect();
  }, []);

  useEffect(() => {
    if (!near) return;
    let stopped = false;
    let task: { cancel: () => void } | undefined;
    (async () => {
      try {
        const page = await doc.getPage(number);
        if (stopped || !box.current || !canvas.current) return;
        const natural = page.getViewport({ scale: 1 });
        setShape(natural.width / natural.height);
        // sharp on dense screens, within what a phone can hold in one canvas (~16 million pixels)
        const wanted = (box.current.clientWidth / natural.width) * (window.devicePixelRatio || 1);
        const viewport = page.getViewport({ scale: Math.min(wanted, Math.sqrt(16e6 / (natural.width * natural.height))) });
        canvas.current.width = Math.floor(viewport.width);
        canvas.current.height = Math.floor(viewport.height);
        const render = page.render({ canvasContext: canvas.current.getContext('2d')!, viewport });
        task = render;
        await render.promise;
      } catch {
        if (!stopped) setFailed(true);
      }
    })();
    return () => {
      stopped = true;
      task?.cancel();
    };
  }, [doc, number, near, zoom]);

  return (
    <div ref={box} className="border border-border-subtle bg-white" style={{ aspectRatio: shape }}>
      {failed ? (
        <Notice>Não foi possível mostrar a página {number}.</Notice>
      ) : (
        // a new canvas per zoom: pdf.js refuses to draw on one whose previous drawing is still being cancelled
        near && <canvas key={zoom} ref={canvas} role="img" aria-label={`Página ${number} de ${doc.numPages}`} className="block w-full" />
      )}
    </div>
  );
}

function refusal(status: number): string {
  if (status === 409) return 'O arquivo ainda está sendo verificado. Tente de novo em instantes.';
  if (status === 403) return 'Arquivo bloqueado por segurança ou fora do seu acesso.';
  if (status === 404 || status === 410) return 'Arquivo indisponível: não foi guardado a tempo ou já foi removido.';
  return 'Não foi possível carregar este arquivo.';
}

// Plain text or nothing: shown as text only, never as markup.
function asText(bytes: Uint8Array): string | null {
  if (bytes.subarray(0, 8192).includes(0)) return null;
  try {
    return new TextDecoder('utf-8', { fatal: true }).decode(bytes);
  } catch {
    return new TextDecoder('windows-1252').decode(bytes); // the usual encoding of older Windows exports
  }
}
