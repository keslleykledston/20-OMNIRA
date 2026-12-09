-- Volta ao schema anterior (000228). ATENÇÃO: apaga, sem volta, o ledger do guard (ai_budget_calls), os contadores, os limites
-- configurados, os preços cadastrados e os valores faturados registrados. Nenhum dado de cliente/conversa é tocado.
-- Antes de rodar com dados reais: exporte as cinco tabelas (ex.: \copy ... TO csv). Com dados reais em produção o caminho
-- normal é forward-fix (nova migration corrigindo), não este down.
SET LOCAL lock_timeout = '5s';
DROP TABLE ai_budget_calls;
DROP TABLE ai_budget_counters;
DROP TABLE ai_budget_limits;
DROP TABLE ai_billed_amounts;
DROP TABLE ai_model_prices;
