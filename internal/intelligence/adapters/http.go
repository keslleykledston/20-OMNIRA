package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/omnira/omnira/internal/aiusage"
	"github.com/omnira/omnira/internal/platform/authn"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/intelligence/application"
	"github.com/omnira/omnira/internal/intelligence/domain"
	"github.com/omnira/omnira/internal/intelligence/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/platform/pagination"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

const (
	permTopicRead          = "topic.read"
	permTopicManage        = "topic.manage"
	permConversationManage = "conversation.manage"
	permTicketCreate       = "ticket.create"
	maxBody                = 16 << 10
	maxMessageIDsOnCreate  = 100
)

// TopicHandler serves the topic API. Reading needs topic.read; changing needs topic.manage AND being the attendant of
// the conversation (or conversation.manage), the same rule that governs sending messages. The tenant is always the
// session's; an id from another tenant answers 404.
type TopicHandler struct {
	pool        *pgxpool.Pool
	svc         *application.TopicService
	repo        ports.TopicRepository
	routing     *application.RoutingService
	routingRepo ports.RoutingRepository
	summaries   *application.SummaryService
	tickets     *application.TopicTicketService
	handoffs    *application.HandoffService
	copilot     *application.CopilotService
	tools       *application.ToolGateway
	restructure *application.RestructureService
	evaluation  ports.EvaluationRepository
	contextView *application.ContextViewService
	refresh     *application.ContextRefreshService
}

// WithContextView enables CONTEXT.2C's context-view and context-analysis/refresh endpoints.
func (h *TopicHandler) WithContextView(view *application.ContextViewService, refresh *application.ContextRefreshService) *TopicHandler {
	h.contextView, h.refresh = view, refresh
	return h
}

// WithEvaluation enables the aggregate evaluation report.
func (h *TopicHandler) WithEvaluation(e ports.EvaluationRepository) *TopicHandler {
	h.evaluation = e
	return h
}

// WithRestructure enables topic merge and split.
func (h *TopicHandler) WithRestructure(r *application.RestructureService) *TopicHandler {
	h.restructure = r
	return h
}

// WithTools enables the policy-gated AI tool gateway endpoints.
func (h *TopicHandler) WithTools(t *application.ToolGateway) *TopicHandler {
	h.tools = t
	return h
}

// ToolAuthorizer lets the tool gateway ask, for the current session's user, the same permission questions the handlers ask.
func (h *TopicHandler) ToolAuthorizer() application.ToolAuthorizer { return toolAuthorizer{h} }

type toolAuthorizer struct{ h *TopicHandler }

func (a toolAuthorizer) Has(ctx context.Context, permission string) (bool, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		return false, errors.New("tenant context not found")
	}
	return a.h.has(ctx, tc, permission)
}

func (a toolAuthorizer) OperatesTopic(ctx context.Context, topicID uuid.UUID) (bool, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		return false, errors.New("tenant context not found")
	}
	return a.h.canOperateTopic(ctx, tc, topicID)
}

// WithCopilot enables the suggest-only reply copilot endpoint.
func (h *TopicHandler) WithCopilot(c *application.CopilotService) *TopicHandler {
	h.copilot = c
	return h
}

// WithHandoffs enables the private handoff endpoints.
func (h *TopicHandler) WithHandoffs(s *application.HandoffService) *TopicHandler {
	h.handoffs = s
	return h
}

// WithTickets enables the ticket policy endpoints.
func (h *TopicHandler) WithTickets(t *application.TopicTicketService) *TopicHandler {
	h.tickets = t
	return h
}

// WithSummaries enables the topic summary endpoints.
func (h *TopicHandler) WithSummaries(s *application.SummaryService) *TopicHandler {
	h.summaries = s
	return h
}

// WithRouting enables the ambiguity endpoints (a person resolves what the router could not place).
func (h *TopicHandler) WithRouting(svc *application.RoutingService, repo ports.RoutingRepository) *TopicHandler {
	h.routing, h.routingRepo = svc, repo
	return h
}

func NewTopicHandler(pool *pgxpool.Pool, svc *application.TopicService, repo ports.TopicRepository) *TopicHandler {
	return &TopicHandler{pool: pool, svc: svc, repo: repo}
}

var errForbidden = errors.New("forbidden")

func (h *TopicHandler) has(ctx context.Context, tc *tenancydomain.TenantContext, permission string) (bool, error) {
	var ok bool
	err := platformdb.QuerierFromContext(ctx, h.pool).QueryRow(ctx, `
		SELECT EXISTS(
		  SELECT 1 FROM memberships m
		  JOIN role_permissions rp ON rp.role_id = m.role_id
		  WHERE m.tenant_id=$1 AND m.user_id=$2 AND m.status='active' AND rp.permission_key=$3)`,
		tc.TenantID, tc.ActorID, permission).Scan(&ok)
	return ok, err
}

// authorize returns the trusted tenant context when the actor holds the permission.
func (h *TopicHandler) authorize(r *http.Request, permission string) (*tenancydomain.TenantContext, error) {
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil || tc.TenantID == uuid.Nil {
		return nil, errors.New("tenant context not found")
	}
	ok, err := h.has(r.Context(), tc, permission)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errForbidden
	}
	return tc, nil
}

func (h *TopicHandler) canOperateConversation(ctx context.Context, tc *tenancydomain.TenantContext, assignee *uuid.UUID) (bool, error) {
	if assignee != nil && *assignee == tc.ActorID {
		return true, nil
	}
	return h.has(ctx, tc, permConversationManage)
}

func (h *TopicHandler) canOperateTopic(ctx context.Context, tc *tenancydomain.TenantContext, topicID uuid.UUID) (bool, error) {
	if ok, err := h.has(ctx, tc, permConversationManage); err != nil || ok {
		return ok, err
	}
	return h.repo.ActorOperatesTopic(ctx, tc.TenantID, topicID, tc.ActorID)
}

func fail(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, domain.ErrTopicNotFound), errors.Is(err, domain.ErrReferenceNotFound):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, domain.ErrInvalidTopic):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, application.ErrHandoffDisabled), errors.Is(err, application.ErrCopilotDisabled), errors.Is(err, application.ErrToolGatewayDisabled):
		http.Error(w, "not found", http.StatusNotFound)
	case errors.Is(err, domain.ErrInvalidTransition), errors.Is(err, domain.ErrPrimaryTicketTaken), errors.Is(err, domain.ErrTooManyHandoffs):
		http.Error(w, err.Error(), http.StatusConflict)
	case errors.Is(err, domain.ErrToolForbidden):
		http.Error(w, "forbidden", http.StatusForbidden)
	case errors.Is(err, domain.ErrUnknownTool), errors.Is(err, domain.ErrInvalidArgs), errors.Is(err, application.ErrBadIdempotencyKey):
		http.Error(w, err.Error(), http.StatusUnprocessableEntity)
	case errors.Is(err, ports.ErrIdempotencyMismatch):
		http.Error(w, "idempotency key already used for a different request", http.StatusConflict)
	case errors.Is(err, aiusage.ErrBudgetExceeded):
		// the platform AI budget is exhausted for the period: nothing was sent to the provider; the rest keeps working
		http.Error(w, "the AI budget limit for this period was reached", http.StatusTooManyRequests)
	case errors.Is(err, application.ErrCopilotUnavailable):
		http.Error(w, "the copilot is unavailable right now", http.StatusServiceUnavailable)
	case errors.Is(err, application.ErrCopilotThrottled):
		w.Header().Set("Retry-After", "5")
		http.Error(w, "too many requests for this topic", http.StatusTooManyRequests)
	case errors.Is(err, application.ErrNoCustomerMessage):
		http.Error(w, "this topic has no customer message to answer", http.StatusUnprocessableEntity)
	case errors.Is(err, ports.ErrSummarizerUnavailable):
		http.Error(w, "summaries are unavailable right now", http.StatusServiceUnavailable)
	case errors.Is(err, application.ErrNothingToSummarize):
		http.Error(w, "this topic has no messages to summarize yet", http.StatusUnprocessableEntity)
	case errors.Is(err, application.ErrContextRefreshThrottled):
		w.Header().Set("Retry-After", "30")
		http.Error(w, "context analysis was already requested recently for this conversation", http.StatusTooManyRequests)
	default:
		http.Error(w, "internal server error", http.StatusInternalServerError)
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func decode(w http.ResponseWriter, r *http.Request, dst any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return false
	}
	return true
}

func pathUUID(w http.ResponseWriter, r *http.Request, name string) (uuid.UUID, bool) {
	id, err := uuid.Parse(r.PathValue(name))
	if err != nil || id == uuid.Nil {
		http.Error(w, "invalid "+name, http.StatusBadRequest)
		return uuid.Nil, false
	}
	return id, true
}

// --- DTOs ---

type topicDTO struct {
	ID                   uuid.UUID  `json:"id"`
	Title                string     `json:"title"`
	Intent               *string    `json:"intent,omitempty"`
	Category             *string    `json:"category,omitempty"`
	Status               string     `json:"status"`
	PrivacyPolicy        string     `json:"privacy_policy"`
	Source               string     `json:"source"`
	RoutingConfidence    *float64   `json:"routing_confidence,omitempty"`
	LegacyUnsegmented    bool       `json:"legacy_unsegmented"`
	PrimaryContactID     *uuid.UUID `json:"primary_contact_id,omitempty"`
	OriginConversationID *uuid.UUID `json:"origin_conversation_id,omitempty"`
	LastActivityAt       string     `json:"last_activity_at"`
	CreatedAt            string     `json:"created_at"`
	ResolvedAt           *string    `json:"resolved_at,omitempty"`
	MessageCount         *int       `json:"message_count,omitempty"`
	TicketCount          *int       `json:"ticket_count,omitempty"`
	LastMessageAt        *string    `json:"last_message_at,omitempty"`
	MergedIntoTopicID    *uuid.UUID `json:"merged_into_topic_id,omitempty"`
	SplitFromTopicID     *uuid.UUID `json:"split_from_topic_id,omitempty"`
}

func ts(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }
func tsp(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := ts(*t)
	return &s
}

func toTopicDTO(t *domain.TopicThread) topicDTO {
	return topicDTO{
		ID: t.ID, Title: t.Title, Intent: t.Intent, Category: t.Category, Status: string(t.Status),
		PrivacyPolicy: string(t.PrivacyPolicy), Source: string(t.Source), RoutingConfidence: t.RoutingConfidence,
		LegacyUnsegmented: t.LegacyUnsegmented, PrimaryContactID: t.PrimaryContactID, OriginConversationID: t.OriginConversationID,
		LastActivityAt: ts(t.LastActivityAt), CreatedAt: ts(t.CreatedAt), ResolvedAt: tsp(t.ResolvedAt),
		MergedIntoTopicID: t.MergedIntoTopicID, SplitFromTopicID: t.SplitFromTopicID,
	}
}

// inSectorScope drops the topics none of whose conversations the actor may see when the company's sector scope is on (ADR-0043 S3). A topic linked to no conversation is
// kept. With the scope off, or for an actor who holds conversation.read_all_queues, the list is returned as it is.
func (h *TopicHandler) inSectorScope(ctx context.Context, items []ports.TopicListItem) ([]ports.TopicListItem, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil {
		return nil, err
	}
	q := platformdb.QuerierFromContext(ctx, h.pool)
	restricted, err := tenancyadapters.SectorScopeRestricts(ctx, q, tc)
	if err != nil || !restricted || len(items) == 0 {
		return items, err
	}
	ids := make([]uuid.UUID, len(items))
	for i := range items {
		ids[i] = items[i].Topic.ID
	}
	rows, err := q.Query(ctx, `SELECT t.id FROM unnest($3::uuid[]) t(id)
		WHERE EXISTS (SELECT 1 FROM topic_conversation_links l WHERE l.tenant_id = $1 AND l.topic_thread_id = t.id AND conversation_in_sector_scope($1, $2, l.conversation_id))`,
		tc.TenantID, tc.ActorID, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	allowed := map[uuid.UUID]bool{}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		allowed[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	out := items[:0:0]
	for _, it := range items {
		if allowed[it.Topic.ID] {
			out = append(out, it)
		}
	}
	return out, nil
}

func toListDTO(items []ports.TopicListItem) []topicDTO {
	out := make([]topicDTO, 0, len(items))
	for i := range items {
		d := toTopicDTO(&items[i].Topic)
		mc, tc := items[i].MessageCount, items[i].TicketCount
		d.MessageCount, d.TicketCount, d.LastMessageAt = &mc, &tc, tsp(items[i].LastMessageAt)
		out = append(out, d)
	}
	return out
}

// --- handlers ---

// ListConversationTopics: GET /tenants/{tenant_id}/inbox/conversations/{conversation_id}/topics
func (h *TopicHandler) ListConversationTopics(w http.ResponseWriter, r *http.Request) {
	tc, err := h.authorize(r, permTopicRead)
	if err != nil {
		fail(w, err)
		return
	}
	convID, ok := pathUUID(w, r, "conversation_id")
	if !ok {
		return
	}
	info, err := h.repo.ConversationInfo(r.Context(), tc.TenantID, convID)
	if err != nil || !info.Exists {
		fail(w, firstErr(err, domain.ErrReferenceNotFound))
		return
	}
	items, err := h.svc.ListConversationTopics(r.Context(), convID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": toListDTO(items)})
}

func firstErr(err, fallback error) error {
	if err != nil {
		return err
	}
	return fallback
}

type createTopicRequest struct {
	Title         string   `json:"title"`
	Intent        *string  `json:"intent"`
	Category      *string  `json:"category"`
	PrivacyPolicy *string  `json:"privacy_policy"`
	MessageIDs    []string `json:"message_ids"`
}

// CreateConversationTopic: POST /tenants/{tenant_id}/inbox/conversations/{conversation_id}/topics
func (h *TopicHandler) CreateConversationTopic(w http.ResponseWriter, r *http.Request) {
	tc, err := h.authorize(r, permTopicManage)
	if err != nil {
		fail(w, err)
		return
	}
	convID, ok := pathUUID(w, r, "conversation_id")
	if !ok {
		return
	}
	var req createTopicRequest
	if !decode(w, r, &req) {
		return
	}
	if len(req.MessageIDs) > maxMessageIDsOnCreate {
		http.Error(w, "too many message_ids", http.StatusUnprocessableEntity)
		return
	}
	info, err := h.repo.ConversationInfo(r.Context(), tc.TenantID, convID)
	if err != nil || !info.Exists {
		fail(w, firstErr(err, domain.ErrReferenceNotFound))
		return
	}
	if ok, err := h.canOperateConversation(r.Context(), tc, info.AssignedTo); err != nil || !ok {
		fail(w, firstErr(err, errForbidden))
		return
	}
	if info.Group {
		// ADR-0062: a group's conversation has no contact to hang a theme on; each demand of a group is an occurrence of the protocol
		http.Error(w, "group_conversation: a group's demands are the protocol's occurrences, not themes", http.StatusConflict)
		return
	}
	in := application.CreateTopicInput{ConversationID: convID, ContactID: &info.ContactID, Title: req.Title, Intent: req.Intent, Category: req.Category}
	if req.PrivacyPolicy != nil {
		in.Privacy = domain.PrivacyPolicy(*req.PrivacyPolicy)
	}
	for _, raw := range req.MessageIDs {
		id, err := uuid.Parse(raw)
		if err != nil || id == uuid.Nil {
			http.Error(w, "invalid message_ids", http.StatusBadRequest)
			return
		}
		in.MessageIDs = append(in.MessageIDs, id)
	}
	topic, err := h.svc.CreateTopic(r.Context(), in)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, toTopicDTO(topic))
}

// GetTopic: GET /tenants/{tenant_id}/topics/{topic_id}
func (h *TopicHandler) GetTopic(w http.ResponseWriter, r *http.Request) {
	if _, err := h.authorize(r, permTopicRead); err != nil {
		fail(w, err)
		return
	}
	id, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return
	}
	topic, err := h.svc.GetTopic(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toTopicDTO(topic))
}

type patchTopicRequest struct {
	Title         *string `json:"title"`
	Intent        *string `json:"intent"`
	Category      *string `json:"category"`
	PrivacyPolicy *string `json:"privacy_policy"`
	Status        *string `json:"status"`
}

// PatchTopic: PATCH /tenants/{tenant_id}/topics/{topic_id}
func (h *TopicHandler) PatchTopic(w http.ResponseWriter, r *http.Request) {
	tc, err := h.authorize(r, permTopicManage)
	if err != nil {
		fail(w, err)
		return
	}
	id, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return
	}
	var req patchTopicRequest
	if !decode(w, r, &req) {
		return
	}
	if _, err := h.svc.GetTopic(r.Context(), id); err != nil {
		fail(w, err)
		return
	}
	if ok, err := h.canOperateTopic(r.Context(), tc, id); err != nil || !ok {
		fail(w, firstErr(err, errForbidden))
		return
	}
	in := application.UpdateTopicInput{Title: req.Title, Intent: req.Intent, Category: req.Category}
	if req.PrivacyPolicy != nil {
		p := domain.PrivacyPolicy(*req.PrivacyPolicy)
		in.Privacy = &p
	}
	if req.Status != nil {
		s := domain.TopicStatus(*req.Status)
		in.Status = &s
	}
	topic, err := h.svc.UpdateTopic(r.Context(), id, in)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toTopicDTO(topic))
}

type topicMessageDTO struct {
	ID             uuid.UUID `json:"id"`
	ConversationID uuid.UUID `json:"conversation_id"`
	Direction      string    `json:"direction"`
	MessageType    string    `json:"message_type"`
	Body           string    `json:"body,omitempty"`
	MimeType       string    `json:"mime_type,omitempty"`
	Status         string    `json:"status"`
	CreatedAt      string    `json:"created_at"`
	Relation       string    `json:"relation"`
	Confidence     *float64  `json:"confidence,omitempty"`
	DecisionSource string    `json:"decision_source"`
}

// ListTopicMessages: GET /tenants/{tenant_id}/topics/{topic_id}/messages (newest first, cursor paginated)
func (h *TopicHandler) ListTopicMessages(w http.ResponseWriter, r *http.Request) {
	if _, err := h.authorize(r, permTopicRead); err != nil {
		fail(w, err)
		return
	}
	id, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return
	}
	opts := pagination.ParsePageOptionsFromQuery(r)
	if opts.Sort != "" && opts.Sort != "created_at:desc" {
		http.Error(w, "unsupported sort", http.StatusBadRequest)
		return
	}
	cursor, err := pagination.DecodeCursor(opts.Cursor)
	if err != nil {
		http.Error(w, "invalid cursor", http.StatusBadRequest)
		return
	}
	msgs, hasMore, err := h.svc.ListTopicMessages(r.Context(), id, cursor, opts.Limit)
	if err != nil {
		fail(w, err)
		return
	}
	items := make([]interface{}, 0, len(msgs))
	for _, m := range msgs {
		items = append(items, topicMessageDTO{ID: m.ID, ConversationID: m.ConversationID, Direction: m.Direction, MessageType: m.MessageType,
			Body: m.Body, MimeType: m.MimeType, Status: m.Status, CreatedAt: ts(m.CreatedAt), Relation: string(m.Relation),
			Confidence: m.Confidence, DecisionSource: string(m.DecisionSource)})
	}
	result := pagination.NewPageResult(items, opts.Limit, "", hasMore)
	if hasMore && len(msgs) > 0 {
		last := msgs[len(msgs)-1]
		result.NextCursor = (&pagination.Cursor{ID: last.ID.String(), Timestamp: last.CreatedAt}).Encode()
	}
	pagination.WritePaginationHeaders(w, result)
	writeJSON(w, http.StatusOK, result)
}

type topicTicketDTO struct {
	ID               uuid.UUID `json:"id"`
	Status           string    `json:"status"`
	Priority         string    `json:"priority"`
	Subject          string    `json:"subject"`
	Provider         *string   `json:"provider,omitempty"`
	ExternalTicketID *string   `json:"external_ticket_id,omitempty"`
	Relation         string    `json:"relation"`
	LinkedAt         string    `json:"linked_at"`
}

// ListTopicTickets: GET /tenants/{tenant_id}/topics/{topic_id}/tickets
func (h *TopicHandler) ListTopicTickets(w http.ResponseWriter, r *http.Request) {
	if _, err := h.authorize(r, permTopicRead); err != nil {
		fail(w, err)
		return
	}
	id, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return
	}
	tickets, err := h.svc.ListTopicTickets(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]topicTicketDTO, 0, len(tickets))
	for _, t := range tickets {
		out = append(out, topicTicketDTO{ID: t.ID, Status: t.Status, Priority: t.Priority, Subject: t.Subject, Provider: t.Provider,
			ExternalTicketID: t.ExternalTicketID, Relation: string(t.Relation), LinkedAt: ts(t.LinkedAt)})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

type linkTicketRequest struct {
	TicketID string  `json:"ticket_id"`
	Relation *string `json:"relation"`
}

// LinkTicket: POST /tenants/{tenant_id}/topics/{topic_id}/tickets/link. Links an EXISTING ticket; never creates one.
func (h *TopicHandler) LinkTicket(w http.ResponseWriter, r *http.Request) {
	tc, err := h.authorize(r, permTopicManage)
	if err != nil {
		fail(w, err)
		return
	}
	id, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return
	}
	var req linkTicketRequest
	if !decode(w, r, &req) {
		return
	}
	ticketID, err := uuid.Parse(req.TicketID)
	if err != nil || ticketID == uuid.Nil {
		http.Error(w, "invalid ticket_id", http.StatusBadRequest)
		return
	}
	relation := domain.TicketRelated
	if req.Relation != nil {
		relation = domain.TicketRelation(*req.Relation)
	}
	if _, err := h.svc.GetTopic(r.Context(), id); err != nil {
		fail(w, err)
		return
	}
	if ok, err := h.canOperateTopic(r.Context(), tc, id); err != nil || !ok {
		fail(w, firstErr(err, errForbidden))
		return
	}
	if err := h.svc.LinkTicket(r.Context(), id, ticketID, relation); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type linkMessageRequest struct {
	MessageID string  `json:"message_id"`
	Relation  *string `json:"relation"`
}

// LinkMessage: POST /tenants/{tenant_id}/topics/{topic_id}/messages (an agent adds a message to a topic)
func (h *TopicHandler) LinkMessage(w http.ResponseWriter, r *http.Request) {
	tc, err := h.authorize(r, permTopicManage)
	if err != nil {
		fail(w, err)
		return
	}
	id, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return
	}
	var req linkMessageRequest
	if !decode(w, r, &req) {
		return
	}
	msgID, err := uuid.Parse(req.MessageID)
	if err != nil || msgID == uuid.Nil {
		http.Error(w, "invalid message_id", http.StatusBadRequest)
		return
	}
	relation := domain.RelationPrimary
	if req.Relation != nil {
		relation = domain.MessageRelation(*req.Relation)
	}
	if _, err := h.svc.GetTopic(r.Context(), id); err != nil {
		fail(w, err)
		return
	}
	if ok, err := h.canOperateTopic(r.Context(), tc, id); err != nil || !ok {
		fail(w, firstErr(err, errForbidden))
		return
	}
	if err := h.svc.LinkMessage(r.Context(), id, msgID, relation); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// UnlinkMessage: DELETE /tenants/{tenant_id}/topics/{topic_id}/messages/{message_id}
func (h *TopicHandler) UnlinkMessage(w http.ResponseWriter, r *http.Request) {
	tc, err := h.authorize(r, permTopicManage)
	if err != nil {
		fail(w, err)
		return
	}
	id, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return
	}
	msgID, ok := pathUUID(w, r, "message_id")
	if !ok {
		return
	}
	if _, err := h.svc.GetTopic(r.Context(), id); err != nil {
		fail(w, err)
		return
	}
	if ok, err := h.canOperateTopic(r.Context(), tc, id); err != nil || !ok {
		fail(w, firstErr(err, errForbidden))
		return
	}
	if err := h.svc.UnlinkMessage(r.Context(), id, msgID); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ListContactTopics: GET /tenants/{tenant_id}/contacts/{contact_id}/topics?status=open
func (h *TopicHandler) ListContactTopics(w http.ResponseWriter, r *http.Request) {
	if _, err := h.authorize(r, permTopicRead); err != nil {
		fail(w, err)
		return
	}
	id, ok := pathUUID(w, r, "contact_id")
	if !ok {
		return
	}
	var status *domain.TopicStatus
	if v := r.URL.Query().Get("status"); v != "" {
		s := domain.TopicStatus(v)
		if !s.Valid() {
			http.Error(w, "invalid status", http.StatusBadRequest)
			return
		}
		status = &s
	}
	items, err := h.svc.ListContactTopics(r.Context(), id, status, 0)
	if err != nil {
		fail(w, err)
		return
	}
	if items, err = h.inSectorScope(r.Context(), items); err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": toListDTO(items)})
}

type ambiguityDTO struct {
	ID         uuid.UUID       `json:"id"`
	MessageID  uuid.UUID       `json:"message_id"`
	Kind       string          `json:"kind"`
	Candidates json.RawMessage `json:"candidates"`
	CreatedAt  string          `json:"created_at"`
}

func toAmbiguityDTOs(items []ports.Ambiguity) []ambiguityDTO {
	out := make([]ambiguityDTO, 0, len(items))
	for _, a := range items {
		out = append(out, ambiguityDTO{ID: a.ID, MessageID: a.Ref.ID, Kind: string(a.Ref.Kind), Candidates: a.Candidates, CreatedAt: ts(a.CreatedAt)})
	}
	return out
}

// ListConversationAmbiguities: GET /tenants/{tenant_id}/inbox/conversations/{conversation_id}/ambiguities
func (h *TopicHandler) ListConversationAmbiguities(w http.ResponseWriter, r *http.Request) {
	tc, err := h.authorize(r, permTopicRead)
	if err != nil {
		fail(w, err)
		return
	}
	convID, ok := pathUUID(w, r, "conversation_id")
	if !ok {
		return
	}
	info, err := h.repo.ConversationInfo(r.Context(), tc.TenantID, convID)
	if err != nil || !info.Exists {
		fail(w, firstErr(err, domain.ErrReferenceNotFound))
		return
	}
	items, err := h.routingRepo.ListOpenAmbiguities(r.Context(), tc.TenantID, ports.KindConversation, convID)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": toAmbiguityDTOs(items)})
}

type resolveAmbiguityRequest struct {
	TopicID       *string `json:"topic_id"`
	NewTopicTitle string  `json:"new_topic_title"`
}

// ResolveAmbiguity: POST /tenants/{tenant_id}/ambiguities/{ambiguity_id}/resolve. The attendant of the conversation (or
// conversation.manage) decides; for a group message the decision needs group.manage.
func (h *TopicHandler) ResolveAmbiguity(w http.ResponseWriter, r *http.Request) {
	tc, err := h.authorize(r, permTopicManage)
	if err != nil {
		fail(w, err)
		return
	}
	id, ok := pathUUID(w, r, "ambiguity_id")
	if !ok {
		return
	}
	var req resolveAmbiguityRequest
	if !decode(w, r, &req) {
		return
	}
	var topicID *uuid.UUID
	if req.TopicID != nil {
		t, err := uuid.Parse(*req.TopicID)
		if err != nil || t == uuid.Nil {
			http.Error(w, "invalid topic_id", http.StatusBadRequest)
			return
		}
		topicID = &t
	}
	a, err := h.routingRepo.GetAmbiguity(r.Context(), tc.TenantID, id)
	if err != nil {
		fail(w, err)
		return
	}
	if a.Ref.Kind == ports.KindGroup {
		ok, err := h.has(r.Context(), tc, "group.manage")
		if err != nil || !ok {
			fail(w, firstErr(err, errForbidden))
			return
		}
	} else if ok, err := h.canOperateConversation(r.Context(), tc, a.AssignedTo); err != nil || !ok {
		fail(w, firstErr(err, errForbidden))
		return
	}
	chosen, err := h.routing.ResolveAmbiguity(r.Context(), id, topicID, req.NewTopicTitle, domain.DecisionAgent)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"topic_id": chosen})
}

type summaryDTO struct {
	ID            uuid.UUID  `json:"id"`
	Version       int        `json:"version"`
	Text          string     `json:"summary_text"`
	Status        string     `json:"status"`
	Model         *string    `json:"model_name,omitempty"`
	Provider      *string    `json:"model_provider,omitempty"`
	PromptVersion *string    `json:"prompt_version,omitempty"`
	AuthoredBy    string     `json:"authored_by"`
	CreatedAt     string     `json:"created_at"`
	ConfirmedAt   *string    `json:"confirmed_at,omitempty"`
	SourceSummary *uuid.UUID `json:"source_summary_id,omitempty"`
}

func toSummaryDTO(s domain.TopicSummary) summaryDTO {
	author := "machine"
	if s.Status == domain.SummaryCorrected {
		author = "agent"
	}
	return summaryDTO{ID: s.ID, Version: s.Version, Text: s.SummaryText, Status: string(s.Status), Model: s.ModelName, Provider: s.ModelProvider,
		PromptVersion: s.PromptVersion, AuthoredBy: author, CreatedAt: ts(s.CreatedAt), ConfirmedAt: tsp(s.ConfirmedAt), SourceSummary: s.SourceSummaryID}
}

func (h *TopicHandler) summariesOrFail(w http.ResponseWriter) bool {
	if h.summaries == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return false
	}
	return true
}

// ListSummaries: GET /tenants/{tenant_id}/topics/{topic_id}/summaries (newest version first; history is never rewritten)
func (h *TopicHandler) ListSummaries(w http.ResponseWriter, r *http.Request) {
	if _, err := h.authorize(r, permTopicRead); err != nil {
		fail(w, err)
		return
	}
	if !h.summariesOrFail(w) {
		return
	}
	id, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return
	}
	list, err := h.summaries.List(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]summaryDTO, 0, len(list))
	for _, s := range list {
		out = append(out, toSummaryDTO(s))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (h *TopicHandler) summaryGate(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	tc, err := h.authorize(r, permTopicManage)
	if err != nil {
		fail(w, err)
		return uuid.Nil, false
	}
	if !h.summariesOrFail(w) {
		return uuid.Nil, false
	}
	id, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return uuid.Nil, false
	}
	if _, err := h.svc.GetTopic(r.Context(), id); err != nil {
		fail(w, err)
		return uuid.Nil, false
	}
	if ok, err := h.canOperateTopic(r.Context(), tc, id); err != nil || !ok {
		fail(w, firstErr(err, errForbidden))
		return uuid.Nil, false
	}
	return id, true
}

// ConfirmSummary: POST /tenants/{tenant_id}/topics/{topic_id}/summary/confirm
func (h *TopicHandler) ConfirmSummary(w http.ResponseWriter, r *http.Request) {
	id, ok := h.summaryGate(w, r)
	if !ok {
		return
	}
	s, err := h.summaries.Confirm(r.Context(), id, domain.DecisionAgent)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toSummaryDTO(*s))
}

type correctSummaryRequest struct {
	SummaryText string `json:"summary_text"`
}

// CorrectSummary: POST /tenants/{tenant_id}/topics/{topic_id}/summary/correct (creates a NEW version)
func (h *TopicHandler) CorrectSummary(w http.ResponseWriter, r *http.Request) {
	id, ok := h.summaryGate(w, r)
	if !ok {
		return
	}
	var req correctSummaryRequest
	if !decode(w, r, &req) {
		return
	}
	s, err := h.summaries.Correct(r.Context(), id, req.SummaryText)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, toSummaryDTO(*s))
}

// GenerateSummary: POST /tenants/{tenant_id}/topics/{topic_id}/summary/generate (machine summary of the current state;
// 200 with the existing one when nothing new happened)
func (h *TopicHandler) GenerateSummary(w http.ResponseWriter, r *http.Request) {
	id, ok := h.summaryGate(w, r)
	if !ok {
		return
	}
	tc, err := tenancydomain.FromContext(r.Context())
	if err != nil || tc.TenantID == uuid.Nil {
		http.Error(w, "tenant context not found", http.StatusInternalServerError)
		return
	}
	// CP.09 R9: the model is called with NO transaction open and no connection held. The gate above ran in the request's transaction, which is
	// committed and released here; the work around the call runs in new short sessions of the actor, each of which asks the gate again
	// (a Hub delegate is re-admitted by ShortSession), so access lost during the wait ends in 403 with nothing stored.
	if err := platformdb.ReleaseSession(r.Context(), w); err != nil {
		http.Error(w, "failed to commit", http.StatusInternalServerError)
		return
	}
	act := func(ctx context.Context, fn func(ctx context.Context) error) error {
		return tenancyadapters.ShortSession(ctx, h.pool, tc.ActorID, func(c context.Context) error {
			if ok, err := h.has(c, tc, permTopicManage); err != nil || !ok {
				return firstErr(err, errForbidden)
			}
			if ok, err := h.canOperateTopic(c, tc, id); err != nil || !ok {
				return firstErr(err, errForbidden)
			}
			return fn(c)
		})
	}
	s, created, err := h.summaries.GenerateShort(platformdb.WithQuerier(r.Context(), h.pool), id, act)
	if errors.Is(err, tenancyadapters.ErrServeDenied) {
		err = errForbidden
	}
	if err != nil {
		fail(w, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, toSummaryDTO(*s))
}

type ticketAdviceDTO struct {
	Action   string     `json:"action"`
	TicketID *uuid.UUID `json:"ticket_id,omitempty"`
	Reason   string     `json:"reason"`
	Allowed  []string   `json:"allowed_actions"`
}

func toAdviceDTO(a domain.TicketAdvice) ticketAdviceDTO {
	allowed := []string{}
	for _, x := range a.Allowed {
		allowed = append(allowed, string(x))
	}
	return ticketAdviceDTO{Action: string(a.Action), TicketID: a.TicketID, Reason: a.Reason, Allowed: allowed}
}

// GetTicketPolicy: GET /tenants/{tenant_id}/topics/{topic_id}/ticket-policy (read-only advice)
func (h *TopicHandler) GetTicketPolicy(w http.ResponseWriter, r *http.Request) {
	if _, err := h.authorize(r, permTopicRead); err != nil {
		fail(w, err)
		return
	}
	if h.tickets == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	id, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return
	}
	adv, err := h.tickets.Advise(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toAdviceDTO(adv))
}

type applyTicketPolicyRequest struct {
	Action string `json:"action"`
}

// ApplyTicketPolicy: POST /tenants/{tenant_id}/topics/{topic_id}/ticket-policy/apply
// The server re-checks the policy; opening a ticket also needs ticket.create.
func (h *TopicHandler) ApplyTicketPolicy(w http.ResponseWriter, r *http.Request) {
	tc, err := h.authorize(r, permTopicManage)
	if err != nil {
		fail(w, err)
		return
	}
	if h.tickets == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	id, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return
	}
	var req applyTicketPolicyRequest
	if !decode(w, r, &req) {
		return
	}
	action := domain.TicketAction(req.Action)
	switch action {
	case domain.TicketActionAdoptActive, domain.TicketActionShareActive, domain.TicketActionCreate:
	default:
		http.Error(w, "unknown action", http.StatusUnprocessableEntity)
		return
	}
	if _, err := h.svc.GetTopic(r.Context(), id); err != nil {
		fail(w, err)
		return
	}
	if ok, err := h.canOperateTopic(r.Context(), tc, id); err != nil || !ok {
		fail(w, firstErr(err, errForbidden))
		return
	}
	if action == domain.TicketActionCreate {
		if ok, err := h.has(r.Context(), tc, permTicketCreate); err != nil || !ok {
			fail(w, firstErr(err, errForbidden))
			return
		}
	}
	res, err := h.tickets.Apply(r.Context(), id, action, domain.TicketLinkAgent)
	if err != nil {
		fail(w, err)
		return
	}
	status := http.StatusOK
	if res.Created {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]any{"action": string(res.Action), "ticket_id": res.TicketID, "relation": string(res.Relation), "created": res.Created})
}

// BackfillLegacyTopic: POST /tenants/{tenant_id}/inbox/conversations/{conversation_id}/legacy-topic
// Gives the conversation's existing unlinked active ticket a topic (200 with created=false when there is nothing to do).
func (h *TopicHandler) BackfillLegacyTopic(w http.ResponseWriter, r *http.Request) {
	tc, err := h.authorize(r, permTopicManage)
	if err != nil {
		fail(w, err)
		return
	}
	if h.tickets == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	convID, ok := pathUUID(w, r, "conversation_id")
	if !ok {
		return
	}
	info, err := h.repo.ConversationInfo(r.Context(), tc.TenantID, convID)
	if err != nil || !info.Exists {
		fail(w, firstErr(err, domain.ErrReferenceNotFound))
		return
	}
	if ok, err := h.canOperateConversation(r.Context(), tc, info.AssignedTo); err != nil || !ok {
		fail(w, firstErr(err, errForbidden))
		return
	}
	topic, created, err := h.tickets.BackfillLegacy(r.Context(), convID, &info.ContactID)
	if err != nil {
		fail(w, err)
		return
	}
	if !created {
		writeJSON(w, http.StatusOK, map[string]any{"created": false})
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"created": true, "topic": toTopicDTO(topic)})
}

type handoffDTO struct {
	ID             uuid.UUID  `json:"id"`
	Status         string     `json:"status"`
	ExpiresAt      string     `json:"expires_at"`
	CreatedAt      string     `json:"created_at"`
	SourceGroupID  *uuid.UUID `json:"source_group_id,omitempty"`
	RedeemedAt     *string    `json:"redeemed_at,omitempty"`
	RedeemedConvID *uuid.UUID `json:"redeemed_conversation_id,omitempty"`
}

func toHandoffDTO(h domain.TopicHandoff) handoffDTO {
	return handoffDTO{ID: h.ID, Status: h.EffectiveStatus(time.Now()), ExpiresAt: ts(h.ExpiresAt), CreatedAt: ts(h.CreatedAt), SourceGroupID: h.SourceGroupID,
		RedeemedAt: tsp(h.RedeemedAt), RedeemedConvID: h.RedeemedConversationID}
}

func (h *TopicHandler) handoffGate(w http.ResponseWriter, r *http.Request, permission string) (*tenancydomain.TenantContext, uuid.UUID, bool) {
	tc, err := h.authorize(r, permission)
	if err != nil {
		fail(w, err)
		return nil, uuid.Nil, false
	}
	if h.handoffs == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return nil, uuid.Nil, false
	}
	id, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return nil, uuid.Nil, false
	}
	if _, err := h.svc.GetTopic(r.Context(), id); err != nil {
		fail(w, err)
		return nil, uuid.Nil, false
	}
	return tc, id, true
}

type createHandoffRequest struct {
	ExpiresInMinutes int `json:"expires_in_minutes"`
}

// CreateHandoff: POST /tenants/{tenant_id}/topics/{topic_id}/handoffs
// The token is in this response ONLY; it is never stored in clear and cannot be read again.
func (h *TopicHandler) CreateHandoff(w http.ResponseWriter, r *http.Request) {
	tc, id, ok := h.handoffGate(w, r, permTopicManage)
	if !ok {
		return
	}
	var req createHandoffRequest
	if r.ContentLength != 0 && !decode(w, r, &req) {
		return
	}
	if req.ExpiresInMinutes < 0 {
		http.Error(w, "invalid expires_in_minutes", http.StatusUnprocessableEntity)
		return
	}
	if ok, err := h.canOperateTopic(r.Context(), tc, id); err != nil || !ok {
		fail(w, firstErr(err, errForbidden))
		return
	}
	hand, token, err := h.handoffs.Create(r.Context(), id, time.Duration(req.ExpiresInMinutes)*time.Minute)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	dto := toHandoffDTO(*hand)
	writeJSON(w, http.StatusCreated, map[string]any{"handoff": dto, "token": token,
		"instructions": "Peça ao cliente para enviar esta mensagem, exatamente como está, no chat privado com o número da empresa. O código vale uma única vez e expira."})
}

// ListHandoffs: GET /tenants/{tenant_id}/topics/{topic_id}/handoffs (no tokens)
func (h *TopicHandler) ListHandoffs(w http.ResponseWriter, r *http.Request) {
	_, id, ok := h.handoffGate(w, r, permTopicRead)
	if !ok {
		return
	}
	list, err := h.handoffs.List(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]handoffDTO, 0, len(list))
	for _, x := range list {
		out = append(out, toHandoffDTO(x))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// RevokeHandoff: POST /tenants/{tenant_id}/topics/{topic_id}/handoffs/{handoff_id}/revoke
func (h *TopicHandler) RevokeHandoff(w http.ResponseWriter, r *http.Request) {
	tc, id, ok := h.handoffGate(w, r, permTopicManage)
	if !ok {
		return
	}
	hid, ok := pathUUID(w, r, "handoff_id")
	if !ok {
		return
	}
	if ok, err := h.canOperateTopic(r.Context(), tc, id); err != nil || !ok {
		fail(w, firstErr(err, errForbidden))
		return
	}
	if err := h.handoffs.Revoke(r.Context(), id, hid); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// SuggestReply: POST /tenants/{tenant_id}/topics/{topic_id}/copilot/suggest-reply
// Returns a DRAFT with deterministic warnings. It never sends anything: the attendant edits it and sends it through the
// normal message endpoint.
func (h *TopicHandler) SuggestReply(w http.ResponseWriter, r *http.Request) {
	tc, err := h.authorize(r, permTopicManage)
	if err != nil {
		fail(w, err)
		return
	}
	if h.copilot == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	id, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return
	}
	if _, err := h.svc.GetTopic(r.Context(), id); err != nil {
		fail(w, err)
		return
	}
	if ok, err := h.canOperateTopic(r.Context(), tc, id); err != nil || !ok {
		fail(w, firstErr(err, errForbidden))
		return
	}
	res, err := h.copilot.Suggest(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	missing, warnings := res.Suggestion.MissingInfo, res.Suggestion.Warnings
	if missing == nil {
		missing = []string{}
	}
	if warnings == nil {
		warnings = []string{}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{
		"reply": res.Suggestion.Reply, "missing_info": missing, "needs_human": res.Suggestion.NeedsHuman, "warnings": warnings,
		"answered_message_id": res.AnsweredMessageID, "based_on_messages": res.BasedOnMessages, "confirmed_summary_version": res.ConfirmedSummary,
		"model": res.Model, "prompt_version": res.PromptVersion, "sent": false,
	})
}

type toolCallDTO struct {
	ID        uuid.UUID       `json:"id"`
	Tool      string          `json:"tool"`
	Risk      string          `json:"risk"`
	Source    string          `json:"source"`
	Status    string          `json:"status"`
	Args      json.RawMessage `json:"args"`
	Result    json.RawMessage `json:"result,omitempty"`
	Untrusted bool            `json:"result_is_untrusted_data"`
	Error     string          `json:"error,omitempty"`
}

func toToolCallDTO(c domain.ToolCall) toolCallDTO {
	return toolCallDTO{ID: c.ID, Tool: c.Tool, Risk: string(c.Risk), Source: string(c.Source), Status: string(c.Status), Args: c.Args, Result: c.Result, Untrusted: true, Error: c.Error}
}

func (h *TopicHandler) toolsGate(w http.ResponseWriter, r *http.Request, permission string) (uuid.UUID, bool) {
	if _, err := h.authorize(r, permission); err != nil {
		fail(w, err)
		return uuid.Nil, false
	}
	if h.tools == nil || !h.tools.Enabled() {
		http.Error(w, "not found", http.StatusNotFound)
		return uuid.Nil, false
	}
	id, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return uuid.Nil, false
	}
	if _, err := h.svc.GetTopic(r.Context(), id); err != nil {
		fail(w, err)
		return uuid.Nil, false
	}
	return id, true
}

// ListAITools: GET /tenants/{tenant_id}/topics/{topic_id}/ai/tools (the closed catalog of real tools)
func (h *TopicHandler) ListAITools(w http.ResponseWriter, r *http.Request) {
	if _, ok := h.toolsGate(w, r, permTopicRead); !ok {
		return
	}
	type view struct {
		Name               string `json:"name"`
		Description        string `json:"description"`
		Risk               string `json:"risk"`
		Permission         string `json:"permission"`
		AIRequiresApproval bool   `json:"ai_requires_approval"`
	}
	out := []view{}
	for _, t := range h.tools.Catalog() {
		out = append(out, view{t.Name, t.Description, string(t.Risk), t.Permission, t.AIRequiresApproval})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// interactiveSession: the request was authenticated by a person's server-side session (cookie or device token). A Bearer ID token leaves SessionKind empty.
func interactiveSession(ctx context.Context) bool {
	p, err := authn.FromContext(ctx)
	if err != nil || p == nil {
		return false
	}
	return p.SessionKind == authn.SessionKindCookie
}

type invokeToolRequest struct {
	Tool           string          `json:"tool"`
	Args           json.RawMessage `json:"args"`
	IdempotencyKey string          `json:"idempotency_key"`
	ProposedBy     string          `json:"proposed_by"`
}

// InvokeAITool: POST /tenants/{tenant_id}/topics/{topic_id}/ai/tools/invoke
// The origin of the call is decided HERE, by how the caller authenticated, never by what the body claims (R-AI-1). A person acting in an interactive session (the browser's cookie session; a device token is NOT enough: it is a bearer credential a script can hold) may ask for proposed_by=agent: the write runs at once, as that person, with that person's keys. Anything else (a Bearer ID token, which is
// what a script or an AI client holds) is always origin "ai": a write waits in the approval queue for a person, whatever proposed_by says. Claiming "agent" without an interactive
// session is refused (403), not silently downgraded, so a client that believed it was running a write learns it was not.
func (h *TopicHandler) InvokeAITool(w http.ResponseWriter, r *http.Request) {
	id, ok := h.toolsGate(w, r, permTopicRead)
	if !ok {
		return
	}
	var req invokeToolRequest
	if !decode(w, r, &req) {
		return
	}
	source := domain.SourceAIToolCall
	switch req.ProposedBy {
	case "", "ai":
	case "agent":
		if !interactiveSession(r.Context()) {
			http.Error(w, "proposed_by agent needs an interactive session", http.StatusForbidden)
			return
		}
		source = domain.SourceAgentTool
	default:
		http.Error(w, "invalid proposed_by", http.StatusUnprocessableEntity)
		return
	}
	call, err := h.tools.Invoke(r.Context(), id, req.Tool, req.Args, req.IdempotencyKey, source)
	if err != nil {
		if call != nil && errors.Is(err, domain.ErrToolForbidden) {
			writeJSON(w, http.StatusForbidden, toToolCallDTO(*call))
			return
		}
		fail(w, err)
		return
	}
	status := http.StatusOK
	if call.Status == domain.ToolPendingApproval {
		status = http.StatusAccepted
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, toToolCallDTO(*call))
}

// ListAIToolCalls: GET /tenants/{tenant_id}/topics/{topic_id}/ai/tool-calls (the audit trail and the approval queue)
func (h *TopicHandler) ListAIToolCalls(w http.ResponseWriter, r *http.Request) {
	id, ok := h.toolsGate(w, r, permTopicRead)
	if !ok {
		return
	}
	list, err := h.tools.List(r.Context(), id)
	if err != nil {
		fail(w, err)
		return
	}
	out := make([]toolCallDTO, 0, len(list))
	for _, c := range list {
		out = append(out, toToolCallDTO(c))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

// ApproveAIToolCall: POST /tenants/{tenant_id}/topics/{topic_id}/ai/tool-calls/{call_id}/approve
func (h *TopicHandler) ApproveAIToolCall(w http.ResponseWriter, r *http.Request) {
	id, ok := h.toolsGate(w, r, permTopicManage)
	if !ok {
		return
	}
	callID, ok := pathUUID(w, r, "call_id")
	if !ok {
		return
	}
	call, err := h.tools.Approve(r.Context(), id, callID)
	if err != nil {
		fail(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, toToolCallDTO(*call))
}

// RejectAIToolCall: POST /tenants/{tenant_id}/topics/{topic_id}/ai/tool-calls/{call_id}/reject
func (h *TopicHandler) RejectAIToolCall(w http.ResponseWriter, r *http.Request) {
	id, ok := h.toolsGate(w, r, permTopicManage)
	if !ok {
		return
	}
	callID, ok := pathUUID(w, r, "call_id")
	if !ok {
		return
	}
	if err := h.tools.Reject(r.Context(), id, callID); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type mergeTopicRequest struct {
	IntoTopicID string `json:"into_topic_id"`
}

type restructureDTO struct {
	Messages      int       `json:"messages_linked"`
	GroupMessages int       `json:"group_messages_linked"`
	Entities      int       `json:"entities_copied"`
	Tickets       int       `json:"tickets_linked"`
	SourceStatus  string    `json:"source_status"`
	NewTopic      *topicDTO `json:"new_topic,omitempty"`
}

func toRestructureDTO(r ports.RestructureResult) restructureDTO {
	d := restructureDTO{Messages: r.Messages, GroupMessages: r.GroupMsgs, Entities: r.Entities, Tickets: r.Tickets, SourceStatus: string(r.SourceStatus)}
	if r.NewTopic != nil {
		t := toTopicDTO(r.NewTopic)
		d.NewTopic = &t
	}
	return d
}

// MergeTopic: POST /tenants/{tenant_id}/topics/{topic_id}/merge   {"into_topic_id": "..."}
// A person's action: the source is archived and points at the target, nothing is deleted. The person must operate BOTH topics.
func (h *TopicHandler) MergeTopic(w http.ResponseWriter, r *http.Request) {
	tc, err := h.authorize(r, permTopicManage)
	if err != nil {
		fail(w, err)
		return
	}
	if h.restructure == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	src, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return
	}
	var req mergeTopicRequest
	if !decode(w, r, &req) {
		return
	}
	dst, err := uuid.Parse(req.IntoTopicID)
	if err != nil || dst == uuid.Nil {
		http.Error(w, "invalid into_topic_id", http.StatusBadRequest)
		return
	}
	for _, id := range []uuid.UUID{src, dst} {
		if _, err := h.svc.GetTopic(r.Context(), id); err != nil {
			fail(w, err)
			return
		}
		if ok, err := h.canOperateTopic(r.Context(), tc, id); err != nil || !ok {
			fail(w, firstErr(err, errForbidden))
			return
		}
	}
	res, err := h.restructure.Merge(r.Context(), src, dst)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusOK, toRestructureDTO(res))
}

type splitTopicRequest struct {
	Title      string   `json:"title"`
	MessageIDs []string `json:"message_ids"`
}

// SplitTopic: POST /tenants/{tenant_id}/topics/{topic_id}/split   {"title": "...", "message_ids": ["..."]}
func (h *TopicHandler) SplitTopic(w http.ResponseWriter, r *http.Request) {
	tc, err := h.authorize(r, permTopicManage)
	if err != nil {
		fail(w, err)
		return
	}
	if h.restructure == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	src, ok := pathUUID(w, r, "topic_id")
	if !ok {
		return
	}
	var req splitTopicRequest
	if !decode(w, r, &req) {
		return
	}
	if len(req.MessageIDs) == 0 || len(req.MessageIDs) > maxMessageIDsOnCreate {
		http.Error(w, "message_ids must hold between 1 and "+strconv.Itoa(maxMessageIDsOnCreate)+" ids", http.StatusUnprocessableEntity)
		return
	}
	if _, err := h.svc.GetTopic(r.Context(), src); err != nil {
		fail(w, err)
		return
	}
	if ok, err := h.canOperateTopic(r.Context(), tc, src); err != nil || !ok {
		fail(w, firstErr(err, errForbidden))
		return
	}
	// a message id may be a conversation message or a group message; the id must exist in the source topic as one of them
	refs := make([]ports.MessageRef, 0, len(req.MessageIDs))
	for _, raw := range req.MessageIDs {
		id, err := uuid.Parse(raw)
		if err != nil || id == uuid.Nil {
			http.Error(w, "invalid message_ids", http.StatusBadRequest)
			return
		}
		kind, err := h.repo.MessageKindInTopic(r.Context(), tc.TenantID, src, id)
		if err != nil {
			fail(w, err)
			return
		}
		refs = append(refs, ports.MessageRef{Kind: kind, ID: id})
	}
	res, err := h.restructure.Split(r.Context(), src, req.Title, refs)
	if err != nil {
		fail(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, toRestructureDTO(res))
}

// GetEvaluation: GET /tenants/{tenant_id}/intelligence/evaluation?days=30
// Aggregate, content-free numbers (no message text): override rate of the router, AI shadow agreement by confidence,
// ambiguity handling, summary corrections, tool requests and handoffs. This is what a rollout decision should be based on.
func (h *TopicHandler) GetEvaluation(w http.ResponseWriter, r *http.Request) {
	tc, err := h.authorize(r, permTopicManage)
	if err != nil {
		fail(w, err)
		return
	}
	if h.evaluation == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	days := 30
	if raw := r.URL.Query().Get("days"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 365 {
			http.Error(w, "days must be between 1 and 365", http.StatusBadRequest)
			return
		}
		days = n
	}
	ev, err := h.evaluation.Report(r.Context(), tc.TenantID, days)
	if err != nil {
		http.Error(w, "failed to build the report", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, ev)
}
