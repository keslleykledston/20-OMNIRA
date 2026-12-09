// Command crmident tells the homologation preflight WHERE each k3g_crm connection of the database really points.
//
// The CRM address lives only inside the encrypted credential of the connection (channel_credentials.ciphertext), so no SQL can read it.
// crmident reads two lines from stdin (never argv: both are secrets): the owner connection URL of the homologation database, then
// OMNIRA_CREDENTIALS_KEY (base64). It connects read-only, decrypts each k3g_crm credential in memory with the same cipher the services use
// and prints, tab separated, ONLY: connection id, organization id, status, scheme, host, port. The token and the full URL are never printed.
//
//	conn	<connection id>	<tenant id>	<status>	<scheme>	<host>	<port>
//	conn	<connection id>	<tenant id>	<status>	no-credential | undecryptable | no-base-url | bad-base-url
//
// Exit 1 on any connection/parse error (the text never carries the password). Zero connections is a valid answer (no output, exit 0).
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/omnira/omnira/internal/channels/adapters/crypto"
)

func main() {
	in := bufio.NewReader(os.Stdin)
	dbURL, _ := in.ReadString('\n')
	key, _ := in.ReadString('\n')
	dbURL, key = strings.TrimSpace(dbURL), strings.TrimSpace(key)
	if dbURL == "" || key == "" {
		fail("expected the database URL and the credentials key on stdin", "")
	}
	if err := os.Setenv("OMNIRA_CREDENTIALS_KEY", key); err != nil {
		fail("cannot set the key", "")
	}
	cph, err := crypto.NewAES256GCMCipher()
	if err != nil {
		fail("invalid credentials key", "")
	}
	cfg, err := pgxpool.ParseConfig(dbURL)
	if err != nil {
		fail("cannot parse the connection string", "")
	}
	pw := cfg.ConnConfig.Password
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "5000"
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	cfg.MaxConns = 1
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		fail("cannot connect", redact(err, pw))
	}
	defer pool.Close()
	rows, err := pool.Query(ctx, `SELECT c.id::text, c.tenant_id::text, c.status, cr.ciphertext
	                                FROM channel_connections c LEFT JOIN channel_credentials cr ON cr.id = c.secret_ref
	                               WHERE c.provider = 'k3g_crm' AND c.channel = 'erp' ORDER BY c.created_at, c.id`)
	if err != nil {
		fail("cannot read the connections", redact(err, pw))
	}
	defer rows.Close()
	for rows.Next() {
		var id, tenant, status string
		var ct []byte
		if err := rows.Scan(&id, &tenant, &status, &ct); err != nil {
			fail("cannot scan a connection", redact(err, pw))
		}
		fmt.Printf("conn\t%s\t%s\t%s\t%s\n", id, tenant, status, describe(cph, ct))
	}
	if err := rows.Err(); err != nil {
		fail("cannot read the connections", redact(err, pw))
	}
}

func fail(what, detail string) {
	if detail != "" {
		fmt.Fprintf(os.Stderr, "crmident: %s: %s\n", what, detail)
	} else {
		fmt.Fprintf(os.Stderr, "crmident: %s\n", what)
	}
	os.Exit(1)
}

func redact(err error, pw string) string {
	s := err.Error()
	if pw != "" {
		s = strings.ReplaceAll(s, pw, "***")
	}
	return s
}

// describe never returns more than scheme, host and port of the CRM address.
func describe(c *crypto.AES256GCMCipher, ciphertext []byte) string {
	if len(ciphertext) == 0 {
		return "no-credential"
	}
	plain, err := c.Decrypt(ciphertext)
	if err != nil {
		return "undecryptable"
	}
	var fields map[string]string
	if json.Unmarshal(plain, &fields) != nil {
		return "undecryptable"
	}
	raw := strings.TrimSpace(fields["base_url"])
	if raw == "" {
		return "no-base-url"
	}
	u, err := url.Parse(raw)
	if err != nil || u.Hostname() == "" {
		return "bad-base-url"
	}
	port := u.Port()
	if port == "" {
		port = "default"
	}
	return fmt.Sprintf("%s\t%s\t%s", strings.ToLower(u.Scheme), strings.ToLower(u.Hostname()), port)
}
