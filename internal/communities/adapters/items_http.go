package adapters

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	ticketdomain "github.com/omnira/omnira/internal/tickets/domain"
)

// ---- item links (seção 5/6 do pacote: vínculo comunidade <-> grupo/conversa)

type linkItemRequest struct {
	GroupID        *string `json:"group_id"`
	ConversationID *string `json:"conversation_id"`
	Classification string  `json:"classification"`
}

func scanItemLink(row pgx.Row) (*itemLinkItem, error) {
	var it itemLinkItem
	if err := row.Scan(&it.ID, &it.CommunityID, &it.GroupID, &it.ConversationID, &it.Classification, &it.Origin, &it.Status, &it.CreatedAt); err != nil {
		return nil, err
	}
	return &it, nil
}

const itemLinkSelectColumns = `id, community_id, group_id, conversation_id, classification, origin, status, created_at`

// LinkItem attaches a group OR a conversation to a community (manual classification, seção 8 passo 1).
// Never duplicates or moves the underlying row — only an organizational pointer.
func (h *Handler) LinkItem(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	communityID, ok := pathUUID(w, r, "community_id")
	if !ok {
		return
	}
	var req linkItemRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if (req.GroupID == nil) == (req.ConversationID == nil) {
		http.Error(w, "exactly one of group_id or conversation_id is required", http.StatusBadRequest)
		return
	}
	if req.Classification == "" {
		req.Classification = "secondary"
	}
	if req.Classification != "primary" && req.Classification != "secondary" {
		http.Error(w, "invalid classification", http.StatusBadRequest)
		return
	}
	var groupID, conversationID *uuid.UUID
	if req.GroupID != nil {
		id, err := uuid.Parse(*req.GroupID)
		if err != nil {
			http.Error(w, "invalid group_id", http.StatusBadRequest)
			return
		}
		groupID = &id
	} else {
		id, err := uuid.Parse(*req.ConversationID)
		if err != nil {
			http.Error(w, "invalid conversation_id", http.StatusBadRequest)
			return
		}
		conversationID = &id
	}

	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)
	id := uuid.New()
	var created *itemLinkItem
	err := attempt(ctx, q, func() error {
		row := q.QueryRow(ctx, `
			INSERT INTO community_item_links (id, tenant_id, community_id, group_id, conversation_id, classification, origin, created_by)
			VALUES ($1,$2,$3,$4,$5,$6,'manual',$7)
			RETURNING `+itemLinkSelectColumns,
			id, tc.TenantID, communityID, groupID, conversationID, req.Classification, tc.ActorID)
		var scanErr error
		created, scanErr = scanItemLink(row)
		return scanErr
	})
	if err != nil {
		switch pgCode(err) {
		case "23503": // community/group/conversation FK: not found in this tenant
			http.Error(w, "community, group or conversation not found", http.StatusNotFound)
			return
		case "23505": // unique violation: either a duplicate (same item+community) or a second primary
			http.Error(w, "item already linked, or already has a primary community", http.StatusConflict)
			return
		}
		http.Error(w, "failed to link item", http.StatusInternalServerError)
		return
	}
	h.record(r, tc, auditdomain.ResourceCommunityItemLink, id, auditdomain.ActionCommunityItemLinked,
		map[string]any{"community_id": communityID, "group_id": groupID, "conversation_id": conversationID, "classification": req.Classification})
	writeJSON(w, http.StatusCreated, created)
}

type communityItemView struct {
	ID             uuid.UUID `json:"id"`
	Kind           string    `json:"kind"` // "group" | "conversation"
	ItemID         uuid.UUID `json:"item_id"`
	Name           string    `json:"name"`
	Classification string    `json:"classification"`
}

// ListItems is the community's own tree node contents (seção 6: "grupos associados") — every ACTIVE link,
// primary and secondary, resolved to a display name without duplicating the underlying group/conversation.
func (h *Handler) ListItems(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permRead)
	if !ok {
		return
	}
	communityID, ok := pathUUID(w, r, "community_id")
	if !ok {
		return
	}
	ctx := r.Context()
	// tenant_id filtered explicitly (not left to RLS alone): has_active_membership(tenant_id, ...) checks
	// the ROW's tenant against every tenant the session's user belongs to, not specifically this request's.
	rows, err := platformdb.QuerierFromContext(ctx, h.pool).Query(ctx, `
		SELECT l.id,
		  CASE WHEN l.group_id IS NOT NULL THEN 'group' ELSE 'conversation' END,
		  COALESCE(l.group_id, l.conversation_id),
		  COALESCE(g.name, ct.display_name, ''),
		  l.classification
		FROM community_item_links l
		LEFT JOIN wa_groups g ON g.tenant_id=l.tenant_id AND g.id=l.group_id
		LEFT JOIN conversations conv ON conv.tenant_id=l.tenant_id AND conv.id=l.conversation_id
		LEFT JOIN contacts ct ON ct.tenant_id=conv.tenant_id AND ct.id=conv.contact_id
		WHERE l.tenant_id=$1 AND l.community_id=$2 AND l.status='active'
		ORDER BY l.classification, 4`, tc.TenantID, communityID)
	if err != nil {
		http.Error(w, "failed to list community items", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []communityItemView{}
	for rows.Next() {
		var it communityItemView
		if err := rows.Scan(&it.ID, &it.Kind, &it.ItemID, &it.Name, &it.Classification); err != nil {
			http.Error(w, "failed to read community items", http.StatusInternalServerError)
			return
		}
		out = append(out, it)
	}
	writeJSON(w, http.StatusOK, out)
}

type reclassifyItemRequest struct {
	Classification string `json:"classification"`
}

// Reclassify promotes a secondary link to primary (demoting whichever link held primary before, if any —
// the unique partial index allows this only because both updates run in one statement) or demotes primary
// to secondary. Never changes group_id/conversation_id/community_id.
func (h *Handler) Reclassify(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	linkID, ok := pathUUID(w, r, "item_link_id")
	if !ok {
		return
	}
	var req reclassifyItemRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if req.Classification != "primary" && req.Classification != "secondary" {
		http.Error(w, "invalid classification", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)
	var updated *itemLinkItem
	err := attempt(ctx, q, func() error {
		// Promoting to primary first demotes any other ACTIVE primary link of the SAME item (group or
		// conversation) to secondary, in the same statement/transaction — so the partial unique index
		// (one active primary per item, across every community) is never violated mid-update.
		if req.Classification == "primary" {
			if _, err := q.Exec(ctx, `
				UPDATE community_item_links SET classification='secondary'
				WHERE tenant_id=$1 AND status='active' AND classification='primary' AND id<>$2
				  AND ( (group_id IS NOT NULL AND group_id = (SELECT group_id FROM community_item_links WHERE tenant_id=$1 AND id=$2))
				     OR (conversation_id IS NOT NULL AND conversation_id = (SELECT conversation_id FROM community_item_links WHERE tenant_id=$1 AND id=$2)) )`,
				tc.TenantID, linkID); err != nil {
				return err
			}
		}
		// tenant_id filtered explicitly here too — this is the row that actually changes classification.
		row := q.QueryRow(ctx, `
			UPDATE community_item_links SET classification=$2, version=version+1
			WHERE tenant_id=$3 AND id=$1 AND status='active'
			RETURNING `+itemLinkSelectColumns, linkID, req.Classification, tc.TenantID)
		var scanErr error
		updated, scanErr = scanItemLink(row)
		return scanErr
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "not found or removed", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to reclassify item", http.StatusInternalServerError)
		return
	}
	h.record(r, tc, auditdomain.ResourceCommunityItemLink, linkID, auditdomain.ActionCommunityItemReclassified,
		map[string]any{"classification": req.Classification})
	writeJSON(w, http.StatusOK, updated)
}

// Unlink is always soft (seção 4: "remover um grupo de uma comunidade não deverá excluir o grupo, suas
// mensagens ou histórico") — never a physical DELETE, which the runtime role cannot do anyway (migration
// 000208 revokes it).
func (h *Handler) Unlink(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	linkID, ok := pathUUID(w, r, "item_link_id")
	if !ok {
		return
	}
	ctx := r.Context()
	tag, err := platformdb.QuerierFromContext(ctx, h.pool).Exec(ctx, `
		UPDATE community_item_links SET status='removed', removed_by=$2, removed_at=now()
		WHERE id=$1 AND tenant_id=$3 AND status='active'`, linkID, tc.ActorID, tc.TenantID)
	if err != nil {
		http.Error(w, "failed to unlink item", http.StatusInternalServerError)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, "not found or already removed", http.StatusNotFound)
		return
	}
	h.record(r, tc, auditdomain.ResourceCommunityItemLink, linkID, auditdomain.ActionCommunityItemUnlinked, nil)
	w.WriteHeader(http.StatusNoContent)
}

type unclassifiedItem struct {
	GroupID uuid.UUID `json:"group_id"`
	Name    string    `json:"name"`
}

// ListUnclassified is Cenário F: every ENABLED group with no active primary community link — absence of
// classification never interrupts ingestion (ADR-0015 G3 stays untouched; this is a read-only list).
// Conversations are not included yet (the package's optional, lower-priority case for this list).
func (h *Handler) ListUnclassified(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permRead)
	if !ok {
		return
	}
	ctx := r.Context()
	rows, err := platformdb.QuerierFromContext(ctx, h.pool).Query(ctx, `
		SELECT g.id, g.name FROM wa_groups g
		WHERE g.tenant_id=$1 AND g.enabled
		  AND NOT EXISTS (
		    SELECT 1 FROM community_item_links l
		    WHERE l.tenant_id=$1 AND l.group_id=g.id AND l.classification='primary' AND l.status='active')
		ORDER BY g.last_message_at DESC NULLS LAST, g.id`, tc.TenantID)
	if err != nil {
		http.Error(w, "failed to list unclassified groups", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []unclassifiedItem{}
	for rows.Next() {
		var it unclassifiedItem
		if err := rows.Scan(&it.GroupID, &it.Name); err != nil {
			http.Error(w, "failed to read unclassified groups", http.StatusInternalServerError)
			return
		}
		out = append(out, it)
	}
	writeJSON(w, http.StatusOK, out)
}

// ---- preferences (seção 6: favorito/expandido/ordenação por usuário — RLS já restringe a linha ao próprio usuário)

func (h *Handler) ListPreferences(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permRead)
	if !ok {
		return
	}
	ctx := r.Context()
	rows, err := platformdb.QuerierFromContext(ctx, h.pool).Query(ctx, `
		SELECT community_id, is_favorite, is_expanded, custom_sort_order
		FROM community_user_preferences WHERE tenant_id=$1 AND user_id=$2`, tc.TenantID, tc.ActorID)
	if err != nil {
		http.Error(w, "failed to list preferences", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []preferenceItem{}
	for rows.Next() {
		var p preferenceItem
		if err := rows.Scan(&p.CommunityID, &p.IsFavorite, &p.IsExpanded, &p.CustomSortOrder); err != nil {
			http.Error(w, "failed to read preferences", http.StatusInternalServerError)
			return
		}
		out = append(out, p)
	}
	writeJSON(w, http.StatusOK, out)
}

type upsertPreferenceRequest struct {
	IsFavorite      *bool `json:"is_favorite"`
	IsExpanded      *bool `json:"is_expanded"`
	CustomSortOrder *int  `json:"custom_sort_order"`
}

func (h *Handler) UpsertPreference(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permRead) // reading one's own panel layout needs no manage permission
	if !ok {
		return
	}
	communityID, ok := pathUUID(w, r, "community_id")
	if !ok {
		return
	}
	var req upsertPreferenceRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	favorite, expanded := false, true
	if req.IsFavorite != nil {
		favorite = *req.IsFavorite
	}
	if req.IsExpanded != nil {
		expanded = *req.IsExpanded
	}
	ctx := r.Context()
	var p preferenceItem
	err := platformdb.QuerierFromContext(ctx, h.pool).QueryRow(ctx, `
		INSERT INTO community_user_preferences (id, tenant_id, user_id, community_id, is_favorite, is_expanded, custom_sort_order)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (tenant_id, user_id, community_id) DO UPDATE SET
		  is_favorite = COALESCE($8::boolean, community_user_preferences.is_favorite),
		  is_expanded = COALESCE($9::boolean, community_user_preferences.is_expanded),
		  custom_sort_order = CASE WHEN $10::boolean THEN $11 ELSE community_user_preferences.custom_sort_order END,
		  updated_at = now()
		RETURNING community_id, is_favorite, is_expanded, custom_sort_order`,
		uuid.New(), tc.TenantID, tc.ActorID, communityID, favorite, expanded, req.CustomSortOrder,
		req.IsFavorite, req.IsExpanded, req.CustomSortOrder != nil, req.CustomSortOrder,
	).Scan(&p.CommunityID, &p.IsFavorite, &p.IsExpanded, &p.CustomSortOrder)
	if err != nil {
		if pgCode(err) == "23503" {
			http.Error(w, "community not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to save preference", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, p)
}

// ---- resolve-context (ADR-0061 Decision 4 — read-only, 3-state, never a grant)

func (h *Handler) ResolveContext(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permRead)
	if !ok {
		return
	}
	groupParam := strings.TrimSpace(r.URL.Query().Get("group_id"))
	conversationParam := strings.TrimSpace(r.URL.Query().Get("conversation_id"))
	if (groupParam == "") == (conversationParam == "") {
		http.Error(w, "exactly one of group_id or conversation_id is required", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)

	if groupParam != "" {
		groupID, err := uuid.Parse(groupParam)
		if err != nil {
			http.Error(w, "invalid group_id", http.StatusBadRequest)
			return
		}
		var groupAccountID, communityAccountID *uuid.UUID
		var groupAccountName, communityAccountName *string
		var communityID *uuid.UUID
		var communityName, contractRef *string
		err = q.QueryRow(ctx, `
			SELECT ga.id, ga.name, c.id, c.name, ca.id, ca.name, c.contract_reference
			FROM wa_groups g
			LEFT JOIN customer_accounts ga ON ga.tenant_id=g.tenant_id AND ga.id=g.account_id
			LEFT JOIN community_item_links l ON l.tenant_id=g.tenant_id AND l.group_id=g.id AND l.classification='primary' AND l.status='active'
			LEFT JOIN operational_communities c ON c.tenant_id=g.tenant_id AND c.id=l.community_id
			LEFT JOIN customer_accounts ca ON ca.tenant_id=c.tenant_id AND ca.id=c.primary_account_id
			WHERE g.tenant_id=$1 AND g.id=$2`, tc.TenantID, groupID).
			Scan(&groupAccountID, &groupAccountName, &communityID, &communityName, &communityAccountID, &communityAccountName, &contractRef)
		if errors.Is(err, pgx.ErrNoRows) {
			writeJSON(w, http.StatusOK, resolveContextResponse{Status: "no_access"})
			return
		}
		if err != nil {
			http.Error(w, "failed to resolve context", http.StatusInternalServerError)
			return
		}
		if groupAccountID != nil && communityAccountID != nil && *groupAccountID != *communityAccountID {
			writeJSON(w, http.StatusOK, resolveContextResponse{
				Status: "ambiguous", CommunityID: communityID, CommunityName: communityName,
				Reason: "o grupo está vinculado a uma empresa diferente da empresa principal da comunidade",
			})
			return
		}
		accountID, accountName := groupAccountID, groupAccountName
		if accountID == nil {
			accountID, accountName = communityAccountID, communityAccountName
		}
		writeJSON(w, http.StatusOK, resolveContextResponse{
			Status: "resolved", CommunityID: communityID, CommunityName: communityName,
			AccountID: accountID, AccountName: accountName, ContractReference: contractRef,
		})
		return
	}

	conversationID, err := uuid.Parse(conversationParam)
	if err != nil {
		http.Error(w, "invalid conversation_id", http.StatusBadRequest)
		return
	}
	var communityID *uuid.UUID
	var communityName, contractRef *string
	var accountID *uuid.UUID
	var accountName *string
	err = q.QueryRow(ctx, `
		SELECT c.id, c.name, ca.id, ca.name, c.contract_reference
		FROM conversations conv
		LEFT JOIN community_item_links l ON l.tenant_id=conv.tenant_id AND l.conversation_id=conv.id AND l.classification='primary' AND l.status='active'
		LEFT JOIN operational_communities c ON c.tenant_id=conv.tenant_id AND c.id=l.community_id
		LEFT JOIN customer_accounts ca ON ca.tenant_id=c.tenant_id AND ca.id=c.primary_account_id
		WHERE conv.tenant_id=$1 AND conv.id=$2`, tc.TenantID, conversationID).
		Scan(&communityID, &communityName, &accountID, &accountName, &contractRef)
	if errors.Is(err, pgx.ErrNoRows) {
		writeJSON(w, http.StatusOK, resolveContextResponse{Status: "no_access"})
		return
	}
	if err != nil {
		http.Error(w, "failed to resolve context", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, resolveContextResponse{
		Status: "resolved", CommunityID: communityID, CommunityName: communityName,
		AccountID: accountID, AccountName: accountName, ContractReference: contractRef,
	})
}

// Indicators (seção 9) aggregates ONLY linked conversations' tickets/SLA — a group never has a ticket or
// SLA of its own (ADR-0015); a group's own activity only counts once an attendance was explicitly opened
// from it (ADR-0061 Decision 2) and that resulting conversation got linked to this same community.
func (h *Handler) Indicators(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permRead)
	if !ok {
		return
	}
	communityID, ok := pathUUID(w, r, "community_id")
	if !ok {
		return
	}
	ctx := r.Context()
	var out indicatorsResponse
	out.CommunityID = communityID
	// tenant_id filtered explicitly at every step (not left to RLS alone, and not derived from the
	// community row itself — that would resolve to a foreign tenant just as happily for a foreign id).
	err := platformdb.QuerierFromContext(ctx, h.pool).QueryRow(ctx, `
		WITH linked AS (
		  SELECT group_id, conversation_id FROM community_item_links
		  WHERE tenant_id=$1 AND community_id=$2 AND status='active'
		), tix AS (
		  SELECT t.status FROM linked li
		  JOIN tickets t ON t.tenant_id=$1 AND t.conversation_id = li.conversation_id
		  WHERE li.conversation_id IS NOT NULL AND `+ticketdomain.RealTicketSQL("t")+`
		), sla AS (
		  SELECT DISTINCT s.conversation_id, s.state,
		    (s.state='running' AND now() >= s.risk_at) AS at_risk
		  FROM linked li
		  JOIN conversation_sla s ON s.tenant_id=$1 AND s.conversation_id = li.conversation_id
		  WHERE li.conversation_id IS NOT NULL
		)
		SELECT
		  (SELECT count(*) FROM tix WHERE status='open'),
		  (SELECT count(*) FROM tix WHERE status='in_progress'),
		  (SELECT count(*) FROM tix WHERE status='waiting'),
		  (SELECT count(*) FROM tix WHERE status='resolved'),
		  (SELECT count(DISTINCT conversation_id) FROM sla WHERE at_risk),
		  (SELECT count(DISTINCT conversation_id) FROM sla WHERE state='breached'),
		  (SELECT count(*) FROM linked WHERE group_id IS NOT NULL),
		  (SELECT count(*) FROM linked WHERE conversation_id IS NOT NULL)`,
		tc.TenantID, communityID).Scan(&out.Open, &out.InProgress, &out.Waiting, &out.Resolved, &out.SLAAtRisk, &out.SLABreached, &out.LinkedGroups, &out.LinkedConversations)
	if err != nil {
		http.Error(w, "failed to compute indicators", http.StatusInternalServerError)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
