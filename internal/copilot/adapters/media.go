package adapters

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/omnira/omnira/internal/copilot/application"
	mediaports "github.com/omnira/omnira/internal/media/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// shownMIMEs: what the assistant may show to a model, by kind. Independent of the provider's own list (the Gemini adapter enforces that one again): the product
// decides what leaves the process, the provider only decides what it can read.
var shownMIMEs = map[string]string{
	"image/jpeg": "image", "image/png": "image", "image/webp": "image", "application/pdf": "pdf",
	"audio/wav": "audio", "audio/mpeg": "audio", "audio/ogg": "audio", "audio/flac": "audio", "audio/aac": "audio", "audio/mp4": "audio",
	"video/mp4": "video", "video/webm": "video", "video/quicktime": "video",
}

// sniffAgrees compares the type recorded when the file was cleared with what the bytes look like NOW. Go's sniffer does not know every audio/video container, so
// "octet-stream" is tolerated only for the ones it cannot see; a recorded image that sniffs as text, or any other disagreement, is refused.
func sniffAgrees(recorded string, head []byte) bool {
	got := strings.ToLower(http.DetectContentType(head))
	if i := strings.Index(got, ";"); i >= 0 {
		got = strings.TrimSpace(got[:i])
	}
	if got == recorded {
		return true
	}
	switch recorded {
	case "audio/wav":
		return got == "audio/wave" || got == "audio/x-wav"
	case "audio/ogg":
		return got == "application/ogg"
	case "audio/flac", "audio/aac", "audio/mp4", "video/quicktime", "video/mp4":
		return got == "application/octet-stream" || got == recorded
	case "audio/mpeg":
		return got == "audio/mpeg" || got == "application/octet-stream"
	}
	return false
}

// MediaContent implements application.Backend. It authorizes in layers and refuses with a closed reason at the first one that fails:
// permission (a delegate needs media.read as well as copilot.use), the message must belong to THIS conversation (RLS decides what exists), the file must be
// cleared (never a quarantined, infected, pending or purged one), a type the product shows, a recorded size under the ceiling BEFORE reading, then the bytes are
// read once (bounded), their digest and their real type are checked against what was recorded.
func (b *Backend) MediaContent(ctx context.Context, env application.Env, messageID uuid.UUID, maxBytes int64) (*application.MediaBlob, error) {
	if b.media == nil {
		return nil, &application.MediaRefusal{Reason: "not_available"}
	}
	var out *application.MediaBlob
	var refusal *application.MediaRefusal
	err := b.as(ctx, env, func(ctx context.Context, q platformdb.Querier) error {
		if tc, _ := tenancydomain.FromContext(ctx); tc != nil && tc.Source == tenancydomain.AccessSourceHubServe {
			ok, err := tenancyadapters.ActorHasPermission(ctx, q, env.TenantID, env.UserID, "media.read")
			if err != nil {
				return err
			}
			if !ok {
				refusal = &application.MediaRefusal{Reason: "not_permitted"}
				return nil
			}
		}
		var one bool
		if err := q.QueryRow(ctx, `SELECT true FROM messages WHERE tenant_id=$1 AND conversation_id=$2 AND id=$3`, env.TenantID, env.ConversationID, messageID).Scan(&one); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				refusal = &application.MediaRefusal{Reason: "not_found"}
				return nil
			}
			return err
		}
		served, err := b.media.Open(ctx, env.TenantID, messageID)
		if errors.Is(err, mediaports.ErrMediaNotFound) {
			refusal = &application.MediaRefusal{Reason: "not_found"}
			return nil
		}
		if err != nil {
			return err
		}
		if served.File != nil {
			defer served.File.Close()
		}
		switch {
		case served.Status == "purged" || served.Status == string(mediaports.StatusSourceGone):
			refusal = &application.MediaRefusal{Reason: "purged"}
			return nil
		case served.Status != string(mediaports.StatusClean) || served.File == nil:
			refusal = &application.MediaRefusal{Reason: "not_clean"}
			return nil
		}
		mime := strings.ToLower(strings.TrimSpace(served.Mime))
		kind, ok := shownMIMEs[mime]
		if !ok {
			refusal = &application.MediaRefusal{Reason: "unsupported_type"}
			return nil
		}
		limit := application.MediaCap(kind)
		if maxBytes > 0 && maxBytes < limit {
			limit = maxBytes
		}
		if served.Size <= 0 {
			refusal = &application.MediaRefusal{Reason: "empty"}
			return nil
		}
		if served.Size > limit {
			refusal = &application.MediaRefusal{Reason: "too_large"}
			return nil
		}
		data, err := io.ReadAll(io.LimitReader(served.File, limit+1))
		if err != nil {
			return err
		}
		if int64(len(data)) > limit {
			refusal = &application.MediaRefusal{Reason: "too_large"}
			return nil
		}
		if int64(len(data)) != served.Size {
			refusal = &application.MediaRefusal{Reason: "integrity_mismatch"}
			return nil
		}
		if sum := sha256.Sum256(data); served.SHA256 != "" && !strings.EqualFold(hex.EncodeToString(sum[:]), served.SHA256) {
			refusal = &application.MediaRefusal{Reason: "integrity_mismatch"}
			return nil
		}
		if !sniffAgrees(mime, data[:min(len(data), 512)]) {
			refusal = &application.MediaRefusal{Reason: "type_mismatch"}
			return nil
		}
		out = &application.MediaBlob{MessageID: messageID, Kind: kind, MIME: mime, Data: bytes.Clone(data)}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if refusal != nil {
		return nil, refusal
	}
	return out, nil
}

func capFor(kind string) int64 { return application.MediaCap(kind) }
