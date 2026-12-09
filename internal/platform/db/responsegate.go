package db

import (
	"bytes"
	"log"
	"net/http"

	"github.com/omnira/omnira/internal/platform/opsmetrics"
)

// txResponseMetric counts the request transactions that ended in an error after the handler had answered. "client_cancelled": the client
// went away (the request context is done), nothing to repair; "commit_failed": the database refused the commit with the client still there.
var txResponseMetric = opsmetrics.NewCounter("omnira_tx_response_failures_total", "Request transactions that failed after the handler answered, by outcome",
	"client_cancelled", "commit_failed", "handler_error")

// ResponseGate holds the response of a handler that runs inside a request transaction until that transaction has committed.
//
// Without it the handler's status and body reach the client while the COMMIT is still to come: when the commit then fails (a deferred
// constraint, a closed connection, a serialization error) the client has been told "created" about something that was rolled back.
// With it the middleware calls Send after the commit succeeded, or Discard and answers 500 when it did not.
//
// A response that cannot be held is let through, exactly as before: a handler that flushes (a stream) or writes more than gateLimit bytes
// (a download) switches the gate to pass-through; Streaming says so. Such responses are reads; nothing to confirm.
type ResponseGate struct {
	w         http.ResponseWriter
	status    int
	buf       bytes.Buffer
	streaming bool
	sent      bool
}

// gateLimit is the most a held response may weigh; past it the gate gives up holding and streams.
const gateLimit = 4 << 20

// NewResponseGate wraps w.
func NewResponseGate(w http.ResponseWriter) *ResponseGate { return &ResponseGate{w: w} }

// Header is the real writer's header map: what the handler sets is what Send writes.
func (g *ResponseGate) Header() http.Header { return g.w.Header() }

// WriteHeader records the status (the first call wins, as net/http does).
func (g *ResponseGate) WriteHeader(code int) {
	if g.streaming {
		if g.status == 0 {
			g.status = code
			g.w.WriteHeader(code)
		}
		return
	}
	if g.status == 0 {
		g.status = code
	}
}

// Write holds the body (or passes it through once the gate is streaming).
func (g *ResponseGate) Write(b []byte) (int, error) {
	if g.streaming {
		if g.status == 0 {
			g.status = http.StatusOK
		}
		return g.w.Write(b)
	}
	if g.status == 0 {
		g.status = http.StatusOK
	}
	if g.buf.Len()+len(b) > gateLimit {
		g.startStreaming()
		return g.w.Write(b)
	}
	return g.buf.Write(b)
}

// Flush turns the gate into pass-through: whoever flushes wants the bytes out now.
func (g *ResponseGate) Flush() {
	g.startStreaming()
	if f, ok := g.w.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap lets http.ResponseController reach the real writer (deadlines).
func (g *ResponseGate) Unwrap() http.ResponseWriter { return g.w }

// Passthrough stops holding the response: the transaction it was waiting for has been committed (ReleaseSession), there is nothing left to confirm.
func (g *ResponseGate) Passthrough() { g.startStreaming() }

func (g *ResponseGate) startStreaming() {
	if g.streaming {
		return
	}
	g.streaming = true
	if g.status != 0 {
		g.w.WriteHeader(g.status)
	}
	if g.buf.Len() > 0 {
		_, _ = g.w.Write(g.buf.Bytes())
	}
	g.buf = bytes.Buffer{} // Reset would keep the 4-8 MiB array alive for as long as the stream lasts
}

// Streaming reports that bytes may already have reached the client (the response can no longer be replaced).
func (g *ResponseGate) Streaming() bool { return g.streaming }

// Status is the status the handler chose (0: none written).
func (g *ResponseGate) Status() int { return g.status }

// Wrote reports that the handler wrote a status or a body, held or not.
func (g *ResponseGate) Wrote() bool { return g.status != 0 }

// Discard drops a held response so the middleware can answer something else (a 500 after a failed commit). No effect on a stream.
func (g *ResponseGate) Discard() {
	if g.streaming {
		return
	}
	g.status = 0
	g.buf = bytes.Buffer{}
}

// Send writes the held response. Idempotent; a no-op when nothing was held or the gate streamed.
func (g *ResponseGate) Send() {
	if g.sent || g.streaming {
		return
	}
	g.sent = true
	if g.status == 0 {
		return
	}
	g.w.WriteHeader(g.status)
	if g.buf.Len() > 0 {
		_, _ = g.w.Write(g.buf.Bytes())
	}
}

// Fail finishes a request whose session returned err (not a handled refusal). scope names the middleware in the log.
//   - the handler answered an error (status >= 400): that answer stands (the transaction was usually aborted by the very query that made it);
//     only logged.
//   - the handler answered success and the commit then failed: the client must NOT see that success. The held response is dropped and the
//     client gets a 500 (unless the client is already gone).
//   - the gate streamed: bytes are out; nothing to replace, only logged.
func (g *ResponseGate) Fail(r *http.Request, scope string, err error) {
	gone := r.Context().Err() != nil
	switch {
	case g.streaming:
		if gone {
			txResponseMetric.Inc("client_cancelled")
			log.Printf("%s: stream ended with the client gone (%v)", scope, err)
			return
		}
		txResponseMetric.Inc("commit_failed")
		log.Printf("%s: erro pós-resposta ao commitar sessão (resposta em fluxo): %v", scope, err)
	case g.status >= 400:
		txResponseMetric.Inc("handler_error")
		log.Printf("%s: the handler answered %d and the session ended with: %v", scope, g.status, err)
	case gone:
		// the client left; if the commit was refused too the write did not happen and nobody was told it did
		txResponseMetric.Inc("client_cancelled")
		log.Printf("%s: client cancelled the request; session ended with: %v", scope, err)
		g.Discard()
	default:
		txResponseMetric.Inc("commit_failed")
		log.Printf("%s: commit failed after the handler answered (answered %d, client gets 500): %v", scope, g.status, err)
		g.Discard()
		http.Error(g, "internal server error", http.StatusInternalServerError)
	}
}

// Finish is what the middleware defers (never Send directly). On the way out of a handler that panicked the transaction has been rolled back
// by the session's deferred rollback, so the held answer ("created") describes something that does not exist: it is dropped, the client gets a
// 500 and the panic goes on (net/http logs it and drops the connection). Otherwise it is Send.
func (g *ResponseGate) Finish() {
	if p := recover(); p != nil {
		if !g.streaming && !g.sent {
			g.sent = true
			g.Discard()
			http.Error(g.w, "internal server error", http.StatusInternalServerError)
		}
		panic(p)
	}
	g.Send()
}
