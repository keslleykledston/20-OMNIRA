export type CopilotFailureCode =
  | 'permission_denied' | 'attendance_not_assumed' | 'access_revoked' | 'crm_unavailable'
  | 'ticket_not_found' | 'uncertain' | 'financial_limit' | 'media_blocked'
  | 'media_too_large' | 'proposal_expired' | 'no_budget' | 'disabled'
  | 'ticket_not_active' | 'company_mismatch' | 'crm_rejected' | 'invalid' | 'failed' | 'media_disabled' | 'busy' | 'context_changed';

const CODE_ALIASES: Record<string, CopilotFailureCode> = {
  forbidden: 'permission_denied', not_permitted: 'permission_denied', permission_denied: 'permission_denied',
  attendance_not_claimed: 'attendance_not_assumed', attendance_not_assumed: 'attendance_not_assumed',
  revoked: 'access_revoked', access_revoked: 'access_revoked',
  crm_unavailable: 'crm_unavailable', ticket_not_found: 'ticket_not_found',
  uncertain: 'uncertain', result_uncertain: 'uncertain', financial_limit: 'financial_limit',
  media_blocked: 'media_blocked', media_too_large: 'media_too_large',
  proposal_expired: 'proposal_expired', expired: 'proposal_expired', no_budget: 'no_budget', disabled: 'disabled',
  // the closed set the server stores on a failed proposal (internal/copilot/domain FailureCodes) and the codes of the ask endpoint
  not_assigned: 'attendance_not_assumed', ticket_not_active: 'ticket_not_active', company_mismatch: 'company_mismatch',
  crm_rejected: 'crm_rejected', invalid: 'invalid', failed: 'failed', media_disabled: 'media_disabled', busy: 'busy', context_changed: 'context_changed',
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
  ticket_not_active: 'Este não é o chamado ativo do atendimento. Abra o chamado ativo para registrar.',
  company_mismatch: 'A empresa deste chamado não pertence a este atendimento. Nada foi alterado.',
  crm_rejected: 'O CRM recusou a operação. Nada foi alterado: confira o chamado antes de tentar de novo.',
  invalid: 'O conteúdo da proposta não é aceito. Edite e confirme de novo.',
  failed: 'Não foi possível concluir. Confira o chamado no CRM antes de tentar novamente.',
  media_disabled: 'A análise de arquivos não está habilitada neste ambiente.',
  busy: 'Outra pergunta está sendo respondida. Aguarde um instante.',
  context_changed: 'O atendimento mudou durante a resposta. Pergunte de novo.',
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
  if (typeof code === 'string' && CODE_ALIASES[code]) return FAILURE_LABELS[CODE_ALIASES[code]];
  // an older row or an unknown code: say what the STATE says, never a made-up cause
  if (error || code) return PROPOSAL_LABELS[state] ?? FAILURE_LABELS.failed;
  return PROPOSAL_LABELS[state] ?? 'Estado da proposta não reconhecido.';
}
