package connectors

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/omnira/omnira/internal/channels/ports"
)

// "Testar conexão" do IXC precisa provar autenticação de verdade, não só que
// algum HTTP respondeu 200. Os casos abaixo usam FIXTURES no formato da
// documentação pública (https://wikiapiprovedor.ixcsoft.com.br/, form
// "cliente", exemplo cURL "Listar"): POST <base>/cliente, header
// "ixcsoft: listar", Basic base64("<id do usuário>:<token>"), resposta com a
// chave "registros". Fixture não é homologação: provam o adapter, não o IXC.

// ixcListFixture — FIXTURE: listagem de 1 cliente, só campos documentados.
const ixcListFixture = `{"page":"1","total":"1","registros":[{"id":"1","razao":"FIXTURE","ativo":"S"}]}`

func ixcProbeServer(t *testing.T, status int, body string, seen *http.Request) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen != nil {
			*seen = *r.Clone(context.Background())
			var q map[string]any
			_ = json.NewDecoder(r.Body).Decode(&q)
			seen.Form = map[string][]string{}
			for k, v := range q {
				if s, ok := v.(string); ok {
					seen.Form[k] = []string{s}
				}
			}
		}
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func probeIXC(srvURL string) error {
	return IXCProbe{Timeout: 2 * time.Second}.Probe(context.Background(), map[string]string{
		"base_url": srvURL, "user": "6", "token": "abc123",
	})
}

func TestIXCProbeSendsDocumentedAuthenticatedListing(t *testing.T) {
	var seen http.Request
	srv := ixcProbeServer(t, http.StatusOK, ixcListFixture, &seen)
	if err := probeIXC(srv.URL); err != nil {
		t.Fatalf("listagem autenticada válida deveria passar: %v", err)
	}
	if seen.Method != http.MethodPost || !strings.HasSuffix(seen.URL.Path, "/cliente") {
		t.Fatalf("sonda deveria ser POST /cliente, foi %s %s", seen.Method, seen.URL.Path)
	}
	if seen.Header.Get("ixcsoft") != "listar" {
		t.Fatalf("sonda sem header ixcsoft: listar")
	}
	if got, want := seen.Header.Get("Authorization"), "Basic "+base64.StdEncoding.EncodeToString([]byte("6:abc123")); got != want {
		t.Fatalf("Authorization = %q, esperado %q", got, want)
	}
	if seen.Form.Get("rp") != "1" {
		t.Fatalf("sonda deve pedir 1 registro (inócua), pediu rp=%q", seen.Form.Get("rp"))
	}
}

func TestIXCProbeReportsRejectedCredentialAsAuthentication(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusForbidden} {
		srv := ixcProbeServer(t, status, "", nil)
		err := probeIXC(srv.URL)
		if !errors.Is(err, ports.ErrAuthentication) {
			t.Fatalf("status %d → %v, esperado ports.ErrAuthentication", status, err)
		}
	}
}

// Um 200 que não é resposta do webservice (página de login, nginx padrão,
// proxy, JSON qualquer) não pode virar "conexão OK".
func TestIXCProbeRejectsNonWebserviceResponses(t *testing.T) {
	for name, body := range map[string]string{
		"html":           "<html><body>Login</body></html>",
		"json vazio":     "{}",
		"json alheio":    `{"status":"ok"}`,
		"erro do ixc":    `{"type":"error","message":"Usuário sem permissão"}`,
		"lista nao-obj":  `[]`,
		"total nulo":     `{"total":null}`,
		"total texto":    `{"total":"abc"}`,
		"total objeto":   `{"total":{}}`,
		"total negativo": `{"total":-1}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv := ixcProbeServer(t, http.StatusOK, body, nil)
			if err := probeIXC(srv.URL); err == nil {
				t.Fatalf("resposta %q não deveria validar a conexão", body)
			}
		})
	}
}

func TestIXCProbeAcceptsEmptyListingWithNumericTotal(t *testing.T) {
	for _, body := range []string{`{"page":"1","total":"0"}`, `{"total":0}`} {
		srv := ixcProbeServer(t, http.StatusOK, body, nil)
		if err := probeIXC(srv.URL); err != nil {
			t.Fatalf("listagem vazia %q deveria validar: %v", body, err)
		}
	}
}
