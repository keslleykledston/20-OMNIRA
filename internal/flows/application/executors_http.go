package application

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/omnira/omnira/internal/flows/domain"
	"github.com/omnira/omnira/internal/flows/ports"
)

// httpRequestExec is the HTTP node (ADR-0019 addendum). Everything that can go wrong with the call is an expected outcome routed to the
// author's ports (success / error / timeout): only an infrastructure failure of the platform itself fails the run. The audit trail of the
// node records destination, method, status, outcome and duration, never the request or answer body.
type httpRequestExec struct{}

func (httpRequestExec) Type() domain.NodeType { return domain.NodeHTTPRequest }

func httpCalls(vars map[string]any) int {
	switch n := vars["_http_calls"].(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return 0
}

func (httpRequestExec) Execute(in StepInput) (StepResult, error) {
	c, err := domain.DecodeConfig[domain.HTTPRequestConfig](in.Node.Config)
	if err != nil {
		return StepResult{}, err
	}
	calls := httpCalls(in.Vars)
	out := map[string]any{"method": c.Method, "destination": c.Destination.ID}
	fail := func(outcome, reason string, n int) StepResult {
		out["outcome"], out["reason"] = outcome, reason
		return StepResult{Port: "error", Reserved: map[string]any{"_http_calls": float64(n)}, Output: out}
	}
	caller, ok := in.Effects.(ports.HTTPCaller)
	if !ok {
		return fail(ports.HTTPUnavailable, "http calls are not enabled in this environment", calls), nil
	}
	if calls >= domain.MaxHTTPCallsPerRun {
		return fail(ports.HTTPRateLimited, fmt.Sprintf("the run reached the limit of %d HTTP calls", domain.MaxHTTPCallsPerRun), calls), nil
	}
	destID, ok := c.Destination.UUID()
	if !ok {
		return fail(ports.HTTPUnavailable, "the node has no destination", calls), nil
	}
	call := ports.HTTPCall{RunID: in.RunID, NodeID: in.Node.ID, DestinationID: destID, Method: c.Method,
		Path: domain.RenderHTTPPath(c.Path, in.Vars), Timeout: time.Duration(c.EffectiveTimeoutSeconds()) * time.Second}
	for _, q := range c.Query {
		call.Query = append(call.Query, [2]string{q.Name, domain.RenderHTTPText(q.Value, in.Vars)})
	}
	for _, h := range c.Headers {
		v := domain.RenderHTTPText(h.Value, in.Vars)
		if strings.ContainsAny(v, "\r\n\x00") || len(v) > 2000 { // a variable may not smuggle a second header
			return fail(ports.HTTPFailed, fmt.Sprintf("header %s has an invalid value after filling the variables", h.Name), calls), nil
		}
		call.Headers = append(call.Headers, [2]string{h.Name, v})
	}
	if domain.HTTPMethodHasBody(c.Method) && len(c.Body) > 0 && string(c.Body) != "null" {
		body, err := domain.RenderHTTPBody(c.Body, in.Vars)
		if err != nil {
			return fail(ports.HTTPFailed, "the body could not be built", calls), nil
		}
		call.Body = body
	}
	res, err := caller.CallHTTP(in.Ctx, call)
	if err != nil {
		return StepResult{}, err
	}
	calls++
	if res.Outcome != ports.HTTPSuccess {
		res.Body = nil
	}
	out["outcome"], out["status"], out["duration_ms"], out["host"] = res.Outcome, res.Status, res.DurationMs, res.Host
	set := map[string]any{}
	if c.StatusVariable != "" {
		set[c.StatusVariable] = float64(res.Status)
	}
	reserved := map[string]any{"_http_calls": float64(calls)}
	switch res.Outcome {
	case ports.HTTPSuccess:
	case ports.HTTPTimeout:
		port := "error"
		if hasEdge(in, "timeout") {
			port = "timeout"
		}
		return StepResult{Port: port, SetVars: set, Reserved: reserved, Output: out}, nil
	default:
		return StepResult{Port: "error", SetVars: set, Reserved: reserved, Output: out}, nil
	}
	if len(c.Extract) > 0 {
		var doc any
		if err := json.Unmarshal(res.Body, &doc); err != nil {
			out["reason"] = "the answer is not JSON"
			return StepResult{Port: "error", SetVars: set, Reserved: reserved, Output: out}, nil
		}
		var missing []string
		for _, e := range c.Extract {
			if v, found := domain.ExtractJSONPath(doc, e.Path); found {
				set[e.Variable] = v
			} else {
				set[e.Variable] = nil // never a stale value from an earlier visit
				missing = append(missing, e.Path)
			}
		}
		if len(missing) > 0 {
			out["missing"] = missing // a missing value empties its variable: the author tests it with a Condition (exists)
		}
	}
	return StepResult{Port: "success", SetVars: set, Reserved: reserved, Output: out}, nil
}
