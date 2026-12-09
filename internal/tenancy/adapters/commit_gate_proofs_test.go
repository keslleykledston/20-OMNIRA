package adapters

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/platform/authn"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	"github.com/omnira/omnira/internal/testhelpers"
)

// gateEnv: a table whose unique constraint is checked only at COMMIT, an owner pool (to inspect and to hold locks) and a small app pool (the
// connections the request transactions use), so a leaked connection shows in the pool statistics.
type gateEnv struct {
	owner, app *pgxpool.Pool
	table      string
}

func newGateEnv(t *testing.T, appConns int32) *gateEnv {
	t.Helper()
	ownerURL, appURL := testhelpers.RequireIntegrationDatabase(t)
	ctx := context.Background()
	owner, err := pgxpool.New(ctx, ownerURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	cfg, err := pgxpool.ParseConfig(appURL)
	if err != nil {
		t.Fatal(err)
	}
	cfg.MaxConns = appConns
	app, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(app.Close)
	table := "commit_proof_" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]
	for _, q := range []string{
		`CREATE TABLE ` + table + ` (id int UNIQUE DEFERRABLE INITIALLY DEFERRED)`,
		`GRANT SELECT, INSERT, DELETE ON ` + table + ` TO PUBLIC`,
	} {
		if _, err := owner.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = owner.Exec(context.Background(), `DROP TABLE IF EXISTS `+table) })
	return &gateEnv{owner: owner, app: app, table: table}
}

func (e *gateEnv) count(t *testing.T, id int) int {
	t.Helper()
	var n int
	if err := e.owner.QueryRow(context.Background(), `SELECT count(*) FROM `+e.table+` WHERE id=$1`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *gateEnv) insert(ctx context.Context, id int) error {
	_, err := platformdb.QuerierFromContext(ctx, e.app).Exec(ctx, `INSERT INTO `+e.table+`(id) VALUES ($1)`, id)
	return err
}

func (e *gateEnv) handler(h http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: uuid.New()}))
		UserSessionMiddleware(e.app)(h).ServeHTTP(w, r)
	})
}

func (e *gateEnv) serve(ctx context.Context, h http.HandlerFunc) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.handler(h).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil).WithContext(ctx))
	return rec
}

// noLeak: every connection of the app pool is back (idle or destroyed), none is checked out.
func (e *gateEnv) noLeak(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for e.app.Stat().AcquiredConns() != 0 && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := e.app.Stat().AcquiredConns(); n != 0 {
		t.Fatalf("%d connections still checked out of the pool", n)
	}
}

// Provas do portão de resposta (ResponseGate) e da sessão de requisição, contra PostgreSQL real.
func TestCommitGateProofs(t *testing.T) {
	t.Run("a COMMIT that exceeds commitTimeout is NOT reported as success", func(t *testing.T) {
		e := newGateEnv(t, 4)
		defer platformdb.SetCommitTimeoutForTest(500 * time.Millisecond)()
		// another transaction holds the same key (uncommitted): the deferred unique check of the request waits for it, at COMMIT
		blocker, err := e.owner.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = blocker.Rollback(context.Background()) }()
		if _, err := blocker.Exec(context.Background(), `INSERT INTO `+e.table+`(id) VALUES (10)`); err != nil {
			t.Fatal(err)
		}
		start := time.Now()
		rec := e.serve(context.Background(), func(w http.ResponseWriter, r *http.Request) {
			if err := e.insert(r.Context(), 10); err != nil {
				panic(err)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"created":true}`))
		})
		took := time.Since(start)
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "created") {
			t.Fatalf("the client was told %d %q about a COMMIT that never completed", rec.Code, rec.Body.String())
		}
		if took > 5*time.Second {
			t.Fatalf("the request took %v: commitTimeout did not bound the COMMIT", took)
		}
		e.noLeak(t)
		// release the blocker: if the abandoned backend were still waiting it would now commit the row the client was told failed
		_ = blocker.Rollback(context.Background())
		time.Sleep(1500 * time.Millisecond)
		if e.count(t, 10) != 0 {
			t.Fatal("the write the client was told failed was persisted afterwards (abandoned COMMIT completed)")
		}
	})

	t.Run("rollback happens with the client gone and leaves the connection clean", func(t *testing.T) {
		e := newGateEnv(t, 1) // one connection: the next Acquire is the SAME connection
		ctx := context.Background()
		var pid1 int
		rctx, leave := context.WithCancel(ctx)
		boom := errors.New("boom")
		err := platformdb.WithTenantSession(rctx, e.app, uuid.New(), false, func(c context.Context) error {
			q := platformdb.QuerierFromContext(c, e.app)
			if err := q.QueryRow(c, `SELECT pg_backend_pid()`).Scan(&pid1); err != nil {
				return err
			}
			if err := e.insert(c, 20); err != nil {
				return err
			}
			leave() // the client hangs up, then the handler fails
			return boom
		})
		if !errors.Is(err, boom) {
			t.Fatalf("err=%v", err)
		}
		e.noLeak(t)
		if e.count(t, 20) != 0 {
			t.Fatal("the row of a failed session is visible")
		}
		conn, err := e.app.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		var pid2 int
		var xid *string
		var guc *string
		if err := conn.QueryRow(ctx, `SELECT pg_backend_pid(), pg_current_xact_id_if_assigned()::text, nullif(current_setting('app.current_user_id', true), '')`).Scan(&pid2, &xid, &guc); err != nil {
			t.Fatal(err)
		}
		if pid2 != pid1 {
			t.Fatalf("the connection was destroyed instead of rolled back cleanly (pid %d -> %d)", pid1, pid2)
		}
		if xid != nil || guc != nil {
			t.Fatalf("the connection came back dirty: xid=%v app.current_user_id=%v", xid, guc)
		}
	})

	t.Run("a panic inside the session rolls back and frees the connection", func(t *testing.T) {
		e := newGateEnv(t, 1)
		func() {
			defer func() { _ = recover() }()
			_ = platformdb.WithTenantSession(context.Background(), e.app, uuid.New(), false, func(c context.Context) error {
				if err := e.insert(c, 21); err != nil {
					return err
				}
				panic("handler bug")
			})
		}()
		e.noLeak(t)
		if e.count(t, 21) != 0 {
			t.Fatal("the row of a panicking session is visible")
		}
	})

	t.Run("the client cancelling mid-statement gives no false success, persists nothing and leaks no connection", func(t *testing.T) {
		for _, variant := range []string{"handler answers 201 anyway", "handler answers 500"} {
			t.Run(variant, func(t *testing.T) {
				e := newGateEnv(t, 4)
				rctx, leave := context.WithCancel(context.Background())
				defer leave()
				rec := e.serve(rctx, func(w http.ResponseWriter, r *http.Request) {
					if err := e.insert(r.Context(), 30); err != nil {
						panic(err)
					}
					time.AfterFunc(200*time.Millisecond, leave) // the client hangs up while a statement is running
					_, err := platformdb.QuerierFromContext(r.Context(), e.app).Exec(r.Context(), `SELECT pg_sleep(5)`)
					if err == nil {
						t.Error("the statement was not interrupted by the cancellation")
					}
					if strings.HasSuffix(variant, "201 anyway") {
						w.WriteHeader(http.StatusCreated)
						_, _ = w.Write([]byte(`{"created":true}`))
						return
					}
					http.Error(w, "cancelled", http.StatusInternalServerError)
				})
				if rec.Code == http.StatusCreated || strings.Contains(rec.Body.String(), "created") {
					t.Fatalf("false success: %d %q", rec.Code, rec.Body.String())
				}
				e.noLeak(t)
				if e.count(t, 30) != 0 {
					t.Fatal("a write of a cancelled request was persisted")
				}
			})
		}
	})

	t.Run("the client cancelling between statements: the answer is true to what was committed, no leaked connection", func(t *testing.T) {
		e := newGateEnv(t, 4)
		rctx, leave := context.WithCancel(context.Background())
		defer leave()
		rec := e.serve(rctx, func(w http.ResponseWriter, r *http.Request) {
			if err := e.insert(r.Context(), 31); err != nil {
				panic(err)
			}
			leave()
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"created":true}`))
		})
		if got, exists := rec.Code == http.StatusCreated, e.count(t, 31) == 1; got != exists {
			t.Fatalf("code=%d but row exists=%v", rec.Code, exists)
		}
		e.noLeak(t)
	})

	t.Run("50 parallel writers: 201 if and only if the row exists; the one with a deferred violation gets 500", func(t *testing.T) {
		e := newGateEnv(t, 8) // fewer connections than requests: they queue
		const n = 50
		const bad = 17
		codes := make([]int, n)
		bodies := make([]string, n)
		var wg sync.WaitGroup
		for i := 0; i < n; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				id := 1000 + i
				rec := e.serve(context.Background(), func(w http.ResponseWriter, r *http.Request) {
					if err := e.insert(r.Context(), id); err != nil {
						panic(err)
					}
					if i == bad {
						if err := e.insert(r.Context(), id); err != nil { // the duplicate is detected only at COMMIT
							panic(err)
						}
					}
					w.WriteHeader(http.StatusCreated)
					_, _ = fmt.Fprintf(w, `{"id":%d}`, id)
				})
				codes[i], bodies[i] = rec.Code, rec.Body.String()
			}(i)
		}
		wg.Wait()
		for i := 0; i < n; i++ {
			exists := e.count(t, 1000+i) == 1
			switch {
			case i == bad:
				if codes[i] != http.StatusInternalServerError || exists || strings.Contains(bodies[i], `"id"`) {
					t.Errorf("writer %d (violation): code=%d body=%q exists=%v", i, codes[i], bodies[i], exists)
				}
			default:
				if codes[i] != http.StatusCreated || !exists || bodies[i] != fmt.Sprintf(`{"id":%d}`, 1000+i) {
					t.Errorf("writer %d: code=%d body=%q exists=%v", i, codes[i], bodies[i], exists)
				}
			}
		}
		e.noLeak(t)
	})

	t.Run("response size: exactly 4 MiB is held, 4 MiB+1 and chunked 5 MiB stream with the right bytes", func(t *testing.T) {
		e := newGateEnv(t, 4)
		violate := func(r *http.Request, id int) {
			if err := e.insert(r.Context(), id); err != nil {
				panic(err)
			}
			if err := e.insert(r.Context(), id); err != nil {
				panic(err)
			}
		}
		const limit = 4 << 20
		// held (at the limit): a failed COMMIT replaces the whole answer
		rec := e.serve(context.Background(), func(w http.ResponseWriter, r *http.Request) {
			violate(r, 40)
			_, _ = w.Write(bytes.Repeat([]byte("h"), limit))
		})
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "hhhh") {
			t.Fatalf("a response of exactly gateLimit was not held: code=%d len=%d", rec.Code, rec.Body.Len())
		}
		// one byte over: streamed, bytes intact (documented: such responses are reads)
		want := bytes.Repeat([]byte("s"), limit+1)
		rec = e.serve(context.Background(), func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(want) })
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), want) {
			t.Fatalf("limit+1: code=%d len=%d", rec.Code, rec.Body.Len())
		}
		// many small writes crossing the limit: order and content preserved across the held/streamed switch
		var chunks bytes.Buffer
		rec = e.serve(context.Background(), func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Probe", "kept")
			w.WriteHeader(http.StatusAccepted)
			for i := 0; chunks.Len() < 5<<20; i++ {
				c := []byte(fmt.Sprintf("%08d|", i))
				chunks.Write(c)
				_, _ = w.Write(c)
			}
		})
		if rec.Code != http.StatusAccepted || rec.Header().Get("X-Probe") != "kept" || !bytes.Equal(rec.Body.Bytes(), chunks.Bytes()) {
			t.Fatalf("chunked: code=%d len=%d want=%d", rec.Code, rec.Body.Len(), chunks.Len())
		}
		// Flush: pass-through from there on, bytes in order
		rec = e.serve(context.Background(), func(w http.ResponseWriter, r *http.Request) {
			_, _ = w.Write([]byte("a"))
			w.(http.Flusher).Flush()
			_, _ = w.Write([]byte("b"))
		})
		if !rec.Flushed || rec.Body.String() != "ab" || rec.Code != http.StatusOK {
			t.Fatalf("flush: flushed=%v code=%d body=%q", rec.Flushed, rec.Code, rec.Body.String())
		}
		e.noLeak(t)
	})

	t.Run("a handler that panics: nothing persisted, the client is never told success", func(t *testing.T) {
		e := newGateEnv(t, 4)
		body := strings.Repeat("c", 3000) // more than net/http's response buffer: the bytes would be flushed on abort
		h := func(w http.ResponseWriter, r *http.Request) {
			if err := e.insert(r.Context(), 50); err != nil {
				panic(err)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(body))
			panic("handler bug after answering")
		}
		// in-process: whatever reached the writer before the panic left the middleware
		rec := httptest.NewRecorder()
		func() {
			defer func() { _ = recover() }()
			e.handler(h).ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/x", nil))
		}()
		if rec.Code == http.StatusCreated || strings.Contains(rec.Body.String(), "ccc") {
			t.Fatalf("the success of a rolled back handler reached the writer: %d (%d bytes)", rec.Code, rec.Body.Len())
		}
		// over a real connection (net/http recovers the panic and drops the connection)
		srv := httptest.NewServer(e.handler(h))
		defer srv.Close()
		resp, err := http.Post(srv.URL, "text/plain", nil)
		if err == nil {
			b, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusCreated {
				t.Fatalf("the client received %d (%d bytes) from a handler that panicked and was rolled back", resp.StatusCode, len(b))
			}
		}
		e.noLeak(t)
		if e.count(t, 50) != 0 {
			t.Fatal("the row of a panicking handler is visible")
		}
	})

	t.Run("a stalled download is bounded by the server's WriteTimeout and frees the connection", func(t *testing.T) {
		// Media/ServeContent over 4 MiB streams INSIDE the request transaction. The server-wide WriteTimeout (httpserver.New: 15 s) is what bounds it;
		// here the same mechanism with 1 s and a client that never reads.
		e := newGateEnv(t, 2)
		srv := httptest.NewUnstartedServer(e.handler(func(w http.ResponseWriter, r *http.Request) {
			chunk := bytes.Repeat([]byte("z"), 1<<20)
			for i := 0; i < 256; i++ { // 256 MiB: far more than the socket buffers can take
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		}))
		srv.Config.WriteTimeout = time.Second
		srv.Start()
		defer srv.Close()
		conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("GET /big HTTP/1.1\r\nHost: x\r\n\r\n")) // and never read
		start := time.Now()
		deadline := time.Now().Add(6 * time.Second)
		for e.app.Stat().AcquiredConns() == 0 && time.Now().Before(deadline) { // the transaction is open now
			time.Sleep(10 * time.Millisecond)
		}
		if e.app.Stat().AcquiredConns() == 0 {
			t.Fatal("the request never took a connection")
		}
		e.noLeak(t)
		if took := time.Since(start); took > 5*time.Second {
			t.Fatalf("the transaction stayed open %v with a stalled client", took)
		}
	})
	t.Run("a handler that releases the session before streaming does not hold a connection while a slow client reads", func(t *testing.T) {
		// Inbox media is authorized and opened inside the request transaction and then streamed; for a file over the gate limit that kept the connection
		// idle in transaction until the client finished or WriteTimeout cut it (LAB: 15.0 s per stalled client). The handler is done with the database once
		// the file is open: ReleaseSession commits and returns the connection, and the gate stops holding (nothing left to confirm).
		e := newGateEnv(t, 2)
		srv := httptest.NewUnstartedServer(e.handler(func(w http.ResponseWriter, r *http.Request) {
			if err := e.insert(r.Context(), 31); err != nil {
				http.Error(w, "db", http.StatusInternalServerError)
				return
			}
			if err := platformdb.ReleaseSession(r.Context(), w); err != nil {
				http.Error(w, "release", http.StatusInternalServerError)
				return
			}
			chunk := bytes.Repeat([]byte("z"), 1<<20)
			for i := 0; i < 256; i++ { // far more than the socket buffers can take: the client never reads
				if _, err := w.Write(chunk); err != nil {
					return
				}
			}
		}))
		srv.Config.WriteTimeout = 8 * time.Second
		srv.Start()
		defer srv.Close()
		conn, err := net.Dial("tcp", strings.TrimPrefix(srv.URL, "http://"))
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		_, _ = conn.Write([]byte("GET /big HTTP/1.1\r\nHost: x\r\n\r\n"))
		deadline := time.Now().Add(3 * time.Second)
		for e.count(t, 31) == 0 && time.Now().Before(deadline) { // committed by the release, while the handler is still writing
			time.Sleep(10 * time.Millisecond)
		}
		if e.count(t, 31) != 1 {
			t.Fatal("the write was not committed by the release")
		}
		time.Sleep(500 * time.Millisecond) // the handler is now blocked writing to a client that does not read, well before WriteTimeout (8 s)
		if n := e.app.Stat().AcquiredConns(); n != 0 {
			t.Fatalf("%d connections checked out while the response streams to a stalled client", n)
		}
		var idleTx int
		if err := e.owner.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE state LIKE 'idle in transaction%' AND datname = current_database()`).Scan(&idleTx); err != nil || idleTx != 0 {
			t.Fatalf("sessions idle in transaction: %d (%v)", idleTx, err)
		}
	})

	t.Run("ReleaseSession reports a commit the database refuses, and the client is told so", func(t *testing.T) {
		e := newGateEnv(t, 2)
		if _, err := e.owner.Exec(context.Background(), `INSERT INTO `+e.table+`(id) VALUES (41)`); err != nil {
			t.Fatal(err)
		}
		rec := e.serve(context.Background(), func(w http.ResponseWriter, r *http.Request) {
			if err := e.insert(r.Context(), 41); err != nil { // the unique key is checked at COMMIT
				http.Error(w, "db", http.StatusInternalServerError)
				return
			}
			if err := platformdb.ReleaseSession(r.Context(), w); err != nil {
				http.Error(w, "release failed", http.StatusInternalServerError)
				return
			}
			_, _ = w.Write([]byte("streamed"))
		})
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "streamed") {
			t.Fatalf("the client was told %d %q about a commit the database refused", rec.Code, rec.Body.String())
		}
		e.noLeak(t)
	})

	t.Run("ReleaseSession outside a request session does nothing", func(t *testing.T) {
		if err := platformdb.ReleaseSession(context.Background(), httptest.NewRecorder()); err != nil {
			t.Fatal(err)
		}
	})
}
