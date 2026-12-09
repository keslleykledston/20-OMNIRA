package adapters

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/testhelpers"
)

// A write must not be reported as done before the database confirmed it. The handler answers inside the request transaction; the answer is
// held until the commit has succeeded (platformdb.ResponseGate), and a commit that fails or a client that leaves changes nothing the client
// was told. Real PostgreSQL: the commit failure is a deferred unique constraint that only fires at COMMIT.
func TestSessionAnswerWaitsForTheCommit(t *testing.T) {
	ownerURL, appURL := testhelpers.RequireIntegrationDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	owner, err := pgxpool.New(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	app, err := pgxpool.New(ctx, appURL)
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()

	table := "commit_gate_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	for _, q := range []string{
		`CREATE TABLE ` + table + ` (id int UNIQUE DEFERRABLE INITIALLY DEFERRED)`,
		`GRANT SELECT, INSERT, DELETE ON ` + table + ` TO PUBLIC`,
	} {
		if _, err := owner.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = owner.Exec(context.Background(), `DROP TABLE IF EXISTS `+table) })

	count := func(t *testing.T, id int) int {
		t.Helper()
		var n int
		if err := owner.QueryRow(ctx, `SELECT count(*) FROM `+table+` WHERE id=$1`, id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	serve := func(rctx context.Context, h http.HandlerFunc) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/x", nil).WithContext(authn.WithPrincipal(rctx, &authn.Principal{UserID: uuid.New()}))
		UserSessionMiddleware(app)(h).ServeHTTP(rec, req)
		return rec
	}
	insert := func(r *http.Request, id int) {
		if _, err := platformdb.QuerierFromContext(r.Context(), app).Exec(r.Context(), `INSERT INTO `+table+`(id) VALUES ($1)`, id); err != nil {
			panic(err)
		}
	}

	t.Run("a committed write is answered after the commit", func(t *testing.T) {
		rec := serve(ctx, func(w http.ResponseWriter, r *http.Request) {
			insert(r, 1)
			w.Header().Set("X-Probe", "yes")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"ok":true}`))
		})
		if rec.Code != http.StatusCreated || rec.Body.String() != `{"ok":true}` || rec.Header().Get("X-Probe") != "yes" {
			t.Fatalf("code=%d body=%q header=%q", rec.Code, rec.Body.String(), rec.Header().Get("X-Probe"))
		}
		if count(t, 1) != 1 {
			t.Fatal("the row was not persisted")
		}
	})

	t.Run("a commit the database refuses is NOT reported as success", func(t *testing.T) {
		rec := serve(ctx, func(w http.ResponseWriter, r *http.Request) {
			insert(r, 2)
			insert(r, 2) // the duplicate is only detected at COMMIT (deferred)
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"created":true}`))
		})
		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("the client was told %d (%q) about a write that was rolled back", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "created") {
			t.Fatalf("the success body leaked: %q", rec.Body.String())
		}
		if count(t, 2) != 0 {
			t.Fatal("the rolled back write is visible")
		}
	})

	t.Run("an error answer of the handler stands when the transaction was already aborted", func(t *testing.T) {
		rec := serve(ctx, func(w http.ResponseWriter, r *http.Request) {
			_, _ = platformdb.QuerierFromContext(r.Context(), app).Exec(r.Context(), `SELECT 1/0`) // aborts the transaction; the handler maps it to 409
			http.Error(w, "conflict", http.StatusConflict)
		})
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "conflict") {
			t.Fatalf("the handler's own refusal was replaced: %d %q", rec.Code, rec.Body.String())
		}
	})

	t.Run("a client that leaves after the handler finished does not roll the write back", func(t *testing.T) {
		rctx, leave := context.WithCancel(ctx)
		serve(rctx, func(w http.ResponseWriter, r *http.Request) {
			insert(r, 3)
			w.WriteHeader(http.StatusCreated)
			leave() // the client hangs up between the handler's last statement and the COMMIT
		})
		if count(t, 3) != 1 {
			t.Fatal("a completed write was rolled back because the client cancelled")
		}
	})

	t.Run("a stream is not held", func(t *testing.T) {
		rec := serve(ctx, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: 1\n\n"))
			w.(http.Flusher).Flush()
			if !rec0(w) {
				t.Error("the writer lost its flusher")
			}
		})
		if !rec.Flushed || rec.Code != http.StatusOK || rec.Body.String() != "data: 1\n\n" {
			t.Fatalf("flushed=%v code=%d body=%q", rec.Flushed, rec.Code, rec.Body.String())
		}
	})

	t.Run("a very large answer is let through, not held in memory", func(t *testing.T) {
		big := strings.Repeat("x", 5<<20)
		rec := serve(ctx, func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write([]byte(big)) })
		if rec.Code != http.StatusOK || rec.Body.Len() != len(big) {
			t.Fatalf("code=%d len=%d", rec.Code, rec.Body.Len())
		}
	})
}

func rec0(w http.ResponseWriter) bool { _, ok := w.(http.Flusher); return ok }
