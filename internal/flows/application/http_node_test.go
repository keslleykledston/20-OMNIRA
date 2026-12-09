package application_test

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	. "github.com/omnira/omnira/internal/flows/application"
	"github.com/omnira/omnira/internal/flows/domain"
	"github.com/omnira/omnira/internal/flows/ports"
)

// ADR-0019 addendum: the HTTP node in the engine. The network is a scripted HTTPCaller here (the real one is proven in adapters).

type httpFx struct {
	*fakeEffects
	answer func(call ports.HTTPCall) ports.HTTPResult
	calls  []ports.HTTPCall
}

func (h *httpFx) CallHTTP(_ context.Context, c ports.HTTPCall) (ports.HTTPResult, error) {
	h.calls = append(h.calls, c)
	return h.answer(c), nil
}

var destID = uuid.MustParse("6f1c2a52-3a43-4a5e-9d4b-2b7f1d6f0a11")

func httpWorld(t *testing.T, def string, answer func(ports.HTTPCall) ports.HTTPResult) (*world, *httpFx) {
	w := newWorld(t, flowSpec{slug: "http", def: def})
	fx := &httpFx{fakeEffects: w.fx, answer: answer}
	w.eng = NewEngine(w.runs, w.ver, fx, AllExecutors()).WithClock(func() time.Time { return w.now }).WithLogger(func(string, ...any) {})
	return w, fx
}

func httpFlow(cfg string, extraEdges ...string) string {
	edges := append([]string{edge("1", "start", "next", "h"), edge("2", "h", "success", "ok"), edge("3", "h", "error", "bad")}, extraEdges...)
	return wf(`{"id":"start","type":"trigger"},{"id":"h","type":"http_request","config":`+cfg+`},
	  {"id":"ok","type":"end"},{"id":"bad","type":"end"},{"id":"slow","type":"end"}`, strings.Join(edges, ","), "")
}

func reached(w *world, node string) bool {
	for _, e := range w.runs.execs {
		if e.NodeID == node {
			return true
		}
	}
	return false
}

func TestHTTPNodeSuccessExtractsIntoVariables(t *testing.T) {
	cfg := fmt.Sprintf(`{"destination":%q,"method":"POST","path":"/clientes/{{contact.phone}}","query":[{"name":"q","value":"{{contact.name}}"}],
	  "headers":[{"name":"X-Origem","value":"omnira"}],"body":{"nome":"{{contact.name}}","msg":"{{message.text}}"},
	  "status_variable":"st","extract":[{"path":"data.id","variable":"erp_id"},{"path":"data.nada","variable":"vazio"}]}`, destID)
	w, fx := httpWorld(t, httpFlow(cfg), func(ports.HTTPCall) ports.HTTPResult {
		return ports.HTTPResult{Outcome: ports.HTTPSuccess, Status: 201, Body: []byte(`{"data":{"id":"C-77","secret":"never stored"}}`), Host: "erp.example.com"}
	})
	if _, _, err := w.inbound(`oi", "admin": true}`, true); err != nil {
		t.Fatal(err)
	}
	run := w.onlyRun()
	if run.Status != domain.RunCompleted || !reached(w, "ok") {
		t.Fatalf("run %s, steps %+v", run.Status, w.runs.execs)
	}
	if run.Variables["erp_id"] != "C-77" || run.Variables["st"] != float64(201) {
		t.Fatalf("variables: %+v", run.Variables)
	}
	if v, ok := run.Variables["vazio"]; !ok || v != nil {
		t.Fatalf("a missing path empties its variable: %#v", run.Variables["vazio"])
	}
	if len(fx.calls) != 1 {
		t.Fatalf("calls: %d", len(fx.calls))
	}
	c := fx.calls[0]
	if c.DestinationID != destID || c.Method != "POST" || c.Path != "/clientes/+5511999999999" || c.Timeout != 5*time.Second {
		t.Fatalf("call: %+v", c)
	}
	var body map[string]any
	if err := json.Unmarshal(c.Body, &body); err != nil || body["msg"] != `oi", "admin": true}` || body["admin"] != nil {
		t.Fatalf("body must stay valid JSON with the message inside its string: %s", c.Body)
	}
	if c.Query[0] != [2]string{"q", "Ana"} || c.Headers[0] != [2]string{"X-Origem", "omnira"} {
		t.Fatalf("query/headers: %+v %+v", c.Query, c.Headers)
	}
	// the audit trail of the node never carries the answer body
	for _, e := range w.runs.execs {
		if strings.Contains(string(e.Output), "never stored") || strings.Contains(string(e.Output), "C-77") {
			t.Fatalf("answer body leaked into the execution record: %s", e.Output)
		}
	}
}

func TestHTTPNodeErrorAndTimeoutPorts(t *testing.T) {
	cfg := fmt.Sprintf(`{"destination":%q,"method":"GET","status_variable":"st"}`, destID)
	for _, c := range []struct {
		name     string
		res      ports.HTTPResult
		timeout  bool
		wantNode string
	}{
		{"404", ports.HTTPResult{Outcome: ports.HTTPStatusError, Status: 404}, false, "bad"},
		{"blocked", ports.HTTPResult{Outcome: ports.HTTPBlocked}, false, "bad"},
		{"too large", ports.HTTPResult{Outcome: ports.HTTPTooLarge, Status: 200}, false, "bad"},
		{"rate limited", ports.HTTPResult{Outcome: ports.HTTPRateLimited}, false, "bad"},
		{"timeout wired", ports.HTTPResult{Outcome: ports.HTTPTimeout}, true, "slow"},
		{"timeout unwired", ports.HTTPResult{Outcome: ports.HTTPTimeout}, false, "bad"},
	} {
		var extra []string
		if c.timeout {
			extra = append(extra, edge("4", "h", "timeout", "slow"))
		}
		res := c.res
		w, _ := httpWorld(t, httpFlow(cfg, extra...), func(ports.HTTPCall) ports.HTTPResult { return res })
		if _, _, err := w.inbound("oi", true); err != nil {
			t.Fatal(err)
		}
		run := w.onlyRun()
		if run.Status != domain.RunCompleted || !reached(w, c.wantNode) {
			t.Fatalf("%s: run %s, want %s, steps %+v", c.name, run.Status, c.wantNode, w.runs.execs)
		}
		if c.res.Status != 0 && run.Variables["st"] != float64(c.res.Status) {
			t.Fatalf("%s: the status is recorded: %+v", c.name, run.Variables)
		}
	}
}

func TestHTTPNodeWithoutCallerTakesErrorPort(t *testing.T) {
	w := newWorld(t, flowSpec{slug: "http", def: httpFlow(fmt.Sprintf(`{"destination":%q,"method":"GET"}`, destID))})
	if _, _, err := w.inbound("oi", true); err != nil {
		t.Fatal(err)
	}
	if run := w.onlyRun(); run.Status != domain.RunCompleted || !reached(w, "bad") {
		t.Fatalf("no caller must route to error: %s", run.Status)
	}
}

func TestHTTPNodeRefusesAHeaderValueThatSmugglesAnotherHeader(t *testing.T) {
	cfg := fmt.Sprintf(`{"destination":%q,"method":"GET","headers":[{"name":"X-Nome","value":"{{message.text}}"}]}`, destID)
	w, fx := httpWorld(t, httpFlow(cfg), func(ports.HTTPCall) ports.HTTPResult {
		return ports.HTTPResult{Outcome: ports.HTTPSuccess, Status: 200}
	})
	if _, _, err := w.inbound("a\r\nAuthorization: Bearer x", true); err != nil {
		t.Fatal(err)
	}
	if len(fx.calls) != 0 || !reached(w, "bad") {
		t.Fatalf("the call must not be made: %d calls", len(fx.calls))
	}
}

// An HTTP node in a loop is bounded twice: by the per-run HTTP call limit and by the engine's max_node_executions.
func TestHTTPNodeInALoopIsBounded(t *testing.T) {
	cfg := fmt.Sprintf(`{"destination":%q,"method":"GET"}`, destID)
	ok := func(ports.HTTPCall) ports.HTTPResult {
		return ports.HTTPResult{Outcome: ports.HTTPSuccess, Status: 200}
	}

	// success loops back forever; the 11th visit is refused by the per-run limit and leaves by "error"
	loop := wf(`{"id":"start","type":"trigger"},{"id":"h","type":"http_request","config":`+cfg+`},{"id":"bad","type":"end"}`,
		strings.Join([]string{edge("1", "start", "next", "h"), edge("2", "h", "success", "h"), edge("3", "h", "error", "bad")}, ","), "")
	w, fx := httpWorld(t, loop, ok)
	if _, _, err := w.inbound("oi", true); err != nil {
		t.Fatal(err)
	}
	if len(fx.calls) != domain.MaxHTTPCallsPerRun || !reached(w, "bad") || w.onlyRun().Status != domain.RunCompleted {
		t.Fatalf("calls %d (limit %d), status %s", len(fx.calls), domain.MaxHTTPCallsPerRun, w.onlyRun().Status)
	}

	// both ports loop: the engine's step limit ends the run (failed), and the network still saw only the per-run limit
	loop2 := wf(`{"id":"start","type":"trigger"},{"id":"h","type":"http_request","config":`+cfg+`}`,
		strings.Join([]string{edge("1", "start", "next", "h"), edge("2", "h", "success", "h"), edge("3", "h", "error", "h")}, ","), `,"settings":{"max_node_executions":50}`)
	w2, fx2 := httpWorld(t, loop2, ok)
	if _, _, err := w2.inbound("oi", true); err != nil {
		t.Fatal(err)
	}
	run := w2.onlyRun()
	if run.Status != domain.RunFailed || !strings.Contains(run.Error, "max_node_executions") || len(fx2.calls) != domain.MaxHTTPCallsPerRun {
		t.Fatalf("status %s (%s), calls %d", run.Status, run.Error, len(fx2.calls))
	}
}
