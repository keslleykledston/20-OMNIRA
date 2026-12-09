package adapters

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	mediadomain "github.com/omnira/omnira/internal/media/domain"
	"github.com/omnira/omnira/internal/messages/application"
	"github.com/omnira/omnira/internal/platform/authn"
)

type attachmentResponse struct {
	ID        uuid.UUID `json:"id"`
	Kind      string    `json:"kind"`
	Mime      string    `json:"mime"`
	SizeBytes int64     `json:"size_bytes"`
	FileName  string    `json:"file_name"`
	ExpiresAt string    `json:"expires_at"`
}

// uploadLimiter caps uploads per operator (a fixed window, in memory): a runaway client cannot fill the disk or keep the antivirus busy.
type uploadLimiter struct {
	mu     sync.Mutex
	max    int
	window time.Duration
	hits   map[uuid.UUID][]time.Time
}

func newUploadLimiter(max int, window time.Duration) *uploadLimiter {
	return &uploadLimiter{max: max, window: window, hits: map[uuid.UUID][]time.Time{}}
}

func (l *uploadLimiter) allow(user uuid.UUID) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	kept := l.hits[user][:0]
	for _, t := range l.hits[user] {
		if now.Sub(t) < l.window {
			kept = append(kept, t)
		}
	}
	if len(kept) >= l.max {
		l.hits[user] = kept
		return false
	}
	l.hits[user] = append(kept, now)
	return true
}

type uploadedFile struct {
	name, mime string
	data       []byte
}

type uploadedFileKey struct{}

// BufferUpload reads the multipart body OUTSIDE the tenant session. The session middleware holds a database connection for as long as the
// handler runs, so reading a slow client's body inside it would let a few slow uploads exhaust the connection pool. Here a slow client
// costs only one of the few upload slots (and a read deadline); the database is touched afterwards, in milliseconds.
// Mount it after authentication and before the tenant session. Only the bytes of the part named "file" are kept (limit 16 MiB), in memory,
// never in a temporary file.
func (h *SendHandler) BufferUpload(next http.Handler) http.Handler {
	return bufferUpload(next, func() bool { return h.att != nil }, func() *uploadLimiter { return h.limiter }, func() chan struct{} { return h.slots }, func(r *http.Request) (uuid.UUID, bool) {
		principal, err := authn.FromContext(r.Context())
		return principal.UserID, err == nil
	}, plainRefusal)
}

// UploadBuffer is BufferUpload for a caller that is not a signed-in person (an external application, ADR-0048): ownerOf names who the rate limit counts, the way
// the person's id does for an operator. It has its own limiter and its own upload slots, so a busy integration cannot starve the operators' composer (nor the reverse).
func UploadBuffer(enabled func() bool, ownerOf func(*http.Request) (uuid.UUID, bool)) func(http.Handler) http.Handler {
	return UploadBufferRefusing(enabled, ownerOf, plainRefusal)
}

// Refusal says how the buffer answers when it stops a request before the handler: the HTTP status, a stable code and a fixed sentence. The workspace answers
// plain text (plainRefusal); an API with its own error document (the external API: RFC 9457 problem+json, ADR-0048) passes its own. retryAfter is the number of
// seconds a client should wait (0 = none to give).
type Refusal func(w http.ResponseWriter, r *http.Request, status int, code, detail string, retryAfter int)

func plainRefusal(w http.ResponseWriter, _ *http.Request, status int, _ string, detail string, retryAfter int) {
	if retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	}
	http.Error(w, detail, status)
}

// UploadBufferRefusing is UploadBuffer with the caller's own way of refusing (same limits, same slots, same statuses).
func UploadBufferRefusing(enabled func() bool, ownerOf func(*http.Request) (uuid.UUID, bool), refuse Refusal) func(http.Handler) http.Handler {
	limiter, slots := newUploadLimiter(20, time.Minute), make(chan struct{}, maxConcurrentUploads)
	return func(next http.Handler) http.Handler {
		return bufferUpload(next, enabled, func() *uploadLimiter { return limiter }, func() chan struct{} { return slots }, ownerOf, refuse)
	}
}

func bufferUpload(next http.Handler, enabled func() bool, limiterOf func() *uploadLimiter, slotsOf func() chan struct{}, ownerOf func(*http.Request) (uuid.UUID, bool), refuse Refusal) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !enabled() {
			refuse(w, r, http.StatusNotImplemented, "media_not_enabled", "outbound media is not enabled", 0)
			return
		}
		owner, ok := ownerOf(r)
		if !ok {
			refuse(w, r, http.StatusUnauthorized, "unauthenticated", "unauthorized", 0)
			return
		}
		if !limiterOf().allow(owner) {
			refuse(w, r, http.StatusTooManyRequests, "upload_rate", "too many uploads, wait a moment", 10)
			return
		}
		slots := slotsOf() // captured: SetUploadSlots must not change the channel this request releases
		select {
		case slots <- struct{}{}:
			defer func() { <-slots }()
		default:
			refuse(w, r, http.StatusServiceUnavailable, "unavailable", "the server is busy with other uploads, try again in a moment", 3)
			return
		}
		rc := http.NewResponseController(w)
		if err := rc.SetReadDeadline(time.Now().Add(uploadReadTimeout)); err != nil {
			log.Printf("messages: upload read deadline not applied (the server's own read timeout governs): %v", err)
		}
		r.Body = http.MaxBytesReader(w, r.Body, mediadomain.MaxOutboundBytes+(1<<20))
		mr, err := r.MultipartReader()
		if err != nil {
			refuse(w, r, http.StatusBadRequest, "invalid_request", "multipart/form-data with a \"file\" part is required", 0)
			return
		}
		var part *multipart.Part
		for {
			p, err := mr.NextPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				refuse(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "invalid or oversized upload", 0)
				return
			}
			if p.FormName() == "file" {
				part = p
				break
			}
			_ = p.Close()
		}
		if part == nil {
			refuse(w, r, http.StatusBadRequest, "invalid_request", "a \"file\" part is required", 0)
			return
		}
		data, err := io.ReadAll(io.LimitReader(part, mediadomain.MaxOutboundBytes+1))
		if err != nil {
			refuse(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "invalid or oversized upload", 0)
			return
		}
		if len(data) > mediadomain.MaxOutboundBytes {
			refuse(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "file too large (limit 16 MiB)", 0)
			return
		}
		_ = rc.SetReadDeadline(time.Time{})
		f := uploadedFile{name: part.FileName(), mime: part.Header.Get("Content-Type"), data: data}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), uploadedFileKey{}, f)))
	})
}

// UploadedFileFromContext returns the file BufferUpload read for this request (name and content type as the client declared them, the bytes already size-limited).
// Other write paths (the Hub's, for an agent) mount BufferUpload in front of their own handler and read the file through here.
func UploadedFileFromContext(ctx context.Context) (name, mime string, data []byte, ok bool) {
	f, found := ctx.Value(uploadedFileKey{}).(uploadedFile)
	if !found {
		return "", "", nil, false
	}
	return f.name, f.mime, f.data, true
}

const uploadReadTimeout = 60 * time.Second

// Upload serves POST /inbox/conversations/{id}/attachments for a body already read by BufferUpload.
func (h *SendHandler) Upload(w http.ResponseWriter, r *http.Request) {
	if h.att == nil {
		http.Error(w, "outbound media is not enabled", http.StatusNotImplemented)
		return
	}
	conversationID, err := uuid.Parse(r.PathValue("conversation_id"))
	if err != nil {
		http.Error(w, "invalid conversation_id", http.StatusBadRequest)
		return
	}
	f, ok := r.Context().Value(uploadedFileKey{}).(uploadedFile)
	if !ok {
		http.Error(w, "a \"file\" part is required", http.StatusBadRequest)
		return
	}
	att, err := h.att.Upload(r.Context(), conversationID, f.name, f.mime, f.data)
	if err != nil {
		if rej := (*application.AttachmentRejected)(nil); errors.As(err, &rej) && rej.Reason == mediadomain.ReasonTooLarge {
			http.Error(w, "file too large (limit 16 MiB)", http.StatusRequestEntityTooLarge)
			return
		}
		fail(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(attachmentResponse{
		ID: att.ID, Kind: att.Kind, Mime: att.Mime, SizeBytes: att.SizeBytes, FileName: att.FileName, ExpiresAt: att.ExpiresAt.UTC().Format(time.RFC3339),
	})
}

// RemoveAttachment serves DELETE /inbox/conversations/{id}/attachments/{attachment_id}: the operator took the file out of the composer.
func (h *SendHandler) RemoveAttachment(w http.ResponseWriter, r *http.Request) {
	if h.att == nil {
		http.Error(w, "outbound media is not enabled", http.StatusNotImplemented)
		return
	}
	conversationID, err := uuid.Parse(r.PathValue("conversation_id"))
	if err != nil {
		http.Error(w, "invalid conversation_id", http.StatusBadRequest)
		return
	}
	attachmentID, err := uuid.Parse(r.PathValue("attachment_id"))
	if err != nil {
		http.Error(w, "invalid attachment_id", http.StatusBadRequest)
		return
	}
	if err := h.att.Remove(r.Context(), conversationID, attachmentID); err != nil {
		fail(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
