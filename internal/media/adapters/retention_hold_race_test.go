package adapters

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"
)

// CP.07 (Codex round 1, HIGH) — a legal hold created AFTER the sweep listed its candidates, and before the file is physically removed, must still
// protect the file. The erase re-checks eligibility under the per-tenant retention lock that creating a hold also takes. Each test below fails on
// the previous "list, then remove, then mark" flow and passes with the locked re-check.

func TestInboundPurgeSeesAHoldCreatedAfterTheCandidateList(t *testing.T) {
	e := newMEnv(t)
	tenant, conv := e.tenant()
	msg := e.message(tenant, conv, "inbound", "http://localhost:3000/api/files/s/race")
	e.ageMedia(msg, 400)
	repo := NewPostgresRepository(e.app)
	cutoff := time.Now().Add(-60 * 24 * time.Hour)

	cands, err := repo.ExpiredFiles(e.ctx, cutoff, 100)
	if err != nil || len(cands) != 1 {
		t.Fatalf("want one candidate before the hold, got %d err=%v", len(cands), err)
	}
	e.hold(tenant, &conv) // the administrator's hold lands between the list and the erase

	removed := false
	purged, err := repo.PurgeFile(e.ctx, cands[0], cutoff, func() error { removed = true; return nil })
	if err != nil {
		t.Fatal(err)
	}
	if purged || removed {
		t.Fatalf("a hold created after the list must stop the erase (purged=%v removed=%v)", purged, removed)
	}
	if e.count(`SELECT count(*) FROM message_media WHERE message_id=$1 AND file_purged_at IS NOT NULL`, msg) != 0 {
		t.Fatal("the row must not be marked purged")
	}
}

func TestInboundPurgeWaitsForTheRetentionLockSoAHoldInProgressWins(t *testing.T) {
	e := newMEnv(t)
	tenant, conv := e.tenant()
	msg := e.message(tenant, conv, "inbound", "http://localhost:3000/api/files/s/race2")
	e.ageMedia(msg, 400)
	repo := NewPostgresRepository(e.app)
	cutoff := time.Now().Add(-60 * 24 * time.Hour)
	cands, _ := repo.ExpiredFiles(e.ctx, cutoff, 100)
	if len(cands) != 1 {
		t.Fatalf("want one candidate, got %d", len(cands))
	}

	// the administrator's transaction creates the hold and has NOT committed yet (the hold trigger holds the tenant's retention lock)
	tx, err := e.seed.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck
	if _, err := tx.Exec(e.ctx, `INSERT INTO retention_legal_holds(id, tenant_id, scope, conversation_id, reason) VALUES($1,$2,'conversation',$3,'litígio em andamento')`, uuid.New(), tenant, conv); err != nil {
		t.Fatal(err)
	}

	type result struct {
		purged  bool
		removed bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		removed := false
		p, err := repo.PurgeFile(e.ctx, cands[0], cutoff, func() error { removed = true; return nil })
		done <- result{p, removed, err}
	}()
	select {
	case r := <-done:
		t.Fatalf("the erase must wait for the hold being created, but it finished: %+v", r)
	case <-time.After(400 * time.Millisecond):
	}
	if err := tx.Commit(e.ctx); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || r.purged || r.removed {
		t.Fatalf("after the hold committed the erase must be refused: %+v", r)
	}
}

func TestOutboundPurgeWaitsForTheRetentionLockSoAHoldInProgressWins(t *testing.T) {
	e := newMEnv(t)
	tenant, conv := e.tenant()
	user := e.member(tenant)
	dir := t.TempDir()
	files, err := NewOutboundFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	msg := uuid.New()
	e.exec(`INSERT INTO messages(id,tenant_id,conversation_id,direction,message_type,body,status) VALUES($1,$2,$3,'outbound','document','', 'sent')`, msg, tenant, conv)
	id := uuid.New()
	e.exec(`INSERT INTO message_outbound_media(id,tenant_id,conversation_id,uploaded_by,kind,mime,size_bytes,sha256,message_id,created_at)
	        VALUES($1,$2,$3,$4,'document','application/pdf',3,$5,$6, now() - interval '400 days')`,
		id, tenant, conv, user, "0000000000000000000000000000000000000000000000000000000000000000", msg)
	if err := os.MkdirAll(filepath.Join(dir, tenant.String()), 0o700); err != nil {
		t.Fatal(err)
	}

	tx, err := e.seed.Begin(e.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(e.ctx) //nolint:errcheck
	if _, err := tx.Exec(e.ctx, `INSERT INTO retention_legal_holds(id, tenant_id, scope, conversation_id, reason) VALUES($1,$2,'conversation',$3,'litígio em andamento')`, uuid.New(), tenant, conv); err != nil {
		t.Fatal(err)
	}
	type result struct {
		purged int
		err    error
	}
	done := make(chan result, 1)
	go func() {
		_, p, err := NewOutboundSweeper(e.app, files, 60*24*time.Hour).Once(e.ctx)
		done <- result{p, err}
	}()
	// The candidate list does not see the uncommitted hold, so the sweep reaches the erase and must block on the retention lock there.
	select {
	case r := <-done:
		t.Fatalf("the erase must wait for the hold being created, but the sweep finished: %+v", r)
	case <-time.After(400 * time.Millisecond):
	}
	if err := tx.Commit(e.ctx); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || r.purged != 0 {
		t.Fatalf("after the hold committed nothing may be purged: %+v", r)
	}
	if e.count(`SELECT count(*) FROM message_outbound_media WHERE id=$1 AND file_purged_at IS NOT NULL`, id) != 0 {
		t.Fatal("the held file must not be marked purged")
	}
}
