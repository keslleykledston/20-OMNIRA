export type CopilotFailureCode =
  | 'permission_denied' | 'attendance_not_assumed' | 'access_revoked' | 'crm_unavailable'
  | 'ticket_not_found' | 'uncertain' | 'financial_limit' | 'media_blocked'
  | 'media_too_large' | 'proposal_expired' | 'no_budget' | 'disabled';

const CODE_ALIASES: Record<string, CopilotFailureCode> = {
  forbidden: 'permission_denied', not_permitted: 'permission_denied', permission_denied: 'permission_denied',
  attendance_not_claimed: 'attendance_not_assumed', attendance_not_assumed: 'attendance_not_assumed',
  revoked: 'access_revoked', access_revoked: 'access_revoked',
  crm_unavailable: 'crm_unavailable', ticket_not_found: 'ticket_not_found',
  uncertain: 'uncertain', result_uncertain: 'uncertain', financial_limit: 'financial_limit',
  media_blocked: 'media_blocked', media_too_large: 'media_too_large',
  proposal_expired: 'proposal_expired', expired: 'proposal_expired', no_budget: 'no_budget', disabled: 'disabled',
};

const FAILURE_LABELS: Record<CopilotFailureCode, string> = {
  permission_denied: 'Sem permissão para realizar esta ação.',
  attendance_not_assumed: 'Assuma o atendimento para registrar no chamado.',
  access_revoked: 'Seu acesso a esta operação foi revogado. Atualize a conversa.',
  crm_unavailable: 'CRM indisponível. A conversa continua disponível.',
  ticket_not_found: 'Chamado não encontrado. Confira a empresa selecionada.',
  uncertain: 'Resultado incerto. Não repita: confira no CRM antes de tentar de novo.',
  financial_limit: 'Limite financeiro do serviço de IA atingido.',
  media_blocked: 'Esta mídia foi bloqueada pela política de segurança.',
  media_too_large: 'Esta mídia excede o limite permitido.',
  proposal_expired: 'A proposta expirou. Consulte o contexto antes de criar outra.',
  no_budget: 'Orçamento de IA indisponível. Contexto e chamados seguem disponíveis.',
  disabled: 'Assistência do Copiloto desabilitada para esta operação.',
};

const PROPOSAL_LABELS: Record<string, string> = {
  proposed: 'Aguardando confirmação', confirmed: 'Confirmada', executing: 'Em processamento',
  done: 'Concluída', cancelled: 'Cancelada', expired: 'Expirada', uncertain: FAILURE_LABELS.uncertain,
  failed: 'Não foi possível concluir. Confira o CRM antes de tentar novamente.',
};

export function copilotFailureMessage(input: { code?: unknown; status?: unknown }): string {
  if (typeof input.code === 'string') {
    const code = CODE_ALIASES[input.code];
    if (code) return FAILURE_LABELS[code];
  }
  if (input.status === 403) return FAILURE_LABELS.permission_denied;
  if (input.status === 404) return FAILURE_LABELS.ticket_not_found;
  return FAILURE_LABELS.crm_unavailable;
}

export function copilotProposalStateLabel(state: string, error?: unknown, code?: unknown): string {
  if (error || code) return copilotFailureMessage({ code, status: undefined });
  return PROPOSAL_LABELS[state] ?? 'Estado da proposta não reconhecido.';
}
