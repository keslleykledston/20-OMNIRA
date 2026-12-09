package adapters

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/external/netpolicy"
	"github.com/omnira/omnira/internal/flows/domain"
	"github.com/omnira/omnira/internal/flows/ports"
	platformdb "github.com/omnira/omnira/internal/platform/db"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// Decrypter opens a credential sealed with the platform key (ADR-0009; channels/adapters/crypto.AESGCM).
type Decrypter interface {
	Decrypt(ciphertext []byte) ([]byte, error)
}

// DefaultHTTPCallsPerMinute is the per-company budget of HTTP node calls when the operator sets none.
const DefaultHTTPCallsPerMinute = 60

// HTTPGatewayOptions. The zero value (plus a cipher) is the production policy.
type HTTPGatewayOptions struct {
	// PerMinute bounds the calls of one company per minute (all its flows together). Default DefaultHTTPCallsPerMinute.
	PerMinute int
	// Private: the private ranges the PLATFORM OPERATOR opened for a company (OMNIRA_FLOWS_HTTP_PRIVATE_ALLOW). Nobody else can.
	Private map[uuid.UUID][]netip.Prefix
	// Resolve, Ports, TLSConfig and ExtraAllowed are for tests (a fake resolver, the httptest port, a private CA, the loopback of httptest).
	Resolve      func(ctx context.Context, host string) ([]net.IP, error)
	Ports        map[string]bool
	TLSConfig    *tls.Config
	ExtraAllowed []netip.Prefix
}

// HTTPGateway is the real ports.HTTPCaller. It runs inside the step's system session: the destination is read for the SESSION tenant only,
// the call goes through the platform's SSRF-safe client (address checked at connection time, no redirects, no proxy) and every call is
// recorded in flow_http_calls without body, header or secret.
type HTTPGateway struct {
	pool   *pgxpool.Pool
	cipher Decrypter
	opt    HTTPGatewayOptions
	now    func() time.Time
}

var _ ports.HTTPCaller = (*HTTPGateway)(nil)

func NewHTTPGateway(pool *pgxpool.Pool, cipher Decrypter, opt HTTPGatewayOptions) *HTTPGateway {
	if opt.PerMinute <= 0 {
		opt.PerMinute = DefaultHTTPCallsPerMinute
	}
	if opt.Ports == nil {
		opt.Ports = netpolicy.DestinationPorts
	}
	return &HTTPGateway{pool: pool, cipher: cipher, opt: opt, now: time.Now}
}

// ParsePrivateAllow reads OMNIRA_FLOWS_HTTP_PRIVATE_ALLOW: "<tenant uuid>=<cidr>" entries separated by commas, semicolons or spaces. Any
// invalid entry rejects the whole value (the caller then opens nothing: fail closed).
func ParsePrivateAllow(s string) (map[uuid.UUID][]netip.Prefix, error) {
	out := map[uuid.UUID][]netip.Prefix{}
	for _, entry := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ';' || r == ' ' || r == '\n' || r == '\t' }) {
		tenant, cidr, ok := strings.Cut(entry, "=")
		id, err := uuid.Parse(strings.TrimSpace(tenant))
		if !ok || err != nil || id == uuid.Nil {
			return nil, fmt.Errorf("flows http: %q is not <tenant uuid>=<cidr>", entry)
		}
		p, err := netpolicy.ParsePrivateCIDR(cidr)
		if err != nil {
			return nil, err
		}
		out[id] = append(out[id], p)
	}
	return out, nil
}

// allow is the address policy of one call. Order matters: the operator's exception for THIS company first (only openable ranges), then
// the platform's block list, then: a credential never crosses the internet in clear text (http + credential only to an opened private range).
func (g *HTTPGateway) allow(tenant uuid.UUID, secretOverHTTP bool) func(net.IP) bool {
	return func(ip net.IP) bool {
		a, ok := netip.AddrFromSlice(ip)
		if !ok {
			return false
		}
		a = a.Unmap()
		for _, p := range g.opt.ExtraAllowed {
			if p.Contains(a) {
				return true
			}
		}
		if netpolicy.PrivateExceptable(ip) {
			for _, p := range g.opt.Private[tenant] {
				if p.Contains(a) {
					return true
				}
			}
		}
		if netpolicy.BlockedIP(ip) {
			return false
		}
		return !secretOverHTTP
	}
}

type destinationRow struct {
	baseURL, authKind string
	authHeader        *string
	ciphertext        []byte
	active            bool
}

func (g *HTTPGateway) CallHTTP(ctx context.Context, c ports.HTTPCall) (ports.HTTPResult, error) {
	tc, err := tenancydomain.FromContext(ctx)
	if err != nil || tc.TenantID == uuid.Nil {
		return ports.HTTPResult{}, errors.New("flows http: tenant context required")
	}
	q := platformdb.QuerierFromContext(ctx, g.pool)
	started := g.now()
	res := ports.HTTPResult{}
	// Reserve the slot BEFORE anything leaves: a short transaction of its own, serialized per company by an advisory lock, counts the
	// calls of the last minute and inserts this one as 'pending'. Strict under concurrency, and the record outlives the step's transaction.
	var callID uuid.UUID
	limited := false
	var run *uuid.UUID
	if c.RunID != uuid.Nil {
		run = &c.RunID
	}
	if err := platformdb.WithSystemTenantSession(ctx, g.pool, tc.TenantID, func(sc context.Context) error {
		rq := platformdb.QuerierFromContext(sc, g.pool)
		if _, err := rq.Exec(sc, `SELECT pg_advisory_xact_lock(hashtextextended('omnira.flow_http_calls:' || $1::text, 0))`, tc.TenantID); err != nil {
			return err
		}
		var used int
		if err := rq.QueryRow(sc, `SELECT count(*) FROM flow_http_calls WHERE tenant_id = $1 AND outcome <> 'rate_limited' AND created_at > clock_timestamp() - interval '1 minute'`, tc.TenantID).Scan(&used); err != nil {
			return err
		}
		outcome := "pending"
		if used >= g.opt.PerMinute {
			outcome, limited = ports.HTTPRateLimited, true
		}
		return rq.QueryRow(sc, `INSERT INTO flow_http_calls (tenant_id, destination_id, flow_run_id, node_id, method, outcome, created_at)
			VALUES ($1,$2,$3,$4,$5,$6, clock_timestamp()) RETURNING id`, tc.TenantID, c.DestinationID, run, truncate(c.NodeID, 64), c.Method, outcome).Scan(&callID)
	}); err != nil {
		return ports.HTTPResult{}, fmt.Errorf("flows http: reserve the call: %w", err)
	}
	if limited {
		res.Outcome = ports.HTTPRateLimited
		return res, nil
	}
	record := func() (ports.HTTPResult, error) {
		res.DurationMs = int(g.now().Sub(started).Milliseconds())
		var status *int
		if res.Status >= 100 && res.Status <= 599 {
			status = &res.Status
		}
		var host *string
		if res.Host != "" {
			host = &res.Host
		}
		// finished in its own transaction too (a context of its own: the call's deadline may already be gone)
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if err := platformdb.WithSystemTenantSession(fctx, g.pool, tc.TenantID, func(sc context.Context) error {
			_, err := platformdb.QuerierFromContext(sc, g.pool).Exec(sc, `UPDATE flow_http_calls SET host=$3, status_code=$4, outcome=$5, duration_ms=$6
				WHERE tenant_id=$1 AND id=$2 AND outcome='pending'`, tc.TenantID, callID, host, status, res.Outcome, res.DurationMs)
			return err
		}); err != nil {
			return ports.HTTPResult{}, fmt.Errorf("flows http: record the call: %w", err)
		}
		return res, nil
	}

	var d destinationRow
	err = q.QueryRow(ctx, `SELECT base_url, auth_kind, auth_header, secret_ciphertext, active FROM flow_http_destination_for_call($1, $2)`, tc.TenantID, c.DestinationID).
		Scan(&d.baseURL, &d.authKind, &d.authHeader, &d.ciphertext, &d.active)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		res.Outcome = ports.HTTPUnavailable // unknown, or another company's: the same answer
		return record()
	case err != nil:
		return ports.HTTPResult{}, fmt.Errorf("flows http: load destination: %w", err)
	}
	base, err := url.Parse(d.baseURL)
	if err != nil || !d.active || netpolicy.ValidateDestinationURLPorts(d.baseURL, g.opt.Ports) != nil {
		res.Outcome = ports.HTTPUnavailable
		return record()
	}
	res.Host = base.Hostname()

	target := base.Scheme + "://" + base.Host + strings.TrimRight(base.EscapedPath(), "/") + c.Path
	if len(c.Query) > 0 {
		v := url.Values{}
		for _, kv := range c.Query {
			v.Add(kv[0], kv[1])
		}
		target += "?" + v.Encode()
	}
	u, err := url.Parse(target)
	if err != nil || u.Host != base.Host || u.Scheme != base.Scheme { // belt: a path can never move the call to another host
		res.Outcome = ports.HTTPFailed
		return record()
	}

	callCtx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	var body io.Reader
	if c.Body != nil {
		body = bytes.NewReader(c.Body)
	}
	req, err := http.NewRequestWithContext(callCtx, c.Method, u.String(), body)
	if err != nil {
		res.Outcome = ports.HTTPFailed
		return record()
	}
	for _, h := range c.Headers {
		req.Header.Set(h[0], h[1])
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "OMNIRA-Flow/1")
	if c.Body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if d.authKind != "none" {
		if g.cipher == nil || d.ciphertext == nil {
			res.Outcome = ports.HTTPUnavailable
			return record()
		}
		secret, err := g.cipher.Decrypt(d.ciphertext)
		if err != nil {
			res.Outcome = ports.HTTPUnavailable
			return record()
		}
		switch d.authKind {
		case "bearer":
			req.Header.Set("Authorization", "Bearer "+string(secret))
		case "basic":
			req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString(secret))
		case "header":
			if d.authHeader == nil {
				res.Outcome = ports.HTTPUnavailable
				return record()
			}
			req.Header.Set(*d.authHeader, string(secret))
		}
	}

	dial := c.Timeout
	if dial > 5*time.Second {
		dial = 5 * time.Second
	}
	client := netpolicy.NewClient(netpolicy.Options{Resolve: g.opt.Resolve, Allow: g.allow(tc.TenantID, base.Scheme == "http" && d.authKind != "none"),
		DialTimeout: dial, Timeout: c.Timeout, TLSConfig: g.opt.TLSConfig, Ports: g.opt.Ports})
	resp, err := client.Do(req)
	if err != nil {
		res.Outcome = classifyHTTPErr(callCtx, err)
		return record()
	}
	defer resp.Body.Close()
	res.Status = resp.StatusCode
	data, err := io.ReadAll(io.LimitReader(resp.Body, domain.MaxHTTPResponseBytes+1))
	switch {
	case err != nil:
		res.Outcome = classifyHTTPErr(callCtx, err)
	case len(data) > domain.MaxHTTPResponseBytes:
		res.Outcome = ports.HTTPTooLarge
	case resp.StatusCode >= 200 && resp.StatusCode < 300:
		res.Outcome, res.Body = ports.HTTPSuccess, data
	default:
		res.Outcome = ports.HTTPStatusError // includes 3xx: redirects are never followed
	}
	return record()
}

func classifyHTTPErr(ctx context.Context, err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, netpolicy.ErrBlockedAddress):
		return ports.HTTPBlocked
	case errors.Is(err, context.DeadlineExceeded), ctx.Err() != nil, errors.As(err, &ne) && ne.Timeout():
		return ports.HTTPTimeout
	}
	return ports.HTTPFailed
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n]
}
