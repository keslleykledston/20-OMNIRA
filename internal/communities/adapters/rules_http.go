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
)

// ---- community_classification_rules (seção 8 do pacote, Fase 4: classificação determinística)
//
// Uma regra é configuração pura, administrada por community.manage (igual às Comunidades em si); nunca
// chamada de IA, nunca custo, nunca ambígua por natureza — evoluir uma regra é decisão explícita do
// administrador. "Aplicar regras" (ApplyRules abaixo) só atua sobre grupos SEM comunidade principal ainda;
// nunca reclassifica um grupo já classificado manualmente ou por outra regra.

type classificationRuleItem struct {
	ID                          uuid.UUID  `json:"id"`
	Name                        string     `json:"name"`
	Priority                    int        `json:"priority"`
	IsActive                    bool       `json:"is_active"`
	MatchChannelConnectionID    *uuid.UUID `json:"match_channel_connection_id"`
	MatchProviderGroupIDPattern *string    `json:"match_provider_group_id_pattern"`
	MatchNamePattern            *string    `json:"match_name_pattern"`
	MatchAccountID              *uuid.UUID `json:"match_account_id"`
	TargetCommunityID           uuid.UUID  `json:"target_community_id"`
	TargetClassification        string     `json:"target_classification"`
}

const ruleSelectColumns = `id, name, priority, is_active, match_channel_connection_id,
	match_provider_group_id_pattern, match_name_pattern, match_account_id, target_community_id, target_classification`

func scanRule(row pgx.Row) (*classificationRuleItem, error) {
	var it classificationRuleItem
	if err := row.Scan(&it.ID, &it.Name, &it.Priority, &it.IsActive, &it.MatchChannelConnectionID,
		&it.MatchProviderGroupIDPattern, &it.MatchNamePattern, &it.MatchAccountID, &it.TargetCommunityID, &it.TargetClassification); err != nil {
		return nil, err
	}
	return &it, nil
}

type ruleRequest struct {
	Name                        string  `json:"name"`
	Priority                    int     `json:"priority"`
	IsActive                    *bool   `json:"is_active"`
	MatchChannelConnectionID    *string `json:"match_channel_connection_id"`
	MatchProviderGroupIDPattern *string `json:"match_provider_group_id_pattern"`
	MatchNamePattern            *string `json:"match_name_pattern"`
	MatchAccountID              *string `json:"match_account_id"`
	TargetCommunityID           string  `json:"target_community_id"`
	TargetClassification        string  `json:"target_classification"`
}

func (h *Handler) CreateRule(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	var req ruleRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" || len(req.Name) > 200 {
		http.Error(w, "name must be between 1 and 200 characters", http.StatusBadRequest)
		return
	}
	if req.MatchChannelConnectionID == nil && req.MatchProviderGroupIDPattern == nil && req.MatchNamePattern == nil && req.MatchAccountID == nil {
		http.Error(w, "at least one match criterion is required", http.StatusBadRequest)
		return
	}
	targetCommunityID, err := uuid.Parse(req.TargetCommunityID)
	if err != nil {
		http.Error(w, "invalid target_community_id", http.StatusBadRequest)
		return
	}
	if req.TargetClassification == "" {
		req.TargetClassification = "primary"
	}
	if req.TargetClassification != "primary" && req.TargetClassification != "secondary" {
		http.Error(w, "invalid target_classification", http.StatusBadRequest)
		return
	}
	if req.Priority == 0 {
		req.Priority = 100
	}
	active := true
	if req.IsActive != nil {
		active = *req.IsActive
	}
	channelID, err := parseOptionalUUID(req.MatchChannelConnectionID)
	if err != nil {
		http.Error(w, "invalid match_channel_connection_id", http.StatusBadRequest)
		return
	}
	accountID, err := parseOptionalUUID(req.MatchAccountID)
	if err != nil {
		http.Error(w, "invalid match_account_id", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)
	id := uuid.New()
	var created *classificationRuleItem
	err = attempt(ctx, q, func() error {
		row := q.QueryRow(ctx, `
			INSERT INTO community_classification_rules (id, tenant_id, name, priority, is_active, match_channel_connection_id,
				match_provider_group_id_pattern, match_name_pattern, match_account_id, target_community_id, target_classification, created_by, updated_by)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$12)
			RETURNING `+ruleSelectColumns,
			id, tc.TenantID, req.Name, req.Priority, active, channelID,
			nullIfEmptyPtr(req.MatchProviderGroupIDPattern), nullIfEmptyPtr(req.MatchNamePattern), accountID, targetCommunityID, req.TargetClassification, tc.ActorID)
		var scanErr error
		created, scanErr = scanRule(row)
		return scanErr
	})
	if err != nil {
		if pgCode(err) == "23503" {
			http.Error(w, "target_community_id, match_channel_connection_id or match_account_id not found", http.StatusBadRequest)
			return
		}
		http.Error(w, "failed to create rule", http.StatusInternalServerError)
		return
	}
	h.record(r, tc, auditdomain.ResourceCommunity, id, auditdomain.ActionCommunityRuleCreated, map[string]any{"name": req.Name, "target_community_id": targetCommunityID})
	writeJSON(w, http.StatusCreated, created)
}

func (h *Handler) ListRules(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	ctx := r.Context()
	rows, err := platformdb.QuerierFromContext(ctx, h.pool).Query(ctx,
		`SELECT `+ruleSelectColumns+` FROM community_classification_rules WHERE tenant_id=$1 ORDER BY priority, name`, tc.TenantID)
	if err != nil {
		http.Error(w, "failed to list rules", http.StatusInternalServerError)
		return
	}
	defer rows.Close()
	out := []classificationRuleItem{}
	for rows.Next() {
		it, err := scanRule(rows)
		if err != nil {
			http.Error(w, "failed to read rules", http.StatusInternalServerError)
			return
		}
		out = append(out, *it)
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *Handler) UpdateRule(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "rule_id")
	if !ok {
		return
	}
	var req struct {
		Name     *string `json:"name"`
		Priority *int    `json:"priority"`
		IsActive *bool   `json:"is_active"`
	}
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)
	var updated *classificationRuleItem
	err := attempt(ctx, q, func() error {
		row := q.QueryRow(ctx, `
			UPDATE community_classification_rules SET
			  name = COALESCE($2, name), priority = COALESCE($3, priority), is_active = COALESCE($4, is_active),
			  updated_by = $5, updated_at = now()
			WHERE id=$1 AND tenant_id=$6 RETURNING `+ruleSelectColumns, id, req.Name, req.Priority, req.IsActive, tc.ActorID, tc.TenantID)
		var scanErr error
		updated, scanErr = scanRule(row)
		return scanErr
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		http.Error(w, "failed to update rule", http.StatusInternalServerError)
		return
	}
	h.record(r, tc, auditdomain.ResourceCommunity, id, auditdomain.ActionCommunityRuleUpdated, nil)
	writeJSON(w, http.StatusOK, updated)
}

func (h *Handler) DeleteRule(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	id, ok := pathUUID(w, r, "rule_id")
	if !ok {
		return
	}
	ctx := r.Context()
	tag, err := platformdb.QuerierFromContext(ctx, h.pool).Exec(ctx,
		`DELETE FROM community_classification_rules WHERE id=$1 AND tenant_id=$2`, id, tc.TenantID)
	if err != nil {
		http.Error(w, "failed to delete rule", http.StatusInternalServerError)
		return
	}
	if tag.RowsAffected() == 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	h.record(r, tc, auditdomain.ResourceCommunity, id, auditdomain.ActionCommunityRuleDeleted, nil)
	w.WriteHeader(http.StatusNoContent)
}

type applyRulesResult struct {
	Classified int `json:"classified"`
}

// ApplyRules evaluates every ACTIVE rule, by priority, against every ENABLED group that still has no
// active primary community — a deterministic, single-statement, no-IA operation (seção 8 passo 2 do
// pacote). Never touches an already-classified group, whatever classified it (manual, another rule, or
// an approved AI suggestion) — "aplicar regras" is additive, never a reclassification.
func (h *Handler) ApplyRules(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.session(w, r, permManage)
	if !ok {
		return
	}
	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)
	var result applyRulesResult
	err := attempt(ctx, q, func() error {
		rows, err := q.Query(ctx, `
			WITH candidates AS (
			  SELECT DISTINCT ON (g.id) g.id AS group_id, rl.target_community_id, rl.target_classification
			  FROM wa_groups g
			  JOIN community_classification_rules rl ON rl.tenant_id = g.tenant_id AND rl.is_active
			    AND (rl.match_channel_connection_id IS NULL OR rl.match_channel_connection_id = g.channel_connection_id)
			    AND (rl.match_provider_group_id_pattern IS NULL OR g.provider_group_id ILIKE rl.match_provider_group_id_pattern)
			    AND (rl.match_name_pattern IS NULL OR g.name ILIKE rl.match_name_pattern)
			    AND (rl.match_account_id IS NULL OR rl.match_account_id = g.account_id)
			  WHERE g.tenant_id=$1 AND g.enabled
			    AND NOT EXISTS (SELECT 1 FROM community_item_links l
			                    WHERE l.tenant_id=g.tenant_id AND l.group_id=g.id AND l.classification='primary' AND l.status='active')
			  ORDER BY g.id, rl.priority ASC
			)
			INSERT INTO community_item_links (id, tenant_id, community_id, group_id, classification, origin, created_by)
			SELECT uuid_generate_v4(), $1, target_community_id, group_id, target_classification, 'rule', $2 FROM candidates
			RETURNING group_id`, tc.TenantID, tc.ActorID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var groupID uuid.UUID
			if err := rows.Scan(&groupID); err != nil {
				return err
			}
			result.Classified++
		}
		return rows.Err()
	})
	if err != nil {
		http.Error(w, "failed to apply rules", http.StatusInternalServerError)
		return
	}
	h.record(r, tc, auditdomain.ResourceCommunity, uuid.Nil, auditdomain.ActionCommunityRulesApplied, map[string]any{"classified": result.Classified})
	writeJSON(w, http.StatusOK, result)
}

func parseOptionalUUID(s *string) (*uuid.UUID, error) {
	if s == nil || *s == "" {
		return nil, nil
	}
	id, err := uuid.Parse(*s)
	if err != nil {
		return nil, err
	}
	return &id, nil
}
