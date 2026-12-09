package httpserver

import (
	"testing"
	"time"
)

// Media downloads over 4 MiB (ServeContent) stream inside the request transaction (platformdb.ResponseGate lets them through); the only bound on
// how long a stalled client keeps that transaction open is the server-wide WriteTimeout. Proof of the mechanism:
// internal/tenancy/adapters TestCommitGateProofs "a stalled download is bounded by the server's WriteTimeout". Removing the timeout would make
// those transactions unbounded, so it is pinned here.
func TestServerKeepsAFiniteWriteTimeout(t *testing.T) {
	s := New("127.0.0.1:0")
	if s.srv.WriteTimeout <= 0 || s.srv.WriteTimeout > time.Minute {
		t.Fatalf("WriteTimeout = %v: a download inside a request transaction would not be bounded", s.srv.WriteTimeout)
	}
}
