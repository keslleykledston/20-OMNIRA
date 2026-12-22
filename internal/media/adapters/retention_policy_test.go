package adapters

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

// CP.02 — ONE source of truth for the media file windows, on real Postgres under the runtime role (FORCE RLS):
//   * switch OFF (default): the sweep keeps the window the caller passes (60 days) whatever the tenant's saved policy says — today's behaviour;
//   * switch ON: each tenant's media_days decides (default 180), per tenant, never across tenants;
//   * a legal hold protects in BOTH modes, tenant-wide or on one conversation, and a released hold stops protecting;
//   * nothing is deleted by the lookup itself, and no other table is touched.

func (e *menv) ageMedia(msg uuid.UUID, days int) {
	e.exec(`UPDATE message_media SET status='clean', created_at = now() - make_interval(days => $2) WHERE message_id=$1`, msg, days)
}

// setPolicy saves an EXPLICIT media period (what an administrator's PUT media_days does, migration 242).
func (e *menv) setPolicy(tenant uuid.UUID, mediaDays int) {
	e.exec(`INSERT INTO tenant_retention_policies(tenant_id, media_days, media_days_explicit) VALUES($1,$2,true)
	        ON CONFLICT (tenant_id) DO UPDATE SET media_days = EXCLUDED.media_days, media_days_explicit = true`, tenant, mediaDays)
}

// setInheritedPolicy stores a row that the administrator created by saving something ELSE (the product default media_days = 180 is only displayed).
func (e *menv) setInheritedPolicy(tenant uuid.UUID) {
	e.exec(`INSERT INTO tenant_retention_policies(tenant_id, enforcement_enabled) VALUES($1,true)
	        ON CONFLICT (tenant_id) DO UPDATE SET enforcement_enabled = true, media_days_explicit = false`, tenant)
}

func (e *menv) hold(tenant uuid.UUID, conversation *uuid.UUID) uuid.UUID {
	id := uuid.New()
	scope := "tenant"
	if conversation != nil {
		scope = "conversation"
	}
	e.exec(`INSERT INTO retention_legal_holds(id, tenant_id, scope, conversation_id, reason) VALUES($1,$2,$3,$4,'litígio em andamento')`, id, tenant, scope, conversation)
	return id
}

func (e *menv) expired(repo *PostgresRepository, tenant uuid.UUID) map[uuid.UUID]bool {
	e.t.Helper()
	got, err := repo.ExpiredFiles(e.ctx, time.Now().Add(-60*24*time.Hour), 100)
	if err != nil {
		e.t.Fatal(err)
	}
	out := map[uuid.UUID]bool{}
	for _, w := range got {
		if w.TenantID == tenant {
			out[w.MessageID] = true
		}
	}
	return out
}

func TestInboundMediaSweepKeepsTheFixedWindowUntilTheSwitchIsOn(t *testing.T) {
	e := newMEnv(t)
	tenant, conv := e.tenant()
	old := e.message(tenant, conv, "inbound", "http://localhost:3000/api/files/s/old")
	recent := e.message(tenant, conv, "inbound", "http://localhost:3000/api/files/s/recent")
	e.ageMedia(old, 100)
	e.ageMedia(recent, 30)
	e.setPolicy(tenant, 365) // the tenant asked for a year; the legacy sweep must not care while the switch is off

	got := e.expired(NewPostgresRepository(e.app), tenant)
	if !got[old] || got[recent] {
		t.Fatalf("switch off must keep the 60-day window: expired=%v (want only the 100-day file)", got)
	}
}

func TestInboundMediaSweepFollowsThePerTenantPolicyWhenTheSwitchIsOn(t *testing.T) {
	e := newMEnv(t)
	a, convA := e.tenant()
	b, convB := e.tenant()
	a100 := e.message(a, convA, "inbound", "http://localhost:3000/api/files/s/a100")
	a200 := e.message(a, convA, "inbound", "http://localhost:3000/api/files/s/a200")
	b100 := e.message(b, convB, "inbound", "http://localhost:3000/api/files/s/b100")
	a45 := e.message(a, convA, "inbound", "http://localhost:3000/api/files/s/a45")
	e.ageMedia(a45, 45)
	e.ageMedia(a100, 100)
	e.ageMedia(a200, 200)
	e.ageMedia(b100, 100)
	e.setPolicy(b, 30) // tenant B explicitly keeps media for 30 days only; tenant A has no saved policy -> legacy 60 days, NOT the displayed default 180

	repo := NewPostgresRepository(e.app).WithRetentionPolicy(true)
	gotA := e.expired(repo, a)
	if !gotA[a100] || !gotA[a200] {
		t.Fatalf("tenant A (no explicit period -> legacy 60d): expired=%v, want both the 100- and 200-day files", gotA)
	}
	gotB := e.expired(repo, b)
	if !gotB[b100] {
		t.Fatalf("tenant B (30d): the 100-day file must be eligible, got %v", gotB)
	}
	// B's 30-day policy must not leak into A: A's 45-day file (past B's 30, inside A's legacy 60) is kept.
	if gotA[a45] {
		t.Fatal("tenant B's policy leaked into tenant A")
	}
}

// Owner decision (a)/(d): with the key ON, an organization WITHOUT an explicit media period keeps the legacy 60 days — a row that exists because something
// else was saved (the enforcement switch; the product default 180 stored with it) must not stretch the window to 180. Fails on migration 240's COALESCE(media_days, 180).
func TestInboundMediaSweepIgnoresAPolicyRowWithoutAnExplicitMediaPeriod(t *testing.T) {
	e := newMEnv(t)
	tenant, conv := e.tenant()
	m45 := e.message(tenant, conv, "inbound", "http://localhost:3000/api/files/s/m45")
	m100 := e.message(tenant, conv, "inbound", "http://localhost:3000/api/files/s/m100")
	m200 := e.message(tenant, conv, "inbound", "http://localhost:3000/api/files/s/m200")
	e.ageMedia(m45, 45)
	e.ageMedia(m100, 100)
	e.ageMedia(m200, 200)
	repo := NewPostgresRepository(e.app).WithRetentionPolicy(true)

	check := func(label string, want100 bool) {
		t.Helper()
		got := e.expired(repo, tenant)
		if got[m45] || got[m100] != want100 || !got[m200] {
			t.Fatalf("%s: expired=%v (45d kept; 100d eligible=%v; 200d eligible)", label, got, want100)
		}
	}
	e.setInheritedPolicy(tenant) // media_days stored = 180 (the default), explicit = false
	if n := e.count(`SELECT media_days FROM tenant_retention_policies WHERE tenant_id=$1`, tenant); n != 180 {
		t.Fatalf("test premise: the stored media_days is the default 180, got %d", n)
	}
	check("row with the implicit default", true)

	e.setPolicy(tenant, 180) // the SAME 180, now chosen on purpose (the K3G reference)
	check("explicit 180", false)

	e.exec(`UPDATE tenant_retention_policies SET media_days_explicit = false WHERE tenant_id=$1`, tenant) // back to inheriting
	check("explicit flag cleared", true)
}

func TestLegalHoldProtectsInboundMediaInBothModesAndReleaseLiftsIt(t *testing.T) {
	for _, onPolicy := range []bool{false, true} {
		name := map[bool]string{false: "switch off", true: "switch on"}[onPolicy]
		t.Run(name, func(t *testing.T) {
			e := newMEnv(t)
			tenant, convHeld := e.tenant()
			// a second conversation of the same tenant, not held
			var contact uuid.UUID
			if err := e.seed.QueryRow(e.ctx, `SELECT contact_id FROM conversations WHERE id=$1`, convHeld).Scan(&contact); err != nil {
				t.Fatal(err)
			}
			convFree := uuid.New()
			e.exec(`INSERT INTO conversations(id,tenant_id,contact_id,status) VALUES($1,$2,$3,'open')`, convFree, tenant, contact)
			held := e.message(tenant, convHeld, "inbound", "http://localhost:3000/api/files/s/held")
			free := e.message(tenant, convFree, "inbound", "http://localhost:3000/api/files/s/free")
			e.ageMedia(held, 400)
			e.ageMedia(free, 400)
			repo := NewPostgresRepository(e.app).WithRetentionPolicy(onPolicy)

			holdID := e.hold(tenant, &convHeld)
			got := e.expired(repo, tenant)
			if got[held] || !got[free] {
				t.Fatalf("conversation hold must protect only its conversation: %v", got)
			}
			e.exec(`UPDATE retention_legal_holds SET released_at=now() WHERE id=$1`, holdID)
			if got := e.expired(repo, tenant); !got[held] {
				t.Fatalf("a released hold must stop protecting: %v", got)
			}
			e.hold(tenant, nil)
			if got := e.expired(repo, tenant); len(got) != 0 {
				t.Fatalf("a tenant-wide hold must protect every file of the tenant: %v", got)
			}
		})
	}
}

func TestOutboundSweepFollowsPolicyAndHonoursHolds(t *testing.T) {
	e := newMEnv(t)
	tenant, conv := e.tenant()
	user := e.member(tenant)
	dir := t.TempDir()
	files, err := NewOutboundFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	mk := func(ageDays int) uuid.UUID {
		msg := uuid.New()
		e.exec(`INSERT INTO messages(id,tenant_id,conversation_id,direction,message_type,body,status) VALUES($1,$2,$3,'outbound','document','', 'sent')`, msg, tenant, conv)
		id := uuid.New()
		e.exec(`INSERT INTO message_outbound_media(id,tenant_id,conversation_id,uploaded_by,kind,mime,size_bytes,sha256,message_id,created_at)
		        VALUES($1,$2,$3,$4,'document','application/pdf',3,$5,$6, now() - make_interval(days => $7))`,
			id, tenant, conv, user, "0000000000000000000000000000000000000000000000000000000000000000", msg, ageDays)
		if err := os.MkdirAll(filepath.Join(dir, tenant.String()), 0o700); err != nil {
			t.Fatal(err)
		}
		return id
	}
	purged := func(id uuid.UUID) bool {
		return e.count(`SELECT count(*) FROM message_outbound_media WHERE id=$1 AND file_purged_at IS NOT NULL`, id) == 1
	}
	e.setPolicy(tenant, 365)

	// Switch off: the 60-day window applies whatever the tenant saved.
	old := mk(100)
	if _, p, err := NewOutboundSweeper(e.app, files, 60*24*time.Hour).Once(e.ctx); err != nil || p < 1 || !purged(old) {
		t.Fatalf("switch off: legacy window must purge a 100-day file (purged=%d err=%v)", p, err)
	}

	// Switch on: the tenant's 365 days keep a 100-day file, but a 400-day one goes.
	keep, gone := mk(100), mk(400)
	if _, _, err := NewOutboundSweeper(e.app, files, 60*24*time.Hour).WithRetentionPolicy(true).Once(e.ctx); err != nil {
		t.Fatal(err)
	}
	if purged(keep) || !purged(gone) {
		t.Fatalf("switch on: want 100d kept and 400d purged, got keep=%v gone=%v", purged(keep), purged(gone))
	}

	// A hold protects in both modes.
	e.hold(tenant, &conv)
	held := mk(400)
	if _, _, err := NewOutboundSweeper(e.app, files, 60*24*time.Hour).WithRetentionPolicy(true).Once(e.ctx); err != nil {
		t.Fatal(err)
	}
	if purged(held) {
		t.Fatal("a legal hold must protect sent outbound files")
	}
	if _, _, err := NewOutboundSweeper(e.app, files, 60*24*time.Hour).Once(e.ctx); err != nil {
		t.Fatal(err)
	}
	if purged(held) {
		t.Fatal("a legal hold must protect sent outbound files with the switch off too")
	}
}

// ADR-0016 (amendment of 2026-12-22): an audio is kept 120 days, and 60 more while its words exist nowhere else; the other files keep their window.
func TestAudioWithoutATranscriptOutlivesTheOneThatHasIt(t *testing.T) {
	e := newMEnv(t)
	a, convA := e.tenant()
	b, convB := e.tenant()
	mk := func(tenant, conv uuid.UUID, kind, transcript string, days int) uuid.UUID {
		m := e.message(tenant, conv, "inbound", "http://localhost:3000/api/files/s/"+uuid.NewString())
		e.ageMedia(m, days)
		e.exec(`UPDATE message_media SET kind=$2 WHERE message_id=$1`, m, kind)
		e.exec(`DELETE FROM message_media_analysis WHERE message_id=$1`, m)
		if transcript != "" {
			body := ""
			if transcript == "done" {
				body = "bom dia"
			}
			e.exec(`INSERT INTO message_media_analysis(tenant_id,message_id,kind,status,body) VALUES($1,$2,'transcript',$3,$4)`, tenant, m, transcript, body)
		}
		return m
	}
	type file struct {
		name string
		id   uuid.UUID
		gone bool
	}
	filesA := []file{
		{"image 100d", mk(a, convA, "image", "", 100), true},
		{"transcribed 100d", mk(a, convA, "audio", "done", 100), false},
		{"transcribed 130d", mk(a, convA, "audio", "done", 130), true},
		{"failed 130d", mk(a, convA, "audio", "failed", 130), false},
		{"pending 130d", mk(a, convA, "audio", "pending", 130), false},
		{"empty 130d", mk(a, convA, "audio", "empty", 130), false},
		{"no transcript row 130d", mk(a, convA, "audio", "", 130), false},
		{"failed 200d", mk(a, convA, "audio", "failed", 200), true},
	}
	e.setPolicy(b, 30) // B chose 30 days: its own period rules, plus the 60 days of an audio without a transcript
	filesB := []file{
		{"B transcribed 45d", mk(b, convB, "audio", "done", 45), true},
		{"B failed 45d", mk(b, convB, "audio", "failed", 45), false},
		{"B failed 100d", mk(b, convB, "audio", "failed", 100), true},
	}
	repo := NewPostgresRepository(e.app).WithRetentionPolicy(true)
	gotA, gotB := e.expired(repo, a), e.expired(repo, b)
	for _, f := range filesA {
		if gotA[f.id] != f.gone {
			t.Errorf("%s: eligible=%v, want %v", f.name, gotA[f.id], f.gone)
		}
	}
	for _, f := range filesB {
		if gotB[f.id] != f.gone {
			t.Errorf("%s: eligible=%v, want %v", f.name, gotB[f.id], f.gone)
		}
	}

	// The erase re-checks the same rule: a transcript that is gone by then (listed as done, requeued since) keeps the file.
	cutoff := time.Now().Add(-60 * 24 * time.Hour)
	cands, err := repo.ExpiredFiles(e.ctx, cutoff, 100)
	if err != nil {
		t.Fatal(err)
	}
	target := filesA[2].id
	e.exec(`UPDATE message_media_analysis SET status='pending', body='' WHERE message_id=$1`, target)
	for _, w := range cands {
		if w.MessageID != target {
			continue
		}
		purged, err := repo.PurgeFile(e.ctx, w, cutoff, func() error { t.Error("the file must not be removed"); return nil })
		if err != nil || purged {
			t.Fatalf("purged=%v err=%v", purged, err)
		}
	}
}

func TestSentAudioIsKeptLongerThanSentDocuments(t *testing.T) {
	e := newMEnv(t)
	tenant, conv := e.tenant()
	user := e.member(tenant)
	files, err := NewOutboundFiles(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mk := func(kind, mime string, ageDays int) uuid.UUID {
		msg, id := uuid.New(), uuid.New()
		e.exec(`INSERT INTO messages(id,tenant_id,conversation_id,direction,message_type,body,status) VALUES($1,$2,$3,'outbound',$4,'','sent')`, msg, tenant, conv, kind)
		e.exec(`INSERT INTO message_outbound_media(id,tenant_id,conversation_id,uploaded_by,kind,mime,size_bytes,sha256,message_id,created_at)
		        VALUES($1,$2,$3,$4,$5,$6,3,repeat('0',64),$7, now() - make_interval(days => $8))`, id, tenant, conv, user, kind, mime, msg, ageDays)
		return id
	}
	doc, audio, oldAudio := mk("document", "application/pdf", 100), mk("audio", "audio/ogg", 130), mk("audio", "audio/ogg", 200)
	if _, _, err := NewOutboundSweeper(e.app, files, 60*24*time.Hour).Once(e.ctx); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[uuid.UUID]int{doc: 1, audio: 0, oldAudio: 1} {
		if got := e.count(`SELECT count(*) FROM message_outbound_media WHERE id=$1 AND file_purged_at IS NOT NULL`, id); got != want {
			t.Errorf("doc=%s audio=%s old=%s: %s purged=%d, want %d", doc, audio, oldAudio, id, got, want)
		}
	}
}
