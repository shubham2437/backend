// Hand-written (sqlc does not generate or overwrite this file).
//
// Store layers transactions on top of the generated Querier:
//
//   - A single DB call needs no transaction: call the Querier method directly.
//   - Several calls that must succeed or fail together go through ExecTx, the
//     one generic helper: the handler passes the steps as a closure.
package chatdb

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Store is the Querier plus transactional operations. Handlers depend on
// this interface, so a test can substitute a fake.
type Store interface {
	Querier

	// ExecTx runs fn inside one transaction: commit if fn returns nil,
	// roll back (and return fn's error) otherwise or on panic.
	ExecTx(ctx context.Context, fn func(q Querier) error) error
	// ExecTxWith is ExecTx with explicit pgx.TxOptions.
	ExecTxWith(ctx context.Context, opts pgx.TxOptions, fn func(q Querier) error) error
}

// ConnPool is what *pgxpool.Pool provides: plain queries plus Begin.
type ConnPool interface {
	DBTX
	BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error)
}

type SQLStore struct {
	*Queries
	pool ConnPool
}

var _ Store = (*SQLStore)(nil)

func NewStore(pool ConnPool) *SQLStore {
	return &SQLStore{Queries: New(pool), pool: pool}
}

// ExecTx runs fn in a transaction with Postgres' default options.
func (s *SQLStore) ExecTx(ctx context.Context, fn func(q Querier) error) error {
	return s.ExecTxWith(ctx, pgx.TxOptions{}, fn)
}

// ExecTxWith is ExecTx with explicit transaction options (isolation level,
// read-only, deferrable). fn gets a Querier bound to the transaction; any
// helper it calls must use that q, not s.Query, or its writes fall outside
// the transaction.
func (s *SQLStore) ExecTxWith(ctx context.Context, opts pgx.TxOptions, fn func(q Querier) error) (err error) {
	tx, err := s.pool.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("db: begin tx: %w", err)
	}
	// Covers fn's error, a panic, and a failed commit. After a successful
	// commit Rollback is a no-op that returns pgx.ErrTxClosed.
	defer func() {
		if rbErr := tx.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) && err == nil {
			err = fmt.Errorf("db: rollback: %w", rbErr)
		}
	}()

	if err = fn(s.Queries.WithTx(tx)); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("db: commit tx: %w", err)
	}
	return nil
}
