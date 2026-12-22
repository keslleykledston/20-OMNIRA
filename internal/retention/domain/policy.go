// Package domain (retention) is the per-tenant retention policy: how long each KIND of data is meant to be kept, a simulation that reports what is past it (and deletes
// nothing), legal holds that protect records, and the erasure of the assistant's own derived memory. Values are product defaults pending approval of the privacy
// policy and the applicable contracts; implementing this does not make a tenant compliant with the LGPD.
package domain

import (
	"fmt"
	"time"
)

// Policy is the retention of each kind of data. Days are counted from the record's own date (messages: when received; assistant sessions: last activity).
type Policy struct {
	MessagesDays int `json:"messages_days"` // original operational history (conversation messages)
	MediaDays    int `json:"media_days"`    // original media files
	// MediaDaysExplicit: an administrator SAVED media_days on purpose. Only then does the media sweep follow it (when the server key is on); otherwise the stored value
	// is just the displayed product default and the sweep keeps the legacy window (owner decision: existing installations keep 60 days; 180 only by explicit setting).
	MediaDaysExplicit  bool `json:"media_days_explicit"`
	CopilotPrivateDays int  `json:"copilot_private_days"` // the agent's private conversations with the Copilot
	SummariesDays      int  `json:"summaries_days"`       // operational summaries
	MediaAnalysisDays  int  `json:"media_analysis_days"`  // transcripts and analyses of media (derived by AI)
	AICacheHours       int  `json:"ai_cache_hours"`       // temporary AI cache (no such store exists yet: the value is reserved)
	AuditDays          int  `json:"audit_days"`           // audit trail
	EnforcementEnabled bool `json:"enforcement_enabled"`  // tenant switch for ERASING derived data; the server has its own switch too
}

// Defaults are the initial product values.
func Defaults() Policy {
	return Policy{MessagesDays: 365, MediaDays: 180, CopilotPrivateDays: 90, SummariesDays: 365, MediaAnalysisDays: 180, AICacheHours: 24, AuditDays: 365}
}

type bound struct {
	name     string
	v        int
	min, max int
}

// Validate mirrors the table's CHECKs so a bad value is a 422, not a database error.
func (p Policy) Validate() error {
	for _, b := range []bound{
		{"messages_days", p.MessagesDays, 30, 3650}, {"media_days", p.MediaDays, 7, 3650}, {"copilot_private_days", p.CopilotPrivateDays, 7, 3650},
		{"summaries_days", p.SummariesDays, 30, 3650}, {"media_analysis_days", p.MediaAnalysisDays, 7, 3650}, {"ai_cache_hours", p.AICacheHours, 1, 720},
		{"audit_days", p.AuditDays, 90, 3650},
	} {
		if b.v < b.min || b.v > b.max {
			return fmt.Errorf("%s must be between %d and %d", b.name, b.min, b.max)
		}
	}
	return nil
}

// Cutoffs are the instants before which a record is past its retention.
type Cutoffs struct {
	Messages, Media, Copilot, Summaries, Analysis, Audit time.Time
	MediaOwn                                             bool // Media is the organization's own saved period (see EffectiveAudio)
}

func (p Policy) Cutoffs(now time.Time) Cutoffs {
	d := func(days int) time.Time { return now.Add(-time.Duration(days) * 24 * time.Hour) }
	return Cutoffs{Messages: d(p.MessagesDays), Media: d(p.MediaDays), Copilot: d(p.CopilotPrivateDays), Summaries: d(p.SummariesDays), Analysis: d(p.MediaAnalysisDays), Audit: d(p.AuditDays)}
}

// Mode says what OMNIRA does with a category past its retention.
type Mode string

const (
	ModeReportOnly Mode = "report_only" // counted and reported; nothing is erased by this feature
	ModeErasable   Mode = "erasable"    // derived data this feature may erase (two switches + an explicit request)
	ModeExternal   Mode = "external"    // not OMNIRA's to erase: the CRM's own policy applies and nothing is propagated
	// ModeAutomaticSweep: a sweep that was already running erases these files on its own schedule (no administrator action). Which window it uses is stated in the note.
	ModeAutomaticSweep Mode = "automatic_sweep"
)

// Category describes one kind of data for the administrator's screen and the documentation.
type Category struct {
	Key   string `json:"key"`
	Class string `json:"class"` // operational_history | private_assistant_memory | ai_derived | cache | media | audit | external
	Label string `json:"label"`
	Mode  Mode   `json:"mode"`
	Note  string `json:"note"`
}

// Categories is the fixed classification (the order of the screen).
func Categories() []Category {
	return []Category{
		{"messages", "operational_history", "Mensagens originais", ModeReportOnly, "Histórico operacional do atendimento. Só relatório: apagar histórico depende de aprovação jurídica."},
		MediaFilesCategory(false, LegacyMediaDays, Defaults()),
		{"copilot_private", "private_assistant_memory", "Conversas privadas com o Copilot", ModeErasable, "Memória privada do agente (derivada). Pode ser apagada com os dois interruptores ligados; some também quando o acesso do autor é revogado."},
		{"summaries", "ai_derived", "Resumos operacionais", ModeReportOnly, "Derivados de IA do histórico; só relatório."},
		{"media_analysis", "ai_derived", "Transcrições e análises de mídia", ModeReportOnly, "Derivados de IA; só relatório."},
		{"ai_cache", "cache", "Cache temporário de IA", ModeReportOnly, "Não existe armazenamento de cache de IA hoje; o valor fica reservado."},
		{"audit", "audit", "Auditoria", ModeReportOnly, "Nunca apagada por este recurso: é a evidência do que os demais fizeram."},
		{"crm_external", "external", "Registros externos no CRM", ModeExternal, "Política do próprio CRM; nada é propagado nem apagado lá."},
	}
}

// Where the media sweep's window comes from (MediaSweep.Source).
const (
	MediaSourceLegacy = "legacy_60d" // the fixed server window that existed before the policy
	MediaSourcePolicy = "policy"     // the organization's explicitly saved media_days
)

// Why the media sweep uses that source (MediaSweep.Why).
const (
	MediaWhyServerSwitchOff = "server_switch_off"      // OMNIRA_RETENTION_MEDIA_FROM_POLICY is off: nobody follows the policy
	MediaWhyNotExplicit     = "no_explicit_media_days" // the key is on, but this organization never set a media period
	MediaWhyExplicit        = "explicit_policy"
)

// EffectiveMedia is THE rule for the window the media file sweeps apply to one organization: the policy's media_days only when the server key is on AND the
// organization saved a media period explicitly; otherwise the legacy window. The report/simulation and the screen use this; the SQL function
// retention_media_cutoff (migration 242) implements the same rule for the sweeps, and a Postgres test keeps the two equal.
func EffectiveMedia(fromPolicy bool, p Policy, legacyDays int) (days int, source, why string) {
	switch {
	case !fromPolicy:
		return legacyDays, MediaSourceLegacy, MediaWhyServerSwitchOff
	case !p.MediaDaysExplicit:
		return legacyDays, MediaSourceLegacy, MediaWhyNotExplicit
	default:
		return p.MediaDays, MediaSourcePolicy, MediaWhyExplicit
	}
}

// LegacyMediaDays is the fixed window the media file sweeps used before they could read this policy.
const LegacyMediaDays = 60

const (
	// AudioMinDays: how long a cleared audio is kept when the organization has no media period of its own (ADR-0016, amendment of 2026-12-22).
	AudioMinDays = 120
	// AudioUntranscribedExtraDays: an audio without a finished transcript is the only record of what was said, so it waits this much longer, then goes anyway.
	AudioUntranscribedExtraDays = 60
)

// EffectiveAudio is the window of an audio file with and without a transcript, given what EffectiveMedia answered. The SQL function
// retention_audio_window (migration 250) is the same rule for the sweeps, and a Postgres test keeps the two equal.
func EffectiveAudio(mediaDays int, source string) (transcribed, untranscribed int) {
	if source != MediaSourcePolicy {
		mediaDays = max(mediaDays, AudioMinDays)
	}
	return mediaDays, mediaDays + AudioUntranscribedExtraDays
}

// MediaFilesCategory describes the media files honestly: a sweep that erases them automatically already exists, so this is neither "report only" nor an
// administrator's erasure. The note says which window that sweep really uses for THIS organization (see EffectiveMedia).
func MediaFilesCategory(fromPolicy bool, legacyDays int, p Policy) Category {
	days, source, why := EffectiveMedia(fromPolicy, p, legacyDays)
	var note string
	switch {
	case source == MediaSourcePolicy:
		note = fmt.Sprintf("A varredura automática de arquivos de mídia segue o prazo definido por esta organização (%d dias); o texto extraído permanece. Retenção legal protege os arquivos.", days)
	case why == MediaWhyNotExplicit:
		note = fmt.Sprintf("A varredura automática de arquivos de mídia usa o prazo padrão de %d dias: esta organização ainda não definiu um prazo próprio de mídia. O texto extraído permanece. Retenção legal protege os arquivos.", days)
	default:
		note = fmt.Sprintf("Uma varredura automática de arquivos de mídia já existe e apaga os arquivos (o texto extraído permanece). Hoje ela usa a janela fixa de %d dias do servidor e AINDA NÃO segue o prazo da política (o servidor não ligou OMNIRA_RETENTION_MEDIA_FROM_POLICY). Retenção legal protege os arquivos nos dois casos.", days)
	}
	transcribed, untranscribed := EffectiveAudio(days, source)
	note += fmt.Sprintf(" Áudios ficam %d dias, ou %d enquanto não houver transcrição.", transcribed, untranscribed)
	return Category{"media_files", "media", "Mídias originais", ModeAutomaticSweep, note}
}
