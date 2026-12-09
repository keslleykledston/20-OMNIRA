package domain

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

// HTTP node (ADR-0019 addendum, 2026-12). A flow calls an HTTP API of a destination the company's ADMINISTRATOR registered (base URL +
// optional credential, kept encrypted by the platform). The node never holds a URL, a host or a secret: it names the destination by id and
// adds a relative path, query parameters, a few plain headers and a JSON body. Every value from the flow is escaped for where it goes.

type HTTPParam struct {
	Name  string `json:"name"`
	Value string `json:"value"` // text with {{variable}} templates
}

type HTTPExtract struct {
	Path     string `json:"path"`     // a.b.0.c over the JSON answer
	Variable string `json:"variable"` // flow variable that receives the value
}

type HTTPRequestConfig struct {
	Destination    ResourceField   `json:"destination"`
	Method         string          `json:"method"`
	Path           string          `json:"path,omitempty"`
	Query          []HTTPParam     `json:"query,omitempty"`
	Headers        []HTTPParam     `json:"headers,omitempty"`
	Body           json.RawMessage `json:"body,omitempty"` // a JSON object or array; strings may carry {{variable}}
	TimeoutSeconds int             `json:"timeout_seconds,omitempty"`
	StatusVariable string          `json:"status_variable,omitempty"`
	Extract        []HTTPExtract   `json:"extract,omitempty"`
}

const (
	DefaultHTTPTimeoutSeconds = 5
	MaxHTTPTimeoutSeconds     = 15
	MaxHTTPCallsPerRun        = 10
	MaxHTTPResponseBytes      = 256 << 10
	MaxHTTPExtracts           = 10
	MaxHTTPExtractRunes       = 1000
	maxHTTPParams             = 20
	maxHTTPHeaders            = 10
	maxHTTPPathLen            = 500
	maxHTTPBodyBytes          = 8 << 10
)

func (c HTTPRequestConfig) EffectiveTimeoutSeconds() int {
	if c.TimeoutSeconds <= 0 {
		return DefaultHTTPTimeoutSeconds
	}
	if c.TimeoutSeconds > MaxHTTPTimeoutSeconds {
		return MaxHTTPTimeoutSeconds
	}
	return c.TimeoutSeconds
}

var httpMethods = map[string]bool{"GET": true, "POST": true, "PUT": true, "PATCH": true, "DELETE": true}

// HTTPMethodHasBody: GET and DELETE send no body.
func HTTPMethodHasBody(m string) bool { return m == "POST" || m == "PUT" || m == "PATCH" }

var (
	headerToken  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,63}$`)
	extractPath  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}(\.[A-Za-z0-9_-]{1,64}){0,15}$`)
	queryNameRe  = regexp.MustCompile(`^[A-Za-z0-9_.\[\]-]{1,100}$`)
	forbiddenHdr = map[string]bool{
		"host": true, "authorization": true, "proxy-authorization": true, "cookie": true, "set-cookie": true, "content-length": true,
		"transfer-encoding": true, "connection": true, "keep-alive": true, "te": true, "trailer": true, "upgrade": true, "expect": true,
		"forwarded": true, "x-real-ip": true, "content-type": true,
	}
)

// forbiddenHeader: framing and routing headers belong to the client; credentials belong to the destination (never typed in a flow).
func forbiddenHeader(name string) bool {
	l := strings.ToLower(name)
	return forbiddenHdr[l] || strings.HasPrefix(l, "proxy-") || strings.HasPrefix(l, "x-forwarded-") || strings.HasPrefix(l, "x-omnira-") ||
		LooksLikeSecretKey(name) || strings.Contains(strings.NewReplacer("-", "", "_", "").Replace(l), "apikey") || strings.Contains(l, "auth")
}

func checkTemplateReads(a *NodeAnalysis, text string) {
	for _, m := range templateRefExpr.FindAllStringSubmatch(text, -1) {
		a.Reads = append(a.Reads, m[1])
	}
}

func analyzeHTTP(n Node) NodeAnalysis {
	a := NodeAnalysis{Ports: []Port{{"success", true}, {"error", true}, {"timeout", false}}}
	c, ok := cfg[HTTPRequestConfig](n, &a)
	if !ok {
		return a
	}
	checkResource(n, &a, "http_destination", c.Destination, true)
	if !httpMethods[c.Method] {
		a.Issues = append(a.Issues, errIssue(n, "invalid_method", fmt.Sprintf("%q: method must be GET, POST, PUT, PATCH or DELETE", n.ID)))
	}
	if p := c.Path; p != "" {
		bad := !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, "?#\\\r\n\t ") || len(p) > maxHTTPPathLen
		for _, seg := range strings.Split(p, "/") {
			if seg == ".." || seg == "." {
				bad = true
			}
		}
		if bad {
			a.Issues = append(a.Issues, errIssue(n, "invalid_path", fmt.Sprintf("%q: path must be relative to the destination, start with / and have no ?, #, spaces or ..", n.ID)))
		}
		checkTemplateReads(&a, p)
	}
	if len(c.Query) > maxHTTPParams {
		a.Issues = append(a.Issues, errIssue(n, "invalid_query", fmt.Sprintf("%q: at most %d query parameters", n.ID, maxHTTPParams)))
	}
	for _, q := range c.Query {
		if !queryNameRe.MatchString(q.Name) {
			a.Issues = append(a.Issues, errIssue(n, "invalid_query", fmt.Sprintf("%q: query parameter name %q is invalid", n.ID, q.Name)))
		}
		checkTemplateReads(&a, q.Value)
	}
	if len(c.Headers) > maxHTTPHeaders {
		a.Issues = append(a.Issues, errIssue(n, "invalid_header", fmt.Sprintf("%q: at most %d headers", n.ID, maxHTTPHeaders)))
	}
	for _, h := range c.Headers {
		switch {
		case !headerToken.MatchString(h.Name):
			a.Issues = append(a.Issues, errIssue(n, "invalid_header", fmt.Sprintf("%q: header name %q is invalid", n.ID, h.Name)))
		case forbiddenHeader(h.Name):
			a.Issues = append(a.Issues, errIssue(n, "forbidden_header", fmt.Sprintf("%q: header %q cannot be set by a flow (credentials come from the destination the administrator registered)", n.ID, h.Name)))
		}
		if strings.ContainsAny(h.Value, "\r\n\x00") || len(h.Value) > 1000 {
			a.Issues = append(a.Issues, errIssue(n, "invalid_header", fmt.Sprintf("%q: header %q has an invalid value", n.ID, h.Name)))
		}
		checkTemplateReads(&a, h.Value)
	}
	if body := bytes.TrimSpace(c.Body); len(body) > 0 && !bytes.Equal(body, []byte("null")) {
		switch {
		case !HTTPMethodHasBody(c.Method):
			a.Issues = append(a.Issues, errIssue(n, "invalid_body", fmt.Sprintf("%q: %s sends no body", n.ID, c.Method)))
		case body[0] != '{' && body[0] != '[':
			a.Issues = append(a.Issues, errIssue(n, "invalid_body", fmt.Sprintf("%q: the body must be a JSON object or array", n.ID)))
		case len(body) > maxHTTPBodyBytes:
			a.Issues = append(a.Issues, errIssue(n, "invalid_body", fmt.Sprintf("%q: the body exceeds %d bytes", n.ID, maxHTTPBodyBytes)))
		default:
			var v any
			if json.Unmarshal(body, &v) != nil {
				a.Issues = append(a.Issues, errIssue(n, "invalid_body", fmt.Sprintf("%q: the body is not valid JSON", n.ID)))
			} else {
				walkStrings(v, func(s string) { checkTemplateReads(&a, s) })
			}
		}
	}
	if c.TimeoutSeconds < 0 || c.TimeoutSeconds > MaxHTTPTimeoutSeconds {
		a.Issues = append(a.Issues, errIssue(n, "invalid_timeout", fmt.Sprintf("%q: timeout_seconds must be between 1 and %d", n.ID, MaxHTTPTimeoutSeconds)))
	}
	if c.StatusVariable != "" {
		checkVarName(n, &a, "status_variable", c.StatusVariable)
	}
	if len(c.Extract) > MaxHTTPExtracts {
		a.Issues = append(a.Issues, errIssue(n, "invalid_extract", fmt.Sprintf("%q: at most %d extracted values", n.ID, MaxHTTPExtracts)))
	}
	for _, e := range c.Extract {
		if !extractPath.MatchString(e.Path) {
			a.Issues = append(a.Issues, errIssue(n, "invalid_extract", fmt.Sprintf("%q: extract path %q must look like data.items.0.id", n.ID, e.Path)))
		}
		checkVarName(n, &a, "variable", e.Variable)
	}
	return a
}

func walkStrings(v any, fn func(string)) {
	switch x := v.(type) {
	case string:
		fn(x)
	case map[string]any:
		for _, val := range x {
			walkStrings(val, fn)
		}
	case []any:
		for _, val := range x {
			walkStrings(val, fn)
		}
	}
}

// interpolateEscaped is Interpolate with every substituted value passed through esc (the template text itself is the author's).
func interpolateEscaped(text string, vars map[string]any, esc func(string) string) string {
	return templateRefExpr.ReplaceAllStringFunc(text, func(m string) string {
		v, _ := Lookup(vars, templateRefExpr.FindStringSubmatch(m)[1])
		return esc(stringify(v))
	})
}

// RenderHTTPPath fills the path; each value is path-escaped, so a variable can never add a segment, a query or leave the destination.
func RenderHTTPPath(path string, vars map[string]any) string {
	return interpolateEscaped(path, vars, url.PathEscape)
}

// RenderHTTPText fills a query value or a header value (the caller encodes the query; header values with CR/LF are refused by the caller).
func RenderHTTPText(text string, vars map[string]any) string { return Interpolate(text, vars) }

// RenderHTTPBody fills the JSON body. The template is parsed first and re-encoded by encoding/json, so a value can never break out of its
// string. A string that is exactly one placeholder takes the variable's own value (a number stays a number; unknown is null).
func RenderHTTPBody(raw json.RawMessage, vars map[string]any) ([]byte, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return json.Marshal(renderValue(v, vars))
}

func renderValue(v any, vars map[string]any) any {
	switch x := v.(type) {
	case string:
		if m := templateRefExpr.FindStringSubmatchIndex(x); m != nil && m[0] == 0 && m[1] == len(x) {
			val, _ := Lookup(vars, x[m[2]:m[3]])
			switch val.(type) {
			case nil, string, float64, bool, int, int64:
				return val
			}
			return stringify(val)
		}
		return Interpolate(x, vars)
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = renderValue(val, vars)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = renderValue(val, vars)
		}
		return out
	}
	return v
}

// ExtractJSONPath reads a.b.0.c from a decoded JSON document. Scalars come back as they are (strings bounded); an object or array comes
// back as compact JSON text (bounded), so a flow variable never holds an unbounded structure.
func ExtractJSONPath(doc any, path string) (any, bool) {
	cur := doc
	for _, part := range strings.Split(path, ".") {
		switch x := cur.(type) {
		case map[string]any:
			v, ok := x[part]
			if !ok {
				return nil, false
			}
			cur = v
		case []any:
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 || i >= len(x) {
				return nil, false
			}
			cur = x[i]
		default:
			return nil, false
		}
	}
	switch x := cur.(type) {
	case nil, bool, float64:
		return x, true
	case string:
		return clipRunes(x, MaxHTTPExtractRunes), true
	}
	b, _ := json.Marshal(cur)
	return clipRunes(string(b), MaxHTTPExtractRunes), true
}

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n])
}
