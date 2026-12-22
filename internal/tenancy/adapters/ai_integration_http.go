package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/omnira/omnira/internal/aiusage"
	"io"
	"log"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	auditdomain "github.com/omnira/omnira/internal/audit/domain"
	auditports "github.com/omnira/omnira/internal/audit/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// SecretCipher is the slice of the credential cipher this handler needs (internal/channels/adapters/crypto.AESGCM
// satisfies it). The output of Encrypt carries its own random nonce.
type SecretCipher interface {
	Encrypt(plaintext []byte) ([]byte, error)
	Decrypt(ciphertext []byte) ([]byte, error)
}

// AIIntegrationHandler manages the per-tenant opt-in for the external AI provider (ADR-0016, decision 3).
//
// Rules, all enforced here and again by the table's CHECK / RLS:
//   - off by default; it can only be switched on by a tenant administrator who has supplied the key AND
//     explicitly accepted the current consent text (who and when are recorded);
//   - the API key is write-only: it is encrypted on arrival, never returned, never logged, never audited;
//   - removing the key switches the integration off.
type AIIntegrationHandler struct {
	pool   *pgxpool.Pool
	audit  auditports.AuditEventRepository
	cipher SecretCipher
	client *http.Client
	// geminiBase is the provider endpoint; a field so tests can point it at a local server.
	geminiBase string
	now        func() time.Time
	usage      UsageSummarizer
	budget     PlatformAIBudget
}

// PlatformAIBudget is the organization's view of the PLATFORM AI budget (simp/ai-cost): its limits and usage, read in the
// caller's session (RLS), and its own limit, never above the operator's ceiling.
type PlatformAIBudget interface {
	TenantOverview(ctx context.Context, tenantID uuid.UUID, now time.Time) (aiusage.TenantOverview, error)
	SetTenantLimit(ctx context.Context, actor, tenantID uuid.UUID, period aiusage.Period, tokens *int64, costUSD *float64) error
}

// WithPlatformBudget enables GET .../integrations/ai/budget and PUT .../integrations/ai/budget/limits.
func (h *AIIntegrationHandler) WithPlatformBudget(b PlatformAIBudget) *AIIntegrationHandler {
	h.budget = b
	return h
}

// aiBudgetNotice: the costs are internal estimates, not the provider's invoice.
const aiBudgetNotice = "Consumo da IA da plataforma (copiloto, resumos, fluxos, grupos). Custos são estimativas internas da OMNIRA a partir " +
	"dos tokens informados pelo provedor e dos preços cadastrados pelo operador; não são o valor faturado. Sem preço cadastrado, o custo é desconhecido. " +
	"Ao atingir o limite, as funções de IA param até o próximo período e o restante do atendimento continua funcionando. Períodos em UTC."

// Budget: GET /tenants/{tenant_id}/integrations/ai/budget
func (h *AIIntegrationHandler) Budget(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.authorize(w, r)
	if !ok {
		return
	}
	if h.budget == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	ov, err := h.budget.TenantOverview(r.Context(), tc.TenantID, h.now())
	if err != nil {
		http.Error(w, "failed to read the AI budget", http.StatusInternalServerError)
		return
	}
	if ov.Limits == nil {
		ov.Limits = []aiusage.Limit{}
	}
	writeAIJSON(w, http.StatusOK, map[string]any{"budget": ov, "notice": aiBudgetNotice})
}

type aiBudgetLimitRequest struct {
	Period     string   `json:"period"`
	MaxTokens  *int64   `json:"max_tokens"`
	MaxCostUSD *float64 `json:"max_cost_usd"`
}

// PutBudgetLimit: PUT /tenants/{tenant_id}/integrations/ai/budget/limits — the organization's own limit (both null removes it).
// The tenant comes from the path resolved by the server's tenant session, never from the body.
func (h *AIIntegrationHandler) PutBudgetLimit(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.authorize(w, r)
	if !ok {
		return
	}
	if h.budget == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	var req aiBudgetLimitRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	err := h.budget.SetTenantLimit(r.Context(), tc.ActorID, tc.TenantID, aiusage.Period(req.Period), req.MaxTokens, req.MaxCostUSD)
	switch {
	case err == nil:
	case errors.Is(err, aiusage.ErrAboveCeiling):
		http.Error(w, "the limit is above the ceiling set by the platform operator", http.StatusUnprocessableEntity)
		return
	case errors.Is(err, aiusage.ErrInvalidLimit):
		http.Error(w, "invalid value", http.StatusBadRequest)
		return
	case errors.Is(err, aiusage.ErrNotOperator):
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	default:
		http.Error(w, "failed to save the limit", http.StatusInternalServerError)
		return
	}
	h.Budget(w, r)
}

// UsageSummarizer reads the month's AI usage of a tenant (ADR-0017 Wave 10) inside the caller's session.
type UsageSummarizer interface {
	Summarize(ctx context.Context, tenantID uuid.UUID, month time.Time) (aiusage.Summary, error)
}

// WithUsage enables GET .../integrations/ai/usage.
func (h *AIIntegrationHandler) WithUsage(u UsageSummarizer) *AIIntegrationHandler {
	h.usage = u
	return h
}

type aiUsageLine struct {
	Provider     string  `json:"provider"`
	Model        string  `json:"model"`
	Task         string  `json:"task"`
	Calls        int     `json:"calls"`
	Failures     int     `json:"failures"`
	InputTokens  int64   `json:"input_tokens"`
	OutputTokens int64   `json:"output_tokens"`
	CostUSD      float64 `json:"estimated_cost_usd"`
}

// Usage: GET /tenants/{tenant_id}/integrations/ai/usage?month=YYYY-MM. Costs are ESTIMATES (the provider's invoice is the
// source of truth); tokens are what the providers reported.
func (h *AIIntegrationHandler) Usage(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.authorize(w, r)
	if !ok {
		return
	}
	if h.usage == nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	month := h.now().UTC()
	if raw := r.URL.Query().Get("month"); raw != "" {
		m, err := time.Parse("2006-01", raw)
		if err != nil {
			http.Error(w, "invalid month (use YYYY-MM)", http.StatusBadRequest)
			return
		}
		month = m
	}
	sum, err := h.usage.Summarize(r.Context(), tc.TenantID, month)
	if err != nil {
		http.Error(w, "failed to read the usage", http.StatusInternalServerError)
		return
	}
	state, _, err := h.load(r.Context(), platformdb.QuerierFromContext(r.Context(), h.pool), tc.TenantID, false)
	if err != nil {
		http.Error(w, "failed to read the integration", http.StatusInternalServerError)
		return
	}
	lines := make([]aiUsageLine, 0, len(sum.Lines))
	var spent float64
	for _, l := range sum.Lines {
		lines = append(lines, aiUsageLine{Provider: l.Provider, Model: l.Model, Task: l.Task, Calls: l.Calls, Failures: l.Failures, InputTokens: l.InputTokens, OutputTokens: l.OutputTokens, CostUSD: l.CostUSD})
		if l.Provider == aiusage.BudgetProvider {
			spent += l.CostUSD
		}
	}
	remaining := state.BudgetUSD - spent
	if remaining < 0 {
		remaining = 0
	}
	writeAIJSON(w, http.StatusOK, map[string]any{
		"month": sum.From.Format("2006-01"), "from": sum.From.Format(time.RFC3339), "to": sum.To.Format(time.RFC3339),
		"budget_usd": state.BudgetUSD, "spent_usd": spent, "remaining_usd": remaining, "items": lines,
	})
}

const (
	aiProvider       = "gemini"
	defaultGeminiURL = "https://generativelanguage.googleapis.com"
	// AIConsentVersion identifies the exact consent text below. Changing the text requires a new version, which
	// makes every tenant accept again before the integration can be switched on.
	AIConsentVersion = "2026-10-gemini-v1"
	// AIConsentText is shown to the administrator and is the text they accept.
	AIConsentText = "Ao ativar, as imagens e os PDFs escaneados recebidos nas conversas desta organização serão enviados " +
		"à API do Google Gemini, usando a conta paga e a chave informada por você, para gerar a descrição e o texto " +
		"extraído. Segundo os termos do Gemini API para serviços pagos, o Google não usa esses dados para melhorar seus " +
		"produtos. Áudios continuam sendo transcritos no próprio servidor e não são enviados. A organização é " +
		"responsável por informar seus clientes sobre esse tratamento (LGPD)."
	// AIAudioConsentVersion identifies the audio term below, accepted separately: the text above promises that audio is not sent, so
	// nobody who accepted only that one ever has audio sent.
	AIAudioConsentVersion = "2026-12-gemini-audio-v1"
	AIAudioConsentText    = "Ao ativar, os áudios recebidos nas conversas desta organização deixam de ser transcritos no próprio servidor e " +
		"passam a ser enviados à API do Google Gemini, usando a conta paga e a chave informada por você, para gerar a transcrição. Para os " +
		"áudios, este termo substitui a frase do termo anterior que diz que eles não são enviados. Se a opção de interpretar imagens " +
		"de grupos do WhatsApp estiver ligada, os áudios dos grupos habilitados também são enviados. A voz é dado pessoal; segundo os termos do Gemini API para " +
		"serviços pagos, o Google não usa esses dados para melhorar seus produtos. A organização é responsável por informar seus clientes " +
		"sobre esse tratamento (LGPD)."
)

var (
	// "." is allowed: Google's newer Gemini keys carry a dot after a short prefix. The key only ever travels in a
	// header (never a URL), so the character is inert there.
	apiKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_.\-]{20,200}$`)
	modelPattern  = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)
)

func NewAIIntegrationHandler(pool *pgxpool.Pool, audit auditports.AuditEventRepository, cipher SecretCipher) *AIIntegrationHandler {
	return &AIIntegrationHandler{
		pool: pool, audit: audit, cipher: cipher,
		client: &http.Client{
			Timeout:       12 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		geminiBase: defaultGeminiURL,
		now:        time.Now,
	}
}

// aiState is the full row minus the secret.
type aiState struct {
	Enabled         bool
	Model           string
	BudgetUSD       float64
	KeySet          bool
	KeySetAt        *time.Time
	KeySetByEmail   *string
	ConsentVersion  *string
	ConsentAt       *time.Time
	ConsentByEmail  *string
	LastTestAt      *time.Time
	LastTestOK      *bool
	LastTestMessage string
	// GroupMediaEnabled (ADR-0015 addendum 2): the SAME key/budget/consent above, but its OWN explicit
	// decision to also read group images — never implied by Enabled alone.
	GroupMediaEnabled bool
	// AudioEnabled (ADR-0016, emenda de 2026-12-22): the same key and budget, but its own decision AND its own accepted term.
	AudioEnabled        bool
	AudioConsentVersion *string
	AudioConsentAt      *time.Time
	AudioConsentByEmail *string
}

func (s aiState) audioConsentCurrent() bool {
	return s.AudioConsentVersion != nil && *s.AudioConsentVersion == AIAudioConsentVersion && s.AudioConsentAt != nil
}

type aiResponse struct {
	Provider          string        `json:"provider"`
	Enabled           bool          `json:"enabled"`
	Model             string        `json:"model"`
	BudgetUSD         float64       `json:"monthly_budget_usd"`
	KeyConfigured     bool          `json:"key_configured"`
	KeySetAt          *string       `json:"key_set_at,omitempty"`
	KeySetBy          *string       `json:"key_set_by,omitempty"`
	ConsentText       string        `json:"consent_text"`
	ConsentVersion    string        `json:"consent_version"`
	ConsentCurrent    bool          `json:"consent_current"`
	ConsentAt         *string       `json:"consent_at,omitempty"`
	ConsentBy         *string       `json:"consent_by,omitempty"`
	LastTest          *aiTestResult `json:"last_test,omitempty"`
	GroupMediaEnabled bool          `json:"group_media_enabled"`

	AudioEnabled        bool    `json:"audio_enabled"`
	AudioConsentText    string  `json:"audio_consent_text"`
	AudioConsentVersion string  `json:"audio_consent_version"`
	AudioConsentCurrent bool    `json:"audio_consent_current"`
	AudioConsentAt      *string `json:"audio_consent_at,omitempty"`
	AudioConsentBy      *string `json:"audio_consent_by,omitempty"`
}

type aiTestResult struct {
	At             string `json:"at"`
	OK             bool   `json:"ok"`
	Message        string `json:"message"`
	ModelAvailable *bool  `json:"model_available,omitempty"`
}

func (h *AIIntegrationHandler) authorize(w http.ResponseWriter, r *http.Request) (*tenancydomain.TenantContext, bool) {
	tc, err := (&TeamHandler{pool: h.pool}).authorize(r, "tenant.manage")
	if err != nil {
		respondAuthzError(w, err)
		return nil, false
	}
	return tc, true
}

func rfc(t *time.Time) *string {
	if t == nil {
		return nil
	}
	s := t.UTC().Format(time.RFC3339)
	return &s
}

func (h *AIIntegrationHandler) toResponse(s aiState) aiResponse {
	out := aiResponse{
		Provider: aiProvider, Enabled: s.Enabled, Model: s.Model, BudgetUSD: s.BudgetUSD,
		KeyConfigured: s.KeySet, KeySetAt: rfc(s.KeySetAt), KeySetBy: s.KeySetByEmail,
		ConsentText: AIConsentText, ConsentVersion: AIConsentVersion,
		ConsentCurrent: s.ConsentVersion != nil && *s.ConsentVersion == AIConsentVersion && s.ConsentAt != nil,
		ConsentAt:      rfc(s.ConsentAt), ConsentBy: s.ConsentByEmail,
		GroupMediaEnabled: s.GroupMediaEnabled,
		AudioEnabled:      s.AudioEnabled, AudioConsentText: AIAudioConsentText, AudioConsentVersion: AIAudioConsentVersion,
		AudioConsentCurrent: s.audioConsentCurrent(), AudioConsentAt: rfc(s.AudioConsentAt), AudioConsentBy: s.AudioConsentByEmail,
	}
	if s.LastTestAt != nil {
		out.LastTest = &aiTestResult{At: *rfc(s.LastTestAt), OK: s.LastTestOK != nil && *s.LastTestOK, Message: s.LastTestMessage}
	}
	return out
}

func defaultAIState() aiState { return aiState{Model: "gemini-2.5-flash", BudgetUSD: 10} }

// load reads the row (without the ciphertext) or returns the defaults when the tenant never configured it.
func (h *AIIntegrationHandler) load(ctx context.Context, q platformdb.Querier, tenant uuid.UUID, lock bool) (aiState, bool, error) {
	suffix := ""
	if lock {
		suffix = " FOR UPDATE OF t"
	}
	var s aiState
	err := q.QueryRow(ctx, `
		SELECT t.enabled, t.model, t.monthly_budget_usd::float8, t.secret_ciphertext IS NOT NULL, t.secret_set_at, ku.email,
		       t.consent_version, t.consent_at, cu.email, t.last_test_at, t.last_test_ok, t.last_test_message, t.group_media_enabled,
		       t.audio_enabled, t.audio_consent_version, t.audio_consent_at, au.email
		FROM tenant_ai_integrations t
		LEFT JOIN users ku ON ku.id = t.secret_set_by
		LEFT JOIN users cu ON cu.id = t.consent_by
		LEFT JOIN users au ON au.id = t.audio_consent_by
		WHERE t.tenant_id = $1 AND t.provider = $2`+suffix, tenant, aiProvider).
		Scan(&s.Enabled, &s.Model, &s.BudgetUSD, &s.KeySet, &s.KeySetAt, &s.KeySetByEmail,
			&s.ConsentVersion, &s.ConsentAt, &s.ConsentByEmail, &s.LastTestAt, &s.LastTestOK, &s.LastTestMessage, &s.GroupMediaEnabled,
			&s.AudioEnabled, &s.AudioConsentVersion, &s.AudioConsentAt, &s.AudioConsentByEmail)
	if errors.Is(err, pgx.ErrNoRows) {
		return defaultAIState(), false, nil
	}
	return s, err == nil, err
}

func (h *AIIntegrationHandler) Get(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.authorize(w, r)
	if !ok {
		return
	}
	s, _, err := h.load(r.Context(), platformdb.QuerierFromContext(r.Context(), h.pool), tc.TenantID, false)
	if err != nil {
		http.Error(w, "failed to read the integration", http.StatusInternalServerError)
		return
	}
	writeAIJSON(w, http.StatusOK, h.toResponse(s))
}

func writeAIJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type aiPutRequest struct {
	Enabled           *bool    `json:"enabled"`
	Model             *string  `json:"model"`
	BudgetUSD         *float64 `json:"monthly_budget_usd"`
	APIKey            *string  `json:"api_key"`
	AcceptExternalAI  *bool    `json:"accept_external_ai"`
	GroupMediaEnabled *bool    `json:"group_media_enabled"`
	AudioEnabled      *bool    `json:"audio_enabled"`

	AcceptAudioExternalAI *bool `json:"accept_audio_external_ai"`
}

// Put applies a partial update. Every invariant is checked before anything is written, in one transaction.
func (h *AIIntegrationHandler) Put(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.authorize(w, r)
	if !ok {
		return
	}
	var req aiPutRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "invalid request body", http.StatusBadRequest)
		return
	}
	if msg := validateAIPut(req); msg != "" {
		http.Error(w, msg, http.StatusUnprocessableEntity)
		return
	}

	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)
	prev, exists, err := h.load(ctx, q, tc.TenantID, true)
	if err != nil {
		http.Error(w, "failed to read the integration", http.StatusInternalServerError)
		return
	}
	next := prev
	keyChanged := false
	var newCipher []byte
	if req.APIKey != nil {
		blob, err := h.cipher.Encrypt([]byte(strings.TrimSpace(*req.APIKey)))
		if err != nil {
			http.Error(w, "failed to protect the key", http.StatusInternalServerError)
			return
		}
		newCipher, keyChanged = blob, true
		next.KeySet = true
	}
	if req.Model != nil {
		next.Model = *req.Model
	}
	if req.BudgetUSD != nil {
		next.BudgetUSD = math.Round(*req.BudgetUSD*100) / 100
	}
	consentRecorded := false
	if req.Enabled != nil {
		next.Enabled = *req.Enabled
	}
	if next.Enabled {
		if !next.KeySet {
			http.Error(w, "informe a chave da API antes de ativar", http.StatusUnprocessableEntity)
			return
		}
		current := prev.ConsentVersion != nil && *prev.ConsentVersion == AIConsentVersion && prev.ConsentAt != nil
		if !current {
			if req.AcceptExternalAI == nil || !*req.AcceptExternalAI {
				http.Error(w, "é preciso aceitar o termo de envio de dados ao provedor externo para ativar", http.StatusUnprocessableEntity)
				return
			}
			consentRecorded = true
		}
	}
	if req.GroupMediaEnabled != nil {
		if *req.GroupMediaEnabled && !next.Enabled {
			http.Error(w, "ative a integração de IA antes de ligar a interpretação de imagens de grupo", http.StatusUnprocessableEntity)
			return
		}
		next.GroupMediaEnabled = *req.GroupMediaEnabled
	}
	audioConsentRecorded := false
	if req.AudioEnabled != nil {
		if *req.AudioEnabled && !next.Enabled {
			http.Error(w, "ative a integração de IA antes de ligar a transcrição de áudio", http.StatusUnprocessableEntity)
			return
		}
		if *req.AudioEnabled && !prev.audioConsentCurrent() {
			if req.AcceptAudioExternalAI == nil || !*req.AcceptAudioExternalAI {
				http.Error(w, "é preciso aceitar o termo de envio de áudios ao provedor externo para ativar", http.StatusUnprocessableEntity)
				return
			}
			audioConsentRecorded = true
		}
		next.AudioEnabled = *req.AudioEnabled
	}
	// ADR-0015 addendum 2: the group toggle rides on the SAME key/budget/consent above — turning the base
	// integration off always turns it off too (never left stranded true with nothing underneath it), even
	// when this request did not mention it at all. The audio toggle falls the same way.
	if !next.Enabled {
		next.GroupMediaEnabled, next.AudioEnabled = false, false
	}

	now := h.now().UTC()
	uid := tc.ActorID
	if exists {
		_, err = q.Exec(ctx, `
			UPDATE tenant_ai_integrations SET
			  enabled = $3, model = $4, monthly_budget_usd = $5,
			  secret_ciphertext = CASE WHEN $6 THEN $7::bytea ELSE secret_ciphertext END,
			  secret_set_at     = CASE WHEN $6 THEN $8::timestamptz ELSE secret_set_at END,
			  secret_set_by     = CASE WHEN $6 THEN $9::uuid ELSE secret_set_by END,
			  consent_version   = CASE WHEN $10 THEN $11::text ELSE consent_version END,
			  consent_at        = CASE WHEN $10 THEN $8::timestamptz ELSE consent_at END,
			  consent_by        = CASE WHEN $10 THEN $9::uuid ELSE consent_by END,
			  group_media_enabled = $12,
			  audio_enabled         = $13,
			  audio_consent_version = CASE WHEN $14 THEN $15::text ELSE audio_consent_version END,
			  audio_consent_at      = CASE WHEN $14 THEN $8::timestamptz ELSE audio_consent_at END,
			  audio_consent_by      = CASE WHEN $14 THEN $9::uuid ELSE audio_consent_by END,
			  updated_at = $8::timestamptz
			WHERE tenant_id = $1 AND provider = $2`,
			tc.TenantID, aiProvider, next.Enabled, next.Model, next.BudgetUSD,
			keyChanged, newCipher, now, uid, consentRecorded, AIConsentVersion, next.GroupMediaEnabled,
			next.AudioEnabled, audioConsentRecorded, AIAudioConsentVersion)
	} else {
		// A brand-new row: values are written as they are (the CHECK sees the final row).
		var secretAt *time.Time
		var secretBy, consentBy *uuid.UUID
		var consentVersion *string
		var consentAt *time.Time
		if keyChanged {
			secretAt, secretBy = &now, &uid
		}
		if consentRecorded {
			v := AIConsentVersion
			consentVersion, consentAt, consentBy = &v, &now, &uid
		}
		var audioVersion *string
		var audioAt *time.Time
		var audioBy *uuid.UUID
		if audioConsentRecorded {
			v := AIAudioConsentVersion
			audioVersion, audioAt, audioBy = &v, &now, &uid
		}
		_, err = q.Exec(ctx, `
			INSERT INTO tenant_ai_integrations (tenant_id, provider, enabled, model, monthly_budget_usd,
			       secret_ciphertext, secret_set_at, secret_set_by, consent_version, consent_at, consent_by, updated_at, group_media_enabled,
			       audio_enabled, audio_consent_version, audio_consent_at, audio_consent_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17)`,
			tc.TenantID, aiProvider, next.Enabled, next.Model, next.BudgetUSD,
			newCipher, secretAt, secretBy, consentVersion, consentAt, consentBy, now, next.GroupMediaEnabled,
			next.AudioEnabled, audioVersion, audioAt, audioBy)
	}
	if err != nil {
		http.Error(w, "failed to save the integration", http.StatusInternalServerError)
		return
	}
	h.record(r, tc, prev, next, keyChanged, consentRecorded, audioConsentRecorded)
	saved, _, err := h.load(ctx, q, tc.TenantID, false)
	if err != nil {
		http.Error(w, "failed to read the integration", http.StatusInternalServerError)
		return
	}
	writeAIJSON(w, http.StatusOK, h.toResponse(saved))
}

func validateAIPut(req aiPutRequest) string {
	if req.APIKey != nil && !apiKeyPattern.MatchString(strings.TrimSpace(*req.APIKey)) {
		return "a chave da API tem formato inválido"
	}
	if req.Model != nil && !modelPattern.MatchString(*req.Model) {
		return "nome de modelo inválido"
	}
	if req.BudgetUSD != nil && (math.IsNaN(*req.BudgetUSD) || *req.BudgetUSD < 0 || *req.BudgetUSD > 10000) {
		return "o orçamento mensal deve estar entre 0 e 10000"
	}
	return ""
}

// DeleteKey removes the key and, with it, the ability to run: the integration is switched off.
func (h *AIIntegrationHandler) DeleteKey(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.authorize(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)
	prev, _, err := h.load(ctx, q, tc.TenantID, true)
	if err != nil {
		http.Error(w, "failed to read the integration", http.StatusInternalServerError)
		return
	}
	if _, err := q.Exec(ctx, `
		UPDATE tenant_ai_integrations
		SET secret_ciphertext = NULL, secret_set_at = NULL, secret_set_by = NULL, enabled = false,
		    group_media_enabled = false, audio_enabled = false,
		    last_test_at = NULL, last_test_ok = NULL, last_test_message = '', updated_at = now()
		WHERE tenant_id = $1 AND provider = $2`, tc.TenantID, aiProvider); err != nil {
		http.Error(w, "failed to remove the key", http.StatusInternalServerError)
		return
	}
	next := prev
	next.KeySet, next.Enabled, next.GroupMediaEnabled, next.AudioEnabled = false, false, false, false
	h.record(r, tc, prev, next, true, false, false)
	saved, _, _ := h.load(ctx, q, tc.TenantID, false)
	writeAIJSON(w, http.StatusOK, h.toResponse(saved))
}

// Test checks the stored key against the provider's model list. The key travels in a header (never a URL),
// the target is a fixed host, redirects are refused, and the provider's body never reaches the client.
//
// CP.09 R9: the probe (up to ~12 s) must not run inside the request transaction, with tenant_ai_integrations locked. (A) the request session locks the row,
// applies the 3 s throttle and CLAIMS the test (last_test_at = now), then is committed and released; (B) the probe runs with no connection; (C) a new short
// session re-authorizes and records the verdict only while the claim is still the row's last_test_at AND the key is still the one that was probed (replaced or
// removed meanwhile: 409, nothing recorded).
func (h *AIIntegrationHandler) Test(w http.ResponseWriter, r *http.Request) {
	tc, ok := h.authorize(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	q := platformdb.QuerierFromContext(ctx, h.pool)
	var blob []byte
	var model string
	var lastTest, keySetAt *time.Time
	err := q.QueryRow(ctx, `SELECT secret_ciphertext, model, last_test_at, secret_set_at FROM tenant_ai_integrations WHERE tenant_id=$1 AND provider=$2 FOR UPDATE`,
		tc.TenantID, aiProvider).Scan(&blob, &model, &lastTest, &keySetAt)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && len(blob) == 0) {
		http.Error(w, "nenhuma chave configurada", http.StatusConflict)
		return
	}
	if err != nil {
		http.Error(w, "failed to read the integration", http.StatusInternalServerError)
		return
	}
	if lastTest != nil && h.now().Sub(*lastTest) < 3*time.Second {
		http.Error(w, "aguarde alguns segundos entre testes", http.StatusTooManyRequests)
		return
	}
	key, err := h.cipher.Decrypt(blob)
	if err != nil {
		http.Error(w, "failed to read the key", http.StatusInternalServerError)
		return
	}
	claim := h.now().UTC().Truncate(time.Microsecond) // the column keeps microseconds: the claim must compare equal
	if _, err := q.Exec(ctx, `UPDATE tenant_ai_integrations SET last_test_at=$3, updated_at=now() WHERE tenant_id=$1 AND provider=$2`, tc.TenantID, aiProvider, claim); err != nil {
		http.Error(w, "failed to read the integration", http.StatusInternalServerError)
		return
	}
	if err := platformdb.ReleaseSession(ctx, w); err != nil { // commits the claim and gives the connection back
		log.Printf("ai integration test: release session: %v", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}

	ok2, available, msg := h.probe(ctx, string(key), model)

	var recorded bool
	err = ShortSession(ctx, h.pool, tc.ActorID, func(c context.Context) error {
		// still allowed to manage the integration after the wait? a revoked member records and learns nothing
		if _, aerr := (&TeamHandler{pool: h.pool}).authorize(r.WithContext(c), "tenant.manage"); aerr != nil {
			return aerr
		}
		tag, uerr := platformdb.QuerierFromContext(c, h.pool).Exec(c, `
			UPDATE tenant_ai_integrations SET last_test_ok=$4, last_test_message=$5, updated_at=now()
			WHERE tenant_id=$1 AND provider=$2 AND last_test_at=$3 AND secret_ciphertext IS NOT NULL AND secret_set_at IS NOT DISTINCT FROM $6::timestamptz`,
			tc.TenantID, aiProvider, claim, ok2, msg, keySetAt)
		recorded = uerr == nil && tag.RowsAffected() == 1
		return uerr
	})
	if err != nil {
		if errors.Is(err, errPermissionDenied) {
			respondAuthzError(w, err)
			return
		}
		log.Printf("ai integration test: record: %v", err)
		http.Error(w, "failed to record the test", http.StatusInternalServerError)
		return
	}
	if !recorded {
		http.Error(w, "a chave foi alterada durante o teste; teste novamente", http.StatusConflict)
		return
	}
	res := aiTestResult{At: claim.Format(time.RFC3339), OK: ok2, Message: msg}
	if ok2 {
		res.ModelAvailable = &available
	}
	writeAIJSON(w, http.StatusOK, res)
}

// probe never returns provider text: only fixed, safe messages.
func (h *AIIntegrationHandler) probe(ctx context.Context, key, model string) (ok, modelAvailable bool, message string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, h.geminiBase+"/v1beta/models?pageSize=1000", nil)
	if err != nil {
		return false, false, "não foi possível preparar o teste"
	}
	req.Header.Set("x-goog-api-key", key)
	req.Header.Set("Accept", "application/json")
	res, err := h.client.Do(req)
	if err != nil {
		return false, false, "não foi possível falar com o Google agora"
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == http.StatusOK:
	case res.StatusCode == http.StatusBadRequest, res.StatusCode == http.StatusUnauthorized, res.StatusCode == http.StatusForbidden:
		return false, false, "o Google recusou a chave (inválida, revogada ou sem permissão)"
	case res.StatusCode == http.StatusTooManyRequests:
		return false, false, "limite de uso do Google atingido; tente mais tarde"
	default:
		return false, false, fmt.Sprintf("o Google respondeu com erro %d", res.StatusCode)
	}
	var body struct {
		Models []struct {
			Name string `json:"name"`
		} `json:"models"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(&body); err != nil {
		return true, false, "chave aceita, mas a lista de modelos não pôde ser lida"
	}
	for _, m := range body.Models {
		if m.Name == "models/"+model {
			return true, true, "chave válida e modelo disponível"
		}
	}
	return true, false, "chave válida, mas o modelo informado não está disponível para ela"
}

func (h *AIIntegrationHandler) record(r *http.Request, tc *tenancydomain.TenantContext, prev, next aiState, keyChanged, consent, audioConsent bool) {
	if h.audit == nil {
		return
	}
	ev, err := auditdomain.NewAuditEvent(tc.TenantID, tc.ActorID, auditdomain.ActionTenantAIIntegration, auditdomain.ResourceTenant, tc.TenantID, auditdomain.OutcomeSuccess, uuid.Nil)
	if err != nil {
		return
	}
	// Flags and values only; the key itself is never an argument here.
	ev.SetMetadata("provider", aiProvider)
	ev.SetMetadata("enabled_from", prev.Enabled)
	ev.SetMetadata("enabled_to", next.Enabled)
	ev.SetMetadata("model_from", prev.Model)
	ev.SetMetadata("model_to", next.Model)
	ev.SetMetadata("budget_from", prev.BudgetUSD)
	ev.SetMetadata("budget_to", next.BudgetUSD)
	ev.SetMetadata("key_changed", keyChanged)
	ev.SetMetadata("key_configured", next.KeySet)
	ev.SetMetadata("consent_recorded", consent)
	ev.SetMetadata("group_media_enabled_from", prev.GroupMediaEnabled)
	ev.SetMetadata("group_media_enabled_to", next.GroupMediaEnabled)
	ev.SetMetadata("audio_enabled_from", prev.AudioEnabled)
	ev.SetMetadata("audio_enabled_to", next.AudioEnabled)
	if audioConsent {
		ev.SetMetadata("audio_consent_version", AIAudioConsentVersion)
	}
	if consent {
		ev.SetMetadata("consent_version", AIConsentVersion)
	}
	_ = h.audit.Store(r.Context(), ev)
}
