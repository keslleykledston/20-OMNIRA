package application

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/omnira/omnira/internal/media/domain"
	"github.com/omnira/omnira/internal/media/ports"
)

// ExternalTranscriptionProcessor transcribes audio with the tenant's own Gemini key (ADR-0016, emenda de 2026-12-22). It fills the same
// transcript row the local engine does; what is different is that the audio leaves the server, so it follows the gates of
// VisionProcessor, plus one: the tenant must have accepted sending AUDIO, a consent of its own. An audio that no longer qualifies
// goes back to the queue untouched, for the local engine.
type ExternalTranscriptionProcessor struct {
	repo    ports.AnalysisRepository
	queue   ports.ExternalTranscriptRepository
	files   ports.CleanFiles
	tenants ports.TenantAIResolver
	engine  ports.AudioTranscriber
	ledger  ports.UsageLedger
	metrics Metrics
	now     func() time.Time

	MaxAttempts int
}

func NewExternalTranscriptionProcessor(repo ports.AnalysisRepository, queue ports.ExternalTranscriptRepository, files ports.CleanFiles, tenants ports.TenantAIResolver,
	engine ports.AudioTranscriber, ledger ports.UsageLedger, m Metrics) (*ExternalTranscriptionProcessor, error) {
	if repo == nil || queue == nil || files == nil || tenants == nil || engine == nil || ledger == nil {
		return nil, errors.New("external transcription: repository, queue, files, tenant resolver, engine and usage ledger are required")
	}
	if m == nil {
		m = noMetrics{}
	}
	return &ExternalTranscriptionProcessor{repo: repo, queue: queue, files: files, tenants: tenants, engine: engine, ledger: ledger, metrics: m, now: time.Now, MaxAttempts: 8}, nil
}

func (p *ExternalTranscriptionProcessor) Run(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if n, err := p.ProcessOnce(ctx); err != nil {
				log.Printf("external transcription: claim failed: %v", err)
			} else if n > 0 {
				log.Printf("external transcription: processed %d item(s)", n)
			}
		}
	}
}

// ProcessOnce claims one job (serial on purpose: cost and rate) and handles it. The lease outlives the longest call.
func (p *ExternalTranscriptionProcessor) ProcessOnce(ctx context.Context) (int, error) {
	items, err := p.queue.ClaimExternalTranscripts(ctx, 1, 6*time.Minute)
	if err != nil {
		return 0, err
	}
	for _, w := range items {
		p.handle(ctx, w)
	}
	return len(items), nil
}

func (p *ExternalTranscriptionProcessor) handle(ctx context.Context, w ports.AnalysisWork) {
	defer func() { // outside the gate nothing is written (the job is retried when its lease ends)
		if r := recover(); r != nil {
			log.Printf("external transcription: panic outside the company gate on %s: %v", w.ID, r)
		}
	}()
	// ADR-0038: nothing leaves the server for a suspended company, and the suspension waits for the call in progress
	if !whileServing(ctx, p.repo, w.TenantID, func(ctx context.Context) {
		defer func() { // recovered INSIDE the gate, so the failure is written while the company is still held active
			if r := recover(); r != nil {
				log.Printf("external transcription: panic on %s: %v", w.ID, r)
				_ = p.repo.FailAnalysis(ctx, w, "internal_error")
			}
		}()
		p.process(ctx, w)
	}) {
		p.metrics.Inc("transcribe_external", "company_suspended")
	}
}

func (p *ExternalTranscriptionProcessor) process(ctx context.Context, w ports.AnalysisWork) {
	// 1. the tenant must still accept sending audio (it may have switched it off since the job was claimed)
	cfg, err := p.tenants.Resolve(ctx, w.TenantID)
	if err != nil {
		p.retry(ctx, w, "config_unavailable")
		return
	}
	if cfg == nil || !cfg.AudioEnabled {
		p.metrics.Inc("transcribe_external", "not_enabled")
		p.retry(ctx, w, "ai_not_enabled")
		return
	}
	// 2. only what the provider accepts leaves the server
	if domain.ExternalAudioMime(w.Mime) == "" {
		p.skip(ctx, w, "mime_not_allowed")
		return
	}
	data, err := p.files.ReadClean(w.TenantID, w.MediaID, domain.MaxBytes)
	if err != nil {
		p.metrics.Inc("transcribe_external", "file_missing")
		_ = p.repo.FailAnalysis(ctx, w, "file_missing")
		return
	}
	if len(data) > domain.MaxExternalMediaBytes {
		p.skip(ctx, w, "too_large")
		return
	}
	// 3. the budget, against the worst case of THIS audio
	spent, err := p.ledger.SpentThisMonth(ctx, w.TenantID, p.now())
	if err != nil {
		p.retry(ctx, w, "ledger_unavailable")
		return
	}
	if spent+domain.WorstCaseAudioCostUSD(cfg.Model, len(data), domain.MaxTranscriptTokens) > cfg.BudgetUSD {
		p.skip(ctx, w, "budget_exceeded")
		return
	}
	a, usage, err := p.engine.TranscribeAudio(ctx, cfg.APIKey, cfg.Model, data, w.Mime)
	record := ports.UsageRecord{TenantID: w.TenantID, Provider: "gemini", Model: cfg.Model, Task: w.Kind, InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens,
		CostUSD: domain.EstimateAudioCostUSD(cfg.Model, usage.InputTokens, usage.OutputTokens), Ref: w.ID}
	switch {
	case errors.Is(err, ports.ErrNoSpeech):
		record.Success = true
		p.account(ctx, record)
		p.empty(ctx, w)
	case errors.Is(err, ports.ErrNothingReadable):
		// no answer is not silence: saying "no speech" would tell the operator the customer said nothing
		record.Reason = "no_answer"
		p.account(ctx, record)
		p.metrics.Inc("transcribe_external", "no_answer")
		_ = p.repo.FailAnalysis(ctx, w, "provider_no_answer")
	case errors.Is(err, ports.ErrProviderRejected):
		record.Reason = "rejected"
		p.account(ctx, record)
		p.metrics.Inc("transcribe_external", "rejected")
		_ = p.repo.FailAnalysis(ctx, w, "provider_rejected")
	case err != nil:
		record.Reason = "transient"
		p.account(ctx, record)
		p.metrics.Inc("transcribe_external", "provider_error")
		p.retry(ctx, w, "provider_unavailable")
	default:
		record.Success = true
		p.account(ctx, record)
		a.Text = domain.SanitizeDerivedText(a.Text)
		if a.Text == "" {
			p.empty(ctx, w)
			return
		}
		a.Suspicious = a.Suspicious || domain.LooksLikeInstruction(a.Text)
		if e := p.repo.SaveAnalysis(ctx, w, a); e != nil {
			log.Printf("external transcription: cannot save %s: %v", w.ID, e)
			return
		}
		p.metrics.Inc("transcribe_external", "done")
		if a.Suspicious {
			p.metrics.Inc("transcribe_external", "suspicious")
		}
	}
}

func (p *ExternalTranscriptionProcessor) empty(ctx context.Context, w ports.AnalysisWork) {
	p.metrics.Inc("transcribe_external", "empty")
	if err := p.repo.SaveAnalysisEmpty(ctx, w, "no_speech"); err != nil {
		log.Printf("external transcription: cannot record empty for %s: %v", w.ID, err)
	}
}

func (p *ExternalTranscriptionProcessor) skip(ctx context.Context, w ports.AnalysisWork, reason string) {
	p.metrics.Inc("transcribe_external", reason)
	if err := p.queue.SkipAnalysis(ctx, w, reason); err != nil {
		log.Printf("external transcription: cannot record skip for %s: %v", w.ID, err)
	}
}

func (p *ExternalTranscriptionProcessor) account(ctx context.Context, u ports.UsageRecord) {
	if err := p.ledger.Record(ctx, u); err != nil {
		log.Printf("external transcription: cannot record usage for %s: %v", u.Ref, err)
	}
}

func (p *ExternalTranscriptionProcessor) retry(ctx context.Context, w ports.AnalysisWork, reason string) {
	if w.Attempts >= p.MaxAttempts {
		_ = p.repo.FailAnalysis(ctx, w, reason)
		return
	}
	if e := p.repo.RetryAnalysis(ctx, w, backoff(w.Attempts, 30*time.Second, 2*time.Hour), reason); e != nil {
		log.Printf("external transcription: cannot reschedule %s: %v", w.ID, e)
	}
}
