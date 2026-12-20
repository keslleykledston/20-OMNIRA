package waha_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/omnira/omnira/internal/channels/adapters/waha"
	"github.com/omnira/omnira/internal/channels/ports"
)

// PILOT.4C §12: the read-only session status contract, exercised against a
// fake WAHA HTTP server — no real provider mutation, no QR/session lifecycle.
func newStatusServer(t *testing.T, handler http.HandlerFunc) *waha.SessionController {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	client, err := waha.NewClient(srv.URL, "secret", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	provider, err := waha.NewProvider(client)
	if err != nil {
		t.Fatal(err)
	}
	return waha.NewSessionController(provider)
}

func TestSessionControllerStatusWorking(t *testing.T) {
	ctrl := newStatusServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"name":"session","status":"WORKING"}`))
	})
	status, err := ctrl.Status(context.Background(), wahaConnection())
	if err != nil || status != ports.SessionWorking {
		t.Fatalf("status=%q err=%v, want working", status, err)
	}
}

func TestSessionControllerStatusNonWorking(t *testing.T) {
	for _, tc := range []struct {
		wahaStatus string
		want       ports.SessionStatus
	}{
		{"SCAN_QR_CODE", ports.SessionNeedsQR},
		{"STARTING", ports.SessionStarting},
		{"STOPPED", ports.SessionStopped},
		{"FAILED", ports.SessionFailed},
		{"some-unrecognized-future-value", ports.SessionFailed}, // fail-safe default, not a panic or silent WORKING
	} {
		t.Run(tc.wahaStatus, func(t *testing.T) {
			ctrl := newStatusServer(t, func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(`{"name":"session","status":"` + tc.wahaStatus + `"}`))
			})
			status, err := ctrl.Status(context.Background(), wahaConnection())
			if err != nil || status != tc.want {
				t.Fatalf("status=%q err=%v, want %q", status, err, tc.want)
			}
		})
	}
}

func TestSessionControllerStatusProviderUnreachable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := srv.URL
	srv.Close() // guarantees connection refused, not a slow/flaky timeout
	client, err := waha.NewClient(url, "secret", srv.Client())
	if err != nil {
		t.Fatal(err)
	}
	provider, err := waha.NewProvider(client)
	if err != nil {
		t.Fatal(err)
	}
	ctrl := waha.NewSessionController(provider)
	status, err := ctrl.Status(context.Background(), wahaConnection())
	if err == nil {
		t.Fatalf("expected an error for an unreachable provider, got status=%q", status)
	}
	if !errors.Is(err, waha.ErrProviderUnavailable) && !errors.Is(err, waha.ErrTransient) {
		t.Fatalf("expected ErrProviderUnavailable/ErrTransient, got %v", err)
	}
}

func TestSessionControllerStatusMalformedResponse(t *testing.T) {
	ctrl := newStatusServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{not json`))
	})
	status, err := ctrl.Status(context.Background(), wahaConnection())
	if err == nil {
		t.Fatalf("expected a decode error, got status=%q", status)
	}
	if !errors.Is(err, waha.ErrUnknown) {
		t.Fatalf("expected ErrUnknown for a malformed response, got %v", err)
	}
}

func TestSessionControllerStatusAuthenticationFailure(t *testing.T) {
	ctrl := newStatusServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
	})
	status, err := ctrl.Status(context.Background(), wahaConnection())
	if err == nil {
		t.Fatalf("expected an authentication error, got status=%q", status)
	}
	if !errors.Is(err, waha.ErrAuthentication) {
		t.Fatalf("expected ErrAuthentication, got %v", err)
	}
}

// ADR-0063: removing a connection deletes its provider session. A paired session has its device unlinked first; a session the
// provider does not know is already the outcome asked for; a provider that cannot be reached is an error (nothing is assumed).
func TestSessionControllerDelete(t *testing.T) {
	for _, tc := range []struct {
		name       string
		status     int
		wahaStatus string
		logoutCode int
		want       []string
		transient  bool
	}{
		{name: "paired session: logout then delete", status: 200, wahaStatus: "WORKING", logoutCode: 200, want: []string{"GET", "POST logout", "DELETE"}},
		{name: "device already unlinked: logout fails, session is still deleted", status: 200, wahaStatus: "WORKING", logoutCode: 422, want: []string{"GET", "POST logout", "DELETE"}},
		{name: "waiting for QR: nothing to unlink", status: 200, wahaStatus: "SCAN_QR_CODE", want: []string{"GET", "DELETE"}},
		{name: "failed session", status: 200, wahaStatus: "FAILED", want: []string{"GET", "DELETE"}},
		{name: "unknown session: nothing to do", status: 404, want: []string{"GET"}},
		{name: "provider down: error, no delete", status: 503, want: []string{"GET"}, transient: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls []string
			ctrl := newStatusServer(t, func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodGet:
					calls = append(calls, "GET")
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(`{"name":"session","status":"` + tc.wahaStatus + `"}`))
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/logout"):
					calls = append(calls, "POST logout")
					w.WriteHeader(tc.logoutCode)
				case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/api/sessions/omnira_"):
					calls = append(calls, "DELETE")
				default:
					t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
				}
			})
			err := ctrl.Delete(context.Background(), wahaConnection())
			if tc.transient != (err != nil) || (tc.transient && !errors.Is(err, ports.ErrTransient)) {
				t.Fatalf("err=%v, transient wanted=%v", err, tc.transient)
			}
			if strings.Join(calls, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("calls=%v, want %v", calls, tc.want)
			}
		})
	}
}

// ADR-0063: only a phone JID identifies the paired number; the device index is not part of it and a privacy id is not a number at all.
func TestSessionControllerAccount(t *testing.T) {
	for id, want := range map[string]string{
		"559291110000@c.us":              "559291110000",
		"559291110000:12@s.whatsapp.net": "559291110000",
		"559291110000":                   "559291110000",
		"123456789012345@lid":            "",
		"559291110000@newsletter":        "",
	} {
		ctrl := newStatusServer(t, func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte(`{"id":"` + id + `","pushName":"x"}`))
		})
		got, err := ctrl.Account(context.Background(), wahaConnection())
		if err != nil || got != want {
			t.Errorf("Account(%q) = %q, %v; want %q", id, got, err, want)
		}
	}
}
