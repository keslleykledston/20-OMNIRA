package adapters

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// CP.06: the api server closes a connection whose response is not written within WriteTimeout (15 s in production). A question or a confirmed write that legitimately takes
// longer must extend its own deadline, or the person sees a failure for an answer that was computed and stored.
func TestLongRequestsExtendTheServerWriteDeadline(t *testing.T) {
	slow := func(extend bool) (*http.Response, error) {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if extend {
				extendWriteDeadline(w)
			}
			time.Sleep(400 * time.Millisecond)
			_, _ = io.WriteString(w, "answer")
		}))
		srv.Config.WriteTimeout = 150 * time.Millisecond
		srv.Start()
		defer srv.Close()
		return http.Get(srv.URL)
	}
	if resp, err := slow(false); err == nil {
		b, rerr := io.ReadAll(resp.Body)
		resp.Body.Close()
		if rerr == nil && string(b) == "answer" {
			t.Fatal("control: without the extension the server write deadline must cut the answer")
		}
	}
	resp, err := slow(true)
	if err != nil {
		t.Fatalf("with the extension the answer must arrive: %v", err)
	}
	defer resp.Body.Close()
	if b, _ := io.ReadAll(resp.Body); string(b) != "answer" {
		t.Fatalf("answer = %q", b)
	}
}
