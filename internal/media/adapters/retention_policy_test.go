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

func (e *menv) setPolicy(tenant uuid.UUID, mediaDays int) {
	e.exec(`INSERT INTO tenant_retention_policies(tenant_id, media_days) VALUES($1,$2)
	        ON CONFLICT (tenant_id) DO UPDATE SET media_days = EXCLUDED.media_days`, tenant, mediaDays)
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
	e.ageMedia(a100, 100)
	e.ageMedia(a200, 200)
	e.ageMedia(b100, 100)
	e.setPolicy(b, 30) // tenant B keeps media for 30 days only; tenant A has no saved policy -> product default 180

	repo := NewPostgresRepository(e.app).WithRetentionPolicy(true)
	gotA := e.expired(repo, a)
	if gotA[a100] || !gotA[a200] {
		t.Fatalf("tenant A (default 180d): expired=%v, want only the 200-day file", gotA)
	}
	gotB := e.expired(repo, b)
	if !gotB[b100] {
		t.Fatalf("tenant B (30d): the 100-day file must be eligible, got %v", gotB)
	}
	// B's short policy must not leak into A: A's 100-day file is still kept.
	if gotA[a100] {
		t.Fatal("tenant B's policy leaked into tenant A")
	}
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
