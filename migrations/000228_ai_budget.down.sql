-- Volta ao schema anterior. Só apaga configuração e contadores de orçamento de IA (nenhum dado de cliente/conversa).
SET LOCAL lock_timeout = '5s';
DROP TABLE ai_budget_calls;
DROP TABLE ai_budget_counters;
DROP TABLE ai_budget_limits;
DROP TABLE ai_billed_amounts;
DROP TABLE ai_model_prices;
