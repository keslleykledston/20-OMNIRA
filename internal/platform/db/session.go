// Package db fornece o mecanismo de sessão tenant-aware que a RLS do
// PostgreSQL depende: cada request autenticado precisa rodar suas queries
// numa transação onde `app.current_user_id` foi setado via set_config(...,
// true) (equivalente a SET LOCAL, dura só a transação corrente).
//
// Sem isso, current_user_id() no banco retorna NULL e toda policy RLS que
// depende dela nega acesso (fail-closed) — correto para segurança, mas
// inútil para servir requests legítimos. Ver migrations 000004/000005/000006
// e o ADR relacionado para o histórico de por que isso é necessário mesmo
// com RLS habilitada.
package db

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/omnira/omnira/internal/platform/sessionctx"
	tenancydomain "github.com/omnira/omnira/internal/tenancy/domain"
)

// Querier — subconjunto comum de *pgxpool.Pool e pgx.Tx usado pelos
// repositórios. Permite que o mesmo código de repositório opere tanto numa
// conexão de pool "solta" (sem tenant context, ex.: login) quanto dentro de
// uma transação com app.current_user_id setado.
type Querier interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

type querierCtxKey struct{}

// WithQuerier — injeta um Querier (tipicamente uma pgx.Tx) no context.
func WithQuerier(ctx context.Context, q Querier) context.Context {
	return context.WithValue(ctx, querierCtxKey{}, q)
}

// QuerierFromContext — recupera o Querier injetado no context, ou retorna
// fallback (o pool global) se nenhum foi injetado. Repositórios devem sempre
// chamar isto em vez de usar seu *pgxpool.Pool diretamente.
func QuerierFromContext(ctx context.Context, fallback Querier) Querier {
	if q, ok := ctx.Value(querierCtxKey{}).(Querier); ok {
		return q
	}
	return fallback
}

// WithTenantSession — adquire uma conexão dedicada do pool, abre uma
// transação, seta app.current_user_id (e app.is_system_admin quando
// isSystemAdmin=true) via set_config com is_local=true, injeta a transação
// no context e executa fn. Commita ao final se fn não retornar erro.
//
// Uma conexão exclusiva é necessária porque SET LOCAL/set_config(...,true)
// só tem efeito dentro da transação da conexão corrente — reusar o pool sem
// isolar a conexão vazaria a GUC entre requests concorrentes.
func WithTenantSession(ctx context.Context, pool *pgxpool.Pool, userID uuid.UUID, isSystemAdmin bool, fn func(ctx context.Context) error) error {
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release() // safe to call twice: ReleaseSession may already have returned the connection

	tx, err := conn.Begin(ctx)
	if err != nil {
		return err
	}
	// Rollback é no-op se a transação já foi commitada. It runs detached from the caller's cancellation: a client that went away
	// must not leave the connection with an open transaction.
	defer func() {
		rctx, stop := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
		defer stop()
		_ = tx.Rollback(rctx)
	}()

	if err := sessionctx.Set(ctx, tx, userID, isSystemAdmin); err != nil {
		return err
	}

	// the callbacks of AfterCommit belong to THIS session's transaction (a nested session has its own)
	q := &afterCommitQueue{}
	st := &sessionState{tx: tx, conn: conn}
	fctx := context.WithValue(context.WithValue(ctx, afterCommitKey{}, q), sessionStateKey{}, st)
	if err := fn(WithQuerier(fctx, tx)); err != nil {
		return err
	}
	if st.released { // the handler committed and returned the connection already (ReleaseSession)
		q.run(context.WithoutCancel(ctx))
		return nil
	}

	// The work is done: the commit is not cancelled because the client hung up in the meantime (that rolled back writes the handler
	// had completed). It still has a deadline, so a stuck database cannot hold the request forever.
	cctx, stop := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	err = tx.Commit(cctx)
	stop()
	if err != nil {
		return err
	}
	q.run(context.WithoutCancel(ctx))
	return nil
}

// commitTimeout bounds the COMMIT (and the ROLLBACK) of a request transaction once the caller's context no longer counts.
var commitTimeout = 15 * time.Second

// SetCommitTimeoutForTest changes commitTimeout and returns the function that restores it. Tests only (not safe for parallel tests).
func SetCommitTimeoutForTest(d time.Duration) (restore func()) {
	old := commitTimeout
	commitTimeout = d
	return func() { commitTimeout = old }
}

// WithSystemTenantSession is the only entry point for non-human tenant work.
// tenantID must already have been derived from trusted persisted state; this
// helper never accepts or resolves tenant ownership from a provider payload.
func WithSystemTenantSession(ctx context.Context, pool *pgxpool.Pool, tenantID uuid.UUID, fn func(ctx context.Context) error) error {
	if tenantID == uuid.Nil {
		return errors.New("system tenant session requires tenant_id")
	}
	return WithTenantSession(ctx, pool, uuid.Nil, true, func(scoped context.Context) error {
		tc, err := tenancydomain.NewTenantContext(tenantID, uuid.Nil, tenancydomain.AccessSourceSystem)
		if err != nil {
			return err
		}
		return fn(tenancydomain.WithTenantContext(scoped, tc))
	})
}

// sessionState is what ReleaseSession needs of the request session it is called in.
type sessionState struct {
	tx       pgx.Tx
	conn     *pgxpool.Conn
	released bool
}

type sessionStateKey struct{}

// ReleaseSession ends the request transaction NOW: it commits (the same bounded commit as the end of the session), gives the connection back to the pool and
// tells the response gate to stop holding, so a handler that is done with the database can stream a long body without keeping a connection
// "idle in transaction" for as long as the client takes to read it (LAB, scripts/homologation/txgate-lab-checks.sh: 15.0 s per stalled download of a file
// over the gate limit, and every connection of the pool with 8 of them). It is for READ handlers that have already opened what they will send (the media
// download opens the file under the caller's authorization, then streams it): after it the handler MUST NOT touch the database through its context.
//
// An error means the commit was refused: nothing was sent yet, answer with an error status. Outside a request session (tests, tools) it does nothing.
func ReleaseSession(ctx context.Context, w http.ResponseWriter) error {
	st, _ := ctx.Value(sessionStateKey{}).(*sessionState)
	if st == nil || st.released {
		return nil
	}
	cctx, stop := context.WithTimeout(context.WithoutCancel(ctx), commitTimeout)
	err := st.tx.Commit(cctx)
	stop()
	if err != nil {
		return err
	}
	st.released = true
	st.conn.Release()
	for w != nil {
		if g, ok := w.(*ResponseGate); ok {
			g.Passthrough()
			break
		}
		u, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			break
		}
		w = u.Unwrap()
	}
	return nil
}
