// Package entitlements holds the per-company capability switches of ADR-0038: which things the platform control plane
// has allowed a company to do. They are enforced on the SERVER (a disabled capability answers 403 whatever the UI shows);
// the table (migration 100) stores only decisions, and no row means enabled, so existing companies keep everything.
//
// Disabling a capability stops NEW use of it. It never deletes data, and it does not tear down what already runs (for
// example an existing WhatsApp session keeps its connection): the registry below says exactly what each key gates.
package entitlements

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

const (
	WhatsAppChannel     = "whatsapp_channel"
	ERPCRM              = "erp_crm"
	OutboundAttachments = "outbound_attachments"
	// ServiceProtocolNotice tells the customer, in the conversation, when the service protocol opens and ends (ADR-0049 addendum). It messages customers, so it is
	// the one switch that starts OFF: a company gets it only when an operator turns it on.
	ServiceProtocolNotice = "service_protocol_notice"
	// HubTicketStatus lets a Hub agent change the ERP status of the ticket of a conversation they hold. It starts ON (the owner's decision); the company can turn it off.
	HubTicketStatus = "hub_ticket_status"
	// SectorScope turns on the visibility by queue (ADR-0043 S3): an agent sees only the queues they are an active member of, their own conversations and the ones without a queue;
	// administrators and supervisors (conversation.read_all_queues) still see everything. It changes what people see, so it starts OFF and is the owner's call per company.
	SectorScope = "sector_scope"
	// GroupPendingCapture stores the messages of WhatsApp groups nobody has classified yet (wa_groups.reading_state = 'pending', migration
	// 000211) instead of dropping them, so the history is there when an administrator enables the group. Captured messages are not read by
	// any automation (AI, intelligence, media, external API) until the group is enabled. It stores data nobody opted into per group, so it
	// starts OFF and is the owner's call per company.
	GroupPendingCapture = "group_pending_capture"
	// GroupLifecyclePolicy makes a WhatsApp group a permanent shared conversation instead of an attendance (group-operations F1, ADR-0062): the operations of a SESSION
	// (assume, release, transfer, take over from an application, finalize the attendance, open a protocol on claim or on finalize) are refused for a conversation of
	// kind 'group', on every door (workspace, Hub, external API). Writing, receiving and opening cases or tickets stay. It changes what people can do, so it starts OFF
	// and is the owner's call per company.
	GroupLifecyclePolicy = "group_lifecycle_policy"
	// InboxGroupViews turns on the Todos / Individuais / Grupos views of the inbox (group-operations F2, ADR-0062): with it ON the list accepts view=all|private|group and
	// view=all (Todos) shows a GROUP only when its last valid message is inside the company's window (24h by default) or it has a known pendency; view=group still lists every
	// group. It changes what the list shows, so it starts OFF and is the owner's call per company. OFF: `view` is ignored and the list is exactly what it was.
	InboxGroupViews = "inbox_group_views"
	// GroupReplyObligations turns on the manual "this group is waiting for an answer" obligation (group-operations F3, ADR-0062): the triage commands (create, resolve, dismiss,
	// reopen, relink, assign), the obligation as a reason that keeps an old group in Todos, and the rule that a customer message without a reply no longer keeps a group in Todos by
	// itself (the answer obligation, not the order of the last two messages, says who still owes an answer). Nothing is created automatically. It changes what the list shows and
	// what people can do, so it starts OFF and is the owner's call per company. The read cursor and the unread counters follow inbox_group_views, not this switch.
	GroupReplyObligations = "group_reply_obligations"
	// GroupCaseSubjects turns on the SUBJECTS of a group (group-operations F5, ADR-0062 "Demandas no grupo"): the occurrence (service_case) as the demand of a group, with message
	// evidence N:N, an informative classification, the per-demand SLA indicator and the optional "resolve its open reply obligations" of the resolve command. The occurrence itself
	// and its routes are not new and do not depend on it. It changes what people can do and what the group's list shows, so it starts OFF and is the owner's call per company.
	GroupCaseSubjects = "group_case_subjects"
	// GroupERPCentral turns on the ERP/CRM central of a group (group-operations F6, ADR-0062 "Central ERP do grupo"): the effective capabilities of the company's adapter, the
	// scoped list (company, group, subject), linking an EXISTING ERP ticket to a subject, and the preview + confirmation of what is written to the ticket. The ticket routes
	// that already exist (open, note, follow-up, status, reconcile) do not depend on it. It changes what people can do, so it starts OFF and is the owner's call per company.
	GroupERPCentral = "group_erp_central"
	// GroupCopilotSubjects turns on the contextual copilot of a group (group-operations F7, ADR-0062 / ADR-0060): the model reads the NEW messages of a group that has its AI consent
	// ON, together with a short summary of its open subjects and pending replies, and SUGGESTS (assign a message to a subject, a new subject, a reply obligation, a summary, a draft
	// reply, a draft ticket comment). It never writes, sends or opens anything: a person accepts or rejects each suggestion, with their own permissions. It spends AI budget and
	// reads customer text, so it starts OFF and is the owner's call per company. OFF: no job is queued, nothing is analysed and the routes answer 403; manual work is unaffected.
	GroupCopilotSubjects = "group_copilot_subjects"
	// GroupCommunitiesInbox turns on the operational communities in the GROUPS view of the inbox (group-operations F8, ADR-0061 / ADR-0062): the optional group_by=community and
	// community_id=<uuid>|none of the list, and the per-community summary. It also needs OMNIRA_OPERATIONAL_COMMUNITIES_ENABLED and the caller's community.read. Purely organizational:
	// it never widens who can read a group. It changes what the list shows, so it starts OFF and is the owner's call per company. OFF: the parameters are ignored, the summary is 403.
	GroupCommunitiesInbox = "group_communities_inbox"
)

// ErrDisabled: the company's operator has switched this capability off.
var ErrDisabled = errors.New("entitlements: capability is disabled for this company")

// Capability describes one switch for the control-plane UI. Gates says what the server really refuses when it is off.
type Capability struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description"`
	Gates       string `json:"gates"`
	// DefaultOff marks a switch that starts OFF (no row = disabled). Every other switch starts on, so existing companies keep everything they have.
	DefaultOff bool `json:"default_off,omitempty"`
}

// Registry is the closed list of switches. Adding one means adding a gate in the code that enforces it.
var Registry = []Capability{
	{WhatsAppChannel, "Canal WhatsApp", "Conectar linhas de WhatsApp (WAHA e Meta).",
		"Criar nova conexão de WhatsApp. Conexões e sessões já existentes continuam.", false},
	{ERPCRM, "ERP / CRM", "Integrar um sistema de retaguarda (CRM/ERP).",
		"Criar nova integração de ERP/CRM. Integrações já existentes continuam.", false},
	{OutboundAttachments, "Anexos de saída", "Enviar arquivos pelo atendimento.",
		"Enviar e remover anexos no atendimento. Mensagens de texto continuam.", false},
	{ServiceProtocolNotice, "Aviso de protocolo ao cliente", "Avisar o cliente, na conversa, quando o protocolo de atendimento abre e quando encerra.",
		"O aviso de início e de fim do protocolo (as mensagens ao cliente). O protocolo em si continua abrindo e encerrando.", true},
	{HubTicketStatus, "Hub altera o status do chamado ERP", "Permitir que o atendente do Hub mude o status do chamado no ERP.",
		"A mudança de status do chamado ERP feita por quem atende pelo Hub (403). Membros da empresa, atualizar o chamado e abrir chamado não mudam.", false},
	{SectorScope, "Visibilidade por fila", "O atendente só vê as filas de que participa (e o que atende); administrador e supervisor continuam vendo tudo.",
		"O que cada pessoa enxerga: conversas de filas fora do alcance do atendente somem das listas e respondem 404 (rotas, mídia, chamados, tópicos, tempo real). Não apaga nem move nada; desligar devolve a visão completa.", true},
	{GroupPendingCapture, "Guardar grupos ainda não classificados", "Guarda as mensagens de grupos de WhatsApp que ninguém ativou nem excluiu ainda, para o histórico existir quando o grupo for classificado.",
		"O armazenamento das mensagens de grupos pendentes (sem mídia). Desligado, elas são descartadas como antes. Grupos excluídos nunca são guardados; IA, análise e API externa só leem grupos ativados.", true},
	{GroupLifecyclePolicy, "Grupos sem atendimento por sessão", "Trata cada grupo de WhatsApp como conversa permanente e compartilhada: ninguém assume, libera, transfere nem finaliza o atendimento do grupo.",
		"Assumir, liberar, transferir, assumir de aplicação externa e finalizar o atendimento de uma conversa de GRUPO, e a abertura automática de protocolo ao assumir ou finalizar (409 group_session_operation_not_allowed, pela interface e pela API). Enviar e receber mensagens, abrir ocorrência e chamado continuam. Conversa individual nunca é afetada; sessões e atendimentos de grupo que já existem não são alterados nem encerrados.", true},
	{InboxGroupViews, "Abas Todos, Individuais e Grupos", "Separa a lista de conversas em Todos, Individuais e Grupos: em Todos, o grupo só aparece com mensagem recente (24h) ou pendência de resposta; a aba Grupos lista todos.",
		"O parâmetro view=all|private|group da lista de conversas (inbox e Hub). Desligado, view é ignorado e a lista é a de sempre. Não apaga nem fecha nada: o grupo fora de Todos continua em Grupos e na busca.", true},
	{GroupReplyObligations, "Resposta pendente de grupo", "Permite à equipe marcar, manualmente, que um grupo aguarda resposta (a partir de uma mensagem), resolver, descartar, reabrir e atribuir; o grupo com resposta pendente fica em Todos.",
		"Os comandos de resposta pendente de grupo (403) e, em Todos, a regra de pendência: com a chave ligada, mensagem de cliente sem resposta deixa de manter o grupo em Todos por si só; fica a resposta pendente marcada e as não lidas de quem consulta. Não apaga nada; responder no grupo não baixa a pendência.", true},
	{GroupCaseSubjects, "Assuntos do grupo", "Trata a ocorrência como o assunto de uma demanda do grupo: liga mensagens como evidência (uma mensagem pode ter vários assuntos), classifica como informativo, mostra o prazo (SLA) por demanda e permite resolver junto as respostas pendentes que o agente escolher.",
		"As rotas de assuntos do grupo (evidências, lista e detalhe com prazo), a classificação da ocorrência e a opção de resolver as respostas pendentes ao resolver (403 / 422 com a chave desligada). A ocorrência, o chamado e as rotas de ocorrência de sempre não mudam; desligar não apaga evidências nem classificações.", true},
	{GroupERPCentral, "Central ERP do grupo", "Mostra, no grupo, o que o ERP da empresa permite (listar, vincular, comentar, anexar), lista os chamados da empresa vinculada ao grupo (inclusive abertos por outros canais), vincula um chamado existente a um assunto e mostra um resumo para confirmar antes de enviar um comentário ao chamado.",
		"As rotas da central ERP do grupo (listagem por empresa/grupo/assunto, vincular chamado existente, prévia e envio confirmado: 403) e a lista de capacidades (tudo desabilitado). Abrir chamado, nota, acompanhamento, status e reconciliação de sempre não mudam; desligar não apaga vínculos nem desfaz envios.", true},
	{GroupCopilotSubjects, "Copiloto de assuntos do grupo", "A IA lê as mensagens novas dos grupos com IA habilitada e SUGERE: ligar mensagens a um assunto, propor um novo assunto, marcar resposta pendente, resumir um assunto e rascunhar resposta ou comentário de chamado. A pessoa aceita ou rejeita cada sugestão; a IA nunca escreve, envia nem abre nada sozinha.",
		"A fila e a análise do copiloto de grupo (nada é lido nem enviado ao provedor de IA) e as rotas de sugestões (403). A operação manual de sempre não muda; desligar não apaga sugestões nem decisões já tomadas.", true},
	{GroupCommunitiesInbox, "Comunidades na visão de grupos", "Na aba Grupos, permite ver os grupos por comunidade operacional (ISP, cliente, projetos...) e filtrar por comunidade ou por \"sem comunidade\", com o resumo de grupos distintos, não lidas e respostas pendentes de cada uma.",
		"Os parâmetros group_by=community e community_id da lista de conversas (ignorados com a chave desligada) e a rota de resumo por comunidade (403). Só para quem tem a permissão de ver comunidades; a lista plana de sempre não muda e nenhum grupo some: grupo sem comunidade continua localizável. Não apaga nem move nada.", true},
}

func Known(key string) bool {
	for _, c := range Registry {
		if c.Key == key {
			return true
		}
	}
	return false
}

// DefaultEnabled is the value of a switch while no decision exists: on, except the ones marked DefaultOff.
func DefaultEnabled(key string) bool {
	for _, c := range Registry {
		if c.Key == key {
			return !c.DefaultOff
		}
	}
	return false
}

// Checker reads the switches with the CALLER's own database session (RLS decides what it may read).
type Checker struct{ pool *pgxpool.Pool }

func NewChecker(pool *pgxpool.Pool) *Checker { return &Checker{pool: pool} }

// Enabled is the company's decision, or the switch's default when none exists (on, except the DefaultOff ones). An unknown key is never enabled.
func (c *Checker) Enabled(ctx context.Context, tenant uuid.UUID, capability string) (bool, error) {
	return EnabledOn(ctx, platformdb.QuerierFromContext(ctx, c.pool), tenant, capability)
}

// EnabledOn is Enabled on a querier the caller already holds (its request or worker transaction), for code that has no pool of its own.
func EnabledOn(ctx context.Context, q platformdb.Querier, tenant uuid.UUID, capability string) (bool, error) {
	if !Known(capability) {
		return false, nil
	}
	var enabled bool
	err := q.QueryRow(ctx,
		`SELECT enabled FROM tenant_entitlements WHERE tenant_id = $1 AND capability = $2`, tenant, capability).Scan(&enabled)
	if errors.Is(err, pgx.ErrNoRows) {
		return DefaultEnabled(capability), nil
	}
	return enabled, err
}

// Gate returns ErrDisabled when the capability is off. A read error fails closed.
func (c *Checker) Gate(ctx context.Context, tenant uuid.UUID, capability string) error {
	ok, err := c.Enabled(ctx, tenant, capability)
	if err != nil {
		return err
	}
	if !ok {
		return ErrDisabled
	}
	return nil
}

// Require wraps a handler that already runs behind the tenant session: the company comes from the resolved tenant
// context, never from the request.
func (c *Checker) Require(capability string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			tc, err := tenancydomain.FromContext(r.Context())
			if err != nil || tc.TenantID == uuid.Nil {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if err := c.Gate(r.Context(), tc.TenantID, capability); err != nil {
				if errors.Is(err, ErrDisabled) {
					http.Error(w, "this capability is disabled for your company", http.StatusForbidden)
					return
				}
				http.Error(w, "internal server error", http.StatusInternalServerError)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
