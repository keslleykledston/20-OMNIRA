package application

import "testing"

// Plain http for a CRM base URL is accepted only for this machine (any loopback address, so a second throwaway stack can use 127.0.0.2); never for another host.
func TestNormalizeBaseURLHTTPOnlyForLoopback(t *testing.T) {
	for _, ok := range []string{"http://127.0.0.1:8443", "http://127.0.0.3:8443", "http://localhost:8443", "http://[::1]:8443", "https://crm.example.com"} {
		if _, err := normalizeBaseURL(ok); err != nil {
			t.Errorf("%s refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"http://10.0.0.5:8443", "http://128.0.0.1:8443", "http://crm.example.com", "http://127.0.0.1.evil.test"} {
		if _, err := normalizeBaseURL(bad); err == nil {
			t.Errorf("%s accepted", bad)
		}
	}
}
