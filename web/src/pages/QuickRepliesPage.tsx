import { useState } from 'react'
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, Card, ConfirmDialog, EmptyState, ErrorState, Input, Modal, PageHeader, PermissionState, SearchField, Skeleton, TextArea } from '../components/primitives'
import { Field, Notice, selectClass } from '../components/attendance/AttendanceFrame'
import { SettingsTabs } from '../components/settings/SettingsTabs'
import { queuesAPI } from '../lib/queues'
import {
  filterQuickReplies,
  normalizeShortcut,
  QUICK_REPLY_VARIABLES,
  quickReplyErrorMessage,
  quickRepliesAPI,
  SHORTCUT_PATTERN,
  type QuickReply,
} from '../lib/quickReplies'
import { getTenantId } from '../lib/session'
import { showToast } from '../lib/toast'
import { useAccess } from '../lib/useAccess'

interface Draft {
  id?: string
  shortcut: string
  title: string
  body: string
  queueId: string
}

const EMPTY: Draft = { shortcut: '', title: '', body: '', queueId: '' }

function draftProblem(d: Draft): string | null {
  const s = normalizeShortcut(d.shortcut)
  if (!s) return 'Informe o atalho.'
  if (!SHORTCUT_PATTERN.test(s)) return 'Atalho: até 32 letras minúsculas, números, - ou _, sem espaço.'
  if (!d.title.trim()) return 'Informe o título.'
  if (d.title.trim().length > 80) return 'Título com até 80 caracteres.'
  if (!d.body.trim()) return 'Escreva o texto da resposta.'
  if (d.body.trim().length > 4000) return 'Texto com até 4000 caracteres.'
  return null
}

// Respostas rápidas: textos prontos que quem atende insere digitando "/atalho" no campo de resposta. Todos da empresa veem a lista; só quem administra
// (tenant.manage) cria, edita e desativa. Nada é apagado; o servidor recusa o que esta tela não deveria permitir.
export default function QuickRepliesPage() {
  const tenantId = getTenantId()
  const qc = useQueryClient()
  const access = useAccess()
  const canRead = access.can('tenant.read')
  const canManage = access.can('tenant.manage')
  const [search, setSearch] = useState('')
  const [draft, setDraft] = useState<Draft | null>(null)
  const [formError, setFormError] = useState<string | null>(null)
  const [deactivating, setDeactivating] = useState<QuickReply | null>(null)
  const [error, setError] = useState<string | null>(null)

  const list = useQuery({ queryKey: ['quick-replies-admin', tenantId], queryFn: quickRepliesAPI.listAll, retry: false, enabled: canRead })
  const queues = useQuery({ queryKey: ['quick-replies-queues', tenantId], queryFn: queuesAPI.options, retry: false, enabled: canManage })

  const refresh = () => {
    void qc.invalidateQueries({ queryKey: ['quick-replies-admin', tenantId] })
    void qc.invalidateQueries({ queryKey: ['quick-replies', tenantId] }) // the composer's lists of this company
  }

  const save = useMutation({
    mutationFn: (d: Draft) => {
      const body = { shortcut: normalizeShortcut(d.shortcut), title: d.title.trim(), body: d.body.trim(), queue_id: d.queueId || null }
      return d.id ? quickRepliesAPI.update(d.id, body) : quickRepliesAPI.create(body)
    },
    onMutate: () => setFormError(null),
    onSuccess: (saved, d) => {
      setDraft(null)
      showToast(d.id ? `Resposta /${saved.shortcut} salva.` : `Resposta /${saved.shortcut} criada.`)
      refresh()
    },
    onError: (err) => setFormError(quickReplyErrorMessage(err)),
  })
  const toggle = useMutation({
    mutationFn: (r: QuickReply) => quickRepliesAPI.update(r.id, { active: !r.active }),
    onMutate: () => setError(null),
    onSuccess: (saved) => {
      showToast(saved.active ? `Resposta /${saved.shortcut} reativada.` : `Resposta /${saved.shortcut} desativada.`)
      refresh()
    },
    onError: (err) => {
      setError(quickReplyErrorMessage(err))
      refresh()
    },
  })

  if (!access.isLoading && !canRead) {
    return (
      <div className="px-6 py-6 lg:px-8 lg:py-8">
        <PermissionState message="Você não tem permissão para ver as configurações." />
      </div>
    )
  }

  const items = list.data ?? []
  const shown = search.trim() ? filterQuickReplies(items, search.trim(), items.length) : items
  const problem = draft ? draftProblem(draft) : null
  const scopeName = (r: QuickReply) => (r.queue_id ? `Fila ${r.queue_name || '(removida)'}` : 'Toda a empresa')

  return (
    <div>
      <PageHeader
        title="Configurações"
        description="Preferências da organização."
        actions={canManage ? <Button onClick={() => { setFormError(null); setDraft({ ...EMPTY }) }}>+ Nova resposta</Button> : undefined}
      />
      <SettingsTabs />
      <div className="max-w-4xl space-y-4 px-6 py-6 lg:px-8 lg:py-8">
        <div>
          <h2 className="text-base font-semibold text-text-primary">Respostas rápidas</h2>
          <p className="text-sm text-text-secondary">
            Textos prontos para o atendimento. No campo de resposta, digite <kbd className="rounded border border-border-subtle px-1 font-mono text-xs">/</kbd> e o atalho para
            escolher um; o texto entra no campo e você revisa antes de enviar. Respostas de uma fila só aparecem nas conversas dela.
          </p>
        </div>
        {error && <ErrorState title="Não foi possível concluir" message={error} isDismissible onDismiss={() => setError(null)} />}
        {items.length > 0 && (
          <div className="max-w-sm">
            <SearchField placeholder="Buscar por atalho, título ou texto" value={search} onChange={(e) => setSearch(e.target.value)} onClear={() => setSearch('')} aria-label="Buscar respostas rápidas" />
          </div>
        )}
        {list.isLoading && <Skeleton className="h-40" />}
        {list.isError && <ErrorState message="Não foi possível carregar as respostas rápidas." action={{ label: 'Tentar novamente', onClick: () => { void list.refetch() } }} />}
        {list.isSuccess && items.length === 0 && (
          <EmptyState
            title="Nenhuma resposta rápida ainda"
            description={canManage ? 'Crie a primeira: por exemplo /boasvindas com a saudação da empresa.' : 'Um administrador cadastra as respostas rápidas.'}
          />
        )}
        {list.isSuccess && items.length > 0 && shown.length === 0 && <p className="text-sm text-text-secondary">Nenhuma resposta corresponde à busca.</p>}
        {shown.length > 0 && (
          <Card padding="compact">
            <ul className="divide-y divide-border-subtle" aria-label="Respostas rápidas">
              {shown.map((r) => (
                <li key={r.id} className="flex flex-wrap items-start justify-between gap-3 py-3" aria-label={`/${r.shortcut}`}>
                  <div className="min-w-0 flex-1">
                    <p className="flex flex-wrap items-center gap-2">
                      <span className="font-mono text-sm font-medium text-accent-primary">/{r.shortcut}</span>
                      <span className="font-medium text-text-primary">{r.title}</span>
                      {!r.active && <Badge size="sm">inativa</Badge>}
                    </p>
                    <p className="mt-0.5 line-clamp-2 whitespace-pre-line text-sm text-text-secondary">{r.body}</p>
                    <p className="mt-0.5 text-xs text-text-tertiary">{scopeName(r)}</p>
                  </div>
                  {canManage && (
                    <div className="flex flex-shrink-0 gap-2">
                      <Button size="sm" variant="secondary" onClick={() => { setFormError(null); setDraft({ id: r.id, shortcut: r.shortcut, title: r.title, body: r.body, queueId: r.queue_id ?? '' }) }}>
                        Editar
                      </Button>
                      {r.active ? (
                        <Button size="sm" variant="secondary" onClick={() => setDeactivating(r)}>Desativar</Button>
                      ) : (
                        <Button size="sm" variant="secondary" disabled={toggle.isPending} onClick={() => toggle.mutate(r)}>Reativar</Button>
                      )}
                    </div>
                  )}
                </li>
              ))}
            </ul>
          </Card>
        )}
        {!canManage && !access.isLoading && items.length > 0 && <p className="text-sm text-text-tertiary">Somente administradores podem alterar as respostas rápidas.</p>}
      </div>

      <Modal
        open={!!draft}
        title={draft?.id ? 'Editar resposta rápida' : 'Nova resposta rápida'}
        onClose={() => setDraft(null)}
        footer={
          <>
            <Button variant="secondary" size="sm" onClick={() => setDraft(null)}>Cancelar</Button>
            <Button size="sm" disabled={!!problem || save.isPending} isLoading={save.isPending} onClick={() => draft && save.mutate(draft)}>
              {draft?.id ? 'Salvar' : 'Criar resposta'}
            </Button>
          </>
        }
      >
        {draft && (
          <div className="space-y-4">
            <Input
              label="Atalho"
              value={draft.shortcut}
              maxLength={33}
              onChange={(e) => setDraft({ ...draft, shortcut: e.target.value })}
              helperText={`No campo de resposta: /${normalizeShortcut(draft.shortcut) || 'atalho'}`}
            />
            <Input label="Título" value={draft.title} maxLength={80} onChange={(e) => setDraft({ ...draft, title: e.target.value })} />
            <TextArea
              label="Texto"
              rows={5}
              maxLength={4000}
              value={draft.body}
              onChange={(e) => setDraft({ ...draft, body: e.target.value })}
              helperText={`Variáveis: ${QUICK_REPLY_VARIABLES.map((v) => `{${v.key}} (${v.label})`).join(', ')}. Sem o dado na tela, a variável fica como está para você completar.`}
            />
            <Field label="Onde aparece">
              <select aria-label="Onde aparece" className={selectClass} value={draft.queueId} onChange={(e) => setDraft({ ...draft, queueId: e.target.value })}>
                <option value="">Toda a empresa</option>
                {draft.queueId && !queues.data?.some((q) => q.id === draft.queueId) && <option value={draft.queueId}>Fila atual</option>}
                {queues.data?.map((q) => <option key={q.id} value={q.id}>Somente na fila {q.name}</option>)}
              </select>
            </Field>
            {problem && (draft.shortcut || draft.title || draft.body) && <p className="text-sm text-status-danger">{problem}</p>}
            {formError && <p role="alert" className="text-sm text-status-danger">{formError}</p>}
            <Notice>A resposta só é inserida no campo; nada é enviado ao cliente sem você clicar em enviar.</Notice>
          </div>
        )}
      </Modal>

      <ConfirmDialog
        open={!!deactivating}
        title={`Desativar /${deactivating?.shortcut ?? ''}?`}
        message="A resposta deixa de aparecer no campo de resposta. Ela continua aqui e pode ser reativada."
        confirmLabel="Desativar"
        destructive
        isPending={toggle.isPending}
        onCancel={() => setDeactivating(null)}
        onConfirm={() => {
          const r = deactivating!
          setDeactivating(null)
          toggle.mutate(r)
        }}
      />
    </div>
  )
}
