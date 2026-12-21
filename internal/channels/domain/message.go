package domain

import (
	"strings"
	"time"
)

// MediaKind — tipo de mídia normalizado, independente do provider.
type MediaKind string

const (
	MediaKindImage    MediaKind = "image"
	MediaKindVideo    MediaKind = "video"
	MediaKindAudio    MediaKind = "audio"
	MediaKindDocument MediaKind = "document"
	MediaKindSticker  MediaKind = "sticker"
)

// DeliveryState — estado de entrega normalizado. O restante do sistema
// (Routing, Automation) nunca vê o vocabulário específico de um provider
// (ex.: "sent"/"delivered"/"read"/"failed" da Meta vs. o que WAHA usar).
type DeliveryState string

const (
	DeliveryStateQueued    DeliveryState = "queued"
	DeliveryStateSent      DeliveryState = "sent"
	DeliveryStateDelivered DeliveryState = "delivered"
	DeliveryStateRead      DeliveryState = "read"
	DeliveryStateFailed    DeliveryState = "failed"
)

// InboundMessage — mensagem recebida, já normalizada pelo adapter. Depois
// deste ponto o pipeline (Contact -> Conversation -> Ticket -> Routing)
// nunca mais toca o payload bruto do provider.
type InboundMessage struct {
	ProviderMessageID string // ID atribuído pelo provider — usado para dedupe
	ConnectionID      string
	FromE164          string // sempre em E.164, normalizado pelo adapter
	// SenderName é o nome de perfil informado pelo remetente (ex.: pushName do
	// WhatsApp). Serve como rótulo de exibição e NUNCA como identidade: quem
	// envia escolhe esse valor livremente. A identidade é FromE164.
	SenderName string
	// ProviderChatID é o endereço da conversa como o provedor o informou
	// (ex.: "1752…@lid"). É por ele que a resposta deve ser endereçada:
	// reconstruir o destino a partir do telefone produz um endereço que o
	// WhatsApp aceita mas não entrega quando o contato é endereçado por LID.
	ProviderChatID   string
	Text             string
	Media            *InboundMedia
	Timestamp        time.Time
	RawProviderEvent string // referência opcional ao payload bruto (auditoria), nunca segredo
	// ParticipantID é o identificador do remetente no provedor ("…@lid", "…@c.us", wa_id da Meta). Vazio quando o
	// provedor não informa um formato confiável: a ingestão segue sem participante, nunca inventa um.
	ParticipantID string
	// ReplyToExternalID é o id (no provedor) da mensagem respondida/citada, se houver. Pode ser o id completo
	// (Meta) ou só o segmento curto (WAHA); a resolução para uma mensagem do OMNIRA é feita no armazenamento.
	ReplyToExternalID string
	// ContentKind marca conteúdo sem texto nem mídia que o adapter transformou num texto legível (localização, contato,
	// enquete) ou num aviso (conteúdo não suportado). Vazio para texto e mídia. Vira o message_type da mensagem.
	ContentKind ContentKind
}

// InboundGroupMessage é uma mensagem de um grupo do WhatsApp (ADR-0015). Fica separada de
// InboundMessage de propósito: o remetente não é um contato 1:1, não há conversa para atender
// e nenhum telefone é guardado. AuthorJID é um endereço opaco do WhatsApp (muitas vezes @lid).
type InboundGroupMessage struct {
	ProviderMessageID string
	ConnectionID      string
	GroupJID          string // "<digitos>@g.us"
	AuthorJID         string
	AuthorName        string // rótulo livre escolhido por quem envia; nunca identidade
	FromMe            bool
	Type              string // text|image|video|audio|document|sticker|location|other
	Text              string
	SentAt            time.Time
	// ReplyToExternalID: id (no provedor) da mensagem do grupo que esta respondeu/citou, se houver.
	ReplyToExternalID string
	// Media (ADR-0015 addendum 2): o MESMO shape de InboundMessage.Media, nunca os bytes aqui — só a
	// referência opaca do provider. Nil quando a mensagem não tem anexo.
	Media *InboundMedia
}

// ProviderGroup é um grupo como o provedor o lista (usado só para o administrador escolher).
type ProviderGroup struct {
	JID              string
	Name             string
	ParticipantCount int
}

// InboundMedia — referência a mídia recebida, ainda não baixada. O download
// em si (com allowlist/SSRF protection) é responsabilidade do adapter via
// ChannelProvider.DownloadMedia — nunca do domínio.
type InboundMedia struct {
	Kind      MediaKind
	MediaRef  string // referência opaca do provider (ex.: media ID da Meta)
	MimeType  string
	SizeBytes int64
}

// MediaContent — conteúdo de mídia já baixado e validado pelo adapter.
type MediaContent struct {
	Kind      MediaKind
	MimeType  string
	Data      []byte
	SizeBytes int64
}

// OutboundTextMessage — comando de envio de texto.
type OutboundTextMessage struct {
	ToE164 string
	// ProviderChatID é o endereço da conversa no provedor, quando conhecido.
	// Tem precedência sobre ToE164: o provedor pode endereçar o contato por um
	// identificador que não se deriva do telefone, e nesse caso o endereço
	// derivado é aceito mas a mensagem não é entregue.
	ProviderChatID string
	Text           string
	// IdempotencyKey identifica este envio de forma única para o
	// provider/worker — reenviar a mesma chave nunca deve duplicar a
	// mensagem no destinatário.
	IdempotencyKey string
	// ReplyToProviderMessageID é o id (no provedor, como foi gravado) da mensagem citada, quando o operador responde a uma mensagem.
	// Vazio: sem citação. Um provedor que não sabe citar envia a mensagem sem citação.
	ReplyToProviderMessageID string
	// Mentions são os ids (no provedor) das pessoas mencionadas no texto com "@<dígitos>", numa mensagem para um grupo. Vazio: sem menção.
	// Um provedor que não sabe mencionar envia o texto como está.
	Mentions []string
}

// GroupSendSupported diz se o provedor envia mensagem a um grupo de WhatsApp (ADR-0062 G2b). Só o WAHA: a WhatsApp Cloud API (Meta) não
// tem envio a grupo neste produto.
func GroupSendSupported(provider string) bool { return provider == ProviderWAHA }

// IsGroupChatID diz se o endereço é o de um grupo de WhatsApp ("<id>@g.us").
func IsGroupChatID(chatID string) bool { return strings.HasSuffix(chatID, "@g.us") }

// OutboundMediaMessage — comando de envio de mídia.
type OutboundMediaMessage struct {
	ToE164 string
	// ProviderChatID endereça a conversa como o provedor a informou (ver OutboundTextMessage).
	ProviderChatID string
	Kind           MediaKind
	MediaURL       string // URL já validada/hospedada pelo OMNIRA, nunca repassada sem checagem
	// Mime, FileName e Data descrevem o arquivo enviado pelo operador (ADR-0024): bytes já classificados pelo conteúdo, sem metadados e
	// liberados pelo antivírus. FileName é o rótulo higienizado que o cliente vê.
	Mime     string
	FileName string
	Data     []byte
	Caption  string
	// IdempotencyKey: nenhum provedor deduplica mídia por id (ver ADR-0024); fica só para correlação e log.
	IdempotencyKey string
	// ReplyToProviderMessageID: ver OutboundTextMessage.
	ReplyToProviderMessageID string
}

// OutboundTemplateMessage — comando de envio de template aprovado
// (obrigatório fora da janela de 24h em providers oficiais).
type OutboundTemplateMessage struct {
	ToE164         string
	TemplateName   string
	LanguageCode   string
	Params         []string
	IdempotencyKey string
}

// InteractiveOption is one button or list row. ID is what the provider echoes back when the person taps it.
type InteractiveOption struct {
	ID    string
	Title string
}

// OutboundInteractiveMessage — reply buttons (up to 3) or a list (up to 10 rows) shown as tappable options.
type OutboundInteractiveMessage struct {
	ToE164 string
	// Body is the question shown above the options.
	Body string
	// ListLabel is the label of the button that opens the list (used only when there are more than 3 options).
	ListLabel string
	Options   []InteractiveOption
}

// WhatsApp Cloud API limits for interactive messages.
const (
	MaxInteractiveButtons     = 3
	MaxInteractiveRows        = 10
	MaxInteractiveBody        = 1024
	MaxInteractiveButtonTitle = 20
	MaxInteractiveRowTitle    = 24
	MaxInteractiveListLabel   = 20
)

// InteractiveFits reports whether a menu can be sent as buttons/list without cutting anything. Titles are never
// truncated: the person's tap comes back as the title text and must still match the option, so a menu that does not fit
// stays a numbered text menu.
func InteractiveFits(body string, options []InteractiveOption) bool {
	n := len(options)
	if n < 1 || n > MaxInteractiveRows || len([]rune(body)) == 0 || len([]rune(body)) > MaxInteractiveBody {
		return false
	}
	limit := MaxInteractiveRowTitle
	if n <= MaxInteractiveButtons {
		limit = MaxInteractiveButtonTitle
	}
	seen := map[string]bool{}
	for _, o := range options {
		t := len([]rune(o.Title))
		if o.ID == "" || len(o.ID) > 200 || t == 0 || t > limit || seen[o.Title] {
			return false
		}
		seen[o.Title] = true
	}
	return true
}

// SendResult — resultado normalizado de um envio.
type SendResult struct {
	ProviderMessageID string
	State             DeliveryState
}

// DeliveryStatusUpdate — atualização de status vinda de um webhook de
// delivery/read receipt, já normalizada.
type DeliveryStatusUpdate struct {
	ProviderMessageID string
	State             DeliveryState
	OccurredAt        time.Time
	// Reason carrega o motivo de falha quando State == DeliveryStateFailed,
	// classificado pelo adapter (ver ErrTransient/ErrPermanent em ports).
	Reason string
}
