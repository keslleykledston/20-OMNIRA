-- Respostas rápidas (docs/product/MARKET-BENCHMARK.md, H1 #4): textos prontos que o atendente insere no campo de resposta digitando "/atalho".
-- Nada aqui envia mensagem: o corpo vai para o campo de texto e a pessoa decide se envia.
--
-- Quem lê:
--   * membro ATIVO da empresa (has_active_membership; membership revogada = nada): as da empresa inteira e as de fila. Com o escopo de setor
--     ligado (ADR-0043 S3, sector_scope_restricts), quem não tem conversation.read_all_queues só lê as das filas de que é membro ATIVO; quem
--     gerencia (tenant.manage) lê todas;
--   * agente do Hub ATENDENDO a empresa (contexto delegado, grant vivo com conversation.reply), só as ATIVAS, só da instância para a qual a
--     requisição age (pin restritivo); as de fila só se a fila está no escopo do contrato (has_active_hub_access); as da empresa inteira só se
--     o contrato alcança alguma fila (all/legacy_all ou listed): um contrato "none" não atende nada e não lê nada.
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
  -- a fila é da mesma empresa. Filas são excluídas de verdade (queues_http.go Delete): enquanto houver resposta apontando para ela a exclusão é
  -- recusada (nem perde as respostas nem as transforma em respostas da empresa inteira); o administrador move ou reaponta antes
  CONSTRAINT quick_replies_queue_fk FOREIGN KEY (tenant_id, queue_id) REFERENCES queues (tenant_id, id) ON DELETE RESTRICT
);
CREATE INDEX quick_replies_list_idx ON quick_replies (tenant_id, active, shortcut);

CREATE TRIGGER quick_replies_tenant_immutable BEFORE UPDATE OF tenant_id ON quick_replies FOR EACH ROW EXECUTE FUNCTION forbid_tenant_change();

-- Pode este MEMBRO ler as respostas desta fila? (escopo de setor). SECURITY DEFINER: queue_members e o escopo são lidos como dono; só um booleano sai.
CREATE FUNCTION quick_reply_queue_readable(p_tenant UUID, p_queue UUID) RETURNS BOOLEAN
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, public, pg_temp AS $$
  SELECT NOT public.sector_scope_restricts(p_tenant, public.current_user_id())
      OR public.actor_has_permission(p_tenant, public.current_user_id(), 'tenant.manage')
      OR EXISTS (SELECT 1 FROM public.queue_members qm
                 WHERE qm.tenant_id = p_tenant AND qm.queue_id = p_queue AND qm.user_id = public.current_user_id() AND qm.active)
$$;
REVOKE ALL ON FUNCTION quick_reply_queue_readable(UUID, UUID) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION quick_reply_queue_readable(UUID, UUID) TO omnira_app;

ALTER TABLE quick_replies ENABLE ROW LEVEL SECURITY;
ALTER TABLE quick_replies FORCE ROW LEVEL SECURITY;

CREATE POLICY quick_replies_read_tenant ON quick_replies FOR SELECT
  USING (is_system_admin()
         OR (has_active_membership(tenant_id, current_user_id()) AND (queue_id IS NULL OR quick_reply_queue_readable(tenant_id, queue_id))));
CREATE POLICY quick_replies_read_delegated ON quick_replies FOR SELECT
  USING (acting_hub() IS NOT NULL AND active
         AND actor_has_permission(tenant_id, current_user_id(), 'conversation.reply')
         AND CASE WHEN queue_id IS NULL
                  THEN EXISTS (SELECT 1 FROM acting_scope() s WHERE s.live_any AND (s.unrestricted OR cardinality(s.queue_texts) > 0))
                  ELSE has_active_hub_access(current_user_id(), tenant_id, queue_id, acting_hub()) END);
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
