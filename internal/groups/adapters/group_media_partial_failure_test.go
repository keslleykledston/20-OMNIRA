package adapters

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	mediaadapters "github.com/omnira/omnira/internal/media/adapters"
	mediaapp "github.com/omnira/omnira/internal/media/application"
	mediaports "github.com/omnira/omnira/internal/media/ports"
)

// CP.02 follow-up — partial failure between the database and the file store in the GROUP capture media sweep (same order and same guarantees as the 1:1 sweep,
// see media/adapters/retention_partial_failure_test.go): lock -> re-check -> REMOVE THE FILE -> mark -> commit.

type purgeFetcher struct{}

func (purgeFetcher) Fetch(context.Context, string) ([]byte, string, error) {
	return nil, "", mediaports.ErrSourceGone
}

type purgeScanner struct{}

func (purgeScanner) Scan(context.Context, []byte) (mediaports.Verdict, error) {
	return mediaports.Verdict{}, nil
}

// agedGroupFile creates an expired, clean group media row whose file really exists in the store's clean area.
func (e *env) agedGroupFile(root string, tenant, group uuid.UUID, ageDays int) (msg, id uuid.UUID, path string) {
	e.t.Helper()
	msg = e.groupMediaMessage(tenant, group, "/api/files/x.jpg", "image/jpeg")
	e.exec(`UPDATE wa_group_message_media SET status='clean', created_at = now() - make_interval(days => $2) WHERE group_message_id=$1`, msg, ageDays)
	if err := e.seed.QueryRow(e.ctx, `SELECT id FROM wa_group_message_media WHERE group_message_id=$1`, msg).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	path = filepath.Join(root, "clean", tenant.String(), id.String())
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("bytes"), 0o600); err != nil {
		e.t.Fatal(err)
	}
	return msg, id, path
}

func (e *env) groupPurged(msg uuid.UUID) bool {
	return e.count(`SELECT count(*) FROM wa_group_message_media WHERE group_message_id=$1 AND file_purged_at IS NOT NULL`, msg) == 1
}

func TestGroupMediaPurgeRecoversWhenTheFileIsGoneButTheMarkFailed(t *testing.T) {
	e := newEnv(t)
	tenant, conn := e.tenant()
	g := e.group(tenant, conn, jid1, "Grupo", true)
	root := t.TempDir()
	store, err := mediaadapters.NewFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	msg, id, path := e.agedGroupFile(root, tenant, g, 400)
	p, err := mediaapp.NewProcessor(NewGroupMediaRepository(e.app), store, purgeFetcher{}, purgeScanner{}, mediaapp.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}
	// the UPDATE that marks this row purged fails (after the file was removed)
	fn := "t_fail_mark_" + strings.ReplaceAll(id.String(), "-", "")
	e.exec(fmt.Sprintf(`CREATE FUNCTION %s() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'injected: cannot mark purged'; END $$`, fn))
	e.exec(fmt.Sprintf(`CREATE TRIGGER %s BEFORE UPDATE ON wa_group_message_media FOR EACH ROW WHEN (OLD.id = '%s' AND OLD.file_purged_at IS NULL AND NEW.file_purged_at IS NOT NULL) EXECUTE FUNCTION %s()`, fn, id, fn))
	lifted := false
	lift := func() {
		if !lifted {
			lifted = true
			e.exec(fmt.Sprintf(`DROP TRIGGER %s ON wa_group_message_media`, fn))
			e.exec(fmt.Sprintf(`DROP FUNCTION %s()`, fn))
		}
	}
	t.Cleanup(func() {
		if !lifted {
			_, _ = e.seed.Exec(context.Background(), fmt.Sprintf(`DROP TRIGGER IF EXISTS %s ON wa_group_message_media`, fn))
			_, _ = e.seed.Exec(context.Background(), fmt.Sprintf(`DROP FUNCTION IF EXISTS %s()`, fn))
		}
	})

	if _, err := p.PurgeExpired(e.ctx); err == nil {
		t.Fatal("a failed mark must be reported")
	}
	if _, statErr := os.Stat(path); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatalf("test premise: the file was removed before the mark failed (stat err=%v)", statErr)
	}
	if e.groupPurged(msg) {
		t.Fatal("the mark failed, so the row must not be marked")
	}
	lift()
	if _, err := p.PurgeExpired(e.ctx); err != nil {
		t.Fatalf("the next sweep must tolerate the already-absent file: %v", err)
	}
	if !e.groupPurged(msg) {
		t.Fatal("the next sweep must mark the row whose file is already gone")
	}
}

func TestGroupMediaPurgeKeepsGoingPastAFileItCannotRemoveAndRetriesItLater(t *testing.T) {
	e := newEnv(t)
	tenant, conn := e.tenant()
	g := e.group(tenant, conn, jid1, "Grupo", true)
	root := t.TempDir()
	store, err := mediaadapters.NewFileStore(root)
	if err != nil {
		t.Fatal(err)
	}
	stuckMsg, _, stuckPath := e.agedGroupFile(root, tenant, g, 500) // older: listed first
	okMsg, _, okPath := e.agedGroupFile(root, tenant, g, 400)
	if err := os.Remove(stuckPath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(stuckPath, "inner"), 0o700); err != nil { // os.Remove -> ENOTEMPTY
		t.Fatal(err)
	}
	p, err := mediaapp.NewProcessor(NewGroupMediaRepository(e.app), store, purgeFetcher{}, purgeScanner{}, mediaapp.DefaultConfig(), nil)
	if err != nil {
		t.Fatal(err)
	}

	if _, err := p.PurgeExpired(e.ctx); err == nil {
		t.Fatal("a removal that fails must be reported")
	}
	if !e.groupPurged(okMsg) {
		t.Fatal("the stuck file must not block the others")
	}
	if _, statErr := os.Stat(okPath); !errors.Is(statErr, os.ErrNotExist) {
		t.Fatal("the removable file must be gone")
	}
	if e.groupPurged(stuckMsg) {
		t.Fatal("a file that could not be removed must NOT be marked purged")
	}
	if err := os.RemoveAll(stuckPath); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(stuckPath, []byte("bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.PurgeExpired(e.ctx); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if !e.groupPurged(stuckMsg) {
		t.Fatal("the retry must erase and mark the previously stuck file")
	}
}
