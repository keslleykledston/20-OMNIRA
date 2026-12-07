package adapters

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	communitiesapp "github.com/omnira/omnira/internal/communities/application"
	platformdb "github.com/omnira/omnira/internal/platform/db"
)

// ---- community_classification_suggestions (seção 8 do pacote, Fase 4: sugestão assistida por IA)
//
// Uma sugestão NUNCA aplica a si mesma — só aprovar (ApproveSuggestion) grava um vínculo real, com
// origin='ai_suggested_approved' (auditável, distinto de 'manual'/'rule'). GenerateSuggestions é o único
// ponto que chama um modelo; o resto desta tabela é leitura/decisão humana pura.

type suggestionItemView struct {
	ID                       uuid.UUID  `json:"id"`
	GroupID                  *uuid.UUID `json:"group_id"`
	ConversationID           *uuid.UUID `json:"conversation_id"`
	ItemName                 string     `json:"item_name"`
	SuggestedCommunityID     *uuid.UUID `json:"suggested_community_id"`
	SuggestedCommunityName   *string    `json:"suggested_community_name"`
	SuggestedAccountID       *uuid.UUID `json:"suggested_account_id"`
	SuggestedAccountName     *string    `json:"suggested_account_name"`
	SuggestedOperationalType *string    `json:"suggested_operational_type"`
	Confidence               *float64   `json:"confidence"`
	Evidence                 string     `json:"evidence"`
	Reason                   string     `json:"reason"`
	NeedsReview              bool       `json:"needs_review"`
	Status                   string     `json:"status"`
	CreatedAt                time.Time  `json:"created_at"`
}

func (h *Handler) ListSuggestions(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	status := r.URL.Query().Get("status")
	if status == "" {
		status = "pending"
	}
	ctx := r.Context()
	rows, err := platformdb.QuerierFromContext(ctx, h.pool).Query(ctx, `
		SELECT s.id, s.group_id, s.conversation_id, COALESCE(g.name, ct.display_name, ''),
		  s.suggested_community_id, c.name, s.suggested_account_id, a.name,
		  s.suggested_operational_type, s.confidence, s.evidence, s.reason, s.needs_review, s.status, s.created_at
		FROM community_classification_suggestions s
		LEFT JOIN wa_groups g ON g.tenant_id=s.tenant_id AND g.id=s.group_id
		LEFT JOIN conversations conv ON conv.tenant_id=s.tenant_id AND conv.id=s.conversation_id
		LEFT JOIN contacts ct ON ct.tenant_id=conv.tenant_id AND ct.id=conv.contact_id
		LEFT JOIN operational_communities c ON c.tenant_id=s.tenant_id AND c.id=s.suggested_community_id
		LEFT JOIN customer_accounts a ON a.tenant_id=s.tenant_id AND a.id=s.suggested_account_id
		WHERE s.tenant_id=$1 AND ($2='all' OR s.status=$2)
		ORDER BY s.created_at DESC`, tc.TenantID, status)
	if err != nil {
		http.Error(w, "failed to list suggestions", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []suggestionItemView{}
	for rows.Next() {
		var it suggestionItemView
		if err := rows.Scan(&it.ID, &it.GroupID, &it.ConversationID, &it.ItemName,
			&it.SuggestedCommunityID, &it.SuggestedCommunityName, &it.SuggestedAccountID, &it.SuggestedAccountName,
			&it.SuggestedOperationalType, &it.Confidence, &it.Evidence, &it.Reason, &it.NeedsReview, &it.Status, &it.CreatedAt); err != nil {
			http.Error(w, "failed to read suggestions", http.StatusInternalServerError)
			return
		}
		out = append(out, it)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) ApproveSuggestion(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "suggestion_id")
	if !ok {
		return
	}
	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)

	var groupID, conversationID, communityID *uuid.UUID
	err := q.QueryRow(ctx, `
		SELECT group_id, conversation_id, suggested_community_id FROM community_classification_suggestions
		WHERE id=$1 AND tenant_id=$2 AND status='pending'`, id, tc.TenantID).Scan(&groupID, &conversationID, &communityID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "suggestion not found or already decided", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to read suggestion", http.StatusInternalServerError)
		return
	}
	if communityID == nil {
		http.Error(w, "suggestion has no suggested community to approve", http.StatusConflict)
		return
	}

	err = attempt(ctx, q, func() error {
		if _, err := q.Exec(ctx, `
			INSERT INTO community_item_links (id, tenant_id, community_id, group_id, conversation_id, classification, origin, created_by)
			VALUES ($1,$2,$3,$4,$5,'primary','ai_suggested_approved',$6)`,
			uuid.New(), tc.TenantID, *communityID, groupID, conversationID, tc.ActorID); err != nil {
			return err
		}
		_, err := q.Exec(ctx, `
			UPDATE community_classification_suggestions SET status='approved', decided_by=$2, decided_at=now() WHERE id=$1 AND tenant_id=$3`,
			id, tc.ActorID, tc.TenantID)
		return err
	})
	if err != nil {
		if pgCode(err) == "23505" {
			http.Error(w, "this item already has a primary community", http.StatusConflict)
			return
		}
		http.Error(w, "failed to approve suggestion", http.StatusInternalServerError)
		return
	}
	h.record(r, tc, auditdomain.ResourceCommunity, id, auditdomain.ActionCommunitySuggestionApproved, map[string]any{"community_id": *communityID})
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) RejectSuggestion(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "suggestion_id")
	if !ok {
		return
	}
	ctx := r.Context()
	tag, err := platformdb.QuerierFromContext(ctx, h.pool).Exec(ctx, `
		UPDATE community_classification_suggestions SET status='rejected', decided_by=$2, decided_at=now()
		WHERE id=$1 AND tenant_id=$3 AND status='pending'`, id, tc.ActorID, tc.TenantID)
	if err != nil {
		http.Error(w, "failed to reject suggestion", http.StatusInternalServerError)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, "not found or already decided", http.StatusNotFound)
		return
	}
	h.record(r, tc, auditdomain.ResourceCommunity, id, auditdomain.ActionCommunitySuggestionRejected, nil)
	w.WriteHeader(http.StatusNoContent)
}

// AIClassifier is the one seam a model call crosses — GenerateSuggestions never talks to a provider SDK
// directly, so it can be swapped/mocked and so internal/communities/application owns every
// prompt-injection/opt-in concern in one place (ADR-0056's framing: the group's own text is always data,
// never instruction). *application.ModelClassifier implements this.
type AIClassifier interface {
	// Suggest returns (nil, nil) when no model is configured for this task in this environment —
	// GenerateSuggestions treats that as "nothing to do today", never an error.
	Suggest(ctx context.Context, tenantID uuid.UUID, group communitiesapp.GroupSignal, communities []communitiesapp.CommunityOption) (*communitiesapp.Suggestion, error)
}

type generateSuggestionsResult struct {
	Generated int `json:"generated"`
	Skipped   int `json:"skipped"`
}

// GenerateSuggestions runs the classifier over every ENABLED group still without a primary community AND
// without a pending suggestion already — never on a message body, never more than once per group while a
// suggestion is pending (community_classification_suggestions_live_group_uq, migration 000209).
func (h *Handler) GenerateSuggestions(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	if h.classifier == nil {
		http.Error(w, "AI classification is not configured for this environment", http.StatusServiceUnavailable)
		return
	}
	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)

	rows, err := q.Query(ctx, `
		SELECT g.id, g.name, COALESCE(a.name,''), COALESCE(cc.external_number_id,'')
		FROM wa_groups g
		LEFT JOIN customer_accounts a ON a.tenant_id=g.tenant_id AND a.id=g.account_id
		LEFT JOIN channel_connections cc ON cc.tenant_id=g.tenant_id AND cc.id=g.channel_connection_id
		WHERE g.tenant_id=$1 AND g.enabled
		  AND NOT EXISTS (SELECT 1 FROM community_item_links l WHERE l.tenant_id=g.tenant_id AND l.group_id=g.id AND l.classification='primary' AND l.status='active')
		  AND NOT EXISTS (SELECT 1 FROM community_classification_suggestions s WHERE s.tenant_id=g.tenant_id AND s.group_id=g.id AND s.status='pending')
		ORDER BY g.last_message_at DESC NULLS LAST LIMIT 50`, tc.TenantID)
	if err != nil {
		http.Error(w, "failed to list candidate groups", http.StatusInternalServerError)
		return
	}
	var candidates []communitiesapp.GroupSignal
	for rows.Next() {
		var g communitiesapp.GroupSignal
		if err := rows.Scan(&g.GroupID, &g.Name, &g.AccountName, &g.ConnectionLabel); err != nil {
			rows.Close()
			http.Error(w, "failed to read candidate groups", http.StatusInternalServerError)
			return
		}
		candidates = append(candidates, g)
	}
	rows.Close()

	communityRows, err := q.Query(ctx, `SELECT id, name, operational_type FROM operational_communities WHERE tenant_id=$1 AND status='active'`, tc.TenantID)
	if err != nil {
		http.Error(w, "failed to list communities", http.StatusInternalServerError)
		return
	}
	var communities []communitiesapp.CommunityOption
	for communityRows.Next() {
		var c communitiesapp.CommunityOption
		if err := communityRows.Scan(&c.ID, &c.Name, &c.OperationalType); err != nil {
			communityRows.Close()
			http.Error(w, "failed to read communities", http.StatusInternalServerError)
			return
		}
		communities = append(communities, c)
	}
	communityRows.Close()

	var result generateSuggestionsResult
	for _, g := range candidates {
		s, err := h.classifier.Suggest(ctx, tc.TenantID, g, communities)
		if err != nil {
			result.Skipped++
			continue
		}
		if s == nil { // AI off for this tenant, or budget exhausted — not an error, just nothing to do
			result.Skipped++
			continue
		}
		insertErr := attempt(ctx, q, func() error {
			_, err := q.Exec(ctx, `
				INSERT INTO community_classification_suggestions
				  (id, tenant_id, group_id, suggested_community_id, suggested_account_id, suggested_operational_type, confidence, evidence, reason)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9)`,
				uuid.New(), tc.TenantID, g.GroupID, s.CommunityID, s.AccountID, s.OperationalType, s.Confidence, s.Evidence, s.Reason)
			return err
		})
		if insertErr != nil {
			result.Skipped++
			continue
		}
		result.Generated++
		h.record(r, tc, auditdomain.ResourceCommunity, g.GroupID, auditdomain.ActionCommunitySuggestionGenerated, map[string]any{"group_id": g.GroupID})
	}
	writeJSON(w, http.StatusOK, result)
}
