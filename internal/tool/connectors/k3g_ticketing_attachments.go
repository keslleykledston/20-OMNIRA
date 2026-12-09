package connectors

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	mediadomain "github.com/omnira/omnira/internal/media/domain"
)

// Limits of the attachment upload. The contract (CRM-TICKET-ANEXOS-API.md) documents only "up to 10 files per request"; the sizes are OMNIRA's own and
// conservative: a file is never bigger than what the media pipeline accepts at all (25 MiB), and one request carries at most 50 MiB.
const (
	K3GAttachmentsPerRequest   = 10
	K3GAttachmentMaxFileBytes  = 25 << 20
	K3GAttachmentMaxRequestMiB = 50
	K3GAttachmentMaxFiles      = 50 // all batches of one call
	k3gAttachmentMaxRequest    = K3GAttachmentMaxRequestMiB << 20
	k3gUploadTimeout           = 3 * time.Minute
)

var (
	k3gFollowupIDPattern = regexp.MustCompile(`^[0-9A-Za-z._-]{1,128}$`)
	k3gFileNamePattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,98}[A-Za-z0-9]$|^[A-Za-z0-9]$`)
)

// exactReader gives exactly want bytes of r: fewer or more is an error, so the length announced in the request is the length sent.
type exactReader struct {
	r    io.ReadCloser
	want int64
	got  int64
}

var errFileSizeChanged = errors.New("file size changed while sending")

func (e *exactReader) Read(p []byte) (int, error) {
	if e.got > e.want {
		return 0, errFileSizeChanged
	}
	// read at most one byte past the end so a longer file is noticed
	if max := e.want - e.got + 1; int64(len(p)) > max {
		p = p[:max]
	}
	n, err := e.r.Read(p)
	e.got += int64(n)
	if e.got > e.want {
		return n, errFileSizeChanged
	}
	if err == io.EOF {
		if e.got != e.want {
			return n, errFileSizeChanged
		}
		return n, io.EOF
	}
	return n, err
}

func (e *exactReader) Close() error { return e.r.Close() }

// k3gAttachmentsResponse is the documented success answer of POST /api/support/tickets/{id}/attachments.
type k3gAttachmentsResponse struct {
	OK          *bool             `json:"ok"`
	Attached    *int              `json:"attached"`
	Failed      *int              `json:"failed"`
	Failures    []json.RawMessage `json:"failures"`
	Attachments []struct {
		ID      json.RawMessage `json:"id"`
		Name    string          `json:"name"`
		EventID json.RawMessage `json:"eventId"`
	} `json:"attachments"`
}

// AddTicketAttachments implements TicketAttachmentUploader on POST /api/support/tickets/{id}/attachments (multipart/form-data: the field followupId and
// the field attachments repeated, one part per file). The followupId is sent BEFORE the files: without it the provider stores a file with eventId null,
// which does not appear on the timeline, and a server that streams parts could already have stored a file when it is still waiting for the id.
//
// Files go in requests of at most 10 files and 50 MiB, all with the SAME followupId. One HTTP attempt per request, never repeated. A request that
// proves nothing (transport error, timeout, 3xx, 429, 5xx, an unreadable 2xx) leaves ITS files uncertain and no later request is made: the provider is not
// answering clearly, so the files not sent yet come back rejected with code NOT_SENT (safe to send again), and the already answered ones keep their result.
// "ok":true or a 200 is NOT proof: a file is confirmed only when the answer lists it with an eventId equal to the followupId; eventId null or another id
// is NOT_ASSOCIATED.
func (c *K3GTicketingConnector) AddTicketAttachments(ctx context.Context, externalTicketID, followupID string, files []TicketFile) (*TicketAttachmentsResult, error) {
	if !k3gTicketIDPattern.MatchString(externalTicketID) {
		return nil, &TicketingError{Code: TicketingValidationError, Message: "externalTicketID is required and must be a plain identifier"}
	}
	if !k3gFollowupIDPattern.MatchString(followupID) {
		return nil, &TicketingError{Code: TicketingValidationError, Message: "followupID is required and must be a plain identifier"}
	}
	if len(files) == 0 || len(files) > K3GAttachmentMaxFiles {
		return nil, &TicketingError{Code: TicketingValidationError, Message: fmt.Sprintf("between 1 and %d files are required", K3GAttachmentMaxFiles)}
	}
	seen := map[string]bool{}
	for _, f := range files {
		switch {
		case !k3gFileNamePattern.MatchString(f.Name):
			return nil, &TicketingError{Code: TicketingValidationError, Message: "a file name is not a plain name"}
		case seen[strings.ToLower(f.Name)]:
			return nil, &TicketingError{Code: TicketingValidationError, Message: "two files have the same name"}
		case !mediadomain.AllowedMime(f.MIME):
			return nil, &TicketingError{Code: TicketingValidationError, Message: "a file type is not allowed"}
		case f.Size <= 0 || f.Size > K3GAttachmentMaxFileBytes:
			return nil, &TicketingError{Code: TicketingValidationError, Message: "a file is empty or bigger than the limit"}
		case f.Open == nil:
			return nil, &TicketingError{Code: TicketingValidationError, Message: "a file has no content source"}
		}
		seen[strings.ToLower(f.Name)] = true
	}

	res := &TicketAttachmentsResult{ExternalTicketID: externalTicketID, FollowupID: followupID, Files: make([]TicketFileResult, len(files))}
	for i, f := range files {
		res.Files[i] = TicketFileResult{Name: f.Name, Outcome: TicketFileRejected, FailureCode: "NOT_SENT"}
	}
	stopped := false
	for _, batch := range splitUploadBatches(files) {
		if stopped {
			break // the results stay NOT_SENT
		}
		out := c.uploadBatch(ctx, externalTicketID, followupID, files, batch)
		for k, idx := range batch {
			res.Files[idx] = out[k]
		}
		for _, r := range out {
			if r.Outcome == TicketFileUncertain || (r.Outcome == TicketFileRejected && (r.FailureCode == "UNAUTHORIZED" || r.FailureCode == "TICKET_NOT_FOUND")) {
				stopped = true
			}
		}
	}
	return res, nil
}

// splitUploadBatches groups the indexes of files in order: at most 10 files and 50 MiB each.
func splitUploadBatches(files []TicketFile) [][]int {
	var out [][]int
	var cur []int
	var size int64
	for i, f := range files {
		if len(cur) > 0 && (len(cur) >= K3GAttachmentsPerRequest || size+f.Size > k3gAttachmentMaxRequest) {
			out = append(out, cur)
			cur, size = nil, 0
		}
		cur = append(cur, i)
		size += f.Size
	}
	if len(cur) > 0 {
		out = append(out, cur)
	}
	return out
}

func allFiles(files []TicketFile, batch []int, o TicketFileOutcome, code string) []TicketFileResult {
	out := make([]TicketFileResult, len(batch))
	for k, idx := range batch {
		out[k] = TicketFileResult{Name: files[idx].Name, Outcome: o, FailureCode: code}
	}
	return out
}

// uploadBatch makes ONE request and says what happened to each file of it (same order as batch).
func (c *K3GTicketingConnector) uploadBatch(ctx context.Context, ticketID, followupID string, files []TicketFile, batch []int) []TicketFileResult {
	// open every source first: a file that cannot be read is known before anything leaves
	readers := make([]io.ReadCloser, 0, len(batch))
	closeAll := func() {
		for _, r := range readers {
			_ = r.Close()
		}
	}
	for _, idx := range batch {
		rc, err := files[idx].Open()
		if err != nil || rc == nil {
			closeAll()
			return allFiles(files, batch, TicketFileRejected, "SOURCE_UNAVAILABLE")
		}
		readers = append(readers, &exactReader{r: rc, want: files[idx].Size})
	}

	boundary, err := newMultipartBoundary()
	if err != nil {
		closeAll()
		return allFiles(files, batch, TicketFileRejected, "NOT_SENT")
	}
	var segs []io.Reader
	var total int64
	add := func(b []byte) { segs = append(segs, bytes.NewReader(b)); total += int64(len(b)) }
	add([]byte("--" + boundary + "\r\nContent-Disposition: form-data; name=\"followupId\"\r\n\r\n" + followupID + "\r\n"))
	for k, idx := range batch {
		f := files[idx]
		add([]byte("--" + boundary + "\r\nContent-Disposition: form-data; name=\"attachments\"; filename=\"" + f.Name + "\"\r\nContent-Type: " + f.MIME + "\r\n\r\n"))
		segs = append(segs, readers[k])
		total += f.Size
		add([]byte("\r\n"))
	}
	add([]byte("--" + boundary + "--\r\n"))

	ctx, cancel := context.WithTimeout(ctx, c.uploadTimeoutOrDefault())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/support/tickets/"+url.PathEscape(ticketID)+"/attachments", io.MultiReader(segs...))
	if err != nil {
		closeAll()
		return allFiles(files, batch, TicketFileRejected, "NOT_SENT")
	}
	req.ContentLength = total
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)

	uc := *c.client
	uc.Timeout = c.uploadTimeoutOrDefault() + 5*time.Second
	resp, err := uc.Do(req)
	closeAll()
	if err != nil {
		// the request may have reached the provider whole: nothing here proves the files were not stored
		return allFiles(files, batch, TicketFileUncertain, "TRANSPORT_ERROR")
	}
	defer resp.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	switch {
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		if readErr != nil {
			return allFiles(files, batch, TicketFileUncertain, "UNREADABLE_RESPONSE")
		}
		return interpretAttachmentsResponse(body, followupID, files, batch)
	case resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden:
		return allFiles(files, batch, TicketFileRejected, "UNAUTHORIZED")
	case resp.StatusCode == http.StatusNotFound:
		return allFiles(files, batch, TicketFileRejected, "TICKET_NOT_FOUND")
	case resp.StatusCode == http.StatusRequestEntityTooLarge:
		return allFiles(files, batch, TicketFileRejected, "TOO_LARGE")
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity:
		// the documented answer for a followupId that is not an event of this ticket: the request was refused as a whole
		return allFiles(files, batch, TicketFileRejected, "REQUEST_REFUSED")
	default:
		// 3xx (a redirect is never followed), 429, 5xx, anything else: the provider may have stored them
		return allFiles(files, batch, TicketFileUncertain, "HTTP_"+strconv.Itoa(resp.StatusCode))
	}
}

func (c *K3GTicketingConnector) uploadTimeoutOrDefault() time.Duration {
	if c.uploadTimeout > 0 {
		return c.uploadTimeout
	}
	return k3gUploadTimeout
}

func newMultipartBoundary() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return "omnira" + hex.EncodeToString(b), nil
}

// jsonStringOrEmpty reads a JSON string; null, absent or any other type is "" with isString=false.
func jsonStringOrEmpty(raw json.RawMessage) (string, bool) {
	var s string
	if len(raw) == 0 || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}

// jsonIDText reads an id that may be a string or a number.
func jsonIDText(raw json.RawMessage) string {
	if s, ok := jsonStringOrEmpty(raw); ok {
		return strings.TrimSpace(s)
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// interpretAttachmentsResponse turns a 2xx answer into one result per file, believing only what proves it.
func interpretAttachmentsResponse(body []byte, followupID string, files []TicketFile, batch []int) []TicketFileResult {
	var r k3gAttachmentsResponse
	if err := json.Unmarshal(body, &r); err != nil || r.OK == nil || !*r.OK || r.Attached == nil || r.Failed == nil {
		return allFiles(files, batch, TicketFileUncertain, "UNEXPECTED_RESPONSE")
	}
	if *r.Attached != len(r.Attachments) || *r.Failed != len(r.Failures) || *r.Attached+*r.Failed > len(batch) {
		return allFiles(files, batch, TicketFileUncertain, "INCONSISTENT_RESPONSE")
	}
	byName := map[string]int{} // attachments entry per name; -1 when the name repeats (ambiguous)
	for i, a := range r.Attachments {
		if _, dup := byName[a.Name]; dup {
			byName[a.Name] = -1
			continue
		}
		byName[a.Name] = i
	}
	failedNames := map[string]bool{}
	for _, raw := range r.Failures {
		if n := failureName(raw); n != "" {
			failedNames[n] = true
		}
	}
	sent := map[string]bool{}
	for _, idx := range batch {
		sent[files[idx].Name] = true
	}
	for _, a := range r.Attachments { // an entry for a file we did not send in this request: the answer cannot be trusted
		if !sent[a.Name] {
			return allFiles(files, batch, TicketFileUncertain, "UNEXPECTED_RESPONSE")
		}
	}

	out := make([]TicketFileResult, len(batch))
	unaccounted := 0
	for k, idx := range batch {
		name := files[idx].Name
		out[k] = TicketFileResult{Name: name}
		i, ok := byName[name]
		switch {
		case ok && i >= 0:
			a := r.Attachments[i]
			ev, isStr := jsonStringOrEmpty(a.EventID)
			id := jsonIDText(a.ID)
			switch {
			case isStr && ev == followupID && id != "":
				out[k].Outcome, out[k].ExternalAttachmentID = TicketFileConfirmed, id
			case isStr && ev == followupID: // associated but no id to keep: not trusted as a clean confirmation
				out[k].Outcome, out[k].FailureCode = TicketFileUncertain, "NO_ATTACHMENT_ID"
			case !isStr || ev == "":
				out[k].Outcome, out[k].FailureCode = TicketFileNotAssociated, "EVENT_ID_NULL"
			default:
				out[k].Outcome, out[k].FailureCode = TicketFileNotAssociated, "EVENT_ID_MISMATCH"
			}
		case ok: // repeated name in the answer
			out[k].Outcome, out[k].FailureCode = TicketFileUncertain, "AMBIGUOUS_RESPONSE"
		case failedNames[name]:
			out[k].Outcome, out[k].FailureCode = TicketFileRejected, "ATTACHMENT_FAILED"
		default:
			out[k].Outcome, out[k].FailureCode = TicketFileUncertain, "NOT_IN_RESPONSE"
			unaccounted++
		}
	}
	// failures that carry no file name: when they are exactly the files the answer does not mention, those files failed
	namedFailures := 0
	for _, raw := range r.Failures {
		if sent[failureName(raw)] {
			namedFailures++
		}
	}
	if unaccounted > 0 && len(r.Failures)-namedFailures == unaccounted {
		for k := range out {
			if out[k].Outcome == TicketFileUncertain && out[k].FailureCode == "NOT_IN_RESPONSE" {
				out[k].Outcome, out[k].FailureCode = TicketFileRejected, "ATTACHMENT_FAILED"
			}
		}
	}
	return out
}

// failureName reads the file name out of one entry of "failures" (a string, or an object with name/filename/file/originalName); "" when it has none.
func failureName(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return strings.TrimSpace(s)
	}
	var o map[string]json.RawMessage
	if json.Unmarshal(raw, &o) != nil {
		return ""
	}
	for _, k := range []string{"name", "filename", "file", "originalName"} {
		if v, ok := o[k]; ok {
			if n, isStr := jsonStringOrEmpty(v); isStr && strings.TrimSpace(n) != "" {
				return strings.TrimSpace(n)
			}
		}
	}
	return ""
}

var _ TicketAttachmentUploader = (*K3GTicketingConnector)(nil)
