import React, { useRef, useEffect, useState, useId } from 'react';
import clsx from 'clsx';
import { Icon } from '../primitives';
import { UploadedAttachment, formatBytes } from '../../lib/attachments';
import { onSessionEnd } from '../../lib/session';
import { applyVariables, filterQuickReplies, slashQuery, type QuickReply, type QuickReplyVars } from '../../lib/quickReplies';
import { filterMentions, mentionQuery, mentionsInText, type MentionCandidate } from '../../lib/mentions';
import UnsavedChangesGuard from '../UnsavedChangesGuard';
import EmojiPicker from './EmojiPicker';

// Drafts live in memory per conversation: switching to another attendance must never carry the text over (it could go to the
// wrong person) nor lose what was typed for the previous one.
const drafts = new Map<string, string>();
// The file chosen for a conversation survives switching away and back, like the text (it is already uploaded and valid for 24 h).
const attachmentDrafts = new Map<string, UploadedAttachment>();
// what was typed for a conversation is the person's work: it does not stay in memory for whoever signs in next in this tab
// Who was picked with "@" for a conversation's draft (the text only carries the name).
const mentionDrafts = new Map<string, MentionCandidate[]>();
onSessionEnd(() => {
  drafts.clear();
  attachmentDrafts.clear();
  mentionDrafts.clear();
});

/** Read or replace the existing per-conversation composer draft (used by Copilot's "use as draft" action). */
export const getComposerDraft = (draftKey: string) => drafts.get(draftKey) ?? '';
export function setComposerDraft(draftKey: string, text: string) {
  if (text) drafts.set(draftKey, text);
  else drafts.delete(draftKey);
  window.dispatchEvent(new CustomEvent('omnira:composer-draft', { detail: { draftKey, text } }));
}

interface MessageComposerProps {
  /** Identifies whose draft this is (tenant + conversation). */
  draftKey?: string;
  // Returns whether the send actually succeeded — the composer only clears the
  // draft on a confirmed success, never optimistically (a 409 "must be
  // assigned first" must not silently drop what the operator typed).
  // `mentions`: the people picked with "@" that are still in the text (text messages only).
  onSend: (text: string, attachmentId?: string, mentions?: MentionCandidate[]) => Promise<boolean> | boolean;
  /** Present only when the server and the line can send files (ADR-0024): shows the paperclip. Rejects with the server's error. */
  onAttach?: (file: File) => Promise<UploadedAttachment>;
  /** Called when the operator takes an uploaded file out before sending. */
  onRemoveAttachment?: (attachmentId: string) => void;
  /** Turns an upload / send error into a sentence. */
  describeError?: (err: unknown) => string;
  disabled?: boolean;
  placeholder?: string;
  /** Small line above the box, e.g. "Responder ao contato · WhatsApp oficial". */
  label?: string;
  labelRight?: string;
  /** Respostas rápidas oferecidas ao digitar "/" (já filtradas pela fila da conversa). Ausente: o "/" é só um caractere. */
  quickReplies?: QuickReply[];
  /** Valores já carregados para {nome_cliente} e {nome_agente}; o que faltar fica como está. */
  quickReplyVars?: QuickReplyVars;
  /** Pessoas oferecidas ao digitar "@" (conversa de grupo). Ausente ou vazio: o "@" é só um caractere. */
  mentionCandidates?: MentionCandidate[];
}

export default function MessageComposer({
  draftKey = '',
  onSend,
  onAttach,
  onRemoveAttachment,
  describeError = () => 'Não foi possível anexar o arquivo.',
  disabled = false,
  placeholder = 'Escreva uma mensagem...',
  label,
  labelRight,
  quickReplies,
  quickReplyVars,
  mentionCandidates,
}: MessageComposerProps) {
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const [text, setTextState] = useState(() => drafts.get(draftKey) ?? '');
  const [attachment, setAttachmentState] = useState<UploadedAttachment | null>(() => attachmentDrafts.get(draftKey) ?? null);
  const [uploading, setUploading] = useState<string | null>(null); // file name while uploading
  const [attachError, setAttachError] = useState<string | null>(null);
  const fileInputRef = useRef<HTMLInputElement>(null);
  // "/atalho" sendo digitado na posição do cursor; Esc fecha a lista até começar outro "/"
  const [slash, setSlash] = useState<{ query: string; start: number } | null>(null);
  const [dismissedAt, setDismissedAt] = useState<number | null>(null);
  // "@nome" sendo digitado na posição do cursor, do mesmo jeito
  const [at, setAt] = useState<{ query: string; start: number } | null>(null);
  const [atDismissedAt, setAtDismissedAt] = useState<number | null>(null);
  const [highlight, setHighlight] = useState(0);
  const [emojiOpen, setEmojiOpen] = useState(false);
  const boxRef = useRef<HTMLDivElement>(null);
  const pendingCaret = useRef<number | null>(null);
  const listId = useId();
  const keyRef = useRef(draftKey);
  const setAttachment = (value: UploadedAttachment | null, key = keyRef.current) => {
    setAttachmentState(value);
    if (value) attachmentDrafts.set(key, value);
    else attachmentDrafts.delete(key);
  };
  const setText = (value: string, key = keyRef.current) => {
    setTextState(value);
    if (value === '') drafts.delete(key);
    else drafts.set(key, value);
  };
  // another conversation: show ITS draft (the previous one stays saved under its own key)
  useEffect(() => {
    keyRef.current = draftKey;
    setTextState(drafts.get(draftKey) ?? '');
    setAttachmentState(attachmentDrafts.get(draftKey) ?? null);
    setAttachError(null);
    setSlash(null);
    setDismissedAt(null);
    setAt(null);
    setAtDismissedAt(null);
    setEmojiOpen(false);
  }, [draftKey]);

  useEffect(() => {
    const syncDraft = (event: Event) => {
      const detail = (event as CustomEvent<{ draftKey: string; text: string }>).detail;
      if (detail?.draftKey !== keyRef.current) return;
      setTextState(detail.text);
      setAttachmentState(null);
      attachmentDrafts.delete(detail.draftKey);
      setAttachError(null);
    };
    window.addEventListener('omnira:composer-draft', syncDraft);
    return () => window.removeEventListener('omnira:composer-draft', syncDraft);
  }, []);

  const matches = quickReplies && slash ? filterQuickReplies(quickReplies, slash.query) : [];
  const menuOpen = !disabled && !!slash && dismissedAt !== slash.start && matches.length > 0;
  const people = mentionCandidates?.length && at ? filterMentions(mentionCandidates, at.query) : [];
  const mentionOpen = !disabled && !menuOpen && !!at && atDismissedAt !== at.start && people.length > 0;
  const optionCount = menuOpen ? matches.length : people.length;
  const active = Math.min(highlight, Math.max(optionCount - 1, 0));

  const track = (value: string, caret: number | null) => {
    if (quickReplies) {
      const next = caret === null ? null : slashQuery(value, caret);
      setSlash(next);
      if (!next || next.start !== slash?.start || next.query !== slash?.query) setHighlight(0);
      if (!next) setDismissedAt(null);
    }
    if (mentionCandidates?.length) {
      const next = caret === null ? null : mentionQuery(value, caret);
      setAt(next);
      if (next && (next.start !== at?.start || next.query !== at?.query)) setHighlight(0);
      if (!next) setAtDismissedAt(null);
    }
  };

  // put the cursor right after the inserted text once React has rendered it
  useEffect(() => {
    const at = pendingCaret.current;
    const el = textareaRef.current;
    if (at !== null && el) {
      pendingCaret.current = null;
      el.focus();
      el.setSelectionRange(at, at);
    }
  }, [text]);

  const insertQuickReply = (reply: QuickReply) => {
    if (!slash) return;
    const el = textareaRef.current;
    const caret = el?.selectionStart ?? slash.start + 1 + slash.query.length;
    const body = applyVariables(reply.body, quickReplyVars);
    const value = text.slice(0, slash.start) + body + text.slice(caret);
    pendingCaret.current = slash.start + body.length;
    setSlash(null);
    setDismissedAt(null);
    setText(value);
  };

  const insertMention = (person: MentionCandidate) => {
    if (!at) return;
    const el = textareaRef.current;
    const caret = el?.selectionStart ?? at.start + 1 + at.query.length;
    const inserted = `@${person.name} `;
    const value = text.slice(0, at.start) + inserted + text.slice(caret);
    pendingCaret.current = at.start + inserted.length;
    const key = keyRef.current;
    mentionDrafts.set(key, [...(mentionDrafts.get(key) ?? []).filter((p) => p.id !== person.id), person]);
    setAt(null);
    setAtDismissedAt(null);
    setText(value);
  };

  // At the cursor, replacing what is selected (the textarea keeps its selection after losing the focus).
  const insertEmoji = (emoji: string) => {
    const el = textareaRef.current;
    const start = el?.selectionStart ?? text.length;
    const end = el?.selectionEnd ?? start;
    pendingCaret.current = start + emoji.length;
    setSlash(null);
    setAt(null);
    setText(text.slice(0, start) + emoji + text.slice(end));
  };

  // the picker stays open while the person picks several or types; a click anywhere else closes it
  useEffect(() => {
    if (!emojiOpen) return;
    const onDown = (e: MouseEvent) => {
      if (!boxRef.current?.contains(e.target as Node)) setEmojiOpen(false);
    };
    document.addEventListener('mousedown', onDown);
    return () => document.removeEventListener('mousedown', onDown);
  }, [emojiOpen]);

  const closeEmoji = () => {
    setEmojiOpen(false);
    textareaRef.current?.focus();
  };

  // Auto-grow textarea
  useEffect(() => {
    const textarea = textareaRef.current;
    if (textarea) {
      textarea.style.height = '40px';
      textarea.style.height = Math.min(textarea.scrollHeight, 120) + 'px';
    }
  }, [text]);

  const handleKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (menuOpen) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        const step = e.key === 'ArrowDown' ? 1 : -1;
        setHighlight((active + step + matches.length) % matches.length);
        return;
      }
      if ((e.key === 'Enter' && !e.shiftKey) || e.key === 'Tab') {
        e.preventDefault();
        insertQuickReply(matches[active]);
        return;
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        setDismissedAt(slash!.start);
        return;
      }
    }
    if (mentionOpen) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        const step = e.key === 'ArrowDown' ? 1 : -1;
        setHighlight((active + step + people.length) % people.length);
        return;
      }
      if ((e.key === 'Enter' && !e.shiftKey) || e.key === 'Tab') {
        e.preventDefault();
        insertMention(people[active]);
        return;
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        e.stopPropagation();
        setAtDismissedAt(at!.start);
        return;
      }
    }
    if (e.key === 'Escape' && emojiOpen) {
      e.preventDefault();
      e.stopPropagation();
      setEmojiOpen(false);
      return;
    }
    if (e.key === 'Enter' && !e.shiftKey && !disabled) {
      e.preventDefault();
      handleSend();
    }
  };

  const handleSend = async () => {
    if ((text.trim() || attachment) && !disabled && !uploading) {
      const sentFrom = keyRef.current;
      setEmojiOpen(false);
      // a file's caption goes as typed: a mention is a text message's
      const mentions = attachment ? [] : mentionsInText(text, mentionDrafts.get(sentFrom) ?? []);
      const sent = await (mentions.length ? onSend(text, attachment?.id, mentions) : onSend(text, attachment?.id));
      // clear the draft of the conversation it was sent from, even if the person already switched away
      if (sent) {
        drafts.delete(sentFrom);
        attachmentDrafts.delete(sentFrom);
        mentionDrafts.delete(sentFrom);
        if (keyRef.current === sentFrom) {
          setTextState('');
          setAttachmentState(null);
        }
      }
    }
  };

  const handleFile = async (file: File | undefined) => {
    if (!file || !onAttach) return;
    const from = keyRef.current;
    setAttachError(null);
    setUploading(file.name);
    try {
      const uploaded = await onAttach(file);
      // a file that finished uploading after the operator switched conversations belongs to the one it was chosen in
      if (keyRef.current === from) setAttachment(uploaded);
      else attachmentDrafts.set(from, uploaded);
    } catch (err) {
      if (keyRef.current === from) setAttachError(describeError(err));
    } finally {
      setUploading(null);
      if (fileInputRef.current) fileInputRef.current.value = '';
    }
  };

  const removeAttachment = () => {
    if (attachment) onRemoveAttachment?.(attachment.id);
    setAttachment(null);
  };

  const canSend = (!!text.trim() || !!attachment) && !disabled && !uploading;
  return (
    <div className="space-y-1.5">
      <UnsavedChangesGuard dirty={!!text.trim() || !!attachment} />
      {label && (
        <div className="flex flex-wrap items-center justify-between gap-1 text-[11px] text-text-tertiary">
          <span className="flex items-center gap-1.5">
            <Icon name="conversations" size={12} />
            {label}
          </span>
          {labelRight && <span className="truncate">{labelRight}</span>}
        </div>
      )}
      {attachError && (
        <div role="alert" className="rounded-control bg-status-danger-soft px-2 py-1.5 text-xs text-status-danger">
          {attachError}
        </div>
      )}
      {(uploading || attachment) && (
        <div className="flex items-center gap-2 rounded-control border border-border-subtle bg-surface-muted px-2 py-1.5 text-xs text-text-secondary" data-testid="attachment-chip">
          <Icon name="paperclip" size={14} />
          {uploading ? (
            <span role="status" className="truncate">Enviando e verificando {uploading}…</span>
          ) : (
            <>
              <span className="truncate font-medium text-text-primary">{attachment!.file_name}</span>
              <span className="flex-shrink-0 text-text-tertiary">{formatBytes(attachment!.size_bytes)}</span>
              <button type="button" onClick={removeAttachment} aria-label="Remover anexo" title="Remover anexo" className="ml-auto rounded p-0.5 text-text-tertiary hover:text-text-primary">
                <Icon name="close" size={14} />
              </button>
            </>
          )}
        </div>
      )}
      <div ref={boxRef} className="relative flex items-end gap-2 rounded-lg border border-border-subtle bg-surface p-2 focus-within:ring-2 focus-within:ring-accent-primary">
        {menuOpen && (
          <ul
            id={listId}
            role="listbox"
            aria-label="Respostas rápidas"
            className="absolute bottom-full left-0 right-0 z-20 mb-1 max-h-64 overflow-y-auto rounded-lg border border-border-subtle bg-surface py-1 shadow-md"
          >
            {matches.map((r, i) => (
              <li
                key={r.id}
                id={`${listId}-${i}`}
                role="option"
                aria-selected={i === active}
                // mousedown, not click: the textarea keeps the focus and the cursor
                onMouseDown={(e) => {
                  e.preventDefault();
                  insertQuickReply(r);
                }}
                onMouseEnter={() => setHighlight(i)}
                className={clsx('cursor-pointer px-3 py-1.5 text-sm', i === active ? 'bg-accent-primary-soft' : 'hover:bg-surface-hover')}
              >
                <div className="flex items-baseline gap-2">
                  <span className="font-mono text-xs font-medium text-accent-primary">/{r.shortcut}</span>
                  <span className="truncate font-medium text-text-primary">{r.title}</span>
                  {r.queue_id && <span className="ml-auto flex-shrink-0 text-[11px] text-text-tertiary">{r.queue_name || 'desta fila'}</span>}
                </div>
                <p className="truncate text-xs text-text-secondary">{applyVariables(r.body, quickReplyVars)}</p>
              </li>
            ))}
          </ul>
        )}
        {mentionOpen && (
          <ul
            id={listId}
            role="listbox"
            aria-label="Mencionar alguém do grupo"
            className="absolute bottom-full left-0 right-0 z-20 mb-1 max-h-64 overflow-y-auto rounded-lg border border-border-subtle bg-surface py-1 shadow-md"
          >
            {people.map((p, i) => (
              <li
                key={p.id}
                id={`${listId}-${i}`}
                role="option"
                aria-selected={i === active}
                // mousedown, not click: the textarea keeps the focus and the cursor
                onMouseDown={(e) => {
                  e.preventDefault();
                  insertMention(p);
                }}
                onMouseEnter={() => setHighlight(i)}
                className={clsx('cursor-pointer truncate px-3 py-1.5 text-sm text-text-primary', i === active ? 'bg-accent-primary-soft' : 'hover:bg-surface-hover')}
              >
                <span className="text-accent-primary">@</span>
                {p.name}
              </li>
            ))}
          </ul>
        )}
        {emojiOpen && !disabled && !menuOpen && !mentionOpen && <EmojiPicker onPick={insertEmoji} onClose={closeEmoji} />}
        {/* a phone or tablet already has emoji on its own keyboard */}
        <button
          type="button"
          onClick={() => (emojiOpen ? closeEmoji() : setEmojiOpen(true))}
          disabled={disabled}
          aria-label="Emojis"
          aria-haspopup="dialog"
          aria-expanded={emojiOpen}
          title="Emojis"
          className={clsx(
            'flex h-9 w-9 flex-shrink-0 items-center justify-center rounded-control transition-colors [@media(pointer:coarse)]:hidden',
            emojiOpen ? 'bg-accent-primary-soft text-accent-primary' : 'text-text-tertiary',
            disabled ? 'cursor-not-allowed opacity-50' : 'hover:bg-surface-muted hover:text-text-primary'
          )}
        >
          <Icon name="smile" className="w-4 h-4" />
        </button>
        {onAttach && (
          <>
            {/* no `accept`: with a list of types the macOS picker greyed out every file, without a word. The server decides by CONTENT and says why it refuses. */}
            <input
              ref={fileInputRef}
              type="file"
              className="hidden"
              data-testid="attachment-input"
              onChange={(e) => void handleFile(e.target.files?.[0])}
            />
            <button
              type="button"
              onClick={() => fileInputRef.current?.click()}
              disabled={disabled || !!uploading || !!attachment}
              aria-label="Anexar arquivo"
              title={attachment ? 'Um arquivo por mensagem' : 'Anexar arquivo'}
              className={clsx(
                'flex h-9 w-9 flex-shrink-0 items-center justify-center rounded-control text-text-tertiary transition-colors',
                disabled || uploading || attachment ? 'cursor-not-allowed opacity-50' : 'hover:bg-surface-muted hover:text-text-primary'
              )}
            >
              <Icon name="paperclip" className="w-4 h-4" />
            </button>
          </>
        )}
        <textarea
          ref={textareaRef}
          value={text}
          onChange={(e) => {
            setText(e.target.value);
            track(e.target.value, e.target.selectionStart);
          }}
          onSelect={(e) => track(e.currentTarget.value, e.currentTarget.selectionStart)}
          onBlur={() => {
            setSlash(null);
            setAt(null);
          }}
          onKeyDown={handleKeyDown}
          disabled={disabled}
          // native textbox role kept (aria-autocomplete/activedescendant are valid on it): the list is announced without changing what the field is
          aria-autocomplete={quickReplies || mentionCandidates?.length ? 'list' : undefined}
          aria-controls={menuOpen || mentionOpen ? listId : undefined}
          aria-activedescendant={menuOpen || mentionOpen ? `${listId}-${active}` : undefined}
          placeholder={attachment ? 'Legenda (opcional)...' : placeholder}
          className={clsx(
            'flex-1 resize-none bg-transparent px-1 py-1.5 text-sm text-text-primary placeholder:text-text-tertiary',
            'focus:outline-none min-h-10 max-h-30',
            disabled && 'opacity-50 cursor-not-allowed'
          )}
        />
        <button
          onClick={handleSend}
          disabled={!canSend}
          aria-label="Enviar mensagem"
          title="Enviar mensagem"
          className={clsx(
            'flex h-9 w-9 flex-shrink-0 items-center justify-center rounded-control transition-colors',
            canSend ? 'bg-accent-primary text-on-accent hover:bg-accent-primary-hover' : 'cursor-not-allowed bg-surface-muted text-text-tertiary'
          )}
        >
          <Icon name="arrow-up" className="w-4 h-4" />
        </button>
      </div>
    </div>
  );
}
