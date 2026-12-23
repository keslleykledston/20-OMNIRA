package application

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/messages/ports"
)

type emptyAttachmentStore struct{ ports.AttachmentStore }

func (emptyAttachmentStore) AttachmentUsage(context.Context, uuid.UUID, uuid.UUID) (ports.AttachmentUsage, error) {
	return ports.AttachmentUsage{}, nil
}

// stuckScanner never answers by itself, like clamd on a machine out of memory.
type stuckScanner struct{}

func (stuckScanner) Scan(ctx context.Context, _ []byte) (ports.VirusVerdict, error) {
	<-ctx.Done()
	return ports.VirusVerdict{}, ctx.Err()
}

func TestAStuckAntivirusIsAnsweredBeforeTheServerCutsTheRequest(t *testing.T) {
	if UploadScanTimeout >= 15*time.Second {
		t.Fatalf("UploadScanTimeout = %v: the API server's 15 s WriteTimeout would drop the answer", UploadScanTimeout)
	}
	a := NewAttachments(nil, emptyAttachmentStore{}, nil, stuckScanner{})
	a.scanTimeout = 20 * time.Millisecond
	target := &AttachmentTarget{TenantID: uuid.New(), ActorID: uuid.New(), Provider: "waha"}
	_, err := a.ingest(context.Background(), target, uuid.New(), "boleto.pdf", "application/pdf", []byte("%PDF-1.4\n%%EOF"))
	if !errors.Is(err, ErrScannerUnavailable) {
		t.Fatalf("got %v, want ErrScannerUnavailable (nothing stored)", err)
	}
}
