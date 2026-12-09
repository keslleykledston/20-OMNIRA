// Package ports declares what the media pipeline needs from the outside world (ADR-0016): the repository
// of media rows, the byte store, the provider the files come from and the antivirus.
package ports

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
)

// Status mirrors message_media.status.
type Status string

const (
	StatusPending     Status = "pending"
	StatusQuarantined Status = "quarantined"
	StatusClean       Status = "clean"
	StatusInfected    Status = "infected"
	StatusRejected    Status = "rejected"
	StatusSourceGone  Status = "source_gone"
	StatusFailed      Status = "failed"
)

// Work is one claimed row. MediaRef is provider-internal and never leaves the worker.
type Work struct {
	ID           uuid.UUID
	TenantID     uuid.UUID
	MessageID    uuid.UUID
	Status       Status
	Attempts     int
	MediaRef     string
	DeclaredMime string
	// ConnectionID is the channel connection the message came in on: it tells which provider (and which credential)
	// the file must be fetched with.
	ConnectionID uuid.UUID
	CreatedAt    time.Time
}

// Quarantined describes a fetched, type-checked file waiting for the antivirus.
type Quarantined struct {
	Kind      string
	Mime      string
	SizeBytes int64
	SHA256    string
}

// Repository persists the state machine. Every verdict is written by the worker's system session; the
// HTTP layer only reads.
type Repository interface {
	// Claim leases up to limit due rows (pending or quarantined) so no other worker takes them for lease.
	Claim(ctx context.Context, limit int, lease time.Duration) ([]Work, error)
	MarkQuarantined(ctx context.Context, w Work, q Quarantined) error
	MarkClean(ctx context.Context, w Work) error
	// MarkTerminal records infected / rejected / source_gone / failed together with its audit event.
	MarkTerminal(ctx context.Context, w Work, status Status, reason string) error
	// Retry gives the row back to the queue after delay without changing its status.
	Retry(ctx context.Context, w Work, delay time.Duration, reason string) error
	// ExpiredFiles returns rows whose file is older than the retention window and not yet purged.
	ExpiredFiles(ctx context.Context, olderThan time.Time, limit int) ([]Work, error)
	// PurgeFile erases ONE file under the per-tenant retention lock, the same lock that creating a legal hold (and changing the policy) takes: inside it the row
	// is re-checked against the SAME eligibility ExpiredFiles used (window, not purged, no hold), then remove() runs and the row is marked, all in one
	// transaction. A hold that landed after the candidate list was read is therefore seen (purged=false, remove not called); a hold that lands after
	// the commit finds the file already erased. If remove fails nothing is marked and the file is retried at the next sweep.
	PurgeFile(ctx context.Context, w Work, olderThan time.Time, remove func() error) (purged bool, err error)
}

// TenantGate is an OPTIONAL capability of a repository (ADR-0038): run something for a company ONLY while it is active, and keep
// it active until the something is done. WhileActive takes a share lock on the company's row for the whole call, so the UPDATE
// that suspends the company waits for the operation in progress and no operation starts after the suspension is visible: that is
// what lets a processor wrap EVERYTHING that acts in the company's name (fetching a file, scanning it, calling an AI provider,
// transcribing, and writing the result, in every branch) in one call. ran=false means the company is suspended (or does not
// exist) and fn did not run; the claimed row is left as it is (its lease expires and it is claimed again once the company is
// active). A repository without the capability (a test fake) is treated as "always active".
type TenantGate interface {
	WhileActive(ctx context.Context, tenant uuid.UUID, fn func(ctx context.Context) error) (ran bool, err error)
}

// Store keeps the bytes. Quarantined files are never readable by the API; only Promote moves a file to the
// area the API serves from.
type Store interface {
	PutQuarantine(w Work, data []byte) error
	GetQuarantine(w Work) ([]byte, error)
	Promote(w Work) error
	// Remove deletes the file wherever it is (quarantine or clean). A missing file is not an error.
	Remove(w Work) error
}

// Fetcher downloads the file from the provider.
type Fetcher interface {
	Fetch(ctx context.Context, mediaRef string) (data []byte, declaredMime string, err error)
}

// WorkFetcher is a Fetcher that needs the whole claimed row (the connection) to pick the provider and credential.
type WorkFetcher interface {
	FetchWork(ctx context.Context, w Work) (data []byte, declaredMime string, err error)
}

// ErrSourceGone means the provider no longer has the file (permanent for the purposes of capture).
var ErrSourceGone = errors.New("media source gone")

// Verdict is the antivirus answer.
type Verdict struct {
	Infected  bool
	Signature string
}

// Scanner is the antivirus. Any error means "not scanned": the caller must treat the file as unsafe.
type Scanner interface {
	Scan(ctx context.Context, data []byte) (Verdict, error)
}

// ErrMediaNotFound means the message has no media row (or belongs to another tenant: RLS hides it).
var ErrMediaNotFound = errors.New("media not found")

// ServedMedia is what the HTTP layer needs to answer a download. File is non-nil only for a cleared file.
type ServedMedia struct {
	// ID is the media row the file belongs to (message_media or message_outbound_media). A caller that authorized ONE media id checks it, because a
	// message can carry a row in each table.
	ID     uuid.UUID
	Status string
	Mime   string
	Size   int64
	// SHA256 identifies the content; the file never changes once cleared, so it doubles as the ETag.
	SHA256 string
	File   ReadSeekCloser
}

// ReadSeekCloser lets the HTTP layer honour Range requests (audio seeking).
type ReadSeekCloser interface {
	Read(p []byte) (int, error)
	Seek(offset int64, whence int) (int64, error)
	Close() error
}

// MediaReader is the API-side view: it reads under the caller's tenant session (RLS) and only ever opens
// files from the clean area.
type MediaReader interface {
	Open(ctx context.Context, tenantID, messageID uuid.UUID) (*ServedMedia, error)
}
