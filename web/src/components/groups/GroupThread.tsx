import { useMemo, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { useMutation, useInfiniteQuery, useQueryClient } from '@tanstack/react-query'
import { Badge, Button, ConfirmDialog, Icon } from '../primitives'
import { GroupCopilot } from './GroupCopilot'
import { useThreadScroll } from '../../hooks/useThreadScroll'
import {
  authorLabel,
  GROUP_PURPOSE_BADGE_VARIANT,
  GROUP_PURPOSE_LABEL,
  GROUP_PURPOSE_OPTIONS,
  GROUP_SUGGESTION_BADGE_VARIANT,
  GROUP_SUGGESTION_LABEL,
  messageText,
  sortGroupMessages,
} from '../../lib/groupModel'
import { groupErrorMessage, groupsAPI, type Group, type GroupMessage, type GroupPurpose } from '../../lib/groups'
import { RELATIONSHIP_LABEL } from '../../lib/contacts'
import { dayLabel } from '../../lib/inboxModel'
import { getTenantId } from '../../lib/session'
import { useAccess } from '../../lib/useAccess'
import { GroupAccountLink } from './GroupAccountLink'
import { GroupMessageMedia } from './GroupMessageMedia'
import { ParticipantProfileModal } from './ParticipantProfileModal'
import { CommunityContextLine } from '../communities/CommunityContextLine'
import { OpenAttendanceModal } from '../communities/OpenAttendanceModal'
import clsx from 'clsx'

interface Props {
  group: Group
  canManage: boolean
  onBack?: () => void
}

const POLL_MS = 15_000

// A group's stored messages, read-only. Same reading behaviour as a conversation (opens on the
// newest, follows what arrives, keeps position when older messages load) but no composer: nothing
// is ever sent to a group from here. New messages arrive by polling, not by the Inbox event stream,
// so a noisy group cannot make every open Inbox reload.
export function GroupThread({ group, canManage, onBack }: Props) {
  const tenantId = getTenantId()
  const queryClient = useQueryClient()
  const [confirmDelete, setConfirmDelete] = useState(false)
  const [deleting, setDeleting] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [editingParticipant, setEditingParticipant] = useState<string | null>(null)
  const [openingAttendance, setOpeningAttendance] = useState(false)
  const access = useAccess()
  const canOpenAttendance = access.can('conversation.claim')
  const navigate = useNavigate()

  // ADR-0062: the group as a channel of the normal inbox (queue, owner, finalize). Opening is idempotent.
  const openAttendance = useMutation({
    mutationFn: () => groupsAPI.openAttendance(group.id),
    onSuccess: (a) => {
      void queryClient.invalidateQueries({ queryKey: ['groups-list', tenantId] })
      navigate(`/inbox?conversation_id=${encodeURIComponent(a.conversation_id)}`)
    },
    onError: (err) => setError(groupErrorMessage(err)),
  })

  const setPurpose = useMutation({
    mutationFn: (purpose: GroupPurpose) => groupsAPI.setPurpose(group.id, purpose),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: ['groups-list', tenantId] }),
    onError: (err) => setError(groupErrorMessage(err)),
  })

  // ADR-0055: suggest-only AI classification, opt-in per group. Never acts, never sends anything —
  // only shows a suggestion next to each message for a human to review.
  const setAIObserver = useMutation({
    mutationFn: (aiObserverEnabled: boolean) => groupsAPI.setAIObserverEnabled(group.id, aiObserverEnabled),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: ['groups-list', tenantId] }),
    onError: (err) => setError(groupErrorMessage(err)),
  })

  // ADR-0058: the ONE exception to "nothing is sent to a group" — at most one group per tenant, and never one
  // linked to a customer account (enforced by the server either way).
  const setAlertChannel = useMutation({
    mutationFn: (isAlertChannel: boolean) => groupsAPI.setAlertChannel(group.id, isAlertChannel),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: ['groups-list', tenantId] }),
    onError: (err) => setError(groupErrorMessage(err)),
  })

  const { data, hasNextPage, isFetchingNextPage, fetchNextPage, isLoading } = useInfiniteQuery({
    queryKey: ['group-messages', tenantId, group.id],
    initialPageParam: '' as string,
    queryFn: ({ pageParam }) => groupsAPI.messages(group.id, pageParam || undefined),
    getNextPageParam: (last) => (last.has_more && last.next_cursor ? last.next_cursor : undefined),
    enabled: !!tenantId,
    refetchInterval: POLL_MS,
  })

  const messages: GroupMessage[] = useMemo(() => sortGroupMessages(data?.pages.flatMap((p) => p.items) ?? []), [data])
  const { scrollRef, contentRef, atBottom, onScroll, requestOlder, jumpToBottom } = useThreadScroll({
    threadKey: group.id,
    messages,
    hasMore: !!hasNextPage,
    isFetchingMore: isFetchingNextPage,
    fetchMore: fetchNextPage,
  })

  const deleteHistory = async () => {
    setDeleting(true)
    setError(null)
    try {
      await groupsAPI.deleteHistory(group.id)
      setConfirmDelete(false)
      await queryClient.invalidateQueries({ queryKey: ['group-messages', tenantId, group.id] })
      await queryClient.invalidateQueries({ queryKey: ['groups-list', tenantId] })
    } catch (err) {
      setError(groupErrorMessage(err))
      setConfirmDelete(false)
    } finally {
      setDeleting(false)
    }
  }

  return (
    <div className="flex h-full flex-col bg-surface">
      <div className="flex flex-wrap items-center justify-between gap-3 border-b border-border-subtle px-4 py-2.5">
        <div className="flex min-w-0 items-center gap-3">
          {onBack && (
            <button type="button" onClick={onBack} title="Voltar" className="rounded-control p-1 hover:bg-surface-muted lg:hidden">
              <Icon name="arrow-left" />
            </button>
          )}
          <div className="min-w-0">
            <h3 className="truncate font-semibold text-text-primary">{group.name || 'Grupo sem nome'}</h3>
            <p className="text-xs text-text-secondary">Somente leitura · nada é enviado ao grupo</p>
            <div className="mt-1">
              <GroupAccountLink group={group} canManage={canManage} />
            </div>
            <CommunityContextLine groupId={group.id} />
          </div>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {canManage ? (
            <label className="flex items-center gap-1.5">
              <span className="sr-only">Classificação do grupo</span>
              <select
                aria-label="Classificação do grupo"
                value={group.purpose}
                disabled={setPurpose.isPending}
                onChange={(e) => setPurpose.mutate(e.target.value as GroupPurpose)}
                className="rounded-control border border-border-subtle bg-surface px-2 py-1 text-xs text-text-primary focus:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary"
              >
                {GROUP_PURPOSE_OPTIONS.map((o) => (
                  <option key={o.value} value={o.value}>
                    {o.label}
                  </option>
                ))}
              </select>
            </label>
          ) : (
            <Badge variant={GROUP_PURPOSE_BADGE_VARIANT[group.purpose]} size="sm">
              {GROUP_PURPOSE_LABEL[group.purpose]}
            </Badge>
          )}
          {canManage && (
            <label className="flex items-center gap-1.5 text-xs text-text-secondary" title="Sugestão de IA por mensagem, só para revisão interna — nada é enviado ao grupo">
              <input
                type="checkbox"
                checked={group.ai_observer_enabled}
                disabled={setAIObserver.isPending || !group.enabled}
                onChange={(e) => setAIObserver.mutate(e.target.checked)}
                className="h-3.5 w-3.5 rounded border-border-subtle"
              />
              IA observadora
            </label>
          )}
          {canManage && (() => {
            const isInternal = group.purpose === 'internal_management' || group.purpose === 'internal_team'
            return (
              <label
                className="flex items-center gap-1.5 text-xs text-text-secondary"
                title={
                  group.account_id
                    ? 'Um grupo vinculado a um cliente não pode ser o canal de alerta'
                    : !isInternal
                      ? 'Canal de alerta exige um grupo classificado como Interno · Gestão ou Interno · Equipe'
                      : 'Canal de alerta: recebe uma mensagem real quando o SLA de uma conversa estoura. No máximo um grupo por conta, nunca um grupo de cliente.'
                }
              >
                <input
                  type="checkbox"
                  checked={group.is_alert_channel}
                  disabled={setAlertChannel.isPending || !group.enabled || !!group.account_id || !isInternal}
                  onChange={(e) => setAlertChannel.mutate(e.target.checked)}
                  className="h-3.5 w-3.5 rounded border-border-subtle"
                />
                Canal de alerta
              </label>
            )
          })()}
          {group.attendance_available && group.open_conversation_id && (
            <Button size="sm" variant="secondary" onClick={() => navigate(`/inbox?conversation_id=${encodeURIComponent(group.open_conversation_id!)}`)}>
              Ver atendimento
            </Button>
          )}
          {group.attendance_available && !group.open_conversation_id && canManage && (
            <Button
              size="sm"
              variant="primary"
              onClick={() => openAttendance.mutate()}
              disabled={openAttendance.isPending || !group.enabled}
              title={group.enabled ? 'Coloca o grupo na caixa de conversas, com fila e responsável' : 'Ative a leitura do grupo para atendê-lo'}
            >
              Abrir atendimento
            </Button>
          )}
          {/* ADR-0061 (Comunidades) Decisão 2: com o atendimento de grupo-conversa indisponível, a única forma de um grupo ganhar fila/SLA é o clique explícito do agente, nomeando uma pessoa. */}
          {canOpenAttendance && !group.attendance_available && (
            <Button size="sm" variant="secondary" onClick={() => setOpeningAttendance(true)}>
              Abrir atendimento
            </Button>
          )}
          {/* renders nothing unless the group copilot exists for this tenant and person (ADR-0060) */}
          <GroupCopilot group={group} />
          {canManage && (
            <Button size="sm" variant="tertiary" onClick={() => setConfirmDelete(true)} disabled={messages.length === 0 && !hasNextPage}>
              Apagar histórico
            </Button>
          )}
        </div>
      </div>

      {error && (
        <p role="alert" className="border-b border-border-subtle bg-status-danger-soft px-4 py-2 text-xs text-status-danger">
          {error}
        </p>
      )}

      <div className="relative min-h-0 flex-1">
        <div ref={scrollRef} onScroll={onScroll} className="absolute inset-0 overflow-y-auto">
          <div ref={contentRef} className="flex min-h-full flex-col justify-end gap-0.5 px-3 py-2">
            {hasNextPage && (
              <button
                type="button"
                onClick={requestOlder}
                disabled={isFetchingNextPage}
                className="mx-auto mb-1 rounded-pill bg-surface-muted px-3 py-1 text-xs text-text-secondary hover:bg-surface-tertiary disabled:opacity-60"
              >
                {isFetchingNextPage ? 'Carregando mensagens anteriores...' : 'Carregar mensagens anteriores'}
              </button>
            )}
            {isLoading ? (
              <div className="py-10 text-center text-sm text-text-tertiary">Carregando...</div>
            ) : messages.length === 0 ? (
              <div className="py-10 text-center text-sm text-text-tertiary">Nenhuma mensagem guardada ainda.</div>
            ) : (
              messages.map((m, i) => {
                const prev = i > 0 ? messages[i - 1] : null
                const day = dayLabel(m.sent_at)
                const newDay = !prev || dayLabel(prev.sent_at) !== day
                const newAuthor = newDay || !prev || authorLabel(prev) !== authorLabel(m)
                return (
                  <div key={m.id} className={newAuthor && prev ? 'mt-1.5' : undefined}>
                    {newDay && (
                      <div className="my-2 flex justify-center">
                        <span className="rounded-pill bg-surface-muted px-3 py-0.5 text-[11px] text-text-secondary">{day}</span>
                      </div>
                    )}
                    <div className={clsx('flex', m.from_me ? 'justify-end' : 'justify-start')}>
                      <div
                        className={clsx(
                          'max-w-[75%] rounded-lg px-3 py-1.5 text-sm leading-snug',
                          m.from_me ? 'rounded-br-none bg-accent-primary-soft text-text-primary' : 'rounded-bl-none bg-surface-muted text-text-primary',
                        )}
                      >
                        {newAuthor && !m.from_me && (
                          <p className="mb-0.5 flex items-center gap-1 text-xs font-semibold text-accent-primary">
                            <span>{authorLabel(m)}</span>
                            {m.company_name && (
                              <span className="font-normal text-text-tertiary">
                                · {m.company_name}
                                {m.company_role && ` · ${RELATIONSHIP_LABEL[m.company_role]}`}
                                {m.is_downstream_client && ' · Cliente'}
                              </span>
                            )}
                            {canManage && m.participant_id && (
                              <button
                                type="button"
                                title="Identificar participante"
                                aria-label="Identificar participante"
                                onClick={() => setEditingParticipant(m.participant_id)}
                                className="rounded-control p-0.5 text-text-tertiary hover:bg-surface-hover hover:text-text-primary"
                              >
                                <Icon name="edit" size={12} />
                              </button>
                            )}
                          </p>
                        )}
                        {m.body.trim() && (
                          <p className="break-words whitespace-pre-wrap">{messageText(m)}</p>
                        )}
                        <GroupMessageMedia tenantId={tenantId} groupId={group.id} message={m} />
                        {!m.body.trim() && m.message_type !== 'image' && m.message_type !== 'document' && (
                          <p className="italic text-text-secondary">{messageText(m)}</p>
                        )}
                        {canManage && m.suggestion && (
                          <div className="mt-1" title={m.suggestion.summary}>
                            <div className="flex items-center gap-1.5">
                              <Badge variant={GROUP_SUGGESTION_BADGE_VARIANT[m.suggestion.category]} size="sm">
                                IA: {GROUP_SUGGESTION_LABEL[m.suggestion.category]}
                              </Badge>
                              <span className="truncate text-[11px] text-text-secondary">{m.suggestion.summary}</span>
                            </div>
                            {m.suggestion.suggested_action && (
                              <p className="mt-0.5 truncate text-[11px] italic text-text-tertiary">
                                Sugestão: {m.suggestion.suggested_action}
                              </p>
                            )}
                          </div>
                        )}
                        <time className="mt-0.5 block text-right text-[11px] text-text-secondary">
                          {new Date(m.sent_at).toLocaleTimeString('pt-BR', { hour: '2-digit', minute: '2-digit' })}
                        </time>
                      </div>
                    </div>
                  </div>
                )
              })
            )}
          </div>
        </div>
        {!atBottom && (
          <button
            type="button"
            onClick={jumpToBottom}
            aria-label="Ir para a última mensagem"
            className="absolute bottom-3 right-4 flex h-9 w-9 items-center justify-center rounded-full border border-border-subtle bg-surface text-text-secondary shadow-sm hover:bg-surface-muted"
          >
            <Icon name="arrow-left" size={16} className="-rotate-90" />
          </button>
        )}
      </div>

      <div className="border-t border-border-subtle px-4 py-2 text-xs text-text-tertiary">
        As respostas a este grupo não são enviadas pelo OMNIRA. Esta área só lê.
      </div>

      <ConfirmDialog
        open={confirmDelete}
        title="Apagar o histórico deste grupo?"
        message="Todas as mensagens guardadas deste grupo são apagadas do OMNIRA, inclusive do arquivo no disco externo, e não podem ser recuperadas por aqui. Cópias de segurança já feitas ainda podem conter essas mensagens até expirarem (7 dias no servidor, 30 na nuvem e 35 no disco externo). O grupo continua habilitado e as novas mensagens voltam a ser guardadas."
        confirmLabel="Apagar histórico"
        destructive
        isPending={deleting}
        onConfirm={() => void deleteHistory()}
        onCancel={() => setConfirmDelete(false)}
      />
      {canManage && (
        <ParticipantProfileModal
          open={!!editingParticipant}
          groupId={group.id}
          participantId={editingParticipant}
          onClose={() => setEditingParticipant(null)}
        />
      )}
      {canOpenAttendance && !group.attendance_available && (
        <OpenAttendanceModal groupId={group.id} groupName={group.name} open={openingAttendance} onClose={() => setOpeningAttendance(false)} />
      )}
    </div>
  )
}
