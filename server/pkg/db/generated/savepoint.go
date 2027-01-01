package db

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// InTransaction reports whether these queries use an open transaction's connection.
func (q *Queries) InTransaction() bool {
	_, ok := q.db.(pgx.Tx)
	return ok
}

// BeginSavepoint starts a nested transaction on the transaction q belongs to,
// for work whose failure must not end that transaction. It is an error on
// Queries that are not bound to a transaction.
func (q *Queries) BeginSavepoint(ctx context.Context) (pgx.Tx, error) {
	tx, ok := q.db.(pgx.Tx)
	if !ok {
		return nil, errors.New("db: savepoint outside a transaction")
	}
	return tx.Begin(ctx)
}
