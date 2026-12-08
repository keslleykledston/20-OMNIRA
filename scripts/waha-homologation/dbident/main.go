// Command dbident identifies the database a connection string really reaches, for the homologation preflight.
//
// It reads ONE connection string from stdin (never argv: it may hold a password), parses it with pgxpool.ParseConfig — the same
// parser omnira-api and omnira-worker use, so query parameters, repeated keys and defaults resolve exactly as in the service —
// connects read-only (default_transaction_read_only=on, short statement_timeout) and prints, tab separated:
//
//	host	<each host the config targets, fallbacks included>   (printed before connecting, also when the connection fails)
//	ident	<pg_control_system().system_identifier>	<current_database()>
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
	var sysid, db string
	if err := pool.QueryRow(ctx, `SELECT system_identifier::text, current_database() FROM pg_control_system()`).Scan(&sysid, &db); err != nil {
		fail("cannot identify the database", redact(err, pw))
	}
	fmt.Printf("ident\t%s\t%s\n", sysid, db)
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
