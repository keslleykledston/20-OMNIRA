package adapters_test

import (
	"os"
	"sort"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// CP.09: the list the media backup reads (scripts/sql/held-media-paths.sql) on real PostgreSQL. It must name exactly the files an active legal hold protects, as the paths of the
// backup's source (clean/<tenant>/<id>, so <tenant>/<id>), tenant by tenant. A file whose SOURCE was purged stays on the list while its hold is active: the backup copy may be the only one left (a hold created after the purge must still protect it). A released hold leaves the list. Outbound files are not in that backup.
func TestHeldMediaPathsListsExactlyTheFilesUnderAnActiveHold(t *testing.T) {
	w := newWorld(t)
	sqlText, err := os.ReadFile("../../../scripts/sql/held-media-paths.sql")
	if err != nil {
		t.Fatal(err)
	}
	list := func() []string {
		rows, err := w.owner.Query(w.ctx, string(sqlText))
		if err != nil {
			t.Fatalf("held list query: %v", err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var p string
			if err := rows.Scan(&p); err != nil {
				t.Fatal(err)
			}
			out = append(out, p)
		}
		sort.Strings(out)
		return out
	}
	msg := func(tenant, conv uuid.UUID) uuid.UUID {
		var id uuid.UUID
		if err := w.owner.QueryRow(w.ctx, `INSERT INTO messages (tenant_id, conversation_id, direction, body, status) VALUES ($1,$2,'inbound','com anexo','received') RETURNING id`, tenant, conv).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	media := func(tenant, m uuid.UUID, purged bool) uuid.UUID {
		id := uuid.New()
		w.exec(`INSERT INTO message_media(id,tenant_id,message_id,status,kind,mime,size_bytes,sha256,file_purged_at) VALUES($1,$2,$3,'clean','image','image/png',8,$4,CASE WHEN $5 THEN now() END)`, id, tenant, m, strings.Repeat("a", 64), purged)
		return id
	}
	a, b := w.tenant["A"], w.tenant["B"]
	heldA := media(a, msg(a, w.conv["A"]), false)
	_ = media(a, msg(a, w.conv["A2"]), false) // free conversation of the same tenant
	purgedA := media(a, msg(a, w.conv["A"]), true)
	inB := media(b, msg(b, w.conv["B"]), false)

	if got := list(); len(got) != 0 {
		t.Fatalf("no hold: the list must be empty, got %v", got)
	}

	var holdA uuid.UUID
	if err := w.owner.QueryRow(w.ctx, `INSERT INTO retention_legal_holds (tenant_id, scope, conversation_id, reason) VALUES ($1,'conversation',$2,'processo 123 - preservar') RETURNING id`, a, w.conv["A"]).Scan(&holdA); err != nil {
		t.Fatal(err)
	}
	want := []string{a.String() + "/" + heldA.String(), a.String() + "/" + purgedA.String()} // the purged file's backup copy is protected too
	sort.Strings(want)
	got := list()
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("conversation hold on A:\n got  %v\n want %v\n(the free conversation and tenant B must not be listed; B's was %s)", got, want, inB)
	}

	// a tenant-wide hold on B lists B's files (and only B's), without touching A's free conversation
	w.exec(`INSERT INTO retention_legal_holds (tenant_id, scope, reason) VALUES ($1,'tenant','auditoria em curso')`, b)
	got = list()
	if !strings.Contains(strings.Join(got, ","), b.String()+"/"+inB.String()) || len(got) != len(want)+1 {
		t.Fatalf("tenant hold on B: %v", got)
	}

	// releasing both brings the list back to empty: the files age out again
	w.exec(`UPDATE retention_legal_holds SET released_at = now() WHERE released_at IS NULL`)
	if got := list(); len(got) != 0 {
		t.Fatalf("released: %v", got)
	}
}
