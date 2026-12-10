package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/omnira/omnira/internal/media/application"
	"github.com/omnira/omnira/internal/media/ports"
)

// CP.02 follow-up — partial failure between the database and the file store in the media file sweeps.
//
// Order of operations (chosen and proven here): lock the tenant -> SELECT ... FOR UPDATE the row -> REMOVE THE FILE -> UPDATE file_purged_at -> COMMIT.
// Removal-then-mark is idempotent: if anything after the removal fails, the transaction rolls back, the row stays unmarked, and the next sweep removes the
// (already absent) file again — Remove treats "not found" as success — and marks it. The reverse order (mark, then remove) would lose track of a file that is
// still on disk past its retention. These tests prove each failure; the sweep must also never let ONE stuck file block the others.

// failMarkTrigger makes the UPDATE that marks `table`'s row `id` as purged fail (the file has been removed by then), and returns a function that lifts it.
func (e *menv) failMarkTrigger(table string, id uuid.UUID) (lift func()) {
	e.t.Helper()
	fn := "t_fail_mark_" + strings.ReplaceAll(id.String(), "-", "")
	e.exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected: cannot mark purged'; END $$`, fn))
	e.exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE UPDATE ON %s FOR EACH ROW WHEN (OLD.id = '%s' AND OLD.file_purged_at IS NULL AND NEW.file_purged_at IS NOT NULL) EXECUTE FUNCTION %s()`, fn, table, id, fn))
	lifted := false
	lift = func() {
		if lifted {
			return
		}
		lifted = true
		e.exec(fmt.Sprintf(`DROP TRIGGER %s ON %s`, fn, table))
		e.exec(fmt.Sprintf(`DROP FUNCTION %s()`, fn))
	}
	e.t.Cleanup(func() {
		if !lifted {
			bg := context.Background()
			_, _ = e.seed.Exec(bg, fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON %s`, fn, table))
			_, _ = e.seed.Exec(bg, fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, fn))
		}
	})
	return lift
}

func (e *menv) mediaID(msg uuid.UUID) uuid.UUID {
	e.t.Helper()
	var id uuid.UUID
	if err := e.seed.QueryRow(e.ctx, `SELECT id FROM message_media WHERE message_id=$1`, msg).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

func (e *menv) purgedMark(msg uuid.UUID) bool {
	return e.count(`SELECT count(*) FROM message_media WHERE message_id=$1 AND file_purged_at IS NOT NULL`, msg) == 1
}

// agedInboundFile creates an expired, clean inbound media row whose file really exists in the store's clean area.
func (e *menv) agedInboundFile(store *FileStore, tenant, conv uuid.UUID, ageDays int) (msg, id uuid.UUID, path string) {
	e.t.Helper()
	msg = e.message(tenant, conv, "inbound", "http://localhost:3000/api/files/s/"+uuid.NewString())
	e.ageMedia(msg, ageDays)
	id = e.mediaID(msg)
	path = store.path("clean", ports.Work{TenantID: tenant, ID: id})
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("bytes"), 0o600); err != nil {
		e.t.Fatal(err)
	}
	return msg, id, path
}

func newPurgeProcessor(t *testing.T, e *menv, store ports.Store) *application.Processor {
	t.Helper()
	fetch := fetcherFunc(func(context.Context, string) ([]byte, string, error) { return nil, "", ports.ErrSourceGone })
	scanner := scannerFunc(func(context.Context, []byte) (ports.Verdict, error) { return ports.Verdict{}, nil })
	p, err := application.NewProcessor(NewPostgresRepository(e.app), store, fetch, scanner, application.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// (i) The file was removed but marking it failed: nothing is marked, the error is reported, and the NEXT sweep tolerates the already-absent file, marks it
// and never touches it again (no permanent error, no endless repetition).
func TestInboundPurgeRecoversWhenTheFileIsGoneButTheMarkFailed(t *testing.T) {
	e := newMEnv(t)
	tenant, conv := e.tenant()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	msg, id, path := e.agedInboundFile(store, tenant, conv, 400)
	p := newPurgeProcessor(t, e, store)
	lift := e.failMarkTrigger("message_media", id)

	if _, err := p.PurgeExpired(e.ctx); err == nil {
		t.Fatal("a failed mark must be reported")
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("test premise: the file was removed before the mark failed (stat err=%v)", statErr)
	}
	if e.purgedMark(msg) {
		t.Fatal("the mark failed, so the row must not be marked")
	}

	lift()
	if _, err := p.PurgeExpired(e.ctx); err != nil {
		t.Fatalf("the next sweep must tolerate the already-absent file: %v", err)
	}
	if !e.purgedMark(msg) {
		t.Fatal("the next sweep must mark the row whose file is already gone")
	}
	// ...and then it is finished: the row is no longer a candidate.
	cands, err := NewPostgresRepository(e.app).ExpiredFiles(e.ctx, time.Now().Add(-60*24*time.Hour), 200)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cands {
		if c.ID == id {
			t.Fatal("a purged row must not be a candidate again")
		}
	}
}

// (ii) Removal fails (I/O, permission): nothing is marked, the error is reported, the next sweep retries and succeeds once the cause is gone. And ONE stuck
// file must not stop the sweep from erasing the others (it used to return at the first error: the oldest stuck file starved every file behind it).
func TestInboundPurgeKeepsGoingPastAFileItCannotRemoveAndRetriesItLater(t *testing.T) {
	e := newMEnv(t)
	tenant, conv := e.tenant()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stuckMsg, stuckID, stuckPath := e.agedInboundFile(store, tenant, conv, 500) // older: listed first
	okMsg, _, okPath := e.agedInboundFile(store, tenant, conv, 400)
	// a non-empty directory where the file should be: os.Remove fails (ENOTEMPTY) whatever user runs the tests
	if err := os.Remove(stuckPath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stuckPath, "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := newPurgeProcessor(t, e, store)

	n, err := p.PurgeExpired(e.ctx)
	if err == nil {
		t.Fatal("a removal that fails must be reported")
	}
	if n < 1 || !e.purgedMark(okMsg) {
		t.Fatalf("the stuck file must not block the others: purged=%d, ok file marked=%v", n, e.purgedMark(okMsg))
	}
	if _, statErr := os.Stat(okPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("the removable file must be gone")
	}
	if e.purgedMark(stuckMsg) {
		t.Fatal("a file that could not be removed must NOT be marked purged")
	}

	// the cause goes away: the next sweep retries and finishes
	if err := os.RemoveAll(stuckPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stuckPath, []byte("bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.PurgeExpired(e.ctx); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if !e.purgedMark(stuckMsg) {
		t.Fatalf("the retry must erase and mark the previously stuck file %s", stuckID)
	}
	if _, statErr := os.Stat(stuckPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("the retried file must be gone")
	}
}

// (iii) A legal hold requested WHILE the file is being removed cannot slip in between the removal and the mark: creating the hold takes the same per-tenant
// lock the erase holds from before the removal until its commit, so the hold waits for the whole erase (and then finds the file already erased: erased
// before the hold is the correct order; a hold created before is covered by the "created after the list" tests in retention_hold_race_test.go).
func TestAHoldRequestedDuringTheRemovalWaitsForTheEraseToFinish(t *testing.T) {
	e := newMEnv(t)
	tenant, conv := e.tenant()
	msg := e.message(tenant, conv, "inbound", "http://localhost:3000/api/files/s/during")
	e.ageMedia(msg, 400)
	repo := NewPostgresRepository(e.app)
	cutoff := time.Now().Add(-60 * 24 * time.Hour)
	cands, err := repo.ExpiredFiles(e.ctx, cutoff, 100)
	if err != nil || len(cands) != 1 {
		t.Fatalf("want one candidate, got %d err=%v", len(cands), err)
	}

	holdDone := make(chan error, 1)
	heldBeforeCommit := false
	purged, err := repo.PurgeFile(e.ctx, cands[0], cutoff, func() error {
		go func() {
			_, err := e.seed.Exec(e.ctx, `INSERT INTO retention_legal_holds(id, tenant_id, scope, conversation_id, reason) VALUES($1,$2,'conversation',$3,'litígio em andamento')`, uuid.New(), tenant, conv)
			holdDone <- err
		}()
		select {
		case <-holdDone:
			heldBeforeCommit = true // the hold got in while the erase was in progress
		case <-time.After(500 * time.Millisecond):
		}
		return nil
	})
	if err != nil || !purged {
		t.Fatalf("the erase that started first must complete: purged=%v err=%v", purged, err)
	}
	if heldBeforeCommit {
		t.Fatal("a hold must not be created in the middle of an erase (between the removal and the mark)")
	}
	if err := <-holdDone; err != nil {
		t.Fatalf("the hold must be created once the erase committed: %v", err)
	}
	if !e.purgedMark(msg) {
		t.Fatal("the row must be marked")
	}
}

// ---- sent outbound files (OutboundSweeper) ----

func (e *menv) agedOutboundFile(files *OutboundFiles, dir string, tenant, conv, user uuid.UUID, ageDays int) (id uuid.UUID, path string) {
	e.t.Helper()
	msg := uuid.New()
	e.exec(`INSERT INTO messages(id,tenant_id,conversation_id,direction,message_type,body,status) VALUES($1,$2,$3,'outbound','document','', 'sent')`, msg, tenant, conv)
	id = uuid.New()
	e.exec(`INSERT INTO message_outbound_media(id,tenant_id,conversation_id,uploaded_by,kind,mime,size_bytes,sha256,message_id,created_at)
	        VALUES($1,$2,$3,$4,'document','application/pdf',5,$5,$6, now() - make_interval(days => $7))`,
		id, tenant, conv, user, "0000000000000000000000000000000000000000000000000000000000000000", msg, ageDays)
	if err := files.Put(tenant, id, []byte("bytes")); err != nil {
		e.t.Fatal(err)
	}
	return id, files.path(tenant, id)
}

func (e *menv) outboundPurged(id uuid.UUID) bool {
	return e.count(`SELECT count(*) FROM message_outbound_media WHERE id=$1 AND file_purged_at IS NOT NULL`, id) == 1
}

func TestOutboundPurgeRecoversWhenTheFileIsGoneButTheMarkFailed(t *testing.T) {
	e := newMEnv(t)
	tenant, conv := e.tenant()
	user := e.member(tenant)
	dir := t.TempDir()
	files, err := NewOutboundFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	id, path := e.agedOutboundFile(files, dir, tenant, conv, user, 400)
	lift := e.failMarkTrigger("message_outbound_media", id)
	sweeper := NewOutboundSweeper(e.app, files, 60*24*time.Hour)

	if _, _, err := sweeper.Once(e.ctx); err == nil {
		t.Fatal("a failed mark must be reported")
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("test premise: the file was removed before the mark failed (stat err=%v)", statErr)
	}
	if e.outboundPurged(id) {
		t.Fatal("the mark failed, so the row must not be marked")
	}
	lift()
	if _, _, err := sweeper.Once(e.ctx); err != nil {
		t.Fatalf("the next sweep must tolerate the already-absent file: %v", err)
	}
	if !e.outboundPurged(id) {
		t.Fatal("the next sweep must mark the row whose file is already gone")
	}
}

func TestOutboundPurgeKeepsGoingPastAFileItCannotRemoveAndRetriesItLater(t *testing.T) {
	e := newMEnv(t)
	tenant, conv := e.tenant()
	user := e.member(tenant)
	dir := t.TempDir()
	files, err := NewOutboundFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	stuck, stuckPath := e.agedOutboundFile(files, dir, tenant, conv, user, 500) // older: listed first
	ok, okPath := e.agedOutboundFile(files, dir, tenant, conv, user, 400)
	if err := os.Remove(stuckPath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stuckPath, "inner"), 0o700); err != nil { // os.Remove -> ENOTEMPTY
		t.Fatal(err)
	}
	sweeper := NewOutboundSweeper(e.app, files, 60*24*time.Hour)

	if _, _, err := sweeper.Once(e.ctx); err == nil {
		t.Fatal("a removal that fails must be reported")
	}
	if !e.outboundPurged(ok) {
		t.Fatal("the stuck file must not block the others")
	}
	if _, statErr := os.Stat(okPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("the removable file must be gone")
	}
	if e.outboundPurged(stuck) {
		t.Fatal("a file that could not be removed must NOT be marked purged")
	}
	if err := os.RemoveAll(stuckPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stuckPath, []byte("bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := sweeper.Once(e.ctx); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if !e.outboundPurged(stuck) {
		t.Fatal("the retry must erase and mark the previously stuck file")
	}
}

// CP.09 §12 — text derived from a file (transcript, description, document text) belongs to the MESSAGE, not to the file (migration 062): when the file sweep erases the
// bytes after the retention window, the derived analysis stays readable on the conversation and the row only carries file_purged_at. Only deleting the message cascades.
func TestDerivedAnalysisSurvivesTheFilePurge(t *testing.T) {
	e := newMEnv(t)
	tenant, conv := e.tenant()
	store, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	msg, _, path := e.agedInboundFile(store, tenant, conv, 400)
	e.exec(`INSERT INTO message_media_analysis (tenant_id, message_id, kind, status, engine, model, body) VALUES ($1,$2,'description','done','gemini','test-model','roteador com luz vermelha')`, tenant, msg)
	p := newPurgeProcessor(t, e, store)

	if _, err := p.PurgeExpired(e.ctx); err != nil {
		t.Fatal(err)
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("test premise: the file bytes were erased (stat err=%v)", statErr)
	}
	if !e.purgedMark(msg) {
		t.Fatal("test premise: the row is marked as purged")
	}
	if n := e.count(`SELECT count(*) FROM message_media_analysis WHERE message_id=$1 AND status='done' AND body='roteador com luz vermelha'`, msg); n != 1 {
		t.Fatalf("the derived analysis must survive the file purge, found %d", n)
	}
}
