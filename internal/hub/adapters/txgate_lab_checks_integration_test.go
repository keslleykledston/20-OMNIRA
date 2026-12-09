package adapters_test

// Commit gate on a real server: what a media download costs in database connections, transactions and memory (docs/ops/TXGATE-HOMOLOGACAO.md).
//
// The route is the production one for inbox media (GET /api/v1/tenants/{tenant_id}/messages/{message_id}/media): the real tenant authorization
// middleware (a request transaction + ResponseGate), the real media Reader over a real FileStore, the real GetMedia handler, served by a real
// http.Server with the production timeouts (internal/platform/httpserver/server.go), on a real listener, downloaded by real curl processes.
// PostgreSQL is the throwaway container of scripts/test-integration-one.sh. What is NOT here: the rest of the API (authn is a header), the reverse
// proxy, and a separate api process (RSS is the one of THIS process: server + pool + test harness; the baseline is taken before each scenario).
//
// Off unless TXGATE_LAB=1 (it takes a few minutes and starts curl). Run it with scripts/homologation/txgate-lab-checks.sh. TXGATE_OUT: file that
// receives the numbers; TXGATE_POOL: size of the application pool (production default is max(4, NumCPU)).

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
	inboxadapters "github.com/omnira/omnira/internal/inbox/adapters"
	mediaadapters "github.com/omnira/omnira/internal/media/adapters"
	"github.com/omnira/omnira/internal/platform/authn"
	"github.com/omnira/omnira/internal/testhelpers"
	tenancyadapters "github.com/omnira/omnira/internal/tenancy/adapters"
	tenancyapplication "github.com/omnira/omnira/internal/tenancy/application"
)

const mib = 1 << 20

type gateLab struct {
	t      *testing.T
	w      *world
	app    *pgxpool.Pool
	pool   int32
	url    string
	user   uuid.UUID
	media  map[string]string // label -> URL path
	out    *os.File
	mu     sync.Mutex
	served []time.Duration // handler+transaction time of every request, in completion order
}

func (l *gateLab) emit(format string, a ...any) {
	line := fmt.Sprintf(format, a...)
	l.t.Log(line)
	if l.out != nil {
		fmt.Fprintln(l.out, line)
	}
}

func rssKiB() int64 {
	b, _ := os.ReadFile("/proc/self/status")
	for _, ln := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(ln, "VmRSS:") {
			f := strings.Fields(ln)
			n, _ := strconv.ParseInt(f[1], 10, 64)
			return n
		}
	}
	return 0
}

// sample is what one scenario observed in PostgreSQL, the pool and the process.
type sample struct {
	maxActive, maxIdleTx, maxAcquired int
	maxXact                           time.Duration
	idleTxFor                         time.Duration // total time with at least one session idle in transaction
	rssBase, rssPeak                  int64
	heapPeak                          uint64
}

type sampler struct {
	l      *gateLab
	stop   chan struct{}
	done   chan struct{}
	result sample
}

func (l *gateLab) startSampling() *sampler {
	runtime.GC()
	s := &sampler{l: l, stop: make(chan struct{}), done: make(chan struct{})}
	s.result.rssBase = rssKiB()
	go func() {
		defer close(s.done)
		const every = 25 * time.Millisecond
		tick := time.NewTicker(every)
		defer tick.Stop()
		var ms runtime.MemStats
		n := 0
		for {
			select {
			case <-s.stop:
				return
			case <-tick.C:
			}
			var active, idleTx int
			var xact float64
			err := l.w.owner.QueryRow(context.Background(), `
				SELECT count(*) FILTER (WHERE state = 'active'), count(*) FILTER (WHERE state LIKE 'idle in transaction%'),
				       COALESCE(max(extract(epoch FROM now() - xact_start)), 0)
				FROM pg_stat_activity WHERE usename = 'omnira_app' AND datname = current_database()`).Scan(&active, &idleTx, &xact)
			if err == nil {
				r := &s.result
				r.maxActive, r.maxIdleTx = max(r.maxActive, active), max(r.maxIdleTx, idleTx)
				if d := time.Duration(xact * float64(time.Second)); d > r.maxXact {
					r.maxXact = d
				}
				if idleTx > 0 {
					r.idleTxFor += every
				}
			}
			s.result.maxAcquired = max(s.result.maxAcquired, int(l.app.Stat().AcquiredConns()))
			s.result.rssPeak = max(s.result.rssPeak, rssKiB())
			if n++; n%4 == 0 {
				runtime.ReadMemStats(&ms)
				s.result.heapPeak = max(s.result.heapPeak, ms.HeapInuse)
			}
		}
	}()
	return s
}

func (s *sampler) finish() sample {
	close(s.stop)
	<-s.done
	return s.result
}

func (s sample) String() string {
	return fmt.Sprintf("pg: max active=%d max idle-in-transaction=%d (idle-in-tx for %.1fs) longest transaction=%.2fs; pool acquired max=%d; process RSS base=%dMiB peak=%dMiB (+%dMiB), Go heap in use peak=%dMiB",
		s.maxActive, s.maxIdleTx, s.idleTxFor.Seconds(), s.maxXact.Seconds(), s.maxAcquired, s.rssBase/1024, s.rssPeak/1024, (s.rssPeak-s.rssBase)/1024, s.heapPeak/mib)
}

// released waits until no connection is checked out of the pool and PostgreSQL has no session of the application in a transaction; it returns how long
// that took (0 = already clean) or fails the test.
func (l *gateLab) released(within time.Duration) time.Duration {
	l.t.Helper()
	start := time.Now()
	for {
		var busy int
		_ = l.w.owner.QueryRow(context.Background(), `SELECT count(*) FROM pg_stat_activity WHERE usename = 'omnira_app' AND datname = current_database()
			AND pid <> pg_backend_pid() AND state <> 'idle'`).Scan(&busy)
		if busy == 0 && l.app.Stat().AcquiredConns() == 0 {
			return time.Since(start)
		}
		if time.Since(start) > within {
			l.t.Errorf("after %s: %d sessions still active/idle in transaction, %d connections checked out of the pool", within, busy, l.app.Stat().AcquiredConns())
			return time.Since(start)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type curlResult struct {
	code    string
	bytes   int64
	seconds float64
	exit    int
}

func (c curlResult) String() string {
	return fmt.Sprintf("http=%s bytes=%d (%.1f MiB) client time=%.2fs curl exit=%d", c.code, c.bytes, float64(c.bytes)/mib, c.seconds, c.exit)
}

func (l *gateLab) curlCmd(path string, rate string, outFile string) *exec.Cmd {
	args := []string{"-sS", "--max-time", "120", "-H", "X-Test-User: " + l.user.String(), "-o", outFile, "-w", "%{http_code} %{size_download} %{time_total}"}
	if rate != "" {
		args = append(args, "--limit-rate", rate)
	}
	args = append(args, l.url+path)
	return exec.Command("curl", args...)
}

func parseCurl(out []byte, err error) curlResult {
	r := curlResult{}
	if ee, ok := err.(*exec.ExitError); ok {
		r.exit = ee.ExitCode()
		if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
			r.exit = -int(ws.Signal())
		}
	}
	f := strings.Fields(string(out))
	if len(f) == 3 {
		r.code = f[0]
		r.bytes, _ = strconv.ParseInt(f[1], 10, 64)
		r.seconds, _ = strconv.ParseFloat(f[2], 64)
	}
	return r
}

func (l *gateLab) download(path, rate string) curlResult {
	out, err := l.curlCmd(path, rate, "/dev/null").Output()
	return parseCurl(out, err)
}

func (l *gateLab) lastServed() time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.served) == 0 {
		return 0
	}
	return l.served[len(l.served)-1]
}

func newGateLab(t *testing.T) *gateLab {
	if os.Getenv("TXGATE_LAB") != "1" {
		t.Skip("TXGATE_LAB=1 runs the commit gate LAB checks (scripts/homologation/txgate-lab-checks.sh)")
	}
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl not found")
	}
	w := newWorld(t)
	_, appURL := testhelpers.RequireIntegrationDatabase(t)
	cfg, err := pgxpool.ParseConfig(appURL)
	w.must(err)
	poolSize := int32(8)
	if v, _ := strconv.Atoi(os.Getenv("TXGATE_POOL")); v > 0 {
		poolSize = int32(v)
	}
	cfg.MaxConns = poolSize
	app, err := pgxpool.NewWithConfig(w.ctx, cfg)
	w.must(err)
	t.Cleanup(app.Close)
	l := &gateLab{t: t, w: w, app: app, pool: poolSize, media: map[string]string{}}
	if p := os.Getenv("TXGATE_OUT"); p != "" {
		l.out, err = os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		w.must(err)
		t.Cleanup(func() { _ = l.out.Close() })
	}

	root, err := os.MkdirTemp(os.Getenv("TXGATE_TMP"), "txgate-media-")
	w.must(err)
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	w.must(os.MkdirAll(filepath.Join(root, "clean"), 0o700))
	store, err := mediaadapters.OpenFileStore(root)
	w.must(err)

	tenant := w.tenant["A"]
	l.user = w.tenantMember("A", "tenant_agent", "active")
	zeros := make([]byte, mib)
	for _, f := range []struct {
		label string
		size  int64
	}{{"1KiB", 1024}, {"3MiB", 3 * mib}, {"4MiB", 4 * mib}, {"4MiB+1", 4*mib + 1}, {"30MiB", 30 * mib}} {
		msg, media := uuid.New(), uuid.New()
		w.exec(`INSERT INTO messages (id, tenant_id, conversation_id, direction) VALUES ($1, $2, $3, 'inbound')`, msg, tenant, w.conv["A"])
		w.exec(`INSERT INTO message_media (id, tenant_id, message_id, status, kind, mime, size_bytes, sha256) VALUES ($1, $2, $3, 'clean', 'document', 'application/pdf', $4, 'x')`,
			media, tenant, msg, f.size)
		dir := filepath.Join(root, "clean", tenant.String())
		w.must(os.MkdirAll(dir, 0o700))
		fh, err := os.Create(filepath.Join(dir, media.String()))
		w.must(err)
		for left := f.size; left > 0; {
			n := min(int64(len(zeros)), left)
			_, err = fh.Write(zeros[:n])
			w.must(err)
			left -= n
		}
		w.must(fh.Close())
		l.media[f.label] = "/api/v1/tenants/" + tenant.String() + "/messages/" + msg.String() + "/media"
	}

	authz := tenancyapplication.NewAuthorizationService(tenancyadapters.NewPostgresMembershipRepository(app), tenancyadapters.NewPostgresTenantRepository(app))
	session := tenancyadapters.AuthorizationMiddleware(app, authz)
	handler := inboxadapters.NewInboxAPIHandler(app).WithMediaReader(mediaadapters.NewReader(app, store))
	who := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
			start := time.Now()
			if u, err := uuid.Parse(r.Header.Get("X-Test-User")); err == nil {
				r = r.WithContext(authn.WithPrincipal(r.Context(), &authn.Principal{UserID: u}))
			}
			next.ServeHTTP(rw, r)
			l.mu.Lock()
			l.served = append(l.served, time.Since(start))
			l.mu.Unlock()
		})
	}
	mux := http.NewServeMux()
	mux.Handle("GET /api/v1/tenants/{tenant_id}/messages/{message_id}/media", who(session(http.HandlerFunc(handler.GetMedia))))
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	w.must(err)
	srv := &http.Server{Handler: mux, ReadTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second} // = httpserver.New
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	l.url = "http://" + ln.Addr().String()
	return l
}

func TestTxGateLabMediaDownloads(t *testing.T) {
	l := newGateLab(t)
	l.emit("== commit gate LAB: pool MaxConns=%d (production: max(4, NumCPU) = %d here), gateLimit 4 MiB, server WriteTimeout 15 s; host load %s",
		l.pool, max(4, runtime.NumCPU()), func() string { b, _ := os.ReadFile("/proc/loadavg"); return strings.TrimSpace(string(b)) }())
	if r := l.download(l.media["1KiB"], ""); r.code != "200" {
		t.Fatalf("warm-up: %s", r)
	}

	// (1) sizes around the gate limit, a fast client
	for _, label := range []string{"3MiB", "4MiB", "4MiB+1", "30MiB"} {
		s := l.startSampling()
		r := l.download(l.media[label], "")
		took := l.lastServed()
		s2 := s.finish()
		l.emit("(1) %-7s fast client: %s; server handler+transaction %.3fs; %s", label, r, took.Seconds(), s2)
		if r.code != "200" {
			t.Errorf("%s: %s", label, r)
		}
		l.released(3 * time.Second)
	}

	// (1b) a slow client (50 kB/s): a response the gate holds (<= 4 MiB) leaves the connection to the pool before the first byte goes out; one it cannot
	// hold (> 4 MiB) streams INSIDE the request transaction until the client is done or WriteTimeout cuts it
	for _, label := range []string{"3MiB", "4MiB+1", "30MiB"} {
		s := l.startSampling()
		r := l.download(l.media[label], "50k")
		took := l.lastServed()
		clientEnd := time.Now()
		rel := l.released(10 * time.Second)
		s2 := s.finish()
		l.emit("(2) %-7s slow client 50 kB/s: %s; server handler+transaction %.2fs; connection back %.0f ms after the client ended (client ended %s ago)", label, r, took.Seconds(), float64(rel.Milliseconds()), time.Since(clientEnd).Round(time.Millisecond))
		l.emit("    %s", s2)
		if label != "3MiB" && s2.idleTxFor > 20*time.Second {
			t.Errorf("a session stayed idle in transaction for %s", s2.idleTxFor)
		}
	}

	// (3) a client that goes away at 20% of a 30 MiB download, and (5) one that is cancelled while the server is blocked writing to a stalled client
	for _, c := range []struct {
		name, rate string
		killAt     func(sizeNow int64) bool
	}{
		{"(3) killed at 20% (2 MB/s)", "2m", func(n int64) bool { return n >= 6*mib }},
		{"(5) cancelled at 3 s while the server is blocked writing (50 kB/s)", "50k", nil},
	} {
		tmp := filepath.Join(os.TempDir(), "txgate-partial-"+uuid.NewString())
		cmd := l.curlCmd(l.media["30MiB"], c.rate, tmp)
		s := l.startSampling()
		w := l.w
		w.must(cmd.Start())
		began := time.Now()
		var got int64
		for {
			time.Sleep(20 * time.Millisecond)
			if st, err := os.Stat(tmp); err == nil {
				got = st.Size()
			}
			if (c.killAt != nil && c.killAt(got)) || (c.killAt == nil && time.Since(began) >= 3*time.Second) {
				break
			}
			if time.Since(began) > 60*time.Second {
				break
			}
		}
		_ = cmd.Process.Kill()
		killed := time.Now()
		_ = cmd.Wait()
		rel := l.released(15 * time.Second)
		s2 := s.finish()
		_ = os.Remove(tmp)
		l.emit("%s: killed after %.1fs with %.1f MiB received; connection back to the pool %.0f ms after the kill; server handler+transaction %.2fs", c.name,
			killed.Sub(began).Seconds(), float64(got)/mib, float64(rel.Milliseconds()), l.lastServed().Seconds())
		l.emit("    %s", s2)
		if rel > 5*time.Second {
			t.Errorf("%s: the connection took %s to come back", c.name, rel)
		}
	}
}

// 40 simultaneous downloads. Three shapes: big files at a fair client speed, big files at a stalled-client speed, and held-size files at a stalled-client
// speed (memory). A probe asks for a 1 KiB media every 400 ms meanwhile: what a small request costs while the big ones run.
func TestTxGateLabFortyConcurrentDownloads(t *testing.T) {
	l := newGateLab(t)
	l.emit("== 40 concurrent downloads: pool MaxConns=%d; theoretical ceiling of the held buffers by the pool = MaxConns x 4 MiB = %d MiB", l.pool, int(l.pool)*4)
	for _, c := range []struct{ name, label, rate string }{
		{"(4a) 40 x 30 MiB at 3 MB/s", "30MiB", "3m"},
		{"(4b) 40 x 30 MiB at 50 kB/s (stalled)", "30MiB", "50k"},
		{"(4c) 40 x 4 MiB at 100 kB/s (held by the gate, slow readers)", "4MiB", "100k"},
	} {
		s := l.startSampling()
		var (
			wg       sync.WaitGroup
			mu       sync.Mutex
			results  []curlResult
			probes   []time.Duration
			probeBad int
		)
		stopProbe := make(chan struct{})
		var pwg sync.WaitGroup
		pwg.Add(1)
		go func() {
			defer pwg.Done()
			time.Sleep(1500 * time.Millisecond) // after the big ones have started
			for {
				select {
				case <-stopProbe:
					return
				case <-time.After(400 * time.Millisecond):
				}
				start := time.Now()
				out, err := exec.Command("curl", "-sS", "--max-time", "60", "-H", "X-Test-User: "+l.user.String(), "-o", "/dev/null", "-w", "%{http_code} %{size_download} %{time_total}", l.url+l.media["1KiB"]).Output()
				r := parseCurl(out, err)
				mu.Lock()
				probes = append(probes, time.Since(start))
				if r.code != "200" {
					probeBad++
				}
				mu.Unlock()
			}
		}()
		began := time.Now()
		for i := 0; i < 40; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r := l.download(l.media[c.label], c.rate)
				mu.Lock()
				results = append(results, r)
				mu.Unlock()
			}()
		}
		wg.Wait()
		wall := time.Since(began)
		close(stopProbe)
		pwg.Wait()
		rel := l.released(20 * time.Second)
		s2 := s.finish()
		ok, cut, other := 0, 0, 0
		for _, r := range results {
			switch {
			case r.code == "200" && r.exit == 0:
				ok++
			case r.exit != 0:
				cut++
			default:
				other++
			}
		}
		sort.Slice(probes, func(i, j int) bool { return probes[i] < probes[j] })
		pr := "no probe completed"
		if n := len(probes); n > 0 {
			pr = fmt.Sprintf("%d probes of a 1 KiB media: median %.0f ms, worst %.0f ms, %d not 200", n, float64(probes[n/2].Milliseconds()), float64(probes[n-1].Milliseconds()), probeBad)
		}
		l.emit("%s: wall %.1fs; complete=%d cut by the server/timeouts=%d other=%d; connections back %.0f ms after the last client", c.name, wall.Seconds(), ok, cut, other, float64(rel.Milliseconds()))
		l.emit("    %s", s2)
		l.emit("    %s", pr)
	}
}
