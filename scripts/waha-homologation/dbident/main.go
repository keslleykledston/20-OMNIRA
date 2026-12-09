// Command dbident identifies the database a connection string really reaches, for the homologation preflight.
//
// It reads ONE connection string from stdin (never argv: it may hold a password), parses it with pgxpool.ParseConfig — the same
// parser omnira-api and omnira-worker use, so query parameters, repeated keys and defaults resolve exactly as in the service —
// connects read-only (default_transaction_read_only=on, short statement_timeout) and prints, tab separated:
//
//	host	<each host the config targets, fallbacks included>   (printed before connecting, also when the connection fails)
//	ident	<omnira_homolog.marker ids, comma separated>	<pg_is_in_recovery(): true|false>	<current_database()>
//
// The marker is a random UUID the operator stores once in the homologation database (see the doc); production never has the
// omnira_homolog schema, so the query fails there and the preflight fails closed. A physical replica of production can share a
// cluster's system identifier, which is why the identity is the marker, and why a database in recovery (a replica) is reported.
//
// Exit 1 on any parse/connect/query error; the error text never carries the password. An empty stdin means "use the PG*
// environment" (the homologation connection of the scripts).
package main

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func main() {
	raw, err := io.ReadAll(bufio.NewReader(io.LimitReader(os.Stdin, 64<<10)))
	if err != nil {
		fail("cannot read stdin", "")
	}
	url := strings.TrimSpace(string(raw))
	cfg, err := pgxpool.ParseConfig(url)
	if err != nil {
		fail("cannot parse the connection string", "")
	}
	cc := cfg.ConnConfig
	pw := cc.Password
	fmt.Printf("host\t%s\n", strings.ToLower(cc.Host))
	for _, fb := range cc.Fallbacks {
		fmt.Printf("host\t%s\n", strings.ToLower(fb.Host))
	}
	cc.RuntimeParams["default_transaction_read_only"] = "on"
	cc.RuntimeParams["statement_timeout"] = "5000"
	cc.ConnectTimeout = 5 * time.Second
	cfg.MaxConns = 1
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		fail("cannot connect", redact(err, pw))
	}
	defer pool.Close()
	var marker, db string
	var recovery bool
	err = pool.QueryRow(ctx, `SELECT coalesce((SELECT string_agg(id::text, ',' ORDER BY id) FROM omnira_homolog.marker), ''),
	                                 pg_is_in_recovery(), current_database()`).Scan(&marker, &recovery, &db)
	if err != nil {
		fail("cannot read the homologation marker (omnira_homolog.marker)", redact(err, pw))
	}
	fmt.Printf("ident\t%s\t%t\t%s\n", marker, recovery, db)
}

func redact(err error, pw string) string {
	s := err.Error()
	if pw != "" {
		s = strings.ReplaceAll(s, pw, "***")
	}
	return s
}

func fail(what, detail string) {
	if detail != "" {
		fmt.Fprintf(os.Stderr, "dbident: %s: %s\n", what, detail)
	} else {
		fmt.Fprintf(os.Stderr, "dbident: %s\n", what)
	}
	os.Exit(1)
}
