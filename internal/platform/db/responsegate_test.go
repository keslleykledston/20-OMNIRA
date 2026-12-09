package db

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Past gateLimit the gate streams and must not keep the 4-8 MiB it held while deciding: a download lives for seconds, with the array pinned.
func TestResponseGateReleasesTheBufferWhenItStreams(t *testing.T) {
	for name, trigger := range map[string]func(g *ResponseGate){
		"over the limit": func(g *ResponseGate) { _, _ = g.Write([]byte("x")) },
		"flush":          func(g *ResponseGate) { g.Flush() },
	} {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			g := NewResponseGate(rec)
			chunk := bytes.Repeat([]byte("a"), 1<<10)
			for g.buf.Len() < gateLimit-len(chunk) {
				_, _ = g.Write(chunk)
			}
			if g.buf.Cap() > 2*gateLimit {
				t.Fatalf("the held buffer grew to %d bytes (> 2 x gateLimit)", g.buf.Cap())
			}
			if name == "over the limit" {
				_, _ = g.Write(bytes.Repeat([]byte("b"), len(chunk)+1))
			} else {
				trigger(g)
			}
			if !g.Streaming() {
				t.Fatal("the gate did not switch to streaming")
			}
			if g.buf.Cap() != 0 {
				t.Fatalf("the streaming gate still pins %d bytes", g.buf.Cap())
			}
		})
	}
}

// A handler that panics after answering must not have its answer delivered: the transaction is rolled back by the deferred rollback,
// and Finish (deferred by the middleware instead of Send) answers 500 and lets the panic go on.
func TestResponseGateFinishOnPanic(t *testing.T) {
	rec := httptest.NewRecorder()
	g := NewResponseGate(rec)
	func() {
		defer func() {
			if r := recover(); r != "boom" {
				t.Fatalf("the panic was swallowed or changed: %v", r)
			}
		}()
		defer g.Finish()
		g.WriteHeader(http.StatusCreated)
		_, _ = g.Write([]byte(`{"created":true}`))
		panic("boom")
	}()
	if rec.Code != http.StatusInternalServerError || bytes.Contains(rec.Body.Bytes(), []byte("created")) {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
}

func TestResponseGateFinishSendsWhenNothingWentWrong(t *testing.T) {
	rec := httptest.NewRecorder()
	g := NewResponseGate(rec)
	func() {
		defer g.Finish()
		g.WriteHeader(http.StatusCreated)
		_, _ = g.Write([]byte("ok"))
	}()
	if rec.Code != http.StatusCreated || rec.Body.String() != "ok" {
		t.Fatalf("code=%d body=%q", rec.Code, rec.Body.String())
	}
}

// A stream that panics has already left: nothing can be replaced, the panic just goes on.
func TestResponseGateFinishOnPanicWhileStreaming(t *testing.T) {
	rec := httptest.NewRecorder()
	g := NewResponseGate(rec)
	func() {
		defer func() { _ = recover() }()
		defer g.Finish()
		_, _ = g.Write([]byte("a"))
		g.Flush()
		panic("boom")
	}()
	if rec.Body.String() != "a" {
		t.Fatalf("body=%q", rec.Body.String())
	}
}
