package store

import (
	"context"
	"database/sql"

	"go.uber.org/zap"
)

// QueryInterceptor provides database query methods with transaction awareness.
// Implementations route queries through an active transaction if present in context.
//
// NOTE: DuckDB durability is handled by the WAL — it replays on startup. Explicit
// checkpointing is only needed before file-level operations (close, clone) and is
// available via Store2.Checkpoint().
type QueryInterceptor interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type queryInterceptor struct {
	db     QueryInterceptor
	logger *zap.SugaredLogger
}

func NewQueryInterceptor(db *sql.DB) QueryInterceptor {
	return &queryInterceptor{
		db:     db,
		logger: zap.S().Named("store"),
	}
}

// AcquireConnection keeps connection-local statements on one database session.
func AcquireConnection(ctx context.Context, querier QueryInterceptor) (QueryInterceptor, func() error, error) {
	switch db := querier.(type) {
	case interface {
		AcquireConnection(context.Context) (QueryInterceptor, func() error, error)
	}:
		return db.AcquireConnection(ctx)
	case *sql.DB:
		conn, err := db.Conn(ctx)
		if err != nil {
			return nil, nil, err
		}
		return conn, conn.Close, nil
	default:
		return querier, func() error { return nil }, nil
	}
}

func (q *queryInterceptor) AcquireConnection(ctx context.Context) (QueryInterceptor, func() error, error) {
	tx, inTransaction := q.txFromContext(ctx)
	if inTransaction {
		return tx, func() error { return nil }, nil
	}
	conn, release, err := AcquireConnection(ctx, q.db)
	if err != nil {
		return nil, nil, err
	}
	return &queryInterceptor{db: conn, logger: q.logger}, release, nil
}

func (q *queryInterceptor) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	q.logger.Debugw("query_row", "query", query, "args", args)

	tx, ok := q.txFromContext(ctx)
	if ok {
		return tx.QueryRowContext(ctx, query, args...)
	}

	return q.db.QueryRowContext(ctx, query, args...)
}

func (q *queryInterceptor) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	q.logger.Debugw("query", "query", query, "args", args)

	tx, ok := q.txFromContext(ctx)
	if ok {
		return tx.QueryContext(ctx, query, args...)
	}

	return q.db.QueryContext(ctx, query, args...)
}

func (q *queryInterceptor) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	q.logger.Debugw("exec", "query", query, "args", args)

	tx, ok := q.txFromContext(ctx)
	if ok {
		return tx.ExecContext(ctx, query, args...)
	}

	return q.db.ExecContext(ctx, query, args...)
}

func (q *queryInterceptor) txFromContext(ctx context.Context) (*sql.Tx, bool) {
	tx, ok := ctx.Value(txKey).(*sql.Tx)
	return tx, ok
}
