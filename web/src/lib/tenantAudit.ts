import axios from 'axios';
import { API_BASE } from './config';
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from './session';

// Configurações > Auditoria (read-only). Mirrors internal/audit/adapters/tenant_list.go: each event is a whitelist of facts, never the raw
// record. The server is the authority (audit.read on an active membership); a 403 hides the tab.
export interface TenantAuditEvent {
  id: string;
  at: string;
  action: string;
  resource_type: string;
  outcome: 'success' | 'failure';
  actor_id?: string;
  actor_name?: string;
  via?: 'hub';
  facts?: Record<string, string | number | boolean>;
}

export interface TenantAuditPage {
  items: TenantAuditEvent[];
  next?: string;
}

export interface TenantAuditFilter {
  /** yyyy-mm-dd (local day, inclusive) */
  from?: string;
  /** yyyy-mm-dd (local day, inclusive) */
  to?: string;
  /** a full action or a group ending in "." */
  action?: string;
  actor?: string;
}

/** Local calendar day -> the RFC3339 instants the API filters on (from inclusive, to exclusive = the next local midnight). */
export function auditQueryParams(f: TenantAuditFilter, before?: string, limit = 50): Record<string, string> {
  const p: Record<string, string> = { limit: String(limit) };
  const day = (s: string, plus = 0) => {
    const [y, m, d] = s.split('-').map(Number);
    return new Date(y, m - 1, d + plus).toISOString();
  };
  if (f.from) p.from = day(f.from);
  if (f.to) p.to = day(f.to, 1);
  if (f.action) p.action = f.action;
  if (f.actor) p.actor = f.actor;
  if (before) p.before = before;
  return p;
}

export const tenantAuditAPI = {
  list: async (f: TenantAuditFilter, before?: string, limit?: number): Promise<TenantAuditPage> => {
    try {
      const { data } = await axios.get<TenantAuditPage>(`${API_BASE}/tenants/${getTenantId()}/audit`, { headers: authHeaders(), params: auditQueryParams(f, before, limit) });
      return data;
    } catch (err) {
      if (isUnauthorized(err)) handleUnauthorized();
      throw err;
    }
  },
};

/** Groups offered in the "what" filter: the prefix of the actions they cover. */
export const AUDIT_GROUPS: { value: string; label: string }[] = [
  { value: 'membership.', label: 'Pessoas e acessos' },
  { value: 'agent.', label: 'Atendentes' },
  { value: 'queue.', label: 'Filas' },
  { value: 'sector.', label: 'Setores' },
  { value: 'calendar.', label: 'Horários' },
  { value: 'channel.', label: 'Canais' },
  { value: 'conversation.', label: 'Conversas' },
  { value: 'contact.', label: 'Contatos' },
  { value: 'account.', label: 'Empresas (clientes)' },
  { value: 'group.', label: 'Grupos' },
  { value: 'external_app.', label: 'Integrações' },
  { value: 'tenant.', label: 'Configurações da empresa' },
];

const LABELS: Record<string, string> = {
  'membership.granted': 'Acesso concedido',
  'membership.revoked': 'Acesso revogado',
  'membership.deactivated': 'Pessoa desativada',
  'membership.reactivated': 'Pessoa reativada',
  'membership.role_changed': 'Função alterada',
  'membership.invitation.created': 'Convite enviado',
  'membership.invitation.revoked': 'Convite cancelado',
  'membership.invitation.resent': 'Convite reenviado',
  'membership.invitation.accepted': 'Convite aceito',
  'membership.invitation.login_prepared': 'Login do convidado preparado',
  'membership.invitation.login_disabled': 'Login do convidado desativado',
  'device.revoked_by_admin': 'Aparelho desconectado pelo administrador',
  'agent.enabled': 'Atendente ativado',
  'agent.disabled': 'Atendente desativado',
  'agent.queue_assigned': 'Atendente incluído em fila',
  'agent.queue_removed': 'Atendente retirado de fila',
  'agent.queue_availability_changed': 'Disponibilidade na fila alterada',
  'agent.queue_capacity_changed': 'Capacidade na fila alterada',
  'agent.shift_set': 'Escala definida',
  'agent.shift_cleared': 'Escala removida',
  'queue.created': 'Fila criada',
  'queue.updated': 'Fila alterada',
  'queue.default_changed': 'Fila padrão alterada',
  'queue.deleted': 'Fila excluída',
  'queue.sector_changed': 'Setor da fila alterado',
  'queue.calendar_changed': 'Horário da fila alterado',
  'queue.closed_notice_saved': 'Aviso de fora do horário salvo',
  'queue.open_notice_saved': 'Aviso de abertura salvo',
  'sector.created': 'Setor criado',
  'sector.updated': 'Setor alterado',
  'calendar.created': 'Horário criado',
  'calendar.updated': 'Horário alterado',
  'calendar.deleted': 'Horário excluído',
  'calendar.suspension_added': 'Suspensão de horário incluída',
  'calendar.suspension_removed': 'Suspensão de horário removida',
  'sla.policy_saved': 'Política de SLA salva',
  'sla.policy_removed': 'Política de SLA removida',
  'overflow.policy_saved': 'Transbordo salvo',
  'overflow.policy_removed': 'Transbordo removido',
  'oncall.roster_created': 'Plantão criado',
  'oncall.roster_updated': 'Plantão alterado',
  'oncall.period_added': 'Período de plantão incluído',
  'oncall.period_removed': 'Período de plantão removido',
  'tenant.default_calendar_changed': 'Horário padrão da empresa alterado',
  'tenant.inbox_settings_updated': 'Preferências de conversas alteradas',
  'tenant.ai_integration_updated': 'Integração de IA alterada',
  'channel.connection_created': 'Canal conectado',
  'channel.session_started': 'Sessão do canal iniciada',
  'channel.session_stopped': 'Sessão do canal parada',
  'channel.line_queue_changed': 'Fila da linha alterada',
  'conversation.assigned': 'Conversa atribuída',
  'conversation.unassigned': 'Conversa sem responsável',
  'conversation.transferred': 'Conversa transferida',
  'conversation.queue_changed': 'Fila da conversa alterada',
  'conversation.kind_changed': 'Tipo da conversa alterado',
  'conversation.takeover_external': 'Conversa assumida por integração',
  'contact.updated': 'Contato alterado',
  'contact.kind_changed': 'Tipo do contato alterado',
  'contact.note_changed': 'Nota do contato alterada',
  'contact.classified': 'Contato classificado',
  'contact.reclassified': 'Contato reclassificado',
  'account.created': 'Empresa cadastrada',
  'account.updated': 'Empresa alterada',
  'external_app.created': 'Aplicação externa criada',
  'external_app.updated': 'Aplicação externa alterada',
  'external_app.suspended': 'Aplicação externa suspensa',
  'external_app.reactivated': 'Aplicação externa reativada',
  'external_app.revoked': 'Aplicação externa revogada',
  'external_app.credential_issued': 'Chave de acesso gerada',
  'external_app.credential_revoked': 'Chave de acesso revogada',
  'ai.conversation.summarize': 'Resumo de conversa por IA',
};

export function tenantAuditLabel(action: string): string {
  return LABELS[action] ?? action;
}

const FACT_LABEL: Record<string, string> = {
  from: 'de', to: 'para', status: 'situação', role: 'função', role_key: 'função', mode: 'modo', op: 'operação', phase: 'etapa', login: 'login',
  account_type: 'tipo', identity_type: 'identidade', resolution: 'resolução', can_manage: 'gerenciar', can_reply: 'responder',
};

export function tenantAuditFacts(e: TenantAuditEvent): string {
  return Object.entries(e.facts ?? {})
    .filter(([k]) => k in FACT_LABEL)
    .map(([k, v]) => `${FACT_LABEL[k]}: ${typeof v === 'boolean' ? (v ? 'sim' : 'não') : String(v)}`)
    .join(' · ');
}
