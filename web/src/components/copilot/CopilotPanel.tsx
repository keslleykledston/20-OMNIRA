import React, { useEffect, useMemo, useRef, useState } from 'react'
import { useQuery } from '@tanstack/react-query'
import axios from 'axios'
import clsx from 'clsx'
import { getTenantId } from '../../lib/session'
import { getActingHub, scopedHeaders, tenantBase, type DelegatedTarget } from '../../lib/acting'
import { SESSION_STATUS_LABEL, serviceAPI } from '../../lib/serviceContext'
import { contextViewAPI } from '../../lib/contextView'
import { topicsAPI } from '../../lib/topics'
import { crmTicketsAPI, type CrmTicketDetail, type CrmTicketList, type CrmTicketSummary } from '../../lib/crmTickets'
import { copilotAPI, type CopilotMessage, type CopilotProposal, type CopilotSession, type CopilotStatus } from '../../lib/copilot'
import { addConversationTicketNote, updateConversationTicketStatus } from '../../lib/tickets'
import { useAccess } from '../../lib/useAccess'
import { Button, Icon } from '../primitives'
import ContextPane from '../inbox/ContextPane'
import DelegatedContextPane from '../inbox/DelegatedContextPane'
import ServiceSessionPanel from '../service/ServiceSessionPanel'
import UnsavedChangesGuard from '../UnsavedChangesGuard'
import { TicketFollowupDialog } from '../TicketFollowupDialog'
import { serviceSessionKey } from '../service/ProtocolTag'
import { setComposerDraft, getComposerDraft } from '../inbox/MessageComposer'
import StructuredBlocks from './StructuredBlocks'
import { copilotFailureMessage, copilotProposalStateLabel } from '../../lib/copilotStates'
import { COPILOT_FOCUS_EVENT, MAX_FOCUS_MESSAGES, type CopilotFocusDetail } from '../../lib/copilotFocus'
import { COPILOT_ACCESS_DROPPED_EVENT } from '../../lib/accessRevocation'

type Tab = 'Contexto' | 'Chamados' | 'Copiloto'
type Size = 'collapsed' | 'normal' | 'expanded'
const SIZE_KEY = 'omnira.copilot.size'
const SIZE_WIDTH: Record<Exclude<Size, 'collapsed'>, string> = { normal: 'minmax(340px, 23vw)', expanded: 'minmax(460px, 30vw)' }
const stateLabel: Record<string, string> = { crm_unavailable: 'CRM indisponível', credential_invalid: 'Credencial inválida', unauthorized: 'Sem autorização para consultar o CRM', not_configured: 'CRM não configurado' }
function proposalBody(proposal: CopilotProposal): Array<[string, string]> {
  const p = proposal.payload as Record<string, unknown>
  const rows: Array<[string, string]> = []
  if (typeof p.subject === 'string') rows.push(['Assunto', p.subject])
  if (typeof p.external_ticket_id === 'string') rows.push(['Chamado', `#${p.external_ticket_id}`])
  if (typeof p.status_code === 'string') rows.push(['Novo status (código)', p.status_code])
  if (typeof p.description === 'string') rows.push(['Descrição', p.description])
  if (typeof p.text === 'string') rows.push(['Texto', p.text])
  if (proposal.kind === 'ticket_followup') rows.push(['Visibilidade', p.private === true ? 'Privada · só a equipe vê' : 'Pública · o cliente pode ver'])
  return rows
}
const proposalLabel: Record<string, string> = { reply_draft: 'Rascunho de resposta', internal_note: 'Nota interna', new_demand: 'Nova ocorrência', new_ticket: 'Novo chamado', ticket_followup: 'Informação no chamado', ticket_status: 'Alteração de status', link_ticket: 'Vínculo de chamado' }
const proposalStateIcon: Record<string, 'clock' | 'check-circle' | 'close' | 'shield-alert'> = {
  proposed: 'clock', confirmed: 'check-circle', executing: 'clock', done: 'check-circle', cancelled: 'close', expired: 'clock', uncertain: 'shield-alert',
}
function truthLabel(level: string) {
  if (level === 'system_verified' || level === 'provider_verified' || level === 'human_confirmed') return 'Comprovado'
  if (level === 'customer_confirmed' || level === 'said_in_group' || level === 'reported') return 'Relatado'
  if (level === 'suggestion' || level === 'suggested_action') return 'Sugestão'
  return 'Inferência'
}
function pendingLabel(kind: string, status: string) {
  if (status === 'confirmed' || status === 'dismissed' || status === 'resolved') return 'Resolvido'
  if (kind === 'commitment') return 'Em tratamento'
  if (kind === 'suggested_action') return 'Aguardando'
  return 'Pendente'
}
const timelineTypeLabel = (type: string) => ({ created: 'Criado', status: 'Status alterado', note: 'Nota', followup: 'Informação', attachment: 'Anexo', assigned: 'Responsável alterado' }[type] || 'Atualização');

/** What a refused/failed Copilot request means for the person. Inside a Hub context a 404 is the server's own switch for the delegated Copilot being off (the same answer an unmarked route gives). */
function copilotFailureState(err: any, delegated: boolean): CopilotStatus['state'] {
  if (err?.status === 403) return 'not_permitted'
  if (err?.code === 'disabled' || (delegated && err?.status === 404)) return 'disabled'
  if (err?.code === 'no_budget') return 'no_budget'
  return 'unavailable'
}

interface Props {
  conversationId: string; onOpenConversation?: (id: string) => void; onSentToQueue?: () => void; draftKey: string; onSizeChange?: (size: Size) => void; inDrawer?: boolean
  onNavigateToMessage?: (messageId: string) => void
  sizeOverride?: Size
  operationName?: string
  /** The instance and the Hub this panel works on when it is NOT the session's own tenant (the Hub's inbox): every request names both and every cache is keyed by both. Absent = the session's tenant, as always. */
  target?: DelegatedTarget
  /** The keys the server says the person holds in that instance (HubItemDetail.access.keys). Absent = the session's own /me/access. The server still decides every request. */
  can?: (key: string) => boolean
  /** What the "Detalhes" area of the Contexto tab shows. Absent = the member's ContextPane (or, inside an instance entered as a Hub agent, its delegated card). */
  renderDetails?: () => React.ReactNode
  /** The "Detalhes" area starts open (the Hub's item keeps its useful sections one glance away). */
  detailsOpen?: boolean
}
export default function CopilotPanel({ conversationId, onOpenConversation, onSentToQueue, draftKey, onSizeChange, onNavigateToMessage, sizeOverride, operationName, inDrawer = false, target: targetProp, can: canProp, renderDetails, detailsOpen = false }: Props) {
  // a stable object: the effects below depend on WHICH company and Hub, never on the identity of the prop
  const target = useMemo(() => (targetProp ? { tenantId: targetProp.tenantId, hubId: targetProp.hubId } : undefined), [targetProp?.tenantId, targetProp?.hubId]) // eslint-disable-line react-hooks/exhaustive-deps
  const tenantId = target?.tenantId ?? getTenantId()
  // the Hub this panel acts through (the target's, or the one the whole tab is acting for): part of every cache key and of the context identity
  const ctxHub = target?.hubId ?? getActingHub()
  const delegatedMode = !!ctxHub
  const scope: string[] = ctxHub ? [ctxHub] : []
  const access = useAccess(!canProp)
  const can = canProp ?? access.can
  const canTickets = can('ticket.read') || can('ticket.create')
  const [storedSize, setSize] = useState<Size>(() => (localStorage.getItem(SIZE_KEY) as Size) || 'normal')
  // inside the drawer (narrow screens) the size controls make no sense and would sit under the drawer's own close button
  const size: Size = inDrawer ? 'normal' : sizeOverride ?? storedSize
  const [tab, setTab] = useState<Tab>('Contexto')
  // messages (files) the agent pointed at with "Analisar com o Copiloto": named to the model on the next question, which looks at them through inspect_media
  const [focusIds, setFocusIds] = useState<string[]>([])
  const [details, setDetails] = useState(detailsOpen)
  const [ticketFilter, setTicketFilter] = useState<'all' | 'active' | 'history'>('all')
  const [ticketSearch, setTicketSearch] = useState('')
  const [ticketPage, setTicketPage] = useState(1)
  const [ticket, setTicket] = useState<CrmTicketSummary | null>(null)
  const [ticketDetail, setTicketDetail] = useState<CrmTicketDetail | null>(null)
  const [ticketActionText, setTicketActionText] = useState('')
  const [ticketStatusText, setTicketStatusText] = useState('')
  const [followupOpen, setFollowupOpen] = useState(false)
  const [ticketActionState, setTicketActionState] = useState('')
  const [question, setQuestion] = useState('')
  const [copilotState, setCopilotState] = useState<CopilotStatus['state'] | 'loading'>('loading')
  const [session, setSession] = useState<CopilotSession | null>(null)
  const [messages, setMessages] = useState<CopilotMessage[]>([])
  const [proposals, setProposals] = useState<CopilotProposal[]>([])
  const [sending, setSending] = useState(false)
  const [draftProposal, setDraftProposal] = useState<string | null>(null)
  const [draftText, setDraftText] = useState('')
  const [confirmReplace, setConfirmReplace] = useState(false)
  const [busyProposal, setBusyProposal] = useState<string | null>(null)
  const [editingProposal, setEditingProposal] = useState<string | null>(null)
  const [proposalEdit, setProposalEdit] = useState({ subject: '', description: '', text: '' })
  const currentContext = useRef('')
  const requestVersion = useRef(0)
  // HML.04: bumped when the Hub says this person's access changed (lib/accessRevocation.ts). Like another attendance, it makes everything the panel holds, and every answer still on its way, inert;
  // the server then decides again what the panel may show.
  const [accessEpoch, setAccessEpoch] = useState(0)
  // the question on its way: aborted when the Hub says the access changed (the server then cancels its own model/CRM calls; never anything the person confirmed: confirmations are not aborted)
  const askAbort = useRef<AbortController | null>(null)
  const scrollRef = useRef<HTMLDivElement>(null)
  const setPanelSize = (next: Size) => { setSize(next); localStorage.setItem(SIZE_KEY, next); onSizeChange?.(next) }

  // The identity of what is on screen: Hub (when delegated), company of the instance, conversation, company of the attendance. Every answer that arrives for another identity is discarded.
  const contextKey = `${ctxHub}:${tenantId}:${conversationId}`
  const conversation = useQuery({
    queryKey: ['copilot-conversation', tenantId, conversationId, ...scope],
    queryFn: async () => (await axios.get(`${tenantBase(target)}/inbox/conversations/${conversationId}`, { headers: scopedHeaders(target) })).data as { contact_name?: string; group_name?: string; conversation_kind?: string; group_account_name?: string; assigned_to_name?: string; status?: string; contact_id?: string; crm_contact_id?: string },
    enabled: !!tenantId && !!conversationId && (!target || can('conversation.read')),
  })
  const service = useQuery({ queryKey: serviceSessionKey(conversationId, target, !target && delegatedMode), queryFn: () => serviceAPI.ofConversation(conversationId, target), enabled: !!tenantId && !!conversationId && (!target || can('service.read')), retry: false })
  const companyContext = useQuery({ queryKey: ['copilot-contact-company-context', tenantId, conversation.data?.contact_id, ...scope], queryFn: () => serviceAPI.contactContext(conversation.data!.contact_id!, target), enabled: !!conversation.data?.contact_id && (!target || can('service.read')), retry: false })
  const context = useQuery({ queryKey: ['inbox-context-view', tenantId, conversationId, ...scope], queryFn: () => contextViewAPI.get(conversationId, target), enabled: !!tenantId && !!conversationId && (!target || can('conversation.read')), retry: false })
  // topics are the member's own routes (not delegable): a Hub context never asks for them
  const topics = useQuery({ queryKey: ['copilot-topics', tenantId, conversationId, ...scope], queryFn: () => topicsAPI.listForConversation(conversationId), enabled: !!tenantId && !!conversationId && !delegatedMode, retry: false })
  const companyId = service.data?.customer_id || undefined
  const tickets = useQuery({
    queryKey: ['crm-company-tickets', tenantId, conversationId, companyId, ticketFilter, ticketPage, ticketSearch, ...scope],
    queryFn: () => crmTicketsAPI.list(conversationId, { company_id: companyId, scope: ticketFilter, page: ticketPage, page_size: 20, q: ticketSearch.trim() || undefined }, target),
    enabled: !!tenantId && !!conversationId && canTickets, retry: false,
  })

  // A session belongs to the active Hub/instance/conversation/company. Incrementing the generation makes every late result inert (a late answer never shows in another attendance).
  useEffect(() => {
    const generation = ++requestVersion.current
    const key = `${contextKey}:${companyId || ''}:${accessEpoch}`
    currentContext.current = key
    setSession(null); setMessages([]); setProposals([]); setCopilotState('loading')
    setTicket(null); setTicketDetail(null)
    setConfirmReplace(false); setDraftProposal(null); setDraftText(''); setSending(false); setBusyProposal(null)
    if (!tenantId || !conversationId) return () => { requestVersion.current++ }
    void (async () => {
      try {
        const status = await copilotAPI.status(conversationId, target)
        if (generation !== requestVersion.current || currentContext.current !== key) return
        if (status.state !== 'ok') { setCopilotState(status.state); return }
        const data = await copilotAPI.session(conversationId, companyId, target)
        if (generation !== requestVersion.current || currentContext.current !== key) return
        if ((data.company_id || '') !== (companyId || '')) { setCopilotState('unavailable'); return }
        setSession(data); setMessages(data.messages ?? []); setProposals(data.proposals ?? []); setCopilotState('ok')
      } catch (err: any) {
        if (generation !== requestVersion.current) return
        setCopilotState(copilotFailureState(err, delegatedMode))
      }
    })()
    return () => { requestVersion.current++ }
  }, [tenantId, ctxHub, conversationId, companyId, accessEpoch]) // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (!ctxHub) return
    const onDropped = (event: Event) => {
      if ((event as CustomEvent<{ hubId?: string }>).detail?.hubId !== ctxHub) return
      askAbort.current?.abort()
      askAbort.current = null
      setAccessEpoch((n) => n + 1)
    }
    window.addEventListener(COPILOT_ACCESS_DROPPED_EVENT, onDropped)
    return () => window.removeEventListener(COPILOT_ACCESS_DROPPED_EVENT, onDropped)
  }, [ctxHub])

  // Another attendance (or company/operation) starts clean: what was typed for the previous one (question, ticket note, status code, search) is NOT carried over.
  // The company of the SAME attendance resolving later does not clear what is being typed.
  useEffect(() => {
    setFocusIds([]); setQuestion(''); setTicketActionText(''); setTicketStatusText(''); setTicketActionState(''); setFollowupOpen(false); setTicketSearch(''); setTicketPage(1)
  }, [tenantId, ctxHub, conversationId])

  // the conversation scrolls to its newest message; Contexto and Chamados always open at the top
  useEffect(() => { if (scrollRef.current) scrollRef.current.scrollTop = tab === 'Copiloto' ? scrollRef.current.scrollHeight : 0 }, [messages, proposals, tab])
  useEffect(() => { setTicketPage(1) }, [ticketFilter, ticketSearch, companyId])
  const companyName = service.data?.customer_id
    ? conversation.data?.conversation_kind === 'group'
      ? conversation.data?.group_account_name || 'Sem empresa vinculada'
      : companyContext.data?.customers.find((item) => item.id === service.data?.customer_id)?.name || 'Empresa do atendimento'
    : conversation.data?.conversation_kind === 'group' ? conversation.data?.group_account_name || 'Sem empresa vinculada' : 'Empresa não selecionada'
  const displayName = conversation.data?.conversation_kind === 'group' ? conversation.data.group_name || 'Grupo' : conversation.data?.contact_name || 'Contato'
  const identityLoading = conversation.isLoading || service.isLoading || (!!service.data?.customer_id && companyContext.isLoading)
  const attendanceLabel = conversation.data?.status === 'closed' ? 'Encerrado' : conversation.data?.status === 'waiting' ? 'Aguardando' : 'Em andamento'
  const summaryFacts = useMemo(() => context.data?.topics.flatMap((topic) => topic.facts.map((fact) => ({ ...fact, topic: topic.title }))) ?? [], [context.data])
  const contextDirty = !!question.trim() || confirmReplace

  useEffect(() => {
    const onFocus = (event: Event) => {
      const d = (event as CustomEvent<CopilotFocusDetail>).detail
      if (!d || d.conversationId !== conversationId || (copilotState !== 'ok' && copilotState !== 'loading')) return
      d.handled = true
      setFocusIds((ids) => (ids.includes(d.messageId) ? ids : [...ids, d.messageId].slice(-MAX_FOCUS_MESSAGES)))
      setQuestion((q) => q.trim() ? q : 'Analise este arquivo e diga o que é relevante para o atendimento.')
      setTab('Copiloto')
      window.setTimeout(() => document.getElementById('copilot-question')?.focus(), 0)
    }
    window.addEventListener(COPILOT_FOCUS_EVENT, onFocus)
    return () => window.removeEventListener(COPILOT_FOCUS_EVENT, onFocus)
  }, [conversationId, copilotState])

  async function sendQuestion(text = question) {
    if (!text.trim() || sending || copilotState !== 'ok') return
    const generation = requestVersion.current
    const key = currentContext.current
    const userMessage: CopilotMessage = { id: `local-${crypto.randomUUID()}`, role: 'user', text: text.trim(), created_at: new Date().toISOString(), sources: [], uncertainty: 'none' }
    setMessages((list) => [...list, userMessage]); setQuestion(''); setSending(true); setTab('Copiloto')
    const abort = new AbortController()
    askAbort.current = abort
    try {
      const result = await copilotAPI.send(conversationId, { session_id: session?.session_id, text: text.trim(), company_id: companyId, client_request_id: crypto.randomUUID(), ...(focusIds.length ? { focus_message_ids: focusIds } : {}) }, target, abort.signal)
      setFocusIds([])
      if (generation !== requestVersion.current || key !== currentContext.current) return
      setMessages((list) => [...list, result.message]); setProposals((list) => [...list, ...(result.proposals ?? [])])
    } catch (err: any) {
      if (generation !== requestVersion.current || key !== currentContext.current) return
      if (err?.status === 429 || err?.status === 409) { setMessages((list) => [...list, { id: `local-${crypto.randomUUID()}`, role: 'assistant', text: err.status === 429 ? 'Aguarde a resposta anterior terminar antes de enviar outra pergunta.' : 'O contexto mudou (outra empresa ou sessão). Atualize o painel e pergunte de novo.', created_at: new Date().toISOString(), sources: [], uncertainty: 'none' }]); return }
      setCopilotState(copilotFailureState(err, delegatedMode)); setTicketActionState(copilotFailureMessage({ code: err?.code, status: err?.status }))
    } finally { if (askAbort.current === abort) askAbort.current = null; if (generation === requestVersion.current) setSending(false) }
  }

  async function openTicket(item: CrmTicketSummary) {
    const key = currentContext.current
    setTicket(item); setTicketDetail(null); setTicketActionState('')
    try {
      const data = await crmTicketsAPI.detail(conversationId, item.external_id, companyId, target)
      if (currentContext.current === key) setTicketDetail(data)
    } catch (err: any) { if (currentContext.current === key) setTicketActionState(crmError(err)) }
  }
  function crmError(err: any) {
    if (err?.status === 403) return 'Sem autorização para esta ação.'
    if (err?.status === 409) return 'O contexto mudou. Atualize os dados antes de continuar.'
    if (err?.status === 503 || !err?.status) return 'CRM indisponível. O restante do atendimento continua funcionando.'
    return 'Não foi possível carregar este chamado.'
  }
  async function ticketAction(kind: 'note' | 'status') {
    if (!ticket) return
    const key = currentContext.current // an answer for another attendance/company/operation is dropped
    const stale = () => key !== currentContext.current
    setTicketActionState('Salvando…')
    try {
      const requestId = crypto.randomUUID()
      if (kind === 'note') {
        if (!ticketActionText.trim()) return
        const result = await addConversationTicketNote({ conversationId, content: ticketActionText.trim(), isPrivate: true, idempotencyKey: requestId, target })
        if (stale()) return
        if (result.kind !== 'ok') { setTicketActionState(result.kind === 'uncertain' ? 'Resultado incerto. Confira o histórico no CRM antes de tentar novamente.' : result.kind === 'forbidden' ? 'Sem autorização para adicionar nota.' : 'Não foi possível registrar a nota.'); return }
        setTicketActionText('')
      } else {
        if (!ticketStatusText.trim()) return
        const result = await updateConversationTicketStatus({ conversationId, targetStatus: ticketStatusText.trim(), idempotencyKey: requestId, target })
        if (stale()) return
        if (result.kind !== 'ok') { setTicketActionState(result.kind === 'network_error' || result.kind === 'reconciliation_required' ? 'Resultado incerto. Confira o chamado no CRM antes de tentar novamente.' : result.kind === 'forbidden' ? 'Sem autorização para alterar o status.' : 'Não foi possível alterar o status.'); return }
        setTicketStatusText('')
      }
      setTicketActionState('Alteração registrada.'); const fresh = await crmTicketsAPI.detail(conversationId, ticket.external_id, companyId, target)
      if (!stale()) setTicketDetail(fresh)
    } catch (err: any) { if (!stale()) setTicketActionState(crmError(err)) }
  }
  async function linkTicket() {
    if (!ticket) return
    if (!window.confirm(`Vincular o chamado #${ticket.number} a este atendimento?`)) return
    const key = currentContext.current
    try {
      await crmTicketsAPI.link(conversationId, ticket.external_id, crypto.randomUUID(), target)
      if (key !== currentContext.current) return
      setTicketActionState('Chamado vinculado.')
      const fresh = await crmTicketsAPI.detail(conversationId, ticket.external_id, companyId, target)
      if (key === currentContext.current) setTicketDetail(fresh)
    } catch (err) { if (key === currentContext.current) setTicketActionState(crmError(err)) }
  }
  function applyProposalDraft(proposal: CopilotProposal) {
    if (proposal.kind !== 'reply_draft') return
    const text = String(proposal.payload.text ?? proposal.payload.reply ?? proposal.summary ?? '')
    if (getComposerDraft(draftKey).trim()) { setDraftProposal(proposal.id); setDraftText(text); setConfirmReplace(true); return }
    setComposerDraft(draftKey, text); setTicketActionState('Rascunho copiado ao compositor. Revise antes de enviar.')
  }
  function applyDraft(replace: boolean) {
    if (draftProposal && replace) setComposerDraft(draftKey, draftText)
    setConfirmReplace(false); setDraftProposal(null)
  }
  async function proposalAction(proposal: CopilotProposal, action: 'edit' | 'confirm' | 'cancel') {
    const generation = requestVersion.current
    const key = currentContext.current
    const stale = () => generation !== requestVersion.current || key !== currentContext.current // another attendance/company/operation is on screen now
    setBusyProposal(proposal.id)
    try {
      let updated: CopilotProposal
      if (action === 'edit') {
        const payload = { ...proposal.payload }
        if (proposalEdit.subject) payload.subject = proposalEdit.subject
        if (proposalEdit.description) payload.description = proposalEdit.description
        if (proposalEdit.text) payload.text = proposalEdit.text
        updated = await copilotAPI.edit(conversationId, proposal.id, payload, companyId, target)
        setEditingProposal(null)
      } else if (action === 'cancel') { await copilotAPI.cancel(conversationId, proposal.id, companyId, target); updated = { ...proposal, state: 'cancelled' } }
      else {
        if (!window.confirm(`Confirmar “${proposal.summary}” para ${companyName}?\n\n${proposalBody(proposal).map(([k, v]) => `${k}: ${v}`).join('\n\n')}`)) return
        updated = await copilotAPI.confirm(conversationId, proposal.id, proposal.payload_hash, crypto.randomUUID(), companyId, target)
      }
      if (stale()) return
      setProposals((list) => list.map((item) => item.id === updated.id ? updated : item))
    } catch (err: any) { if (stale()) return; setTicketActionState(err?.code === 'not_enabled' ? 'A execução desta ação ainda não está habilitada. Nada foi enviado.' : err?.status === 409 ? 'A proposta mudou ou expirou. Revise o conteúdo antes de confirmar.' : copilotFailureMessage({ code: err?.code, status: err?.status })) }
    finally { if (!stale()) setBusyProposal(null) }
  }

  // The "Detalhes" area: the caller's own (the Hub's item keeps its sections), else the member's pane, else — inside an instance entered as a Hub agent — the delegated card
  const detailsContent = renderDetails ? renderDetails() : target ? null : delegatedMode ? <DelegatedContextPane conversationId={conversationId} /> : <ContextPane conversationId={conversationId} onOpenConversation={onOpenConversation} onSentToQueue={onSentToQueue} />

  if (size === 'collapsed') return <aside className="flex h-full min-h-0 flex-col items-center border-l border-border-subtle bg-surface px-1 py-2" aria-label="OMNIRA Copilot recolhido">
    <button type="button" aria-label="Expandir OMNIRA Copilot" onClick={() => setPanelSize('normal')} className="rounded-control p-2 text-accent-primary hover:bg-surface-hover focus-visible:ring-2 focus-visible:ring-accent-primary"><Icon name="sparkles" size={18} /></button>
    <span className="mt-3 text-xs font-semibold text-text-secondary [writing-mode:vertical-rl]">OMNIRA Copilot</span>
  </aside>

  return <aside className="flex h-full min-h-0 min-w-0 flex-col overflow-hidden bg-surface" aria-label="OMNIRA Copilot" data-testid="copilot-panel" data-size={size}>
    <header className="shrink-0 border-b border-border-subtle px-3 pt-2.5">
      <div className="flex items-center justify-between gap-2">
        <div className="min-w-0 flex-1"><h2 className="truncate text-sm font-semibold text-text-primary">OMNIRA Copilot</h2>{identityLoading ? <div role="status" aria-label="Carregando identificação do atendimento" className="mt-1 space-y-1.5"><span className="block h-3 w-3/4 animate-pulse rounded bg-surface-muted" /><span className="block h-3 w-1/2 animate-pulse rounded bg-surface-muted" /></div> : <><p className="truncate text-xs text-text-primary">{displayName} · {companyName}</p><div className="mt-1.5 flex min-w-0 flex-wrap items-center gap-1.5"><span className="max-w-full truncate rounded-full bg-surface-muted px-2 py-0.5 text-xs font-medium text-text-primary">{operationName || 'Operação'} · {delegatedMode ? 'Delegado pelo Hub' : 'Próprio'}</span><span className="rounded-full bg-surface-secondary px-2 py-0.5 text-xs font-medium text-text-primary">{attendanceLabel}</span>{service.data?.protocol && <span className="truncate text-xs text-text-secondary">Protocolo {service.data.protocol}</span>}</div></>}</div>
        {!inDrawer && <div className="flex shrink-0 items-center gap-1">
          <button type="button" aria-label="Expandir painel" title="Expandir painel" onClick={() => setPanelSize(size === 'expanded' ? 'normal' : 'expanded')} className="rounded-control p-1.5 text-text-secondary hover:bg-surface-hover focus-visible:ring-2 focus-visible:ring-accent-primary"><Icon name="sparkles" size={16} /></button>
          <button type="button" aria-label="Recolher painel" title="Recolher painel" onClick={() => setPanelSize('collapsed')} className="rounded-control p-1.5 text-text-secondary hover:bg-surface-hover focus-visible:ring-2 focus-visible:ring-accent-primary"><Icon name="arrow-left" size={16} /></button>
        </div>}
        {inDrawer && <span className="w-8 shrink-0" aria-hidden="true" />}
      </div>
      <div role="tablist" aria-label="OMNIRA Copilot" className="mt-2 grid grid-cols-3">
        {(['Contexto', 'Chamados', 'Copiloto'] as Tab[]).map((name) => <button key={name} type="button" role="tab" aria-selected={tab === name} onClick={() => setTab(name)} className={clsx('border-b-2 px-1 py-2 text-xs font-medium focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-accent-primary', tab === name ? 'border-accent-primary text-accent-primary' : 'border-transparent text-text-secondary hover:text-text-primary')}>{name}</button>)}
      </div>
    </header>

    <div ref={scrollRef} className="min-h-0 flex-1 overflow-y-auto overflow-x-hidden" role="tabpanel">
      {tab === 'Contexto' && <div className="space-y-3 p-3">
        <section aria-label="Identificação" className="border-b border-border-subtle pb-2">
          <div className="flex items-center justify-between gap-2"><h3 className="text-xs font-semibold text-text-primary">Identificação</h3><span className="truncate text-xs text-text-secondary">{conversation.data?.conversation_kind === 'group' ? 'Grupo' : 'Contato'}</span></div>
          <div className="mt-1 flex flex-wrap gap-x-3 gap-y-1 text-xs text-text-secondary"><span>Operação: {delegatedMode ? 'delegada pelo Hub' : 'membro do Tenant'}</span><span>CRM: {conversation.data?.crm_contact_id ? 'vínculo existente' : 'sem vínculo'}</span></div>
        </section>
        <ServiceSessionPanel conversationId={conversationId} can={can} hub={target} delegated={!target && delegatedMode} group={conversation.data?.conversation_kind === 'group'} groupCompanyName={conversation.data?.group_account_name} conversationClosed={conversation.data?.status === 'closed'} />
        <section aria-label="Resumo operacional"><div className="flex items-center justify-between"><h3 className="text-xs font-semibold text-text-primary">Resumo operacional</h3>{context.data?.stale && <span className="text-xs text-status-warning">Desatualizado</span>}</div>
          {context.isLoading ? <p className="mt-1 text-xs text-text-secondary">Carregando contexto…</p> : context.data?.summary ? <p className="mt-1 text-xs leading-5 text-text-secondary">{context.data.summary}</p> : <p className="mt-1 text-xs leading-5 text-text-secondary">Sem resumo de IA. Use os dados operacionais disponíveis e confirme informações com o contato.</p>}
          {summaryFacts.length > 0 && <ul className="mt-2 space-y-1.5">{summaryFacts.slice(0, 5).map((fact) => <li key={fact.id} className="flex gap-2 text-xs"><span className="shrink-0 rounded px-1.5 py-0.5 text-xs text-text-secondary bg-surface-muted">{truthLabel(fact.truth_level)}</span><span className="min-w-0 text-text-secondary">{fact.text}</span></li>)}</ul>}</section>
        <section><h3 className="text-xs font-semibold text-text-primary">Temas e pendências</h3>{topics.isLoading ? <p className="mt-1 text-xs text-text-secondary">Carregando assuntos…</p> : (topics.data ?? []).length === 0 && summaryFacts.length === 0 ? <p className="mt-1 text-xs text-text-secondary">Nenhum assunto registrado.</p> : <ul className="mt-1 space-y-1.5">{(topics.data ?? []).slice(0, 5).map((item) => <li key={item.id} className="flex items-center justify-between gap-2 text-xs"><span className="truncate text-text-secondary">{item.title}</span><span className="shrink-0 text-xs text-text-secondary">{item.status === 'resolved' || item.status === 'archived' ? 'Resolvido' : 'Pendente'}</span></li>)}{summaryFacts.filter((fact) => fact.status === 'open').slice(0, 4).map((fact) => <li key={fact.id} className="flex items-center justify-between gap-2 text-xs"><span className="min-w-0 truncate text-text-secondary">{fact.text}</span><span className="shrink-0 text-xs text-text-secondary">{pendingLabel(fact.kind, fact.status)}</span></li>)}</ul>}</section>
        <section><div className="flex items-center justify-between"><h3 className="text-xs font-semibold text-text-primary">Chamados relacionados</h3><button type="button" onClick={() => setTab('Chamados')} className="text-xs text-accent-primary hover:underline">Ver todos</button></div>
          {tickets.data?.state === 'ok' && tickets.data.items.filter((item) => item.linked).length === 0 && <p className="mt-1 text-xs leading-5 text-text-secondary">Nenhum chamado ligado a este atendimento. Consulte os chamados da empresa na aba Chamados.</p>}
          {tickets.data?.state === 'ok' && tickets.data.items.filter((item) => item.linked).slice(0, 3).map((item) => <button key={item.external_id} type="button" onClick={() => { setTab('Chamados'); void openTicket(item) }} className="mt-1 flex w-full justify-between gap-2 text-left text-xs hover:bg-surface-hover"><span className="truncate text-text-primary">#{item.number} · {item.title}</span><span className="shrink-0 text-text-secondary">{item.status_label}</span></button>)}
          {tickets.isError && <p className="mt-1 text-xs text-text-secondary">Não foi possível consultar o CRM agora.</p>}
        </section>
        <section className="flex flex-wrap gap-1.5 border-t border-border-subtle pt-2" aria-label="Ações rápidas">
          {can('ticket.create') && <button type="button" onClick={() => setDetails(true)} className="rounded-control border border-border-subtle px-2 py-1 text-xs text-text-secondary hover:bg-surface-hover">Novo chamado</button>}
          {can('contact.note') && <button type="button" onClick={() => setDetails(true)} className="rounded-control border border-border-subtle px-2 py-1 text-xs text-text-secondary hover:bg-surface-hover">Nota interna</button>}
          {can('topic.manage') && <button type="button" onClick={() => setDetails(true)} className="rounded-control border border-border-subtle px-2 py-1 text-xs text-text-secondary hover:bg-surface-hover">Registrar demanda</button>}
          {can('attendance.history') && <button type="button" onClick={() => setDetails(true)} className="rounded-control border border-border-subtle px-2 py-1 text-xs text-text-secondary hover:bg-surface-hover">Consultar histórico</button>}
        </section>
        <button type="button" aria-expanded={details} onClick={() => setDetails(!details)} className="flex w-full items-center justify-between border-t border-border-subtle pt-2 text-xs font-medium text-text-secondary hover:text-text-primary">Detalhes <Icon name="chevron-down" size={14} /></button>
        {details && <div className="-mx-3 h-72 min-h-[220px] overflow-hidden border-t border-border-subtle">{detailsContent}</div>}
      </div>}

      {tab === 'Chamados' && <div className="space-y-3 p-3">
        {ticket ? <div>
          <div className="mb-2 flex items-center justify-between gap-2"><button type="button" onClick={() => { setTicket(null); setTicketDetail(null) }} className="text-xs text-accent-primary hover:underline">‹ Voltar à lista</button><button type="button" onClick={() => setTab('Copiloto')} className="text-xs text-accent-primary hover:underline">Voltar ao Copiloto</button></div>
          {!ticketDetail ? <p className="text-xs text-text-secondary">Carregando detalhe do chamado…</p> : <>
            <div className="border-b border-border-subtle pb-2"><h3 className="text-sm font-semibold text-text-primary">#{ticketDetail.ticket.number} · {ticketDetail.ticket.title}</h3><p className="mt-1 text-xs text-text-secondary">{ticketDetail.ticket.status_label} · {ticketDetail.ticket.assignee || 'Sem responsável'} · {ticketDetail.ticket.company.name}</p><p className="mt-2 whitespace-pre-wrap text-xs leading-5 text-text-secondary">{ticketDetail.ticket.description || 'Sem descrição.'}</p>{ticketDetail.ticket.linked && <span className="mt-2 inline-block text-xs font-medium text-accent-primary">Vinculado a este atendimento</span>}</div>
            <h4 className="text-xs font-semibold text-text-primary">Histórico</h4><ol className="space-y-2 border-l border-border-subtle pl-3">{ticketDetail.timeline.map((event) => <li key={event.id} className="text-xs"><div className="font-medium text-text-secondary">{timelineTypeLabel(event.type)} · {event.author}</div><p className="mt-0.5 whitespace-pre-wrap text-text-secondary">{event.content}</p><time className="text-xs text-text-secondary">{event.date ? new Date(event.date).toLocaleString('pt-BR') : ''}</time>{event.attachments.map((file) => <div key={file.id} className="mt-1 text-xs text-text-secondary">Anexo: {file.name}</div>)}</li>)}</ol>
            <div className="space-y-2 border-t border-border-subtle pt-2">
              {ticketDetail.capabilities.add_note && <><label className="block text-xs font-medium text-text-secondary" htmlFor="ticket-note">Nota interna no chamado</label><textarea id="ticket-note" value={ticketActionText} onChange={(e) => setTicketActionText(e.target.value)} className="w-full rounded-control border border-border-subtle bg-surface px-2 py-1.5 text-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary" rows={2} /><Button size="sm" onClick={() => void ticketAction('note')}>Adicionar nota</Button></>}
              {ticketDetail.capabilities.add_followup && <Button size="sm" variant="secondary" onClick={() => setFollowupOpen(true)}>Adicionar informação / anexos</Button>}
              {ticketDetail.capabilities.change_status && <><label className="block text-xs font-medium text-text-secondary" htmlFor="ticket-status">Código de status aceito pelo CRM</label><input id="ticket-status" value={ticketStatusText} onChange={(e) => setTicketStatusText(e.target.value)} className="w-full rounded-control border border-border-subtle bg-surface px-2 py-1.5 text-xs" /><Button size="sm" variant="secondary" onClick={() => void ticketAction('status')}>Alterar status</Button></>}
              {ticketDetail.capabilities.link && !ticketDetail.ticket.linked && <Button size="sm" variant="secondary" onClick={() => void linkTicket()}>Vincular ao atendimento</Button>}
              {!ticketDetail.capabilities.add_note && <p className="text-xs text-text-secondary">Notas não disponíveis neste CRM.</p>}
              {!ticketDetail.capabilities.add_followup && <p className="text-xs text-text-secondary">Informações e anexos não disponíveis neste CRM.</p>}
              {!ticketDetail.capabilities.change_status && <p className="text-xs text-text-secondary">Alteração de status não disponível neste CRM.</p>}
              {!ticketDetail.capabilities.link && <p className="text-xs text-text-secondary">Vínculo com atendimento não disponível neste CRM.</p>}
              {ticketDetail.ticket.crm_url && <a className="ml-2 text-xs text-accent-primary hover:underline" href={ticketDetail.ticket.crm_url} target="_blank" rel="noreferrer">Abrir no CRM</a>}
              {ticketActionState && <p role="status" className="text-xs text-text-secondary">{ticketActionState}</p>}
            </div>
          </>}
        </div> : <>
          <div className="flex gap-1" aria-label="Filtro de chamados">{([['all', 'Todos'], ['active', 'Ativos'], ['history', 'Resolvidos']] as const).map(([value, label]) => <button key={value} type="button" aria-pressed={ticketFilter === value} onClick={() => { setTicketFilter(value); setTicketPage(1) }} className={clsx('rounded-control px-2 py-1 text-xs', ticketFilter === value ? 'bg-accent-primary text-on-accent' : 'bg-surface-muted text-text-secondary')}>{label}</button>)}</div>
          <label className="sr-only" htmlFor="crm-ticket-search">Buscar chamados nesta página</label><input id="crm-ticket-search" value={ticketSearch} onChange={(e) => { setTicketSearch(e.target.value); setTicketPage(1) }} placeholder="Buscar por número ou título" className="w-full rounded-control border border-border-subtle bg-surface px-2 py-1.5 text-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary" />
          {!canTickets ? <p className="rounded-control bg-surface-muted p-3 text-xs text-text-secondary">Sem autorização para consultar chamados.</p> : tickets.isLoading ? <p role="status" className="text-xs text-text-secondary">Carregando chamados…</p> : tickets.isError ? <p role="alert" className="rounded-control bg-status-warning-soft p-3 text-xs text-text-secondary">{stateLabel[(tickets.error as any)?.code] || ((tickets.error as any)?.status === 403 ? 'Sem autorização para consultar o CRM.' : (tickets.error as any)?.status === 401 ? 'Credencial inválida.' : 'CRM indisponível. A conversa e o contexto continuam disponíveis.')}</p> : tickets.data?.state !== 'ok' ? <p role="status" className="rounded-control bg-status-warning-soft p-3 text-xs text-text-secondary">{stateLabel[tickets.data?.state || ''] || 'CRM indisponível.'}</p> : <>
            {tickets.data.stale && <p role="status" className="rounded-control bg-status-warning-soft px-2 py-1.5 text-xs text-text-secondary">Dados desatualizados · consulta de {tickets.data.fetched_at ? new Date(tickets.data.fetched_at).toLocaleString('pt-BR') : 'horário não informado'}.</p>}
            <p className="text-xs text-text-secondary">Busca por número/título dentro da página consultada pelo CRM.</p>
            {tickets.data.items.length === 0 ? <div className="rounded-control bg-surface-muted p-3"><p className="text-sm font-medium text-text-primary">Nenhum chamado ligado a este atendimento</p><p className="mt-1 text-xs leading-5 text-text-secondary">Os chamados disponíveis para a empresa selecionada aparecem aqui.</p><button type="button" onClick={() => { setTab('Copiloto'); setQuestion('Há algum chamado relacionado a este atendimento?') }} className="mt-2 text-xs font-semibold text-accent-primary hover:underline">Perguntar ao Copiloto</button></div> : <ul className="divide-y divide-border-subtle">{tickets.data.items.map((item) => <li key={item.external_id}><button type="button" onClick={() => void openTicket(item)} className="w-full py-2 text-left hover:bg-surface-hover"><div className="flex items-center justify-between gap-2"><span className="truncate text-xs font-medium text-text-primary">#{item.number} · {item.title}</span><span className="shrink-0 text-xs text-text-secondary">{item.status_label}</span></div><div className="mt-1 flex justify-between gap-2 text-xs text-text-secondary"><span className="truncate">{item.assignee || 'Sem responsável'}</span><span>{item.linked ? 'Vinculado' : item.active ? 'Ativo da empresa' : 'Histórico'}</span></div></button></li>)}</ul>}
          </>}
          {tickets.data?.state === 'ok' && <div className="flex items-center justify-between text-xs text-text-secondary"><button type="button" disabled={ticketPage <= 1} onClick={() => setTicketPage((p) => Math.max(1, p - 1))} className="disabled:opacity-40">Anterior</button><span>Página {ticketPage}{tickets.data.has_more ? '' : ' · fim'}</span><button type="button" disabled={!tickets.data.has_more} onClick={() => setTicketPage((p) => p + 1)} className="disabled:opacity-40">Próxima</button></div>}
        </>}
      </div>}

      {tab === 'Copiloto' && <div className="space-y-3 p-3">
        {copilotState === 'loading' ? <div role="status" aria-label="Carregando conversa privada" className="space-y-3 rounded-control bg-surface-muted p-3"><span className="block h-3 w-2/3 animate-pulse rounded bg-surface-secondary" /><span className="block h-10 w-4/5 animate-pulse rounded bg-surface-secondary" /><span className="block h-3 w-1/3 animate-pulse rounded bg-surface-secondary" /></div> : copilotState !== 'ok' ? <div role="status" className="rounded-control bg-surface-muted p-3 text-xs text-text-secondary">{copilotState === 'disabled' ? 'Assistência de IA desabilitada para esta operação.' : copilotState === 'no_budget' ? 'Orçamento de IA indisponível. Contexto e chamados seguem disponíveis.' : copilotState === 'not_permitted' ? 'Você não tem autorização para usar o Copiloto.' : 'Assistência de IA indisponível. Contexto e chamados seguem disponíveis.'}</div> : <>
          <div className="rounded-control bg-surface-muted px-2 py-1.5 text-xs text-text-secondary">Assistência privada — não vai ao WhatsApp</div>
          {messages.length === 0 && <div><p className="mb-2 text-xs text-text-secondary">Perguntas rápidas para este contexto</p><div className="flex flex-wrap gap-1.5">{['O que o cliente pede?', 'Quais pendências existem?', 'Há chamado aberto?', 'Sugira uma resposta'].map((suggestion) => <button key={suggestion} type="button" onClick={() => void sendQuestion(suggestion)} className="rounded-full border border-border-subtle px-2 py-1 text-xs text-text-secondary hover:bg-surface-hover">{suggestion}</button>)}</div></div>}
          {messages.map((message) => <article key={message.id} className={clsx('max-w-[95%] rounded-control px-2.5 py-2 text-sm leading-5', message.role === 'user' ? 'ml-auto bg-accent-primary text-on-accent' : 'mr-auto bg-surface-muted text-text-primary')}><p className="whitespace-pre-wrap">{message.text}</p>{message.blocks && <StructuredBlocks blocks={message.blocks} onNavigateToMessage={onNavigateToMessage} onOpenTicket={(id) => { const item = tickets.data?.state === 'ok' ? tickets.data.items.find((candidate) => candidate.external_id === id) : undefined; if (item) { setTab('Chamados'); void openTicket(item) } }} onCopySuggestion={(text) => { setComposerDraft(draftKey, text); setTicketActionState('Sugestão copiada para o compositor. Revise antes de enviar.') }} />}{message.sources?.length > 0 && <div className="mt-2 flex flex-wrap gap-1">{message.sources.map((source) => <button key={`${source.kind}:${source.ref}`} type="button" onClick={() => { if (source.kind === 'ticket') { setTab('Chamados'); const item = tickets.data?.state === 'ok' ? tickets.data.items.find((candidate) => candidate.external_id === source.ref) : undefined; if (item) void openTicket(item) } else if (source.kind === 'message') onNavigateToMessage?.(source.ref) }} className="rounded-full bg-surface px-2 py-1 text-xs text-text-secondary">{source.label} · {source.trust === 'reported' ? 'Relatado' : source.trust === 'proven' ? 'Comprovado' : source.trust === 'inference' ? 'Inferência' : source.trust === 'suggestion' ? 'Sugestão' : 'Indisponível'}</button>)}</div>}</article>)}
          {sending && <p role="status" className="text-xs text-text-secondary">Consultando fontes autorizadas…</p>}
          {proposals.map((proposal) => <section key={proposal.id} className="rounded-control bg-surface-muted p-3 shadow-sm" aria-label="Proposta de ação">
            <div className="flex flex-wrap items-center justify-between gap-2"><span className="text-xs font-semibold text-text-secondary">{proposalLabel[proposal.kind] || 'Ação sugerida'}</span><span className="inline-flex items-center gap-1 rounded-full bg-surface px-2 py-0.5 text-xs font-medium text-text-primary"><Icon name={proposalStateIcon[proposal.state] || 'shield-alert'} size={13} />{copilotProposalStateLabel(proposal.state, proposal.error, proposal.error_code ?? proposal.code)}</span></div>
            <p className="mt-1.5 text-sm font-semibold leading-5 text-text-primary">{proposal.summary}</p>
            <details className="mt-2"><summary className="cursor-pointer text-xs font-medium text-text-secondary">Ver detalhes</summary><dl className="mt-2 space-y-2">{proposalBody(proposal).map(([label, value]) => <div key={label}><dt className="text-xs font-semibold text-text-secondary">{label}</dt><dd className={`whitespace-pre-wrap break-words text-sm ${label === 'Visibilidade' && value.startsWith('Pública') ? 'font-semibold text-status-warning-strong' : 'text-text-primary'}`}>{value}</dd></div>)}</dl>
            {(proposal.attachments?.length ?? 0) > 0 && <p className="mt-2 text-xs text-text-secondary">Anexos: {(proposal.attachments ?? []).map((attachment) => attachment.name).join(', ')}</p>}
            </details>
            {editingProposal === proposal.id && <div className="mt-2 space-y-2" aria-label="Editar proposta">
              {typeof proposal.payload.subject === 'string' && <label className="block text-xs text-text-secondary">Assunto<input value={proposalEdit.subject} onChange={(event) => setProposalEdit((value) => ({ ...value, subject: event.target.value }))} className="mt-1 w-full rounded-control border border-border-subtle bg-surface px-2 py-1.5 text-sm text-text-primary" /></label>}
              {typeof proposal.payload.description === 'string' && <label className="block text-xs text-text-secondary">Descrição<textarea value={proposalEdit.description} onChange={(event) => setProposalEdit((value) => ({ ...value, description: event.target.value }))} rows={3} className="mt-1 w-full rounded-control border border-border-subtle bg-surface px-2 py-1.5 text-sm text-text-primary" /></label>}
              {typeof proposal.payload.text === 'string' && <label className="block text-xs text-text-secondary">Texto<textarea value={proposalEdit.text} onChange={(event) => setProposalEdit((value) => ({ ...value, text: event.target.value }))} rows={3} className="mt-1 w-full rounded-control border border-border-subtle bg-surface px-2 py-1.5 text-sm text-text-primary" /></label>}
            </div>}
            <div className="mt-3 flex flex-wrap gap-2">
              {proposal.kind === 'reply_draft' && <button type="button" onClick={() => applyProposalDraft(proposal)} className="rounded-control bg-surface px-2 py-1.5 text-xs">Copiar para o compositor</button>}
              {proposal.state === 'proposed' && <>{editingProposal === proposal.id ? <><button type="button" disabled={busyProposal === proposal.id} onClick={() => void proposalAction(proposal, 'edit')} className="rounded-control bg-accent-primary px-2 py-1.5 text-xs text-on-accent">Salvar edição</button><button type="button" onClick={() => setEditingProposal(null)} className="rounded-control px-2 py-1.5 text-xs text-text-secondary">Cancelar edição</button></> : <button type="button" onClick={() => { const payload = proposal.payload; setProposalEdit({ subject: typeof payload.subject === 'string' ? payload.subject : '', description: typeof payload.description === 'string' ? payload.description : '', text: typeof payload.text === 'string' ? payload.text : '' }); setEditingProposal(proposal.id) }} className="rounded-control bg-surface px-2 py-1.5 text-xs">Editar</button>}<button type="button" disabled={busyProposal === proposal.id} onClick={() => void proposalAction(proposal, 'confirm')} className="rounded-control bg-accent-primary px-2 py-1.5 text-xs text-on-accent">Confirmar</button><button type="button" disabled={busyProposal === proposal.id} onClick={() => void proposalAction(proposal, 'cancel')} className="rounded-control px-2 py-1.5 text-xs text-text-secondary">Cancelar</button></>}
            </div>
          </section>)}
          {ticketActionState && <p role="status" className="text-xs text-text-secondary">{ticketActionState}</p>}
        </>}
      </div>}
    </div>

    {confirmReplace && <div className="shrink-0 border-t border-border-subtle bg-surface-muted p-2" role="alertdialog" aria-label="Substituir rascunho do compositor"><p className="text-xs font-medium text-text-primary">Já existe um rascunho para esta conversa.</p><textarea aria-label="Texto sugerido" value={draftText} onChange={(e) => setDraftText(e.target.value)} rows={3} className="mt-1 w-full rounded-control border border-border-subtle bg-surface p-2 text-xs" /><div className="mt-1 flex justify-end gap-2"><button type="button" onClick={() => applyDraft(false)} className="text-xs text-text-secondary">Cancelar</button><button type="button" onClick={() => applyDraft(true)} className="rounded-control bg-accent-primary px-2 py-1 text-xs text-on-accent">Substituir rascunho</button></div></div>}
    <form onSubmit={(e) => { e.preventDefault(); void sendQuestion() }} className="shrink-0 border-t border-border-subtle bg-surface px-3 py-2">
      {focusIds.length > 0 && <div className="mb-1.5 flex flex-wrap items-center gap-1.5" aria-label="Arquivos em foco">
        {focusIds.map((id, i) => <span key={id} className="inline-flex items-center gap-1 rounded-full bg-surface-muted px-2 py-0.5 text-[11px] text-text-secondary">
          <button type="button" onClick={() => onNavigateToMessage?.(id)} className="underline-offset-2 hover:underline">Arquivo em foco {focusIds.length > 1 ? i + 1 : ''}</button>
          <button type="button" aria-label={`Remover arquivo em foco ${i + 1}`} onClick={() => setFocusIds((ids) => ids.filter((x) => x !== id))} className="rounded-full px-1 hover:bg-surface">×</button>
        </span>)}
      </div>}
      <label className="mb-1 block text-xs font-medium text-text-secondary" htmlFor="copilot-question">Assistência privada — não vai ao WhatsApp</label>
      <div className="flex items-end gap-2"><textarea id="copilot-question" value={question} onChange={(e) => setQuestion(e.target.value)} placeholder="Pergunte sobre este cliente, atendimento ou chamado..." rows={2} className="min-h-10 min-w-0 flex-1 resize-y rounded-control border border-border-subtle bg-surface px-2 py-1.5 text-xs focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-accent-primary" /><button type="submit" disabled={!question.trim() || sending || copilotState !== 'ok'} aria-label="Perguntar ao Copiloto" className="rounded-control bg-accent-primary p-2 text-on-accent disabled:opacity-40">Perguntar</button></div>
    </form>
    {ticket && <TicketFollowupDialog open={followupOpen} onClose={() => setFollowupOpen(false)} conversationId={conversationId} target={target} customerName={ticketDetail?.ticket.company.name} />}
    <UnsavedChangesGuard dirty={contextDirty} />
  </aside>
}
