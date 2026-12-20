import axios from 'axios';
import { API_BASE } from './config';
import { authHeaders, getTenantId, handleUnauthorized, isUnauthorized } from './session';

export type ProviderKind = 'official' | 'unofficial';
export type ConnectMethod = 'qr_session' | 'credentials' | 'oauth_redirect';

export interface ProviderInputDescriptor {
  key: string;
  label: string;
  type: 'text' | 'secret' | 'select' | 'phone';
  required: boolean;
  pattern?: string;
  help?: string;
  example?: string;
  secret: boolean;
  options?: string[];
}

export interface ProviderDisplayDescriptor {
  key: string;
  label: string;
  value_template?: string;
  copyable: boolean;
  sensitive: boolean;
  help?: string;
}

export interface ProviderDescriptor {
  id: string;
  name: string;
  channel: string;
  kind: ProviderKind;
  connect_method: ConnectMethod;
  risk_notice?: string;
  capabilities: string[];
  enabled: boolean;
  unavailable_reason?: string;
  inputs: ProviderInputDescriptor[];
  displays: ProviderDisplayDescriptor[];
}

export interface ChannelConnection {
  id: string;
  provider: string;
  provider_kind: ProviderKind;
  status: 'pending' | 'active' | 'degraded' | 'disconnected' | 'failed' | 'revoked';
  session_status?: 'missing' | 'starting' | 'needs_qr' | 'working' | 'stopped' | 'failed';
  external_account_id?: string;
  capabilities: string[];
  risk_acknowledged_at?: string;
  created_at: string;
  /** The company's own name for this connection (ADR-0063); absent = none. */
  label?: string;
  /** Why the connection is down, when the server knows: another WhatsApp number was paired on it. */
  notice?: 'number_mismatch';
  /** Non-secret values to show the operator (callback URL, verify token, number facts). */
  displays?: Record<string, string>;
}

export interface QRImage {
  mimetype: string;
  data: string;
}

async function call<T>(fn: () => Promise<{ data: T }>): Promise<T> {
  try {
    return (await fn()).data;
  } catch (err) {
    if (isUnauthorized(err)) handleUnauthorized();
    throw err;
  }
}

/**
 * The channel/integration client for ONE place the channels live. `channelsBase` is the URL of its `channels` collection:
 * the signed-in company's own (`/tenants/{id}/channels`, the default below) or, for a person the Hub delegates management to,
 * an instance reached through the hub (`/hubs/{hub}/instances/{tenant}/channels`, ADR-0038 phase 3). The paths below it are identical.
 */
export function createIntegrationsAPI(channelsBase: () => string) {
  const connectionsBase = () => `${channelsBase()}/connections`;
  return {
    providers: () => call<{ items: ProviderDescriptor[] }>(() => axios.get(`${channelsBase()}/providers`, { headers: authHeaders() })).then((d) => d.items),
    list: () => call<{ items: ChannelConnection[] }>(() => axios.get(connectionsBase(), { headers: authHeaders() })).then((d) => d.items),
    get: (id: string) => call<ChannelConnection>(() => axios.get(`${connectionsBase()}/${id}`, { headers: authHeaders() })),
    create: (provider: string, inputs: Record<string, string>, riskAcknowledged: boolean) =>
      call<ChannelConnection>(() => axios.post(connectionsBase(), {
        provider,
        inputs,
        risk_acknowledged: riskAcknowledged,
      }, { headers: authHeaders() })),
    start: (id: string) => call<ChannelConnection>(() => axios.post(`${connectionsBase()}/${id}/session/start`, undefined, { headers: authHeaders() })),
    test: (id: string) => call<ChannelConnection>(() => axios.post(`${connectionsBase()}/${id}/test`, undefined, { headers: authHeaders() })),
    stop: (id: string) => call<ChannelConnection>(() => axios.post(`${connectionsBase()}/${id}/session/stop`, undefined, { headers: authHeaders() })),
    rename: (id: string, label: string) => call<ChannelConnection>(() => axios.patch(`${connectionsBase()}/${id}`, { label }, { headers: authHeaders() })),
    /** Takes the connection out of use for good (ADR-0063): the session is deleted and the history is kept. Answers 204. */
    remove: (id: string) => call<void>(() => axios.delete(`${connectionsBase()}/${id}`, { headers: authHeaders() })),
    qr: (id: string) => call<QRImage>(() => axios.get(`${connectionsBase()}/${id}/qr`, { headers: authHeaders() })),
  };
}

export type IntegrationsAPI = ReturnType<typeof createIntegrationsAPI>;

export const integrationsAPI: IntegrationsAPI = createIntegrationsAPI(() => `${API_BASE}/tenants/${getTenantId()}/channels`);

export function integrationErrorMessage(err: any, fallback = 'Não foi possível concluir a operação'): string {
  switch (err?.response?.status) {
    case 403:
      return 'Você não tem permissão para gerenciar este tipo de integração.';
    case 404:
      return 'Integração não encontrada.';
    case 409:
      if (err?.config?.method === 'post' && /connections$/.test(err?.config?.url ?? '')) return 'Esse número já está conectado.';
      if (err?.config?.method === 'delete') return 'Este tipo de integração ainda não pode ser removido por aqui.';
      if (err?.config?.method === 'patch') return 'Este tipo de integração ainda não pode ser renomeado.';
      return 'O QR ainda não está disponível. Aguarde um momento e tente novamente.';
    case 422:
      if (err?.config?.method === 'patch') return 'Nome inválido: use texto simples de até 60 caracteres.';
      return 'Confira os dados e aceite o aviso de risco para continuar.';
    case 502:
      return 'O gateway do WhatsApp não respondeu. Tente novamente; se persistir, contate o suporte.';
    case 503:
      return 'Integração indisponível: o servidor não está configurado para este provedor.';
    default:
      return fallback;
  }
}
