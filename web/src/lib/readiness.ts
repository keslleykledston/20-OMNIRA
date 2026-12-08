import axios from 'axios';
import { API_BASE } from './config';
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from './session';

// "Pronto para atender?" on the company administrator's Dashboard. Mirrors internal/dashboard/adapters/readiness.go: the server computes
// each fact from what already exists (tenant.manage only; anyone else gets 403 and sees nothing). The labels and links live here.
export interface Readiness {
  channel_active: boolean;
  agent_with_queue: boolean;
  sector_with_hours: boolean;
  default_queue: boolean;
  crm_configured: boolean;
  crm_tested: boolean;
  first_conversation: boolean;
}

export type ReadinessState = 'done' | 'pending' | 'optional';

export interface ReadinessItem {
  key: string;
  label: string;
  /** What to do when it is not done yet. */
  hint: string;
  state: ReadinessState;
  /** The screen that resolves it. */
  to: string;
  action: string;
}

export function readinessItems(r: Readiness): ReadinessItem[] {
  const req = (ok: boolean): ReadinessState => (ok ? 'done' : 'pending');
  return [
    { key: 'channel', label: 'Canal conectado e ativo', hint: 'Conecte uma linha de WhatsApp para receber mensagens.', state: req(r.channel_active), to: '/channels', action: 'Abrir Canais' },
    { key: 'default-queue', label: 'Fila padrão definida', hint: 'A fila padrão recebe o que não tem outro destino.', state: req(r.default_queue), to: '/settings/attendance/sectors', action: 'Abrir Filas e setores' },
    { key: 'sector-hours', label: 'Setor com horário de atendimento', hint: 'Dê um horário a um setor (ou defina o horário padrão da empresa).', state: req(r.sector_with_hours), to: '/settings/attendance/calendars', action: 'Abrir Horários' },
    { key: 'agent-queue', label: 'Pelo menos um atendente em uma fila', hint: 'Coloque uma pessoa ativa como atendente de uma fila.', state: req(r.agent_with_queue), to: '/settings/people', action: 'Abrir Pessoas' },
    {
      key: 'crm',
      label: 'Integração CRM/ERP testada',
      hint: r.crm_configured ? 'A aplicação ainda não usou a chave de acesso. Faça uma chamada de teste a partir do CRM/ERP.' : 'Opcional: só se a empresa usa um CRM/ERP.',
      state: !r.crm_configured ? 'optional' : req(r.crm_tested),
      to: '/settings/integrations/apps',
      action: 'Abrir Integrações',
    },
    { key: 'first-conversation', label: 'Primeiro atendimento recebido', hint: 'Mande uma mensagem de teste para a linha conectada.', state: req(r.first_conversation), to: '/inbox', action: 'Abrir Conversas' },
  ];
}

/** Everything required is done (an optional item that is not configured does not hold the checklist open). */
export function readinessComplete(items: ReadinessItem[]): boolean {
  return items.every((i) => i.state !== 'pending');
}

// Dismissed for this browser tab only (sessionStorage): it comes back in a new tab or session until everything is done.
const dismissKey = (tenantId: string) => `omnira.readiness.dismissed.${tenantId}`;
export function isReadinessDismissed(tenantId: string | null): boolean {
  if (!tenantId) return false;
  try {
    return sessionStorage.getItem(dismissKey(tenantId)) === '1';
  } catch {
    return false;
  }
}
export function dismissReadiness(tenantId: string | null): void {
  if (!tenantId) return;
  try {
    sessionStorage.setItem(dismissKey(tenantId), '1');
  } catch {
    /* storage unavailable: hidden until reload */
  }
}

export const readinessAPI = {
  get: async (): Promise<Readiness> => {
    try {
      return (await axios.get<Readiness>(`${API_BASE}/tenants/${getTenantId()}/dashboard/readiness`, { headers: authHeaders() })).data;
    } catch (err) {
      if (isUnauthorized(err)) handleUnauthorized();
      throw err;
    }
  },
};
