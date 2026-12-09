package connectors

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// FIXTURE: every test in this file talks to a local httptest server that imitates the multipart contract the CRM team sent
// (CRM-TICKET-ANEXOS-API.md). Nothing here proves the real CRM, production or homologation, behaves like this.

const fuFollowup = "02e66b20-1f4e-4e47-83f9-b166a59c727d"

// png: the first bytes of a PNG, enough for a body (the connector does not sniff; the media pipeline did that before)
func memFile(name, mimeType string, content string) TicketFile {
	return TicketFile{Name: name, MIME: mimeType, Size: int64(len(content)), Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader(content)), nil }}
}

type gotPart struct {
	field, filename, ctype string
	size                   int
	body                   string
}

type capturedUpload struct {
	path, auth, ctype string
	contentLength     int64
	parts             []gotPart
	bodyBytes         int
}

// readMultipart parses the request the connector sent, keeping the ORDER of the parts.
func readMultipart(t *testing.T, r *http.Request) capturedUpload {
	t.Helper()
	c := capturedUpload{path: r.URL.Path, auth: r.Header.Get("Authorization"), ctype: r.Header.Get("Content-Type"), contentLength: r.ContentLength}
	_, params, err := mime.ParseMediaType(c.ctype)
	if err != nil {
		t.Errorf("content-type %q: %v", c.ctype, err)
		return c
	}
	raw, _ := io.ReadAll(r.Body)
	c.bodyBytes = len(raw)
	mr := multipart.NewReader(bytes.NewReader(raw), params["boundary"])
	for {
		p, err := mr.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Errorf("multipart: %v", err)
			break
		}
		b, _ := io.ReadAll(p)
		gp := gotPart{field: p.FormName(), filename: p.FileName(), ctype: p.Header.Get("Content-Type"), size: len(b)}
		if len(b) < 64 {
			gp.body = string(b)
		}
		c.parts = append(c.parts, gp)
	}
	return c
}

// answerFor builds the documented success answer for the files in the request: eventOf(name) decides each eventId (nil = null).
func answerFor(c capturedUpload, eventOf func(name string) any) string {
	var atts []map[string]any
	for _, p := range c.parts {
		if p.field != "attachments" {
			continue
		}
		atts = append(atts, map[string]any{"id": "att-" + p.filename, "name": p.filename, "mime": p.ctype, "url": "/support/tickets/1/attachments/x", "eventId": eventOf(p.filename)})
	}
	b, _ := json.Marshal(map[string]any{"ok": true, "attached": len(atts), "failed": 0, "failures": []any{}, "attachments": atts, "source": "crm"})
	return string(b)
}

func TestK3GAddTicketAttachmentsSendsFollowupIdFirstThenFiles(t *testing.T) {
	var got capturedUpload
	var method string
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		method = r.Method
		got = readMultipart(t, r)
		_, _ = w.Write([]byte(answerFor(got, func(string) any { return fuFollowup })))
	})
	res, err := conn.AddTicketAttachments(context.Background(), "27470", fuFollowup, []TicketFile{
		memFile("imagem-1.png", "image/png", "PNGDATA1"),
		memFile("audio-2.ogg", "audio/ogg", "OGGDATA22"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if method != http.MethodPost || got.path != "/api/support/tickets/27470/attachments" || got.auth != "Bearer test-token-do-not-log" || !strings.HasPrefix(got.ctype, "multipart/form-data; boundary=") {
		t.Fatalf("request = %s %s auth=%q ct=%q", method, got.path, got.auth, got.ctype)
	}
	if len(got.parts) != 3 || got.parts[0].field != "followupId" || got.parts[0].body != fuFollowup {
		t.Fatalf("followupId must be the first part: %+v", got.parts)
	}
	if got.parts[1].field != "attachments" || got.parts[1].filename != "imagem-1.png" || got.parts[1].ctype != "image/png" || got.parts[1].size != 8 ||
		got.parts[2].field != "attachments" || got.parts[2].filename != "audio-2.ogg" || got.parts[2].ctype != "audio/ogg" || got.parts[2].size != 9 {
		t.Fatalf("file parts = %+v", got.parts[1:])
	}
	if got.contentLength != int64(got.bodyBytes) {
		t.Fatalf("announced length %d, body %d", got.contentLength, got.bodyBytes)
	}
	for i, f := range res.Files {
		if f.Outcome != TicketFileConfirmed || f.ExternalAttachmentID != "att-"+[]string{"imagem-1.png", "audio-2.ogg"}[i] {
			t.Fatalf("file %d = %+v", i, f)
		}
	}
}

func TestK3GAddTicketAttachmentsBatchesOfTenWithTheSameFollowup(t *testing.T) {
	var mu sync.Mutex
	var reqs []capturedUpload
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		c := readMultipart(t, r)
		mu.Lock()
		reqs = append(reqs, c)
		mu.Unlock()
		_, _ = w.Write([]byte(answerFor(c, func(string) any { return fuFollowup })))
	})
	var files []TicketFile
	for i := 0; i < 12; i++ {
		files = append(files, memFile(fmt.Sprintf("arquivo-%02d.png", i), "image/png", "x"))
	}
	res, err := conn.AddTicketAttachments(context.Background(), "9", fuFollowup, files)
	if err != nil {
		t.Fatal(err)
	}
	if len(reqs) != 2 {
		t.Fatalf("requests = %d, want 2", len(reqs))
	}
	if n := len(reqs[0].parts); n != 11 { // followupId + 10 files
		t.Fatalf("first request parts = %d", n)
	}
	if n := len(reqs[1].parts); n != 3 {
		t.Fatalf("second request parts = %d", n)
	}
	for _, r := range reqs {
		if r.parts[0].field != "followupId" || r.parts[0].body != fuFollowup {
			t.Fatalf("every request carries the same followupId first: %+v", r.parts[0])
		}
	}
	if len(res.Files) != 12 {
		t.Fatalf("results = %d", len(res.Files))
	}
	for i, f := range res.Files {
		if f.Outcome != TicketFileConfirmed || f.Name != files[i].Name {
			t.Fatalf("file %d = %+v", i, f)
		}
	}
}

func TestK3GAddTicketAttachmentsOkTrueWithNullEventIdIsNotAssociated(t *testing.T) {
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		c := readMultipart(t, r)
		_, _ = w.Write([]byte(answerFor(c, func(string) any { return nil })))
	})
	res, err := conn.AddTicketAttachments(context.Background(), "9", fuFollowup, []TicketFile{memFile("a.png", "image/png", "x")})
	if err != nil {
		t.Fatal(err)
	}
	if f := res.Files[0]; f.Outcome != TicketFileNotAssociated || f.ExternalAttachmentID != "" || f.FailureCode != "EVENT_ID_NULL" {
		t.Fatalf("file = %+v", f)
	}
}

func TestK3GAddTicketAttachmentsEventIdOfAnotherFollowupIsNotAssociated(t *testing.T) {
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		c := readMultipart(t, r)
		_, _ = w.Write([]byte(answerFor(c, func(string) any { return "11111111-2222-3333-4444-555555555555" })))
	})
	res, _ := conn.AddTicketAttachments(context.Background(), "9", fuFollowup, []TicketFile{memFile("a.png", "image/png", "x")})
	if f := res.Files[0]; f.Outcome != TicketFileNotAssociated || f.FailureCode != "EVENT_ID_MISMATCH" || f.ExternalAttachmentID != "" {
		t.Fatalf("file = %+v", f)
	}
}

func TestK3GAddTicketAttachmentsPartialFailureIsPerFile(t *testing.T) {
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		_ = readMultipart(t, r)
		// two sent: ok.png attached, bad.png failed (named), third sent but not mentioned at all
		_, _ = w.Write([]byte(`{"ok":true,"attached":1,"failed":1,"failures":[{"name":"bad.png","error":"tipo não permitido"}],
			"attachments":[{"id":"7","name":"ok.png","mime":"image/png","eventId":"` + fuFollowup + `"}],"source":"crm"}`))
	})
	res, err := conn.AddTicketAttachments(context.Background(), "9", fuFollowup, []TicketFile{
		memFile("ok.png", "image/png", "x"), memFile("bad.png", "image/png", "y"), memFile("lost.png", "image/png", "z"),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		o TicketFileOutcome
		c string
	}{{TicketFileConfirmed, ""}, {TicketFileRejected, "ATTACHMENT_FAILED"}, {TicketFileUncertain, "NOT_IN_RESPONSE"}}
	for i, w := range want {
		if res.Files[i].Outcome != w.o || res.Files[i].FailureCode != w.c {
			t.Fatalf("file %d = %+v, want %s/%s", i, res.Files[i], w.o, w.c)
		}
	}
	if res.Files[0].ExternalAttachmentID != "7" {
		t.Fatalf("id = %q", res.Files[0].ExternalAttachmentID)
	}
}

func TestK3GAddTicketAttachmentsUnnamedFailuresMatchTheFilesNotMentioned(t *testing.T) {
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		_ = readMultipart(t, r)
		_, _ = w.Write([]byte(`{"ok":true,"attached":1,"failed":1,"failures":[{"error":"x"}],"attachments":[{"id":"7","name":"ok.png","eventId":"` + fuFollowup + `"}]}`))
	})
	res, _ := conn.AddTicketAttachments(context.Background(), "9", fuFollowup, []TicketFile{memFile("ok.png", "image/png", "x"), memFile("bad.png", "image/png", "y")})
	if res.Files[0].Outcome != TicketFileConfirmed || res.Files[1].Outcome != TicketFileRejected {
		t.Fatalf("results = %+v", res.Files)
	}
}

func TestK3GAddTicketAttachmentsDefinitiveRefusals(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
	}{{400, "REQUEST_REFUSED"}, {401, "UNAUTHORIZED"}, {403, "UNAUTHORIZED"}, {404, "TICKET_NOT_FOUND"}, {413, "TOO_LARGE"}, {422, "REQUEST_REFUSED"}} {
		t.Run(fmt.Sprint(tc.status), func(t *testing.T) {
			var calls atomic.Int32
			conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = io.Copy(io.Discard, r.Body)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"error":"followup not found","code":"X"}`))
			})
			var files []TicketFile
			for i := 0; i < 12; i++ { // two batches: a refusal that stops the rest is not retried against the provider
				files = append(files, memFile(fmt.Sprintf("f%02d.png", i), "image/png", "x"))
			}
			res, err := conn.AddTicketAttachments(context.Background(), "9", fuFollowup, files)
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range res.Files[:10] {
				if f.Outcome != TicketFileRejected || f.FailureCode != tc.code {
					t.Fatalf("file = %+v", f)
				}
			}
			if tc.status == 401 || tc.status == 403 || tc.status == 404 {
				if calls.Load() != 1 || res.Files[10].FailureCode != "NOT_SENT" {
					t.Fatalf("calls=%d second batch=%+v", calls.Load(), res.Files[10])
				}
			}
		})
	}
}

func TestK3GAddTicketAttachmentsServerErrorIsUncertainAndStops(t *testing.T) {
	for _, status := range []int{429, 500, 502, 503} {
		var calls atomic.Int32
		conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(status)
		})
		var files []TicketFile
		for i := 0; i < 11; i++ {
			files = append(files, memFile(fmt.Sprintf("f%02d.png", i), "image/png", "x"))
		}
		res, _ := conn.AddTicketAttachments(context.Background(), "9", fuFollowup, files)
		if calls.Load() != 1 {
			t.Fatalf("status %d: %d requests, want exactly 1 (never repeated, the next batch waits)", status, calls.Load())
		}
		for _, f := range res.Files[:10] {
			if f.Outcome != TicketFileUncertain {
				t.Fatalf("status %d: %+v", status, f)
			}
		}
		if f := res.Files[10]; f.Outcome != TicketFileRejected || f.FailureCode != "NOT_SENT" {
			t.Fatalf("status %d: the batch after an uncertain one is not sent: %+v", status, f)
		}
	}
}

func TestK3GAddTicketAttachmentsTimeoutIsUncertain(t *testing.T) {
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		time.Sleep(600 * time.Millisecond)
	})
	conn.uploadTimeout = 150 * time.Millisecond
	res, err := conn.AddTicketAttachments(context.Background(), "9", fuFollowup, []TicketFile{memFile("a.png", "image/png", "x")})
	if err != nil {
		t.Fatal(err)
	}
	if f := res.Files[0]; f.Outcome != TicketFileUncertain || f.FailureCode != "TRANSPORT_ERROR" {
		t.Fatalf("file = %+v", f)
	}
}

func TestK3GAddTicketAttachmentsUnexpectedBodyIsUncertain(t *testing.T) {
	bodies := map[string]string{
		"html":               `<html>502</html>`,
		"ok false":           `{"ok":false,"attached":1,"failed":0,"failures":[],"attachments":[]}`,
		"no counters":        `{"ok":true}`,
		"counter mismatch":   `{"ok":true,"attached":2,"failed":0,"failures":[],"attachments":[{"id":"1","name":"a.png","eventId":"` + fuFollowup + `"}]}`,
		"foreign name":       `{"ok":true,"attached":1,"failed":0,"failures":[],"attachments":[{"id":"1","name":"other.png","eventId":"` + fuFollowup + `"}]}`,
		"empty 200":          ``,
		"attached over sent": `{"ok":true,"attached":2,"failed":0,"failures":[],"attachments":[{"id":"1","name":"a.png","eventId":"x"},{"id":"2","name":"b.png","eventId":"x"}]}`,
	}
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				_, _ = w.Write([]byte(body))
			})
			res, _ := conn.AddTicketAttachments(context.Background(), "9", fuFollowup, []TicketFile{memFile("a.png", "image/png", "x")})
			if f := res.Files[0]; f.Outcome != TicketFileUncertain {
				t.Fatalf("file = %+v", f)
			}
		})
	}
}

func TestK3GAddTicketAttachmentsRedirectIsNotFollowedAndTokenNeverTravels(t *testing.T) {
	var otherSawAuth atomic.Value
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { otherSawAuth.Store(r.Header.Get("Authorization")) }))
	t.Cleanup(other.Close)
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		http.Redirect(w, r, other.URL+"/steal", http.StatusTemporaryRedirect)
	})
	res, _ := conn.AddTicketAttachments(context.Background(), "9", fuFollowup, []TicketFile{memFile("a.png", "image/png", "x")})
	if f := res.Files[0]; f.Outcome != TicketFileUncertain {
		t.Fatalf("file = %+v", f)
	}
	if v := otherSawAuth.Load(); v != nil {
		t.Fatalf("the redirect target was reached with %q", v)
	}
}

func TestK3GAddTicketAttachmentsTokenNeverInTheResult(t *testing.T) {
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		w.WriteHeader(500)
		_, _ = w.Write([]byte(`{"error":"boom test-token-do-not-log Bearer test-token-do-not-log"}`))
	})
	res, err := conn.AddTicketAttachments(context.Background(), "9", fuFollowup, []TicketFile{memFile("a.png", "image/png", "x")})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := json.Marshal(res); strings.Contains(string(b), "test-token-do-not-log") {
		t.Fatalf("token in the result: %s", b)
	}
	// and a transport failure (the server is gone) does not carry it either
	conn2, srv := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {})
	srv.Close()
	res2, _ := conn2.AddTicketAttachments(context.Background(), "9", fuFollowup, []TicketFile{memFile("a.png", "image/png", "x")})
	if b, _ := json.Marshal(res2); strings.Contains(string(b), "test-token-do-not-log") || res2.Files[0].Outcome != TicketFileUncertain {
		t.Fatalf("result: %s", b)
	}
}

func TestK3GAddTicketAttachmentsValidatesBeforeAnyRequest(t *testing.T) {
	var calls atomic.Int32
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	ok := memFile("a.png", "image/png", "x")
	big := ok
	big.Size = K3GAttachmentMaxFileBytes + 1
	empty := memFile("e.png", "image/png", "")
	noOpen := TicketFile{Name: "n.png", MIME: "image/png", Size: 1}
	cases := map[string]struct {
		ticket, followup string
		files            []TicketFile
	}{
		"no files":          {"9", fuFollowup, nil},
		"ticket escape":     {"9/../1", fuFollowup, []TicketFile{ok}},
		"no followup":       {"9", "", []TicketFile{ok}},
		"followup injected": {"9", "x\r\n--y", []TicketFile{ok}},
		"mime not allowed":  {"9", fuFollowup, []TicketFile{memFile("a.exe", "application/x-msdownload", "x")}},
		"svg":               {"9", fuFollowup, []TicketFile{memFile("a.svg", "image/svg+xml", "x")}},
		"name path":         {"9", fuFollowup, []TicketFile{memFile("../a.png", "image/png", "x")}},
		"name quote":        {"9", fuFollowup, []TicketFile{memFile("a\".png", "image/png", "x")}},
		"duplicate names":   {"9", fuFollowup, []TicketFile{ok, memFile("A.PNG", "image/png", "y")}},
		"too big":           {"9", fuFollowup, []TicketFile{big}},
		"empty file":        {"9", fuFollowup, []TicketFile{empty}},
		"no source":         {"9", fuFollowup, []TicketFile{noOpen}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := conn.AddTicketAttachments(context.Background(), c.ticket, c.followup, c.files); TicketingErrorCodeOf(err) != TicketingValidationError {
				t.Fatalf("err = %v, want VALIDATION_ERROR", err)
			}
		})
	}
	if calls.Load() != 0 {
		t.Fatalf("provider called %d times for invalid input", calls.Load())
	}
}

func TestK3GAddTicketAttachmentsSourceThatCannotBeOpenedIsRejectedWithoutARequest(t *testing.T) {
	var calls atomic.Int32
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	bad := TicketFile{Name: "a.png", MIME: "image/png", Size: 1, Open: func() (io.ReadCloser, error) { return nil, io.ErrUnexpectedEOF }}
	res, _ := conn.AddTicketAttachments(context.Background(), "9", fuFollowup, []TicketFile{bad})
	if f := res.Files[0]; f.Outcome != TicketFileRejected || f.FailureCode != "SOURCE_UNAVAILABLE" || calls.Load() != 0 {
		t.Fatalf("file=%+v calls=%d", f, calls.Load())
	}
}

func TestK3GAddTicketAttachmentsFileThatChangesSizeIsUncertain(t *testing.T) {
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = w.Write([]byte(`{"ok":true,"attached":0,"failed":0,"failures":[],"attachments":[]}`))
	})
	short := TicketFile{Name: "a.png", MIME: "image/png", Size: 10, Open: func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("only5")), nil }}
	res, _ := conn.AddTicketAttachments(context.Background(), "9", fuFollowup, []TicketFile{short})
	if f := res.Files[0]; f.Outcome == TicketFileConfirmed {
		t.Fatalf("a file that was not sent whole cannot be confirmed: %+v", f)
	}
}

// a file of the largest size goes through in streaming: the server counts the bytes, the connector never needs the file in one slice.
type repeatReader struct{ left int64 }

func (r *repeatReader) Read(p []byte) (int, error) {
	if r.left <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > r.left {
		p = p[:r.left]
	}
	for i := range p {
		p[i] = 'a'
	}
	r.left -= int64(len(p))
	return len(p), nil
}
func (r *repeatReader) Close() error { return nil }

func TestK3GAddTicketAttachmentsLargestFileIsStreamed(t *testing.T) {
	var gotSize int
	conn, _ := newTestK3GTicketingConnector(t, func(w http.ResponseWriter, r *http.Request) {
		_, params, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		mr := multipart.NewReader(r.Body, params["boundary"])
		var names []string
		for {
			p, err := mr.NextPart()
			if err != nil {
				break
			}
			n, _ := io.Copy(io.Discard, p)
			if p.FormName() == "attachments" {
				gotSize = int(n)
				names = append(names, p.FileName())
			}
		}
		atts := fmt.Sprintf(`[{"id":"1","name":%q,"eventId":%q}]`, names[0], fuFollowup)
		_, _ = w.Write([]byte(`{"ok":true,"attached":1,"failed":0,"failures":[],"attachments":` + atts + `}`))
	})
	f := TicketFile{Name: "grande.pdf", MIME: "application/pdf", Size: K3GAttachmentMaxFileBytes, Open: func() (io.ReadCloser, error) { return &repeatReader{left: K3GAttachmentMaxFileBytes}, nil }}
	res, err := conn.AddTicketAttachments(context.Background(), "9", fuFollowup, []TicketFile{f})
	if err != nil || res.Files[0].Outcome != TicketFileConfirmed || gotSize != K3GAttachmentMaxFileBytes {
		t.Fatalf("res=%+v err=%v size=%d", res, err, gotSize)
	}
}

func TestSplitUploadBatchesRespectsCountAndSize(t *testing.T) {
	mk := func(sizes ...int64) []TicketFile {
		var fs []TicketFile
		for _, s := range sizes {
			fs = append(fs, TicketFile{Size: s})
		}
		return fs
	}
	if b := splitUploadBatches(mk(25<<20, 25<<20, 1)); len(b) != 2 || len(b[0]) != 2 || len(b[1]) != 1 {
		t.Fatalf("by size: %v", b)
	}
	if b := splitUploadBatches(mk(1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1)); len(b) != 2 || len(b[0]) != 10 {
		t.Fatalf("by count: %v", b)
	}
}
