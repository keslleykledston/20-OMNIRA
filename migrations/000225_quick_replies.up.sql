-- Respostas rápidas (docs/product/MARKET-BENCHMARK.md, H1 #4): textos prontos que o atendente insere no campo de resposta digitando "/atalho".
-- Nada aqui envia mensagem: o corpo vai para o campo de texto e a pessoa decide se envia.
--
-- Quem lê:
--   * membro ATIVO da empresa (has_active_membership; membership revogada = nada), todas as respostas da empresa;
--   * agente do Hub ATENDENDO a empresa (contexto delegado, grant vivo com conversation.reply), só as ATIVAS, só da instância para a qual a
--     requisição age (pin restritivo) e, quando a resposta é de uma fila, só se a fila está no escopo do contrato (has_active_hub_access).
-- Quem escreve: quem tem tenant.manage na empresa (não delegável: um agente do Hub nunca escreve aqui). Nada é apagado: desativa-se.
SET LOCAL lock_timeout = '5s';

CREATE TABLE quick_replies (
  id         UUID PRIMARY KEY DEFAULT uuid_generate_v4(),
  tenant_id  UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
  shortcut   TEXT NOT NULL CHECK (shortcut ~ '^[a-z0-9][a-z0-9_-]{0,31}$'),
  title      TEXT NOT NULL CHECK (char_length(btrim(title)) BETWEEN 1 AND 80),
  body       TEXT NOT NULL CHECK (char_length(btrim(body)) BETWEEN 1 AND 4000),
  queue_id   UUID, -- NULL = toda a empresa
  active     BOOLEAN NOT NULL DEFAULT true,
  created_by UUID REFERENCES users(id) ON DELETE SET NULL,
  updated_by UUID REFERENCES users(id) ON DELETE SET NULL,
  created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
  UNIQUE (tenant_id, id),
  -- um atalho por escopo: o mesmo "/boasvindas" pode existir para a empresa e, diferente, para uma fila
  CONSTRAINT quick_replies_shortcut_uq UNIQUE NULLS NOT DISTINCT (tenant_id, queue_id, shortcut),
  -- a fila é da mesma empresa; excluir a fila leva junto as respostas dela (não viram respostas da empresa inteira)
  CONSTRAINT quick_replies_queue_fk FOREIGN KEY (tenant_id, queue_id) REFERENCES queues (tenant_id, id) ON DELETE CASCADE
);
CREATE INDEX quick_replies_list_idx ON quick_replies (tenant_id, active, shortcut);

CREATE TRIGGER quick_replies_tenant_immutable BEFORE UPDATE OF tenant_id ON quick_replies FOR EACH ROW EXECUTE FUNCTION forbid_tenant_change();

ALTER TABLE quick_replies ENABLE ROW LEVEL SECURITY;
ALTER TABLE quick_replies FORCE ROW LEVEL SECURITY;

CREATE POLICY quick_replies_read_tenant ON quick_replies FOR SELECT
  USING (is_system_admin() OR has_active_membership(tenant_id, current_user_id()));
CREATE POLICY quick_replies_read_delegated ON quick_replies FOR SELECT
  USING (acting_hub() IS NOT NULL AND active
         AND actor_has_permission(tenant_id, current_user_id(), 'conversation.reply')
         AND (queue_id IS NULL OR has_active_hub_access(current_user_id(), tenant_id, queue_id, acting_hub())));
CREATE POLICY quick_replies_insert_tenant ON quick_replies FOR INSERT
  WITH CHECK (is_system_admin() OR actor_has_permission(tenant_id, current_user_id(), 'tenant.manage'));
CREATE POLICY quick_replies_update_tenant ON quick_replies FOR UPDATE
  USING (is_system_admin() OR actor_has_permission(tenant_id, current_user_id(), 'tenant.manage'))
  WITH CHECK (is_system_admin() OR actor_has_permission(tenant_id, current_user_id(), 'tenant.manage'));
-- uma instância por vez: agindo por um Hub, só a empresa para a qual a requisição age (FOR ALL: vale também para escrita)
CREATE POLICY quick_replies_acting_pin ON quick_replies AS RESTRICTIVE
  USING (acting_hub() IS NULL OR tenant_id = acting_tenant());

-- nada é apagado pela aplicação (desativar); os privilégios padrão da 000006 dão DELETE a toda tabela nova, então é retirado explicitamente
REVOKE DELETE ON quick_replies FROM omnira_app;
GRANT SELECT, INSERT, UPDATE ON quick_replies TO omnira_app;
