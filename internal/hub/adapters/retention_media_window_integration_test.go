package adapters_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	auditadapters "github.com/omnira/omnira/internal/audit/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	retentionadapters "github.com/omnira/omnira/internal/retention/adapters"
	retentionapp "github.com/omnira/omnira/internal/retention/application"
	"github.com/omnira/omnira/internal/retention/domain"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

// CP.02 (owner decision, migration 242): the media window of an organization follows its policy ONLY when an administrator set it explicitly.
// One rule (domain.EffectiveMedia) feeds the screen (GET /retention media_sweep), the simulation (what the sweep would erase) and — through the SQL function
// retention_media_cutoff, which this test compares with it — the sweeps themselves.
func TestRetentionMediaWindowIsExplicitOneRuleForScreenSimulationAndSweep(t *testing.T) {
	w := newWorld(t)
	admin := w.tenantMember("A", "tenant_admin", "active")

	build := func(mediaFromPolicy bool) http.Handler {
		repo := auditadapters.NewPostgresAuditEventRepository(w.app)
		svc := retentionapp.NewService(retentionadapters.NewStore(w.app), retentionadapters.NewAuditor(repo), false).WithMediaSweep(mediaFromPolicy, 0)
		h := retentionadapters.NewHandler(w.app, svc, repo)
		authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(w.app), tenancyadapters.NewPostgresTenantRepository(w.app))
		session := tenancyadapters.AuthorizationMiddleware(w.app, authz)
		mux := http.NewServeMux()
		h.Routes(mux, func(fn http.HandlerFunc) http.Handler { return session(fn) })
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
				r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
			}
			mux.ServeHTTP(rw, r)
		})
	}
	keyOn, keyOff := build(true), build(false)
	do := func(h http.Handler, method, path, body string) (int, map[string]any, string) {
		req := httptest.NewRequest(method, "/api/v1/tenants/"+w.tenant["A"].String()+"/retention"+path, strings.NewReader(body))
		req.Header.Set("X-Test-User", admin.String())
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		var m map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &m)
		return rec.Code, m, rec.Body.String()
	}
	sweepOf := func(m map[string]any) map[string]any { s, _ := m["media_sweep"].(map[string]any); return s }
	policyOf := func(m map[string]any) map[string]any { s, _ := m["policy"].(map[string]any); return s }
	mustPut := func(h http.Handler, body string) map[string]any {
		t.Helper()
		code, m, b := do(h, "PUT", "", body)
		if code != 200 {
			t.Fatalf("PUT %s: %d %s", body, code, b)
		}
		return m
	}

	// inbound media of the tenant: 100 days old and clean (past 60, inside 180)
	msg := uuid.New()
	w.exec(`INSERT INTO messages (id, tenant_id, conversation_id, direction, message_type, body, media_ref, mime_type, status) VALUES ($1,$2,$3,'inbound','image','','http://localhost:3000/api/files/s/x','image/jpeg','received')`, msg, w.tenant["A"], w.conv["A"])
	w.exec(`UPDATE message_media SET status='clean', created_at = now() - interval '100 days' WHERE message_id=$1`, msg)
	pastRetention := func(h http.Handler) float64 {
		t.Helper()
		code, m, b := do(h, "POST", "/simulate", "")
		if code != 200 {
			t.Fatalf("simulate: %d %s", code, b)
		}
		rep := m["report"].(map[string]any)
		if rep["media_sweep"] == nil {
			t.Fatalf("the stored report must say which media window it used: %s", b)
		}
		return rep["media_files"].(map[string]any)["past_retention"].(float64)
	}

	// ---- nothing saved: the legacy 60 days, whatever the key ----
	code, m, b := do(keyOn, "GET", "", "")
	if code != 200 || sweepOf(m)["source"] != "legacy_60d" || sweepOf(m)["effective_days"] != float64(60) || sweepOf(m)["why"] != "no_explicit_media_days" || sweepOf(m)["from_policy_enabled"] != true {
		t.Fatalf("nothing saved, key on: %d %s", code, b)
	}
	if pastRetention(keyOn) != 1 {
		t.Fatal("the simulation must use the sweep's 60 days: a 100-day file is past retention")
	}

	// ---- the simulation applies the audio window too: 100 days is past retention for an image, not for an audio ----
	w.exec(`UPDATE message_media SET kind='audio' WHERE message_id=$1`, msg)
	if s := sweepOf(m); s["audio_days"] != float64(120) || s["audio_untranscribed_days"] != float64(180) || pastRetention(keyOn) != 0 {
		t.Fatalf("audio window: %v", s)
	}
	w.exec(`UPDATE message_media SET kind='image' WHERE message_id=$1`, msg)

	// ---- saving ANOTHER field creates the row with the displayed default media_days=180: it must NOT become the window ----
	m = mustPut(keyOn, `{"copilot_private_days":60}`)
	if policyOf(m)["media_days"] != float64(180) || policyOf(m)["media_days_explicit"] != false {
		t.Fatalf("the stored default must not be explicit: %v", policyOf(m))
	}
	if s := sweepOf(m); s["source"] != "legacy_60d" || s["effective_days"] != float64(60) || s["policy_explicit"] != false || s["why"] != "no_explicit_media_days" {
		t.Fatalf("a row created by another field must keep the legacy window: %v", s)
	}
	if pastRetention(keyOn) != 1 {
		t.Fatal("simulation after saving another field: still 60 days")
	}

	// ---- the administrator sets the media period on purpose (K3G reference: 180) ----
	m = mustPut(keyOn, `{"media_days":180}`)
	if s := sweepOf(m); s["source"] != "policy" || s["effective_days"] != float64(180) || s["policy_explicit"] != true || s["why"] != "explicit_policy" {
		t.Fatalf("explicit 180: %v", s)
	}
	if policyOf(m)["media_days_explicit"] != true {
		t.Fatalf("explicit flag: %v", policyOf(m))
	}
	if pastRetention(keyOn) != 0 {
		t.Fatal("the simulation must follow the explicit 180 days exactly like the sweep: a 100-day file is not past retention")
	}
	// with the server key off the same row changes nothing: legacy 60 for everybody
	if code, m, _ := do(keyOff, "GET", "", ""); code != 200 || sweepOf(m)["source"] != "legacy_60d" || sweepOf(m)["why"] != "server_switch_off" || sweepOf(m)["effective_days"] != float64(60) {
		t.Fatalf("key off: %v", sweepOf(m))
	}
	if pastRetention(keyOff) != 1 {
		t.Fatal("key off: the simulation counts with the legacy 60 days")
	}

	// ---- back to the inherited default without losing the stored number ----
	m = mustPut(keyOn, `{"media_days_explicit":false}`)
	if s := sweepOf(m); s["source"] != "legacy_60d" || s["effective_days"] != float64(60) || policyOf(m)["media_days"] != float64(180) || policyOf(m)["media_days_explicit"] != false {
		t.Fatalf("inherit again: %v / %v", s, policyOf(m))
	}
	// explicit=true with no number marks the current value as the organization's own
	if s := sweepOf(mustPut(keyOn, `{"media_days_explicit":true}`)); s["source"] != "policy" || s["effective_days"] != float64(180) {
		t.Fatalf("explicit without a number: %v", s)
	}
	// a number together with "not explicit" is contradictory
	if code, _, b := do(keyOn, "PUT", "", `{"media_days":90,"media_days_explicit":false}`); code != 422 {
		t.Fatalf("contradictory body: %d %s", code, b)
	}
	// out of range is still refused, and refused values change nothing
	if code, _, b := do(keyOn, "PUT", "", `{"media_days":3}`); code != 422 {
		t.Fatalf("out of range: %d %s", code, b)
	}

	// ---- the SQL rule the sweeps apply equals the Go rule the screen and the simulation use, in every state ----
	for _, state := range []struct {
		name     string
		row      bool
		explicit bool
		days     int
	}{
		{"no row", false, false, 0}, {"row, implicit default", true, false, 180}, {"row, implicit stored 30", true, false, 30},
		{"explicit 180", true, true, 180}, {"explicit 30", true, true, 30}, {"explicit 3650", true, true, 3650},
	} {
		w.exec(`DELETE FROM tenant_retention_policies WHERE tenant_id=$1`, w.tenant["A"])
		if state.row {
			w.exec(`INSERT INTO tenant_retention_policies (tenant_id, media_days, media_days_explicit) VALUES ($1,$2,$3)`, w.tenant["A"], state.days, state.explicit)
		}
		for _, keyIsOn := range []bool{false, true} {
			var cutoff time.Time
			legacy := time.Now().Add(-60 * 24 * time.Hour)
			w.must(w.owner.QueryRow(w.ctx, `SELECT retention_media_cutoff($1, $2, $3)`, w.tenant["A"], legacy, keyIsOn).Scan(&cutoff))
			p := domain.Defaults()
			if state.row {
				p.MediaDays, p.MediaDaysExplicit = state.days, state.explicit
			}
			days, source, _ := domain.EffectiveMedia(keyIsOn, p, domain.LegacyMediaDays)
			want := time.Now().Add(-time.Duration(days) * 24 * time.Hour)
			if d := cutoff.Sub(want); d > 2*time.Minute || d < -2*time.Minute {
				t.Fatalf("%s, key=%v: the sweep's SQL cutoff (%s) differs from the Go rule's %d days (%s)", state.name, keyIsOn, cutoff, days, want)
			}
			withText, withoutText := domain.EffectiveAudio(days, source)
			for _, f := range []struct {
				kind, status string
				transcribed  bool
				days         int
			}{{"audio", "clean", true, withText}, {"audio", "clean", false, withoutText}, {"audio", "quarantined", false, days}, {"image", "clean", false, days}} {
				w.must(w.owner.QueryRow(w.ctx, `SELECT retention_media_file_cutoff($1, $2, $3, $4, $5, $6)`, w.tenant["A"], legacy, keyIsOn, f.kind, f.status, f.transcribed).Scan(&cutoff))
				want := time.Now().Add(-time.Duration(f.days) * 24 * time.Hour)
				if d := cutoff.Sub(want); d > 2*time.Minute || d < -2*time.Minute {
					t.Fatalf("%s, key=%v, %+v: the sweep's SQL cutoff is %s, the Go rule says %s", state.name, keyIsOn, f, cutoff, want)
				}
			}
		}
	}
}
