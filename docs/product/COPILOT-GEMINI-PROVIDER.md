# Copiloto — provedor de IA (Gemini): retenção, processamento, exclusão e como o OMNIRA envia mídia (CP.09 §13)

Fonte: páginas oficiais públicas do Google lidas em 2026-12-10 (sem chamada de API, sem credencial); relatório completo com URLs e marcadores `[NAO CONFIRMADO]` em `omnira-evidence/copilot/cp09/gemini-provider-research.md`. A documentação do provedor não traz data por página e se contradiz em pontos (abaixo): **reconferir a cada troca de modelo e antes de qualquer cláusula contratual**. Isto não é aconselhamento jurídico: DPO/jurídico valida o aceite do DPA.

## 1. Como o OMNIRA envia mídia (código, verificado)
- **Sempre inline (base64)** em `generateContent` (`internal/ai/adapters/gemini_chat.go`, `internal/media/adapters/gemini.go`). **A Files API não é usada**: nenhuma cópia persistente do arquivo fica no provedor por nossa causa (a menor retenção "de arquivo" possível; a Files API reteria 48 h).
- Só o que o agente pediu: a ferramenta `inspect_media` (única porta, autorização/limites/orçamento inalterados). No Hub, o gesto "Analisar com o Copiloto" envia apenas os `focus_message_ids` (≤ 3, validados no servidor); o texto do turno cita os ids, **os bytes só saem por `inspect_media`**.
- Limites de byte configuráveis (`OMNIRA_COPILOT_MEDIA_IMAGE_MB` 6, `_PDF_MB` 10, `_AUDIO_MB` 4, `_VIDEO_MB` 8, `_ANSWER_MB` 10, `_FILES_PER_ANSWER` 2 [máx 8]); teto inline do adaptador de visão 18 MB (a API limita o request a ~20 MB com base64 ≈ 1,33× o binário). Acima do limite o arquivo fica na conversa e o modelo recebe `anexado:false` com o motivo (nunca um erro cru).
- Modelo configurável: `OMNIRA_AI_MODEL_COPILOT_CHAT` (conversa) / `OMNIRA_AI_MODEL_COPILOT` / `OMNIRA_AI_MODEL`; chave `OMNIRA_AI_API_KEY` por arquivo/segredo (nunca no chat).

## 2. Retenção e uso dos dados no provedor (API Developer)
| Item | Fato (fonte oficial) |
|---|---|
| Nível pago (projeto com faturamento) | prompts e respostas **não** são usados para melhorar produtos; ficam em log "por período limitado" só para detectar abuso — **55 dias** (usage-policies) |
| Nível gratuito | conteúdo **é usado** para melhorar produtos e pode ser lido por revisores humanos; **nunca** usar chave gratuita com dado de cliente |
| Cache implícito | ligado por padrão (RAM até ~24 h; isolado por projeto); sem controle documentado para desligar na API Developer |
| Cache explícito / Grounding (Search/Maps) / Interactions `store` / Live | **não usados** pelo OMNIRA; não habilitar (grounding guarda 30 dias sem opt-out) |
| Files API | 48 h, `DELETE /v1beta/files/{name}`; **não usada** |
| Logs do projeto (AI Studio) | padrão ligado só em projetos com faturamento (≤ 55 dias); desligar/reduzir no console |
| Residência | sem garantia regional na API Developer (qualquer país onde o Google tenha instalações); transferência internacional exige base legal LGPD (SCCs BR do DPA) |
| ZDR / DPA corporativo / região UE-BR | só pela Vertex AI (endpoint regional, `store=false`, log de requisição desligado) |

## 3. Exclusão
Arquivo (se um dia for usado): `files.delete`. Cache explícito: `caches.delete`. **Exclusão do log de abuso a pedido do cliente não é documentada** `[NAO CONFIRMADO]`. Do lado do OMNIRA: análises derivadas (transcrição/descrição) pertencem à **mensagem**, não ao arquivo, e **sobrevivem** à varredura de retenção do arquivo (prova: `TestDerivedAnalysisSurvivesTheFilePurge`); só apagar a mensagem as remove (cascata).

## 4. Riscos a informar ao tenant e ao cliente final
1. Mídia com dados pessoais de terceiros (foto, voz, documento) vai a um subprocessador; base legal e aviso ao tenant.
2. 55 dias de log de abuso com possível revisão humana de itens sinalizados; sem opt-out público.
3. Limite inline: a documentação diz 20 MB nas páginas de mídia e 100 MB (50 MB PDF) na página de métodos de entrada — conflito; usamos o teto conservador e tratamos 400/413 como "não lido por limite".
4. Preço **informado pelo dono**, nunca presumido; teto de orçamento obrigatório (`OMNIRA_AI_REQUIRE_BUDGET`).
5. `[NAO CONFIRMADO]`: purga física após `delete`; TTL padrão do cache explícito; function calling com mídia; taxas por tier; escopo exato do DPA para a API Developer.

## 5. Decisão pendente do dono (retenção do provedor para bytes de mídia)
Manter **inline** (recomendado; zero retenção de arquivo) e exigir chave de projeto **pago**; avaliar Vertex AI regional se o jurídico exigir ZDR/residência. Nada foi alterado em produção.

## 6. Preparação da homologação com Gemini real (CP.09 — aceitação final, 2026-12-10)

**Estado: preparada, NÃO executada.** Nenhum gasto real, nenhuma chave recebida. Preços e modelos abaixo foram lidos hoje nas páginas oficiais do Google (`ai.google.dev/gemini-api/docs/pricing` e `/models`, que redirecionam para `aistudio.google.com/docs/...`); **as páginas não trazem data de atualização**, então reconferir no dia do gasto.

### 6.1 Modelo (Flash estável e configurável)
| Modelo (ID) | Estado na página | Entrada texto/imagem/vídeo | Entrada áudio | Saída (inclui thinking) | Observação |
|---|---|---|---|---|---|
| `gemini-3.5-flash-lite` | Stable | US$ 0,30 / 1M | US$ 0,30 / 1M | US$ 2,50 / 1M | preço único por modalidade; sem alteração anunciada; **já é o modelo da IA da plataforma em produção** |
| `gemini-3.6-flash` | Stable | US$ 0,75 até 31/12/2026; **US$ 1,50 a partir de 01/01/2027** | linha única | US$ 3,75 → **7,50** em 01/01/2027 | preço dobra daqui a 3 semanas |
| `gemini-3.8-flash` | Stable | idem 3.6 | idem | idem | idem |
| `gemini-2.5-flash` | **desligado em 01/12/2026** (roteado para 3.5-flash-lite) | — | — | — | não usar |
| `gemini-3-flash-preview` | Preview | — | — | — | não usar (não é estável) |

**Recomendação (a confirmar pelo dono):** `gemini-3.5-flash-lite` para a homologação — estável, aceita imagem/áudio/vídeo, o menor preço, sem aumento anunciado e já em uso. É **configuração** (`E2E_GEMINI_MODEL` / `ai_model_prices`), nunca fixo em código; trocar por `3.6/3.8-flash` é só mudar o ID e o preço. **Não confirmado nas páginas:** quais modalidades cada Flash aceita (a lista só aparece nos cartões do Gemini 4) — a confirmação é a própria execução com arquivo sintético de cada tipo (imagem, áudio, PDF, vídeo), que falha de forma visível.

### 6.2 Orçamento obrigatório e dados
- Projeto **comercial pago** (nunca o gratuito: no gratuito o Google pode usar o conteúdo para melhoria dos produtos; no pago não — seção 2).
- **Dados 100 % sintéticos** (frases combinadas, imagem/áudio/PDF/vídeo de teste). Nenhum dado de cliente real até a aprovação do dono sobre privacidade/retenção (seção 5).
- **Teto inicial: US$ 10**, **sujeito a configuração e autorização antes de qualquer gasto real**: registrar em `ai_budget_limits` (`max_cost_usd = 10`, janela mês) e o preço em `ai_model_prices` com valor **igual ou acima** do publicado no dia (a guarda reserva por cima; `docs/ops/INTELLIGENCE.md`). Teto em tokens adicional (`E2E_GEMINI_CAP_TOKENS`, padrão 200 000) no harness. Sem preço cadastrado ⇒ `price_missing` (bloqueia). Alerta de orçamento também no console do Google AI Studio/Cloud Billing (o OMNIRA estima; quem fatura é o Google).
- **Limites de mídia existentes mantidos** (bytes, tipos, `OMNIRA_COPILOT_MEDIA_*`; duração de áudio/vídeo só por bytes — risco R conhecido).
- **Independência de provedor preservada:** o Copiloto fala com a interface de IA da plataforma (`ai_model_prices`/`ai_budget_limits` por `provider`); trocar para outro provedor não altera o Copiloto.

### 6.3 Execução (quando houver chave e autorização)
`E2E_GEMINI_KEY_FILE=<arquivo modo 600> E2E_GEMINI_MODEL=gemini-3.5-flash-lite E2E_GEMINI_PRICE_IN=0.30 E2E_GEMINI_PRICE_OUT=2.50 scripts/e2e-journeys.sh --copilot --real-gemini` (pilha descartável em loopback; WhatsApp/CRM/clamd simulados; spec `cp08-real-gemini.spec.ts`). Depois, no ambiente de homologação isolado (`omnira-hml`), repetir com o laço do navegador dos itens de mídia (imagem, áudio, PDF, vídeo suportado; Tenant e Hub). Aceite: invariantes de segurança (privado, com fonte, nada gravado sem confirmação, injeção inerte) + consumo medido ≤ teto + `ai_usage` coerente com o faturamento do Google.

### 6.4 O que preciso (única entrada indispensável)
Caminho de um **arquivo modo 600** com a chave do projeto pago (**nunca pelo chat**), o **ID do modelo escolhido**, e a **autorização explícita do teto** (US$ 10 ou outro). Confirmação de privacidade/retenção para a modalidade contratada: ver seção 5 (inline + chave paga ⇒ 55 dias de log de abuso; ZDR/DPA/regional só via Vertex AI).
