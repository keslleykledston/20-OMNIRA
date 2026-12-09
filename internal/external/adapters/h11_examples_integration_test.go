package adapters_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/omnira/omnira/internal/external/adapters"
	"github.com/omnira/omnira/internal/external/domain"
)

// TestExamplesCRMHandoff writes docs/ops/crm-handoff/EXEMPLOS-API-EXTERNA.md from REAL answers: the real handlers, the real control/send/attendance services,
// a throwaway PostgreSQL as omnira_app. Nothing reaches WhatsApp or Meta (no WAHA, no Graph API): a message is QUEUED, never delivered. It only runs when
// OMNIRA_EXAMPLES_OUT names the file, so the normal gate never rewrites a document:
//
//	OMNIRA_EXAMPLES_OUT=$PWD/docs/ops/crm-handoff/EXEMPLOS-API-EXTERNA.md scripts/test-integration-one.sh ./internal/external/adapters TestExamplesCRMHandoff
//
// Ids are replaced by stable aliases (the same entity keeps the same alias through the document); the token is a placeholder, never a real one.
func TestExamplesCRMHandoff(t *testing.T) {
	out := os.Getenv("OMNIRA_EXAMPLES_OUT")
	if out == "" {
		t.Skip("OMNIRA_EXAMPLES_OUT not set: the examples document is only regenerated on request")
	}
	e := newEnv(t)
	e.writeAPI()
	e.groupsAPI()
	doc := &exampleDoc{e: e}

	tn := e.tenant()
	admin := e.member(tn, "tenant_admin")
	person := e.member(tn, "tenant_agent")
	waha := e.connection(tn)
	meta := uuid.New()
	e.exec(`INSERT INTO channel_connections(id,tenant_id,channel,provider,provider_kind,external_number_id,status,capabilities) VALUES($1,$2,'whatsapp','meta_cloud','official',$3,'active','["text"]'::jsonb)`, meta, tn, "m-"+meta.String())
	tpl := uuid.New()
	e.exec(`INSERT INTO channel_message_templates(id,tenant_id,connection_id,name,language,category,status,body_text,variable_count,sendable) VALUES($1,$2,$3,'alerta_rede','pt_BR','UTILITY','APPROVED','Alerta de rede: {{1}}.',1,true)`, tpl, tn, meta)
	queue := e.queue(tn)
	e.agentInQueue(tn, queue)
	code, raw := e.admin(admin, tn, http.MethodPost, "", map[string]any{"name": "CRM K3G", "scopes": allScopes, "rate_limit_per_min": 6000})
	if code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, raw)
	}
	var crm created
	_ = json.Unmarshal(raw, &crm)
	tok := crm.Credential.Token
	doc.token = tok
	readOnly := e.install(admin, tn, "so leitura", "conversation.read")

	// ---- 1. open a conversation by phone ----
	doc.section("1. Abrir conversa por telefone", "`POST /conversations` precisa dos escopos `contact.write` e `conversation.open`. Sempre com `Idempotency-Key`. Nunca leva `If-Match` (não havia versão anterior).")
	created1 := doc.do("Criar (linha oficial, modelo aprovado: o único jeito de abrir fora da janela de 24 h)", "", "POST", "/api/v1/external/conversations", tok,
		map[string]string{"Idempotency-Key": "alerta-rede-0001"}, map[string]any{"phone_e164": "+5592999990101", "channel_id": meta, "queue_id": queue, "external_agent_id": "gateway-alertas",
			"message": map[string]any{"template": map[string]any{"id": tpl, "params": []string{"link Manaus-Parintins fora"}}}})
	doc.do("Repetir a mesma chamada (mesma chave, mesmo corpo): mesma conversa, mesma mensagem, nada novo", "", "POST", "/api/v1/external/conversations", tok,
		map[string]string{"Idempotency-Key": "alerta-rede-0001"}, map[string]any{"phone_e164": "+5592999990101", "channel_id": meta, "queue_id": queue, "external_agent_id": "gateway-alertas",
			"message": map[string]any{"template": map[string]any{"id": tpl, "params": []string{"link Manaus-Parintins fora"}}}})
	doc.do("Reusar: já existe conversa aberta para o telefone e esta instalação a segura (200, `created: false`)", "", "POST", "/api/v1/external/conversations", tok,
		map[string]string{"Idempotency-Key": "alerta-rede-0002"}, map[string]any{"phone_e164": "+5592999990101", "channel_id": meta})
	doc.do("`window_closed`: texto livre numa conversa nova da linha oficial (não há mensagem do cliente: fora da janela). Nada é criado", "", "POST", "/api/v1/external/conversations", tok,
		map[string]string{"Idempotency-Key": "alerta-rede-0003"}, map[string]any{"phone_e164": "+5592999990102", "channel_id": meta, "message": map[string]any{"text": "link fora do ar"}})
	// a conversation another party holds
	heldConv, heldContact := e.conv(tn, convOpts{conn: &waha})
	_ = heldContact
	var heldPhone string
	if err := e.seed.QueryRow(e.ctx, `SELECT ct.phone_e164 FROM conversations c JOIN contacts ct ON ct.id=c.contact_id WHERE c.id=$1`, heldConv).Scan(&heldPhone); err != nil {
		t.Fatal(err)
	}
	e.exec(`UPDATE conversations SET control_kind='tenant_user', control_holder_id=$2, control_version=control_version+1, control_since=now(), control_origin='workspace' WHERE id=$1`, heldConv, person)
	doc.do("`held_by_other`: o telefone já tem conversa aberta e uma pessoa do atendimento a segura. Nada é criado nem alterado", "", "POST", "/api/v1/external/conversations", tok,
		map[string]string{"Idempotency-Key": "alerta-rede-0004"}, map[string]any{"phone_e164": heldPhone, "channel_id": waha})
	freeConv, _ := e.conv(tn, convOpts{conn: &waha})
	var freePhone string
	if err := e.seed.QueryRow(e.ctx, `SELECT ct.phone_e164 FROM conversations c JOIN contacts ct ON ct.id=c.contact_id WHERE c.id=$1`, freeConv).Scan(&freePhone); err != nil {
		t.Fatal(err)
	}
	doc.do("`not_holder`: existe conversa aberta, ninguém a segura, e a chamada traz `message`. Reusar nunca assume a conversa: faça `claim` antes", "", "POST", "/api/v1/external/conversations", tok,
		map[string]string{"Idempotency-Key": "alerta-rede-0005"}, map[string]any{"phone_e164": freePhone, "channel_id": waha, "message": map[string]any{"text": "oi"}})
	// an installation limited to one queue, and a phone whose conversation lives in another queue
	otherQueue := e.queue(tn)
	code, raw = e.admin(admin, tn, http.MethodPost, "", map[string]any{"name": "CRM so fila A", "scopes": allScopes, "queue_ids": []string{queue.String()}, "rate_limit_per_min": 6000})
	if code != http.StatusCreated {
		t.Fatalf("create limited = %d %s", code, raw)
	}
	var limitedApp created
	_ = json.Unmarshal(raw, &limitedApp)
	elsewhere, _ := e.conv(tn, convOpts{conn: &waha, queue: &otherQueue})
	var elsewherePhone string
	if err := e.seed.QueryRow(e.ctx, `SELECT ct.phone_e164 FROM conversations c JOIN contacts ct ON ct.id=c.contact_id WHERE c.id=$1`, elsewhere).Scan(&elsewherePhone); err != nil {
		t.Fatal(err)
	}
	doc.do("Fora da visibilidade: instalação limitada à fila A, e o telefone tem conversa aberta na fila B. `409 held_by_other` sem id da conversa, sem contato e sem `ETag` (o `GET` dessa conversa é 404)", "", "POST", "/api/v1/external/conversations", limitedApp.Credential.Token,
		map[string]string{"Idempotency-Key": "alerta-rede-0006"}, map[string]any{"phone_e164": elsewherePhone, "channel_id": waha})
	// a work conversation on the WAHA line
	work := doc.do("Criar na linha WAHA sem mensagem (a conversa nasce segurada por esta instalação)", "", "POST", "/api/v1/external/conversations", tok,
		map[string]string{"Idempotency-Key": "atendimento-0001"}, map[string]any{"phone_e164": "+5592999990103", "channel_id": waha, "queue_id": queue})
	workID := work.id("conversation_id")
	e.message(tn, workID, "inbound", "Bom dia, minha internet caiu", "received", 2*time.Minute, nil)

	// ---- 2. templates ----
	doc.section("2. Listar templates", "`GET /templates` (escopo `template.read`): só os aprovados e enviáveis, dentro da lista de linhas da instalação. O `id` é o que `message.template.id` recebe.")
	doc.do("Listar", "", "GET", "/api/v1/external/templates", tok, nil, nil)

	// ---- 3. send text ----
	doc.section("3. Enviar texto", "`POST /conversations/{id}/messages` (escopo `message.send`). `Idempotency-Key` e `If-Match` obrigatórios; a instalação precisa SEGURAR a conversa na versão apresentada. `202` = ENFILEIRADA, não entregue.")
	cur := doc.do("Ler a conversa: o `ETag` é a versão de controle que vai no `If-Match`", "", "GET", "/api/v1/external/conversations/"+workID.String(), tok, nil, nil)
	v := cur.etag()
	doc.do("Enviar texto", "", "POST", "/api/v1/external/conversations/"+workID.String()+"/messages", tok,
		map[string]string{"Idempotency-Key": "msg-2026-0001", "If-Match": v}, map[string]any{"text": "Bom dia! Já estamos verificando o seu link."})
	doc.do("Repetir (rede caiu, mesma chave e mesmo corpo): mesma resposta, `Idempotent-Replay: true`, nenhuma mensagem nova", "", "POST", "/api/v1/external/conversations/"+workID.String()+"/messages", tok,
		map[string]string{"Idempotency-Key": "msg-2026-0001", "If-Match": v}, map[string]any{"text": "Bom dia! Já estamos verificando o seu link."})
	doc.do("`window_closed` na rota de envio: texto livre, mais de 24 h desde a última mensagem do cliente, linha oficial", "", "POST", "/api/v1/external/conversations/"+created1.id("conversation_id").String()+"/messages", tok,
		map[string]string{"Idempotency-Key": "msg-2026-0002", "If-Match": created1.etag()}, map[string]any{"text": "alguma novidade?"})

	// ---- 4. private note ----
	doc.section("4. Nota privada", "`POST /conversations/{id}/notes` `{text}` (escopo `message.note`). Aparece para a equipe, NUNCA vai ao cliente: não existe job de entrega. Mesmas regras de chave e de `If-Match`.")
	doc.do("Registrar nota", "", "POST", "/api/v1/external/conversations/"+workID.String()+"/notes", tok,
		map[string]string{"Idempotency-Key": "nota-2026-0001", "If-Match": v}, map[string]any{"text": "Cliente já pagou a fatura de dezembro; confirmar no financeiro."})

	// ---- 5. groups ----
	doc.section("5. Leitura de grupos", "Só leitura (escopo `group.read.external`). Grupos desligados ou fora da lista de linhas da instalação não existem para ela (`404`). Só nome de autor: nunca JID.")
	g := e.group(tn, waha, "Plantão NOC", true)
	alice := e.channelParticipant(tn, waha, "Alice")
	e.groupMessageFrom(tn, g, alice, "Alice", "Link de Parintins voltou.", 5*time.Minute)
	e.groupMessage(tn, g, "Bruno", "Confirmado, monitorando.", 3*time.Minute)
	doc.do("Listar grupos", "", "GET", "/api/v1/external/groups", tok, nil, nil)
	doc.do("Mensagens de um grupo", "", "GET", "/api/v1/external/groups/"+g.String()+"/messages?limit=50&order=asc", tok, nil, nil)
	doc.do("Participantes de um grupo", "", "GET", "/api/v1/external/groups/"+g.String()+"/participants", tok, nil, nil)

	// ---- 6. control ----
	doc.section("6. Posse da conversa: claim, heartbeat, release, transfer, finalize", "Todos com `Idempotency-Key`. Menos `claim`, todos exigem `If-Match` (com `claim` ele é opcional). A resposta traz o `control` novo e o `ETag` novo.")
	doc.do("Devolver (`release`): a conversa fica livre para o roteador", "", "POST", "/api/v1/external/conversations/"+workID.String()+"/release", tok,
		map[string]string{"Idempotency-Key": "rel-2026-0001", "If-Match": v}, nil)
	free := doc.do("Assumir (`claim`) uma conversa livre: sem `If-Match`", "", "POST", "/api/v1/external/conversations/"+workID.String()+"/claim", tok,
		map[string]string{"Idempotency-Key": "claim-2026-0001"}, nil)
	doc.do("Batimento (`heartbeat`): prova que a aplicação está viva; renova a concessão", "", "POST", "/api/v1/external/conversations/"+workID.String()+"/heartbeat", tok,
		map[string]string{"Idempotency-Key": "hb-2026-0001", "If-Match": free.etag()}, nil)
	doc.do("Transferir para uma fila (`transfer`): a aplicação deixa de ser titular", "", "POST", "/api/v1/external/conversations/"+workID.String()+"/transfer", tok,
		map[string]string{"Idempotency-Key": "trf-2026-0001", "If-Match": free.etag()}, map[string]any{"queue_id": queue})
	fin := doc.do("Criar outra conversa para finalizar", "", "POST", "/api/v1/external/conversations", tok,
		map[string]string{"Idempotency-Key": "atendimento-0002"}, map[string]any{"phone_e164": "+5592999990104", "channel_id": waha})
	doc.do("Finalizar (`finalize`): encerra como o Workspace; `notify_protocol: false` não avisa o cliente", "", "POST", "/api/v1/external/conversations/"+fin.id("conversation_id").String()+"/finalize", tok,
		map[string]string{"Idempotency-Key": "fin-2026-0001", "If-Match": fin.etag()}, map[string]any{"reason": "resolved", "note": "Resolvido pelo CRM", "notify_protocol": false})

	// ---- 7. errors ----
	doc.section("7. Erros", "Sempre `application/problem+json` com `code` estável e `request_id`. Os textos são fixos: nunca trazem SQL, id de outra empresa nem detalhe interno.")
	doc.shown = "omn_ext_REVOGADO.segredo-que-nao-vale-mais"
	doc.do("401: credencial ausente, malformada, desconhecida, revogada, suspensa ou vencida (a causa nunca é revelada)", "", "GET", "/api/v1/external/me", "omn_ext_aaaaaaaaaaaa.bbbbbbbbbbbbbbbbbbbbbbbb", nil, nil)
	doc.shown = ""
	doc.do("403: a instalação não tem o ESCOPO (aqui só `conversation.read`). Julgado antes de qualquer coisa sobre o recurso", "", "POST", "/api/v1/external/conversations/"+workID.String()+"/messages", readOnly.Credential.Token,
		map[string]string{"Idempotency-Key": "msg-2026-0003", "If-Match": v}, map[string]any{"text": "x"})
	doc.do("404: o id não existe", "", "GET", "/api/v1/external/conversations/"+uuid.NewString(), tok, nil, nil)
	other := e.tenant()
	otherConn := e.connection(other)
	foreign, _ := e.conv(other, convOpts{conn: &otherConn})
	doc.do("404: o id existe, mas é de outra empresa (mesmo documento: indistinguível do anterior)", "", "GET", "/api/v1/external/conversations/"+foreign.String(), tok, nil, nil)
	staff := e.member(tn, "tenant_agent")
	staffConv, _ := e.conv(tn, convOpts{staff: &staff, conn: &waha})
	doc.do("404: conversa com a equipe interna (fora da visibilidade). O mesmo vale para contato interno/spam e para fila ou linha fora da lista da instalação", "", "POST", "/api/v1/external/conversations/"+staffConv.String()+"/claim", tok,
		map[string]string{"Idempotency-Key": "claim-2026-0002"}, nil)
	doc.do("409 `held_by_other`: outro titular (aqui o Workspace tomou a conversa). Releia e não repita às cegas", "", "POST", "/api/v1/external/conversations/"+heldConv.String()+"/claim", tok,
		map[string]string{"Idempotency-Key": "claim-2026-0003"}, nil)
	doc.do("409 `not_holder`: a instalação não segura a conversa (está livre)", "", "POST", "/api/v1/external/conversations/"+freeConv.String()+"/messages", tok,
		map[string]string{"Idempotency-Key": "msg-2026-0004", "If-Match": `"control-0"`}, map[string]any{"text": "x"})
	stale := doc.do("(preparo) assumir uma conversa para mostrar o 412", "", "POST", "/api/v1/external/conversations/"+freeConv.String()+"/claim", tok,
		map[string]string{"Idempotency-Key": "claim-2026-0004"}, nil)
	doc.do("412 `stale_control_version`: o `If-Match` não é a versão atual. Nada foi enfileirado; o `ETag` da resposta é a versão de agora", "", "POST", "/api/v1/external/conversations/"+freeConv.String()+"/messages", tok,
		map[string]string{"Idempotency-Key": "msg-2026-0005", "If-Match": `"control-7"`}, map[string]any{"text": "x"})
	_ = stale
	doc.do("428 `if_match_required`: faltou o `If-Match`", "", "POST", "/api/v1/external/conversations/"+freeConv.String()+"/messages", tok,
		map[string]string{"Idempotency-Key": "msg-2026-0006"}, map[string]any{"text": "x"})
	doc.do("422 `idempotency_key_reused`: a mesma chave de uma chamada anterior (acima, `msg-2026-0001`) com OUTRO corpo", "", "POST", "/api/v1/external/conversations/"+workID.String()+"/messages", tok,
		map[string]string{"Idempotency-Key": "msg-2026-0001", "If-Match": v}, map[string]any{"text": "outro texto"})
	doc.do("400: `Idempotency-Key` ausente", "", "POST", "/api/v1/external/conversations/"+workID.String()+"/messages", tok,
		map[string]string{"If-Match": v}, map[string]any{"text": "x"})
	// 429
	code, raw = e.admin(admin, tn, http.MethodPost, "", map[string]any{"name": "devagar", "scopes": []string{"conversation.read"}, "rate_limit_per_min": 10})
	if code != http.StatusCreated {
		t.Fatalf("create slow = %d %s", code, raw)
	}
	var slow created
	_ = json.Unmarshal(raw, &slow)
	doc.hidden = true
	var limited *example
	for i := 0; i < 30 && limited == nil; i++ {
		if x := doc.do("", "", "GET", "/api/v1/external/me", slow.Credential.Token, nil, nil); x.Code == http.StatusTooManyRequests {
			limited = x
		}
	}
	doc.hidden = false
	if limited == nil {
		t.Fatal("never limited")
	}
	doc.add("429 `rate_limited`: passou do limite por minuto da instalação (aqui 10/min). Espere o `Retry-After` (segundos)", "GET", "/api/v1/external/me", slow.Credential.Token, nil, nil, limited)
	// 503
	dead := e.deadPool()
	mw := adapters.NewMiddleware(adapters.NewPostgresLookup(e.app))
	bad := http.NewServeMux()
	bad.Handle("GET /api/v1/external/conversations/{id}", mw.Authenticated(adapters.RequireScope(domain.ScopeConversationRead, http.HandlerFunc(adapters.NewReadHandler(dead, nil).GetConversation))))
	doc.mux = bad
	doc.do("503 `unavailable`: o banco (ou outra dependência) está fora (simulado fechando o pool de conexões do handler). Temporário: repita depois de `Retry-After` segundos, com a MESMA `Idempotency-Key` se for comando", "", "GET", "/api/v1/external/conversations/"+workID.String(), tok, nil, nil)
	doc.mux = nil

	if err := os.WriteFile(out, []byte(doc.render()), 0o644); err != nil {
		t.Fatal(err)
	}
}

type example struct {
	Code   int
	Header map[string]string
	Raw    []byte
	title  string
	req    string
}

func (x *example) id(field string) uuid.UUID {
	var m map[string]any
	_ = json.Unmarshal(x.Raw, &m)
	id, _ := uuid.Parse(fmt.Sprint(m[field]))
	return id
}

func (x *example) etag() string { return x.Header["ETag"] }

type exampleDoc struct {
	e      *env
	token  string
	shown  string // the token as shown, when it is not the live one
	hidden bool
	mux    http.Handler
	b      strings.Builder
}

func (d *exampleDoc) section(title, text string) {
	fmt.Fprintf(&d.b, "\n## %s\n\n%s\n", title, text)
}

// do performs the call against the real handlers and writes it down (unless hidden).
func (d *exampleDoc) do(title, _ string, method, path, token string, hdr map[string]string, body any) *example {
	d.e.t.Helper()
	var raw []byte
	if body != nil {
		raw, _ = json.Marshal(body)
	}
	mux := d.mux
	if mux == nil {
		mux = d.e.ext
	}
	h := map[string]string{}
	for k, v := range hdr {
		h[k] = v
	}
	x := d.e.exchange(mux, method, path, token, h, raw)
	ex := &example{Code: x.Code, Raw: x.Raw, Header: map[string]string{}}
	for _, k := range []string{"Content-Type", "ETag", "Idempotent-Replay", "Retry-After", "WWW-Authenticate", "X-Request-ID"} {
		if v := x.Header.Get(k); v != "" {
			ex.Header[k] = v
		}
	}
	if !d.hidden {
		d.add(title, method, path, token, hdr, raw, ex)
	}
	return ex
}

func (d *exampleDoc) add(title, method, path, token string, hdr map[string]string, raw []byte, ex *example) {
	shown := d.shown
	if shown == "" {
		shown = "$OMNIRA_TOKEN"
	}
	fmt.Fprintf(&d.b, "\n### %s\n\n> **SIMULADO**: Postgres efêmero real, handlers reais; sem WAHA, sem Meta (nada é entregue ao WhatsApp).\n\n```bash\ncurl -sS -i -X %s \"$OMNIRA_URL%s\" \\\n  -H \"Authorization: Bearer %s\"", title, method, path, shown)
	keys := make([]string, 0, len(hdr))
	for k := range hdr {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(&d.b, " \\\n  -H \"%s: %s\"", k, strings.ReplaceAll(hdr[k], `"`, `\"`))
	}
	if len(raw) > 0 {
		var pretty bytes.Buffer
		_ = json.Indent(&pretty, raw, "", "  ")
		fmt.Fprintf(&d.b, " \\\n  -H \"Content-Type: application/json\" \\\n  -d '%s'", pretty.String())
	}
	fmt.Fprintf(&d.b, "\n```\n\n```http\nHTTP/1.1 %d %s\n", ex.Code, http.StatusText(ex.Code))
	hk := make([]string, 0, len(ex.Header))
	for k := range ex.Header {
		hk = append(hk, k)
	}
	sort.Strings(hk)
	for _, k := range hk {
		fmt.Fprintf(&d.b, "%s: %s\n", k, ex.Header[k])
	}
	var pretty bytes.Buffer
	if json.Indent(&pretty, ex.Raw, "", "  ") == nil {
		fmt.Fprintf(&d.b, "\n%s\n", pretty.String())
	} else {
		fmt.Fprintf(&d.b, "\n%s\n", ex.Raw)
	}
	d.b.WriteString("```\n")
}

var uuidRe = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// render gives every id a stable alias (the same entity keeps the same one through the document) and puts the preface on top.
func (d *exampleDoc) render() string {
	body := d.b.String()
	alias := map[string]string{}
	body = uuidRe.ReplaceAllStringFunc(body, func(s string) string {
		if a, ok := alias[s]; ok {
			return a
		}
		a := fmt.Sprintf("00000000-0000-4000-8000-%012d", len(alias)+1)
		alias[s] = a
		return a
	})
	pre := `# Exemplos reais da API externa (para o pacote do CRM)

> **SIMULADO**: todos os exemplos abaixo foram gerados por ` + "`go test`" + ` contra os handlers REAIS do OMNIRA e um PostgreSQL efêmero real (papel ` + "`omnira_app`" + `, RLS ligada).
> Não há WAHA, Meta nem WhatsApp: ` + "`202 delivery: queued`" + ` significa ENFILEIRADA, nada foi entregue. Os ids são apelidos estáveis (a mesma coisa tem sempre o mesmo id neste documento);
> o token é sempre ` + "`$OMNIRA_TOKEN`" + ` (nunca um segredo real) e ` + "`$OMNIRA_URL`" + ` é o endereço do OMNIRA. Telefones e nomes são fictícios.

Regenerar (não edite à mão):

` + "```bash\nOMNIRA_EXAMPLES_OUT=$PWD/docs/ops/crm-handoff/EXEMPLOS-API-EXTERNA.md scripts/test-integration-one.sh ./internal/external/adapters TestExamplesCRMHandoff\n```" + `

Regras que estes exemplos mostram (tabela completa por rota em ` + "`docs/product/K3G-CRM-BIDIRECIONAL.md`" + `, seção "Erros da API externa"):

- ` + "`401`" + ` credencial; ` + "`403 forbidden_scope`" + ` falta ESCOPO; ` + "`404`" + ` não existe OU está fora da sua visibilidade (um só documento); ` + "`409`" + ` titularidade (` + "`held_by_other`, `not_holder`" + `);
  ` + "`412`" + ` ` + "`If-Match`" + ` desatualizado; ` + "`428`" + ` faltou ` + "`If-Match`" + `; ` + "`422`" + ` regra de negócio ou ` + "`idempotency_key_reused`" + `; ` + "`429`" + ` e ` + "`503`" + ` com ` + "`Retry-After`" + `.
- ` + "`Idempotency-Key`" + ` (8 a 128 de ` + "`A-Za-z0-9._:-`" + `): mesma chave + mesmo corpo = mesma resposta (` + "`Idempotent-Replay: true`" + `); mesma chave + outro corpo = ` + "`422`" + `. Vale por instalação e operação.
- ` + "`If-Match: \"control-N\"`" + `: o ` + "`ETag`" + ` que a leitura devolveu. Obrigatório em send, note, release, heartbeat, transfer e finalize; opcional em claim.
`
	return pre + body
}
