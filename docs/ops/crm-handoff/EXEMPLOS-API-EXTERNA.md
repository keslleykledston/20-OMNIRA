# Exemplos reais da API externa (para o pacote do CRM)

> **SIMULADO**: todos os exemplos abaixo foram gerados por `go test` contra os handlers REAIS do OMNIRA e um PostgreSQL efêmero real (papel `omnira_app`, RLS ligada).
> Não há WAHA, Meta nem WhatsApp: `202 delivery: queued` significa ENFILEIRADA, nada foi entregue. Os ids são apelidos estáveis (a mesma coisa tem sempre o mesmo id neste documento);
> o token é sempre `$OMNIRA_TOKEN` (nunca um segredo real) e `$OMNIRA_URL` é o endereço do OMNIRA. Telefones e nomes são fictícios.

Regenerar (não edite à mão):

```bash
OMNIRA_EXAMPLES_OUT=$PWD/docs/ops/crm-handoff/EXEMPLOS-API-EXTERNA.md scripts/test-integration-one.sh ./internal/external/adapters TestExamplesCRMHandoff
```

Regras que estes exemplos mostram (tabela completa por rota em `docs/product/K3G-CRM-BIDIRECIONAL.md`, seção "Erros da API externa"):

- `401` credencial; `403 forbidden_scope` falta ESCOPO; `404` não existe OU está fora da sua visibilidade (um só documento); `409` titularidade (`held_by_other`, `not_holder`);
  `412` `If-Match` desatualizado; `428` faltou `If-Match`; `422` regra de negócio ou `idempotency_key_reused`; `429` e `503` com `Retry-After`.
- `Idempotency-Key` (8 a 128 de `A-Za-z0-9._:-`): mesma chave + mesmo corpo = mesma resposta (`Idempotent-Replay: true`); mesma chave + outro corpo = `422`. Vale por instalação e operação.
- `If-Match: "control-N"`: o `ETag` que a leitura devolveu. Obrigatório em send, note, release, heartbeat, transfer e finalize; opcional em claim.

## 1. Abrir conversa por telefone

`POST /conversations` precisa dos escopos `contact.write` e `conversation.open`. Sempre com `Idempotency-Key`. Nunca leva `If-Match` (não havia versão anterior).

### Criar (linha oficial, modelo aprovado: o único jeito de abrir fora da janela de 24 h)

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: alerta-rede-0001" \
  -H "Content-Type: application/json" \
  -d '{
  "channel_id": "00000000-0000-4000-8000-000000000001",
  "external_agent_id": "gateway-alertas",
  "message": {
    "template": {
      "id": "00000000-0000-4000-8000-000000000002",
      "params": [
        "link Manaus-Parintins fora"
      ]
    }
  },
  "phone_e164": "+5592999990101",
  "queue_id": "00000000-0000-4000-8000-000000000003"
}'
```

```http
HTTP/1.1 201 Created
Content-Type: application/json
ETag: "control-1"
X-Request-ID: 00000000-0000-4000-8000-000000000004

{
  "conversation_id": "00000000-0000-4000-8000-000000000005",
  "status": "open",
  "control": {
    "state": "held",
    "holder": {
      "kind": "crm_application",
      "mine": true
    },
    "version": 1,
    "origin": "crm",
    "since": "2026-12-09T10:33:00.410921-04:00"
  },
  "contact_id": "00000000-0000-4000-8000-000000000006",
  "created": true,
  "message_id": "00000000-0000-4000-8000-000000000007",
  "delivery": "queued"
}
```

### Repetir a mesma chamada (mesma chave, mesmo corpo): mesma conversa, mesma mensagem, nada novo

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: alerta-rede-0001" \
  -H "Content-Type: application/json" \
  -d '{
  "channel_id": "00000000-0000-4000-8000-000000000001",
  "external_agent_id": "gateway-alertas",
  "message": {
    "template": {
      "id": "00000000-0000-4000-8000-000000000002",
      "params": [
        "link Manaus-Parintins fora"
      ]
    }
  },
  "phone_e164": "+5592999990101",
  "queue_id": "00000000-0000-4000-8000-000000000003"
}'
```

```http
HTTP/1.1 201 Created
Content-Type: application/json
ETag: "control-1"
Idempotent-Replay: true
X-Request-ID: 00000000-0000-4000-8000-000000000008

{
  "status": "open",
  "control": {
    "since": "2026-12-09T10:33:00.410921-04:00",
    "state": "held",
    "holder": {
      "kind": "crm_application",
      "mine": true
    },
    "origin": "crm",
    "version": 1
  },
  "created": true,
  "delivery": "queued",
  "contact_id": "00000000-0000-4000-8000-000000000006",
  "message_id": "00000000-0000-4000-8000-000000000007",
  "conversation_id": "00000000-0000-4000-8000-000000000005"
}
```

### Reusar: já existe conversa aberta para o telefone e esta instalação a segura (200, `created: false`)

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: alerta-rede-0002" \
  -H "Content-Type: application/json" \
  -d '{
  "channel_id": "00000000-0000-4000-8000-000000000001",
  "phone_e164": "+5592999990101"
}'
```

```http
HTTP/1.1 200 OK
Content-Type: application/json
ETag: "control-1"
X-Request-ID: 00000000-0000-4000-8000-000000000009

{
  "conversation_id": "00000000-0000-4000-8000-000000000005",
  "status": "open",
  "control": {
    "state": "held",
    "holder": {
      "kind": "crm_application",
      "mine": true
    },
    "version": 1,
    "origin": "crm",
    "since": "2026-12-09T10:33:00.410921-04:00"
  },
  "contact_id": "00000000-0000-4000-8000-000000000006",
  "created": false
}
```

### `window_closed`: texto livre numa conversa nova da linha oficial (não há mensagem do cliente: fora da janela). Nada é criado

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: alerta-rede-0003" \
  -H "Content-Type: application/json" \
  -d '{
  "channel_id": "00000000-0000-4000-8000-000000000001",
  "message": {
    "text": "link fora do ar"
  },
  "phone_e164": "+5592999990102"
}'
```

```http
HTTP/1.1 422 Unprocessable Entity
Content-Type: application/problem+json
ETag: "control-1"
X-Request-ID: 00000000-0000-4000-8000-000000000010

{
  "type": "urn:omnira:problem:window_closed",
  "title": "Customer-service window closed",
  "status": 422,
  "detail": "More than 24 hours passed since the contact wrote: send an approved template.",
  "code": "window_closed",
  "request_id": "00000000-0000-4000-8000-000000000010"
}

```

### `held_by_other`: o telefone já tem conversa aberta e uma pessoa do atendimento a segura. Nada é criado nem alterado

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: alerta-rede-0004" \
  -H "Content-Type: application/json" \
  -d '{
  "channel_id": "00000000-0000-4000-8000-000000000011",
  "phone_e164": "+5592966000001"
}'
```

```http
HTTP/1.1 409 Conflict
Content-Type: application/problem+json
ETag: "control-1"
X-Request-ID: 00000000-0000-4000-8000-000000000012

{
  "type": "urn:omnira:problem:held_by_other",
  "title": "Held by someone else",
  "status": 409,
  "detail": "Another holder has the conversation.",
  "code": "held_by_other",
  "request_id": "00000000-0000-4000-8000-000000000012"
}

```

### `not_holder`: existe conversa aberta, ninguém a segura, e a chamada traz `message`. Reusar nunca assume a conversa: faça `claim` antes

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: alerta-rede-0005" \
  -H "Content-Type: application/json" \
  -d '{
  "channel_id": "00000000-0000-4000-8000-000000000011",
  "message": {
    "text": "oi"
  },
  "phone_e164": "+5592966000002"
}'
```

```http
HTTP/1.1 409 Conflict
Content-Type: application/problem+json
ETag: "control-0"
X-Request-ID: 00000000-0000-4000-8000-000000000013

{
  "type": "urn:omnira:problem:not_holder",
  "title": "Not the holder",
  "status": 409,
  "detail": "This installation does not hold the conversation: claim it first.",
  "code": "not_holder",
  "request_id": "00000000-0000-4000-8000-000000000013"
}

```

### Fora da visibilidade: instalação limitada à fila A, e o telefone tem conversa aberta na fila B. `409 held_by_other` sem id da conversa, sem contato e sem `ETag` (o `GET` dessa conversa é 404)

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: alerta-rede-0006" \
  -H "Content-Type: application/json" \
  -d '{
  "channel_id": "00000000-0000-4000-8000-000000000011",
  "phone_e164": "+5592966000003"
}'
```

```http
HTTP/1.1 409 Conflict
Content-Type: application/problem+json
X-Request-ID: 00000000-0000-4000-8000-000000000014

{
  "type": "urn:omnira:problem:held_by_other",
  "title": "Held by someone else",
  "status": 409,
  "detail": "Another holder has the conversation.",
  "code": "held_by_other",
  "request_id": "00000000-0000-4000-8000-000000000014"
}

```

### Criar na linha WAHA sem mensagem (a conversa nasce segurada por esta instalação)

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: atendimento-0001" \
  -H "Content-Type: application/json" \
  -d '{
  "channel_id": "00000000-0000-4000-8000-000000000011",
  "phone_e164": "+5592999990103",
  "queue_id": "00000000-0000-4000-8000-000000000003"
}'
```

```http
HTTP/1.1 201 Created
Content-Type: application/json
ETag: "control-1"
X-Request-ID: 00000000-0000-4000-8000-000000000015

{
  "conversation_id": "00000000-0000-4000-8000-000000000016",
  "status": "open",
  "control": {
    "state": "held",
    "holder": {
      "kind": "crm_application",
      "mine": true
    },
    "version": 1,
    "origin": "crm",
    "since": "2026-12-09T10:33:00.643856-04:00"
  },
  "contact_id": "00000000-0000-4000-8000-000000000017",
  "created": true
}
```

## 2. Listar templates

`GET /templates` (escopo `template.read`): só os aprovados e enviáveis, dentro da lista de linhas da instalação. O `id` é o que `message.template.id` recebe.

### Listar

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X GET "$OMNIRA_URL/api/v1/external/templates" \
  -H "Authorization: Bearer $OMNIRA_TOKEN"
```

```http
HTTP/1.1 200 OK
Content-Type: application/json
X-Request-ID: 00000000-0000-4000-8000-000000000018

{
  "items": [
    {
      "id": "00000000-0000-4000-8000-000000000002",
      "channel_connection_id": "00000000-0000-4000-8000-000000000001",
      "name": "alerta_rede",
      "language": "pt_BR",
      "body": "Alerta de rede: {{1}}.",
      "variable_count": 1
    }
  ]
}

```

## 3. Enviar texto

`POST /conversations/{id}/messages` (escopo `message.send`). `Idempotency-Key` e `If-Match` obrigatórios; a instalação precisa SEGURAR a conversa na versão apresentada. `202` = ENFILEIRADA, não entregue.

### Ler a conversa: o `ETag` é a versão de controle que vai no `If-Match`

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X GET "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000016" \
  -H "Authorization: Bearer $OMNIRA_TOKEN"
```

```http
HTTP/1.1 200 OK
Content-Type: application/json
ETag: "control-1"
X-Request-ID: 00000000-0000-4000-8000-000000000019

{
  "id": "00000000-0000-4000-8000-000000000016",
  "status": "open",
  "contact_id": "00000000-0000-4000-8000-000000000017",
  "channel": {
    "connection_id": "00000000-0000-4000-8000-000000000011",
    "provider": "waha"
  },
  "queue_id": "00000000-0000-4000-8000-000000000003",
  "control": {
    "state": "held",
    "holder": {
      "kind": "crm_application",
      "mine": true
    },
    "version": 1,
    "origin": "crm",
    "since": "2026-12-09T10:33:00.643856-04:00"
  },
  "can": {
    "claim": false,
    "reply": true,
    "release": true,
    "transfer": true,
    "finalize": true
  },
  "last_message_at": "2026-12-09T10:31:00.667975-04:00",
  "last_message": {
    "id": "00000000-0000-4000-8000-000000000020",
    "direction": "inbound",
    "type": "text",
    "body": "Bom dia, minha internet caiu",
    "created_at": "2026-12-09T10:31:00.667975-04:00"
  },
  "created_at": "2026-12-09T10:33:00.643856-04:00",
  "updated_at": "2026-12-09T10:33:00.643856-04:00"
}

```

### Enviar texto

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000016/messages" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: msg-2026-0001" \
  -H "If-Match: \"control-1\"" \
  -H "Content-Type: application/json" \
  -d '{
  "text": "Bom dia! Já estamos verificando o seu link."
}'
```

```http
HTTP/1.1 202 Accepted
Content-Type: application/json
ETag: "control-1"
X-Request-ID: 00000000-0000-4000-8000-000000000021

{
  "conversation_id": "00000000-0000-4000-8000-000000000016",
  "status": "open",
  "control": {
    "state": "held",
    "holder": {
      "kind": "crm_application",
      "mine": true
    },
    "version": 1,
    "origin": "crm",
    "since": "2026-12-09T10:33:00.643856-04:00"
  },
  "message_id": "00000000-0000-4000-8000-000000000022",
  "delivery": "queued"
}
```

### Repetir (rede caiu, mesma chave e mesmo corpo): mesma resposta, `Idempotent-Replay: true`, nenhuma mensagem nova

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000016/messages" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: msg-2026-0001" \
  -H "If-Match: \"control-1\"" \
  -H "Content-Type: application/json" \
  -d '{
  "text": "Bom dia! Já estamos verificando o seu link."
}'
```

```http
HTTP/1.1 202 Accepted
Content-Type: application/json
ETag: "control-1"
Idempotent-Replay: true
X-Request-ID: 00000000-0000-4000-8000-000000000023

{
  "status": "open",
  "control": {
    "since": "2026-12-09T10:33:00.643856-04:00",
    "state": "held",
    "holder": {
      "kind": "crm_application",
      "mine": true
    },
    "origin": "crm",
    "version": 1
  },
  "delivery": "queued",
  "message_id": "00000000-0000-4000-8000-000000000022",
  "conversation_id": "00000000-0000-4000-8000-000000000016"
}
```

### `window_closed` na rota de envio: texto livre, mais de 24 h desde a última mensagem do cliente, linha oficial

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000005/messages" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: msg-2026-0002" \
  -H "If-Match: \"control-1\"" \
  -H "Content-Type: application/json" \
  -d '{
  "text": "alguma novidade?"
}'
```

```http
HTTP/1.1 422 Unprocessable Entity
Content-Type: application/problem+json
ETag: "control-1"
X-Request-ID: 00000000-0000-4000-8000-000000000024

{
  "type": "urn:omnira:problem:window_closed",
  "title": "Customer-service window closed",
  "status": 422,
  "detail": "More than 24 hours passed since the contact wrote: send an approved template.",
  "code": "window_closed",
  "request_id": "00000000-0000-4000-8000-000000000024"
}

```

## 4. Nota privada

`POST /conversations/{id}/notes` `{text}` (escopo `message.note`). Aparece para a equipe, NUNCA vai ao cliente: não existe job de entrega. Mesmas regras de chave e de `If-Match`.

### Registrar nota

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000016/notes" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: nota-2026-0001" \
  -H "If-Match: \"control-1\"" \
  -H "Content-Type: application/json" \
  -d '{
  "text": "Cliente já pagou a fatura de dezembro; confirmar no financeiro."
}'
```

```http
HTTP/1.1 201 Created
Content-Type: application/json
ETag: "control-1"
X-Request-ID: 00000000-0000-4000-8000-000000000025

{
  "conversation_id": "00000000-0000-4000-8000-000000000016",
  "status": "open",
  "control": {
    "state": "held",
    "holder": {
      "kind": "crm_application",
      "mine": true
    },
    "version": 1,
    "origin": "crm",
    "since": "2026-12-09T10:33:00.643856-04:00"
  },
  "message_id": "00000000-0000-4000-8000-000000000026"
}
```

## 5. Leitura de grupos

Só leitura (escopo `group.read.external`). Grupos desligados ou fora da lista de linhas da instalação não existem para ela (`404`). Só nome de autor: nunca JID.

### Listar grupos

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X GET "$OMNIRA_URL/api/v1/external/groups" \
  -H "Authorization: Bearer $OMNIRA_TOKEN"
```

```http
HTTP/1.1 200 OK
Content-Type: application/json
X-Request-ID: 00000000-0000-4000-8000-000000000027

{
  "items": [
    {
      "id": "00000000-0000-4000-8000-000000000028",
      "name": "Plantão NOC",
      "channel_connection_id": "00000000-0000-4000-8000-000000000011",
      "last_message": {
        "author_name": "Bruno",
        "from_me": false,
        "type": "text",
        "body": "Confirmado, monitorando.",
        "sent_at": "2026-12-09T10:30:00.786766-04:00"
      }
    }
  ]
}

```

### Mensagens de um grupo

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X GET "$OMNIRA_URL/api/v1/external/groups/00000000-0000-4000-8000-000000000028/messages?limit=50&order=asc" \
  -H "Authorization: Bearer $OMNIRA_TOKEN"
```

```http
HTTP/1.1 200 OK
Content-Type: application/json
X-Request-ID: 00000000-0000-4000-8000-000000000029

{
  "items": [
    {
      "id": "00000000-0000-4000-8000-000000000030",
      "author_name": "Alice",
      "from_me": false,
      "type": "text",
      "body": "Link de Parintins voltou.",
      "sent_at": "2026-12-09T10:28:00.777735-04:00"
    },
    {
      "id": "00000000-0000-4000-8000-000000000031",
      "author_name": "Bruno",
      "from_me": false,
      "type": "text",
      "body": "Confirmado, monitorando.",
      "sent_at": "2026-12-09T10:30:00.786766-04:00"
    }
  ],
  "has_more": false
}

```

### Participantes de um grupo

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X GET "$OMNIRA_URL/api/v1/external/groups/00000000-0000-4000-8000-000000000028/participants" \
  -H "Authorization: Bearer $OMNIRA_TOKEN"
```

```http
HTTP/1.1 200 OK
Content-Type: application/json
X-Request-ID: 00000000-0000-4000-8000-000000000032

{
  "items": [
    {
      "id": "00000000-0000-4000-8000-000000000033",
      "name": "Alice"
    }
  ]
}

```

## 6. Posse da conversa: claim, heartbeat, release, transfer, finalize

Todos com `Idempotency-Key`. Menos `claim`, todos exigem `If-Match` (com `claim` ele é opcional). A resposta traz o `control` novo e o `ETag` novo.

### Devolver (`release`): a conversa fica livre para o roteador

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000016/release" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: rel-2026-0001" \
  -H "If-Match: \"control-1\""
```

```http
HTTP/1.1 200 OK
Content-Type: application/json
ETag: "control-2"
X-Request-ID: 00000000-0000-4000-8000-000000000034

{
  "conversation_id": "00000000-0000-4000-8000-000000000016",
  "status": "open",
  "control": {
    "state": "unassigned",
    "version": 2
  },
  "changed": true
}
```

### Assumir (`claim`) uma conversa livre: sem `If-Match`

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000016/claim" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: claim-2026-0001"
```

```http
HTTP/1.1 200 OK
Content-Type: application/json
ETag: "control-3"
X-Request-ID: 00000000-0000-4000-8000-000000000035

{
  "conversation_id": "00000000-0000-4000-8000-000000000016",
  "status": "open",
  "control": {
    "state": "held",
    "holder": {
      "kind": "crm_application",
      "mine": true
    },
    "version": 3,
    "origin": "crm",
    "since": "2026-12-09T10:33:00.875405-04:00"
  },
  "changed": true
}
```

### Batimento (`heartbeat`): prova que a aplicação está viva; renova a concessão

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000016/heartbeat" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: hb-2026-0001" \
  -H "If-Match: \"control-3\""
```

```http
HTTP/1.1 200 OK
Content-Type: application/json
ETag: "control-3"
X-Request-ID: 00000000-0000-4000-8000-000000000036

{
  "conversation_id": "00000000-0000-4000-8000-000000000016",
  "status": "open",
  "control": {
    "state": "held",
    "holder": {
      "kind": "crm_application",
      "mine": true
    },
    "version": 3,
    "origin": "crm",
    "since": "2026-12-09T10:33:00.875405-04:00"
  },
  "changed": false
}
```

### Transferir para uma fila (`transfer`): a aplicação deixa de ser titular

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000016/transfer" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: trf-2026-0001" \
  -H "If-Match: \"control-3\"" \
  -H "Content-Type: application/json" \
  -d '{
  "queue_id": "00000000-0000-4000-8000-000000000003"
}'
```

```http
HTTP/1.1 200 OK
Content-Type: application/json
ETag: "control-4"
X-Request-ID: 00000000-0000-4000-8000-000000000037

{
  "conversation_id": "00000000-0000-4000-8000-000000000016",
  "status": "open",
  "control": {
    "state": "unassigned",
    "version": 4
  },
  "changed": true
}
```

### Criar outra conversa para finalizar

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: atendimento-0002" \
  -H "Content-Type: application/json" \
  -d '{
  "channel_id": "00000000-0000-4000-8000-000000000011",
  "phone_e164": "+5592999990104"
}'
```

```http
HTTP/1.1 201 Created
Content-Type: application/json
ETag: "control-1"
X-Request-ID: 00000000-0000-4000-8000-000000000038

{
  "conversation_id": "00000000-0000-4000-8000-000000000039",
  "status": "open",
  "control": {
    "state": "held",
    "holder": {
      "kind": "crm_application",
      "mine": true
    },
    "version": 1,
    "origin": "crm",
    "since": "2026-12-09T10:33:00.940498-04:00"
  },
  "contact_id": "00000000-0000-4000-8000-000000000040",
  "created": true
}
```

### Finalizar (`finalize`): encerra como o Workspace; `notify_protocol: false` não avisa o cliente

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000039/finalize" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: fin-2026-0001" \
  -H "If-Match: \"control-1\"" \
  -H "Content-Type: application/json" \
  -d '{
  "note": "Resolvido pelo CRM",
  "notify_protocol": false,
  "reason": "resolved"
}'
```

```http
HTTP/1.1 200 OK
Content-Type: application/json
ETag: "control-2"
X-Request-ID: 00000000-0000-4000-8000-000000000041

{
  "conversation_id": "00000000-0000-4000-8000-000000000039",
  "status": "closed",
  "control": {
    "state": "unassigned",
    "version": 2
  },
  "closure_id": "00000000-0000-4000-8000-000000000042",
  "reason": "resolved"
}
```

## 7. Erros

Sempre `application/problem+json` com `code` estável e `request_id`. Os textos são fixos: nunca trazem SQL, id de outra empresa nem detalhe interno.

### 401: credencial ausente, malformada, desconhecida, revogada, suspensa ou vencida (a causa nunca é revelada)

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X GET "$OMNIRA_URL/api/v1/external/me" \
  -H "Authorization: Bearer omn_ext_REVOGADO.segredo-que-nao-vale-mais"
```

```http
HTTP/1.1 401 Unauthorized
Content-Type: application/problem+json
WWW-Authenticate: Bearer realm="omnira-external"
X-Request-ID: 00000000-0000-4000-8000-000000000043

{
  "type": "urn:omnira:problem:unauthenticated",
  "title": "Authentication required",
  "status": 401,
  "detail": "Send Authorization: Bearer \u003cintegration token\u003e.",
  "code": "unauthenticated",
  "request_id": "00000000-0000-4000-8000-000000000043"
}

```

### 403: a instalação não tem o ESCOPO (aqui só `conversation.read`). Julgado antes de qualquer coisa sobre o recurso

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000016/messages" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: msg-2026-0003" \
  -H "If-Match: \"control-1\"" \
  -H "Content-Type: application/json" \
  -d '{
  "text": "x"
}'
```

```http
HTTP/1.1 403 Forbidden
Content-Type: application/problem+json
X-Request-ID: 00000000-0000-4000-8000-000000000044

{
  "type": "urn:omnira:problem:forbidden_scope",
  "title": "Scope not granted",
  "status": 403,
  "detail": "This installation does not hold the scope message.send.",
  "code": "forbidden_scope",
  "request_id": "00000000-0000-4000-8000-000000000044"
}

```

### 404: o id não existe

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X GET "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000045" \
  -H "Authorization: Bearer $OMNIRA_TOKEN"
```

```http
HTTP/1.1 404 Not Found
Content-Type: application/problem+json
X-Request-ID: 00000000-0000-4000-8000-000000000046

{
  "type": "urn:omnira:problem:not_found",
  "title": "Not found",
  "status": 404,
  "detail": "The resource does not exist or is not visible to this installation.",
  "code": "not_found",
  "request_id": "00000000-0000-4000-8000-000000000046"
}

```

### 404: o id existe, mas é de outra empresa (mesmo documento: indistinguível do anterior)

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X GET "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000047" \
  -H "Authorization: Bearer $OMNIRA_TOKEN"
```

```http
HTTP/1.1 404 Not Found
Content-Type: application/problem+json
X-Request-ID: 00000000-0000-4000-8000-000000000048

{
  "type": "urn:omnira:problem:not_found",
  "title": "Not found",
  "status": 404,
  "detail": "The resource does not exist or is not visible to this installation.",
  "code": "not_found",
  "request_id": "00000000-0000-4000-8000-000000000048"
}

```

### 404: conversa com a equipe interna (fora da visibilidade). O mesmo vale para contato interno/spam e para fila ou linha fora da lista da instalação

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000049/claim" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: claim-2026-0002"
```

```http
HTTP/1.1 404 Not Found
Content-Type: application/problem+json
X-Request-ID: 00000000-0000-4000-8000-000000000050

{
  "type": "urn:omnira:problem:not_found",
  "title": "Not found",
  "status": 404,
  "detail": "The resource does not exist or is not visible to this installation.",
  "code": "not_found",
  "request_id": "00000000-0000-4000-8000-000000000050"
}

```

### 409 `held_by_other`: outro titular (aqui o Workspace tomou a conversa). Releia e não repita às cegas

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000051/claim" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: claim-2026-0003"
```

```http
HTTP/1.1 409 Conflict
Content-Type: application/problem+json
ETag: "control-1"
X-Request-ID: 00000000-0000-4000-8000-000000000052

{
  "type": "urn:omnira:problem:held_by_other",
  "title": "Held by someone else",
  "status": 409,
  "detail": "Another holder has the conversation.",
  "code": "held_by_other",
  "request_id": "00000000-0000-4000-8000-000000000052"
}

```

### 409 `not_holder`: a instalação não segura a conversa (está livre)

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000053/messages" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: msg-2026-0004" \
  -H "If-Match: \"control-0\"" \
  -H "Content-Type: application/json" \
  -d '{
  "text": "x"
}'
```

```http
HTTP/1.1 409 Conflict
Content-Type: application/problem+json
ETag: "control-0"
X-Request-ID: 00000000-0000-4000-8000-000000000054

{
  "type": "urn:omnira:problem:not_holder",
  "title": "Not the holder",
  "status": 409,
  "detail": "This installation does not hold the conversation: claim it first.",
  "code": "not_holder",
  "request_id": "00000000-0000-4000-8000-000000000054"
}

```

### (preparo) assumir uma conversa para mostrar o 412

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000053/claim" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: claim-2026-0004"
```

```http
HTTP/1.1 200 OK
Content-Type: application/json
ETag: "control-1"
X-Request-ID: 00000000-0000-4000-8000-000000000055

{
  "conversation_id": "00000000-0000-4000-8000-000000000053",
  "status": "open",
  "control": {
    "state": "held",
    "holder": {
      "kind": "crm_application",
      "mine": true
    },
    "version": 1,
    "origin": "crm",
    "since": "2026-12-09T10:33:01.076957-04:00"
  },
  "changed": true
}
```

### 412 `stale_control_version`: o `If-Match` não é a versão atual. Nada foi enfileirado; o `ETag` da resposta é a versão de agora

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000053/messages" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: msg-2026-0005" \
  -H "If-Match: \"control-7\"" \
  -H "Content-Type: application/json" \
  -d '{
  "text": "x"
}'
```

```http
HTTP/1.1 412 Precondition Failed
Content-Type: application/problem+json
ETag: "control-1"
X-Request-ID: 00000000-0000-4000-8000-000000000056

{
  "type": "urn:omnira:problem:stale_control_version",
  "title": "The conversation changed",
  "status": 412,
  "detail": "The control version is not the current one; read the conversation again.",
  "code": "stale_control_version",
  "request_id": "00000000-0000-4000-8000-000000000056"
}

```

### 428 `if_match_required`: faltou o `If-Match`

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000053/messages" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: msg-2026-0006" \
  -H "Content-Type: application/json" \
  -d '{
  "text": "x"
}'
```

```http
HTTP/1.1 428 Precondition Required
Content-Type: application/problem+json
X-Request-ID: 00000000-0000-4000-8000-000000000057

{
  "type": "urn:omnira:problem:if_match_required",
  "title": "If-Match is required",
  "status": 428,
  "detail": "Send If-Match: \"control-N\" with the control version you read.",
  "code": "if_match_required",
  "request_id": "00000000-0000-4000-8000-000000000057"
}

```

### 422 `idempotency_key_reused`: a mesma chave de uma chamada anterior (acima, `msg-2026-0001`) com OUTRO corpo

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000016/messages" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "Idempotency-Key: msg-2026-0001" \
  -H "If-Match: \"control-1\"" \
  -H "Content-Type: application/json" \
  -d '{
  "text": "outro texto"
}'
```

```http
HTTP/1.1 422 Unprocessable Entity
Content-Type: application/problem+json
X-Request-ID: 00000000-0000-4000-8000-000000000058

{
  "type": "urn:omnira:problem:idempotency_key_reused",
  "title": "Idempotency-Key reused",
  "status": 422,
  "detail": "The key was already used with a different request.",
  "code": "idempotency_key_reused",
  "request_id": "00000000-0000-4000-8000-000000000058"
}

```

### 400: `Idempotency-Key` ausente

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X POST "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000016/messages" \
  -H "Authorization: Bearer $OMNIRA_TOKEN" \
  -H "If-Match: \"control-1\"" \
  -H "Content-Type: application/json" \
  -d '{
  "text": "x"
}'
```

```http
HTTP/1.1 400 Bad Request
Content-Type: application/problem+json
X-Request-ID: 00000000-0000-4000-8000-000000000059

{
  "type": "urn:omnira:problem:invalid_request",
  "title": "Invalid request",
  "status": 400,
  "detail": "Idempotency-Key is required: 8 to 128 characters of A-Z a-z 0-9 . _ : -",
  "code": "invalid_request",
  "request_id": "00000000-0000-4000-8000-000000000059"
}

```

### 429 `rate_limited`: passou do limite por minuto da instalação (aqui 10/min). Espere o `Retry-After` (segundos)

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X GET "$OMNIRA_URL/api/v1/external/me" \
  -H "Authorization: Bearer $OMNIRA_TOKEN"
```

```http
HTTP/1.1 429 Too Many Requests
Content-Type: application/problem+json
Retry-After: 6
X-Request-ID: 00000000-0000-4000-8000-000000000060

{
  "type": "urn:omnira:problem:rate_limited",
  "title": "Too many requests",
  "status": 429,
  "detail": "Slow down and retry after the indicated time.",
  "code": "rate_limited",
  "request_id": "00000000-0000-4000-8000-000000000060"
}

```

### 503 `unavailable`: o banco (ou outra dependência) está fora (simulado fechando o pool de conexões do handler). Temporário: repita depois de `Retry-After` segundos, com a MESMA `Idempotency-Key` se for comando

> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).

```bash
curl -sS -i -X GET "$OMNIRA_URL/api/v1/external/conversations/00000000-0000-4000-8000-000000000016" \
  -H "Authorization: Bearer $OMNIRA_TOKEN"
```

```http
HTTP/1.1 503 Service Unavailable
Content-Type: application/problem+json
Retry-After: 5
X-Request-ID: 00000000-0000-4000-8000-000000000061

{
  "type": "urn:omnira:problem:unavailable",
  "title": "Temporarily unavailable",
  "status": 503,
  "detail": "Try again shortly.",
  "code": "unavailable",
  "request_id": "00000000-0000-4000-8000-000000000061"
}

```
