import { useEffect, useRef, type ReactNode } from 'react'
import clsx from 'clsx'
import { Button } from './Button'
import { Icon } from './Icon'

const FOCUSABLE =
  'a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"])'

interface ModalProps {
  open: boolean
  title: string
  description?: string
  onClose: () => void
  children?: ReactNode
  footer?: ReactNode
  size?: 'sm' | 'md' | 'xl'
}

export function Modal({ open, title, description, onClose, children, footer, size = 'md' }: ModalProps) {
  const panelRef = useRef<HTMLDivElement>(null)
  const restoreTo = useRef<HTMLElement | null>(null)
  // O efeito de foco só deve rodar quando o modal abre/fecha. Com `onClose` nas dependências, um callback inline (identidade nova a
  // cada render) refazia o foco inicial a cada tecla e engolia o texto digitado em qualquer campo dentro do modal.
  const onCloseRef = useRef(onClose)
  onCloseRef.current = onClose
  // Clicar no fundo fecha, a menos que a pessoa já tenha mexido num campo do modal: um clique perdido não pode descartar o que foi
  // digitado (X, Esc e "Cancelar" continuam fechando). O clique só conta se começou no fundo: arrastar uma seleção de texto de
  // dentro do painel até fora dele também gera um clique no fundo.
  const touched = useRef(false)
  const pressedOnBackdrop = useRef(false)

  useEffect(() => {
    if (!open) return
    touched.current = false
    restoreTo.current = document.activeElement as HTMLElement

    const panel = panelRef.current
    panel?.querySelector<HTMLElement>(FOCUSABLE)?.focus()

    const onKey = (e: KeyboardEvent) => {
      if (e.key === 'Escape') {
        e.stopPropagation()
        onCloseRef.current()
        return
      }
      if (e.key !== 'Tab' || !panel) return
      const nodes = Array.from(panel.querySelectorAll<HTMLElement>(FOCUSABLE))
      if (nodes.length === 0) return
      const first = nodes[0]
      const last = nodes[nodes.length - 1]
      if (e.shiftKey && document.activeElement === first) {
        e.preventDefault()
        last.focus()
      } else if (!e.shiftKey && document.activeElement === last) {
        e.preventDefault()
        first.focus()
      }
    }

    document.addEventListener('keydown', onKey)
    return () => {
      document.removeEventListener('keydown', onKey)
      restoreTo.current?.focus()
    }
  }, [open])

  if (!open) return null

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center p-4"
      // margin 0 inline: rendered in place, a parent's space-y-* margin would push the fixed overlay down and uncover the top
      style={{ backgroundColor: 'var(--color-surface-overlay)', margin: 0 }}
      onMouseDown={(e) => { pressedOnBackdrop.current = e.target === e.currentTarget }}
      onClick={(e) => {
        if (e.target === e.currentTarget && pressedOnBackdrop.current && !touched.current) onClose()
        pressedOnBackdrop.current = false
      }}
    >
      <div
        ref={panelRef}
        role="dialog"
        aria-modal="true"
        aria-label={title}
        onInput={() => { touched.current = true }}
        className={clsx(
          // never taller than the screen: header and footer stay put and only the body scrolls, so a long list can
          // never push the confirm/close buttons out of reach
          'flex max-h-[calc(100dvh-2rem)] w-full flex-col overflow-hidden rounded-sheet bg-surface shadow-lg',
          size === 'sm' ? 'max-w-md' : size === 'xl' ? 'max-w-5xl' : 'max-w-lg',
        )}
      >
        <header className="flex flex-shrink-0 items-start justify-between gap-4 border-b border-border-subtle px-6 py-5">
          <div className="min-w-0">
            <h2 className="text-section-md font-semibold text-text-primary">{title}</h2>
            {description && <p className="mt-1 text-body-sm text-text-secondary">{description}</p>}
          </div>
          <button
            type="button"
            onClick={onClose}
            aria-label="Fechar"
            className="rounded-control p-1 text-text-tertiary transition-colors hover:bg-surface-hover hover:text-text-primary focus-visible:ring-2 focus-visible:ring-accent-primary"
          >
            <Icon name="close" size={20} />
          </button>
        </header>

        {children && <div className="min-h-0 flex-1 overflow-y-auto px-6 py-5">{children}</div>}

        {footer && (
          <footer className="flex flex-shrink-0 justify-end gap-2 border-t border-border-subtle bg-surface-muted px-6 py-4">
            {footer}
          </footer>
        )}
      </div>
    </div>
  )
}

interface ConfirmProps {
  open: boolean
  title: string
  message: string
  confirmLabel: string
  destructive?: boolean
  isPending?: boolean
  onConfirm: () => void
  onCancel: () => void
}

export function ConfirmDialog({
  open,
  title,
  message,
  confirmLabel,
  destructive,
  isPending,
  onConfirm,
  onCancel,
}: ConfirmProps) {
  return (
    <Modal
      open={open}
      title={title}
      onClose={onCancel}
      size="sm"
      footer={
        <>
          <Button variant="secondary" size="sm" onClick={onCancel} disabled={isPending}>
            Cancelar
          </Button>
          <Button
            variant={destructive ? 'danger' : 'primary'}
            size="sm"
            onClick={onConfirm}
            isLoading={isPending}
          >
            {confirmLabel}
          </Button>
        </>
      }
    >
      <p className="text-body-sm text-text-secondary">{message}</p>
    </Modal>
  )
}
