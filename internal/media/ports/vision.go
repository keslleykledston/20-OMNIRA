package ports

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/aiusage"
)

// VisionInput is one attachment for the external vision model. Data is the CLEARED file (antivirus passed, mime
// verified from the bytes), never anything from quarantine.
type VisionInput struct {
	Data []byte
	Mime string
	Kind string // description (image) | document_text (PDF)
}

// Usage is what the provider reported for one call.
type Usage struct {
	InputTokens  int
	OutputTokens int
}

// VisionAnalyzer reads an image or a PDF with an external model. The text it returns is untrusted data.
type VisionAnalyzer interface {
	Analyze(ctx context.Context, apiKey, model string, in VisionInput) (Analysis, Usage, error)
}

// AudioTranscriber turns speech into text with an external model. ErrNoSpeech means the audio holds none; ErrNothingReadable means
// the provider returned no answer at all (for example it blocked the content). The text it returns is untrusted data.
type AudioTranscriber interface {
	TranscribeAudio(ctx context.Context, apiKey, model string, audio []byte, mime string) (Analysis, Usage, error)
}

var (
	// ErrProviderTransient: timeout, rate limit, 5xx. Worth retrying later.
	ErrProviderTransient = errors.New("vision: provider temporarily unavailable")
	// ErrProviderRejected: the key or request was refused (401/403/400). Retrying cannot help.
	ErrProviderRejected = errors.New("vision: provider rejected the request")
	// ErrNothingReadable: the model found nothing intelligible (or blocked the content). A result, not a failure.
	ErrNothingReadable = errors.New("vision: nothing readable in the attachment")
)

// TenantAI is the tenant's own external-AI configuration (ADR-0016). It exists only when the tenant administrator has
// supplied a key, recorded the consent and switched it on.
type TenantAI struct {
	APIKey    string
	Model     string
	BudgetUSD float64
	// AudioEnabled: the tenant also accepted, separately, that audio is sent. Never implied by the integration being on.
	AudioEnabled bool
}

// TenantAIResolver returns nil when the tenant has not opted in (or the key cannot be read): nothing leaves the server.
type TenantAIResolver interface {
	Resolve(ctx context.Context, tenantID uuid.UUID) (*TenantAI, error)
}

// The usage ledger is shared by every feature that calls a model (ADR-0017 Wave 10): one definition, in internal/aiusage.
type (
	UsageRecord = aiusage.Record
	UsageLedger = aiusage.Ledger
)

// VisionRepository is the part of the analysis storage the vision step adds.
type VisionRepository interface {
	// EnqueueVision creates pending description / document_text jobs for cleared, still-present images and PDFs of
	// tenants that have opted in. It never creates one for a tenant that has not.
	EnqueueVision(ctx context.Context, newerThan time.Time, limit int) (int, error)
	// SkipAnalysis records that the job will not run, with the reason (for example the budget).
	SkipAnalysis(ctx context.Context, w AnalysisWork, reason string) error
}

// ExternalTranscriptRepository is the part of the analysis storage the external transcription step adds.
type ExternalTranscriptRepository interface {
	// ClaimExternalTranscripts leases due transcript jobs of tenants that accepted sending audio out. ClaimAnalysis never returns
	// those jobs, so each audio has exactly one engine.
	ClaimExternalTranscripts(ctx context.Context, limit int, lease time.Duration) ([]AnalysisWork, error)
	SkipAnalysis(ctx context.Context, w AnalysisWork, reason string) error
}
