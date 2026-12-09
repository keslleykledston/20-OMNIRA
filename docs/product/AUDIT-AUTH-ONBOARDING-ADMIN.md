# Auditoria: autenticação, onboarding e administração SaaS (2026-12-08)

Somente leitura em `45e2c481`. Testes Postgres citados existem; não foram rodados nesta auditoria.

## Decisões

| Área | Estado | Decisão |
|---|---|---|
| Login OIDC (PKCE, sessão opaca, 2 h ociosa / 10 h máx.) | `authn/oidc.go:345-515` | KEEP |
| Device sessions (ADR-0022) | flag off, sem app | DEFER |
| Convites (TTL 72 h, reenvio, revogação, conta no Keycloak) | `invitations_http.go` | KEEP |
| `email_verified` estrito, sem autocadastro | `oidc.go:100` | KEEP |
| Recuperação de senha pelo Keycloak | ligada desde 2026-10-18 | KEEP |
| Reset de senha local (`/auth/password-reset*`, sem remetente; grava hash que o login não usa) | `server.go:247-249` | REMOVE — feito 2026-12-08 (404) |
| "Trocar senha" grava hash local | `password_handler.go:228-257` | FIX → troca no Keycloak — feito 2026-12-08 (`oidc/start?action=password`) |
| Revogação por empresa (imediata, SSE rechecado) | `team_http.go`, `sse.go:548` | KEEP |
| Desligar da plataforma (users.status, sessões, Keycloak) | não existe | FIX — feito 2026-12-08 (`/platform/people/*`, hubctl `person`) |
| Pessoas | implantado | KEEP |
| Papéis fixos; customizados sem rota | `rbac/application/service.go:48` | KEEP / DEFER |
| 2FA; console Keycloak e realm `master` expostos | não existe | FIX — implementado e provado em ambiente isolado 2026-12-08, NÃO aplicado (`docs/ops/KEYCLOAK-2FA.md`; aplicar exige ordem do dono e backup do realm) |
| Criar organização pelo console | `companies/service.go:247-345` | KEEP; bootstrap do operador/hub_admin em script |
| Primeiro administrador de empresa nova (exige conta existente; autocadastro fechado) | `companies/service.go:303-311` | FIX (maior trava) — feito 2026-12-08 (sempre convite `tenant_admin` `first_admin`, um por empresa, migration 000225) |
| Fluxo guiado de configuração (8–10 telas soltas) | não existe | SIMPLIFY: checklist calculado (feito, ON1) |
| Setores/filas padrão, assistente WAHA | implantados | KEEP |
| Conector ERP/IXC | sem validação real | FIX só o do piloto |
| Console `/admin` | LAB; login Keycloak real não provado | KEEP |
| Auditoria do tenant (API sem tela) | `server.go:504` | FIX: aba somente leitura (feito, ON1; API deixou de expor metadata crua) |
| Update Manager | flag off | DEFER |

## Prioridade
1. Primeiro administrador por convite quando não há conta.
2. 2FA para administradores + bloquear console Keycloak no nginx público (operação; pedido ao dono).
3. Desligar pessoa da plataforma (status, sessões, aparelhos, Keycloak, auditoria).
4. Senha só no Keycloak (remover rotas legadas; tela leva à troca do Keycloak).
5. Checklist "pronto para atender?" no Dashboard + aba de auditoria do tenant.

Benchmark: 2FA/SSO é item básico de mercado (MARKET-BENCHMARK item 8); onboarding rápido é oportunidade; multiempresa com
contratos revogáveis é diferencial (nenhum dos 9 documenta).
