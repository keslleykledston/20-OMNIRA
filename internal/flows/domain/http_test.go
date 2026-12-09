package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

// ADR-0019 addendum: the HTTP node's validation and the deterministic rendering of path, query, headers and body.

func httpNode(cfg string) Node {
	return Node{ID: "h", Type: NodeHTTPRequest, Config: json.RawMessage(cfg)}
}

func httpCodes(a NodeAnalysis) map[string]bool {
	out := map[string]bool{}
	for _, i := range a.Issues {
		out[i.Code] = true
	}
	return out
}

const dest = `"destination":"6f1c2a52-3a43-4a5e-9d4b-2b7f1d6f0a11"`

func TestHTTPNodeValidConfig(t *testing.T) {
	spec, _ := SpecFor(NodeHTTPRequest)
	a := spec.Analyze(httpNode(`{` + dest + `,"method":"POST","path":"/clientes/{{contact.phone}}","query":[{"name":"q","value":"{{cpf}}"}],
		"headers":[{"name":"X-Origem","value":"omnira"}],"body":{"nome":"{{contact.name}}","n":"{{qtd}}"},"timeout_seconds":8,
		"status_variable":"http_status","extract":[{"path":"data.id","variable":"erp_id"},{"path":"items.0.name","variable":"primeiro"}]}`))
	if len(a.Issues) != 0 {
		t.Fatalf("valid config has issues: %+v", a.Issues)
	}
	ports := map[string]bool{}
	for _, p := range a.Ports {
		ports[p.Name] = p.Required
	}
	if !ports["success"] || !ports["error"] {
		t.Fatalf("success and error are required ports: %+v", a.Ports)
	}
	if req, ok := ports["timeout"]; !ok || req {
		t.Fatalf("timeout is an optional port: %+v", a.Ports)
	}
	if len(a.Refs) != 1 || a.Refs[0].Kind != "http_destination" {
		t.Fatalf("the destination is a tenant resource reference: %+v", a.Refs)
	}
	reads := strings.Join(a.Reads, ",")
	for _, r := range []string{"contact.phone", "cpf", "contact.name", "qtd"} {
		if !strings.Contains(reads, r) {
			t.Errorf("reads %q not recorded: %s", r, reads)
		}
	}
	defs := strings.Join(a.Defines, ",")
	for _, d := range []string{"http_status", "erp_id", "primeiro"} {
		if !strings.Contains(defs, d) {
			t.Errorf("defines %q not recorded: %s", d, defs)
		}
	}
}

func TestHTTPNodeRejects(t *testing.T) {
	spec, _ := SpecFor(NodeHTTPRequest)
	cases := map[string]struct{ cfg, code string }{
		"no destination":           {`{"method":"GET"}`, "missing_resource"},
		"free url field":           {`{"url":"http://169.254.169.254/",` + dest + `}`, "invalid_config"},
		"bad method":               {`{` + dest + `,"method":"TRACE"}`, "invalid_method"},
		"absolute path":            {`{` + dest + `,"method":"GET","path":"http://evil.example.com/x"}`, "invalid_path"},
		"protocol-relative":        {`{` + dest + `,"method":"GET","path":"//evil.example.com/x"}`, "invalid_path"},
		"query in path":            {`{` + dest + `,"method":"GET","path":"/x?y=1"}`, "invalid_path"},
		"dot-dot":                  {`{` + dest + `,"method":"GET","path":"/a/../admin"}`, "invalid_path"},
		"backslash":                {`{` + dest + `,"method":"GET","path":"/a\\b"}`, "invalid_path"},
		"authorization header":     {`{` + dest + `,"method":"GET","headers":[{"name":"Authorization","value":"x"}]}`, "forbidden_header"},
		"api key header":           {`{` + dest + `,"method":"GET","headers":[{"name":"X-Api-Key","value":"x"}]}`, "forbidden_header"},
		"host header":              {`{` + dest + `,"method":"GET","headers":[{"name":"Host","value":"internal"}]}`, "forbidden_header"},
		"cookie header":            {`{` + dest + `,"method":"GET","headers":[{"name":"Cookie","value":"a=b"}]}`, "forbidden_header"},
		"bad header name":          {`{` + dest + `,"method":"GET","headers":[{"name":"X Bad","value":"x"}]}`, "invalid_header"},
		"crlf header value":        {`{` + dest + `,"method":"GET","headers":[{"name":"X-A","value":"a\r\nX-B: c"}]}`, "invalid_header"},
		"body on GET":              {`{` + dest + `,"method":"GET","body":{"a":1}}`, "invalid_body"},
		"body is a string":         {`{` + dest + `,"method":"POST","body":"{\"a\":1}"}`, "invalid_body"},
		"timeout too long":         {`{` + dest + `,"method":"GET","timeout_seconds":60}`, "invalid_timeout"},
		"bad extract path":         {`{` + dest + `,"method":"GET","extract":[{"path":"a..b","variable":"x"}]}`, "invalid_extract"},
		"bad extract variable":     {`{` + dest + `,"method":"GET","extract":[{"path":"a","variable":"X-1"}]}`, "invalid_variable"},
		"too many extracts":        {`{` + dest + `,"method":"GET","extract":[` + strings.TrimSuffix(strings.Repeat(`{"path":"a","variable":"x"},`, MaxHTTPExtracts+1), ",") + `]}`, "invalid_extract"},
		"query name empty":         {`{` + dest + `,"method":"GET","query":[{"name":"","value":"x"}]}`, "invalid_query"},
		"literal secret in a body": {`{` + dest + `,"method":"POST","body":{"auth":"Bearer abcdefghijklmnop"}}`, ""},
	}
	for name, c := range cases {
		a := spec.Analyze(httpNode(c.cfg))
		if c.code == "" {
			continue // covered by Validate below (secret_in_flow is judged over the whole config)
		}
		if !httpCodes(a)[c.code] {
			t.Errorf("%s: want issue %s, got %+v", name, c.code, a.Issues)
		}
	}
	// a literal secret anywhere in the config blocks publishing
	def := &Definition{SchemaVersion: 1, Nodes: []Node{{ID: "t", Type: NodeTrigger}, httpNode(`{` + dest + `,"method":"POST","body":{"auth":"Bearer abcdefghijklmnop"}}`)}}
	found := false
	for _, i := range Validate(def, ValidateOptions{}) {
		if i.Code == "secret_in_flow" {
			found = true
		}
	}
	if !found {
		t.Fatal("a literal bearer token in the body must be refused")
	}
}

func TestRenderHTTPPathEscapesEveryValue(t *testing.T) {
	vars := map[string]any{"id": "../../admin?x=1#f", "n": float64(42), "contact": map[string]any{"phone": "+55 11 9"}}
	got := RenderHTTPPath("/clientes/{{id}}/{{n}}/{{contact.phone}}", vars)
	if got != "/clientes/..%2F..%2Fadmin%3Fx=1%23f/42/+55%2011%209" {
		t.Fatalf("path not escaped: %q", got)
	}
}

func TestRenderHTTPBodyKeepsJSONValidWhateverTheValues(t *testing.T) {
	vars := map[string]any{"name": `Ana "x", "admin": true}`, "qtd": float64(3), "ok": true, "contact": map[string]any{"name": "Zé\n"}}
	raw := json.RawMessage(`{"nome":"{{name}}","quantidade":"{{qtd}}","ativo":"{{ok}}","texto":"Olá {{contact.name}} ({{qtd}})","faltando":"{{nada}}","lista":["{{qtd}}",1]}`)
	out, err := RenderHTTPBody(raw, vars)
	if err != nil {
		t.Fatal(err)
	}
	var back map[string]any
	if err := json.Unmarshal(out, &back); err != nil {
		t.Fatalf("rendered body is not JSON: %v (%s)", err, out)
	}
	if back["nome"] != `Ana "x", "admin": true}` {
		t.Errorf("an injected quote must stay inside the string: %#v", back["nome"])
	}
	if _, injected := back["admin"]; injected {
		t.Fatal("JSON injection")
	}
	if back["quantidade"] != float64(3) || back["ativo"] != true {
		t.Errorf("a whole-value placeholder keeps the variable's type: %#v %#v", back["quantidade"], back["ativo"])
	}
	if back["texto"] != "Olá Zé\n (3)" {
		t.Errorf("mixed text: %#v", back["texto"])
	}
	if back["faltando"] != nil {
		t.Errorf("an unknown variable is null: %#v", back["faltando"])
	}
	if l, _ := back["lista"].([]any); len(l) != 2 || l[0] != float64(3) {
		t.Errorf("arrays are rendered too: %#v", back["lista"])
	}
}

func TestExtractJSONPath(t *testing.T) {
	var doc any
	_ = json.Unmarshal([]byte(`{"data":{"id":7,"name":"X","tags":["a","b"],"nested":{"k":1}},"items":[{"name":"first"}],"ok":true,"nil":null}`), &doc)
	cases := map[string]struct {
		want  any
		found bool
	}{
		"data.id":      {float64(7), true},
		"data.name":    {"X", true},
		"data.tags.1":  {"b", true},
		"items.0.name": {"first", true},
		"ok":           {true, true},
		"nil":          {nil, true},
		"data.nested":  {`{"k":1}`, true}, // objects become compact JSON text
		"data.tags.9":  {nil, false},
		"missing.path": {nil, false},
		"items.x":      {nil, false},
	}
	for path, c := range cases {
		got, found := ExtractJSONPath(doc, path)
		if found != c.found || got != c.want {
			t.Errorf("%s: got %#v,%v want %#v,%v", path, got, found, c.want, c.found)
		}
	}
	long := strings.Repeat("é", MaxHTTPExtractRunes+50)
	got, _ := ExtractJSONPath(map[string]any{"s": long}, "s")
	if n := len([]rune(got.(string))); n != MaxHTTPExtractRunes {
		t.Errorf("extracted strings are bounded: %d runes", n)
	}
}
