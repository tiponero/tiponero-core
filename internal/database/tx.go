package database

import "database/sql"

// Querier is satisfied by *DB and *sql.Tx. A repository function that takes a
// Querier runs either in its own transaction or inside the caller's.
type Querier interface {
	Exec(query string, args ...any) (sql.Result, error)
	Query(query string, args ...any) (*sql.Rows, error)
	QueryRow(query string, args ...any) *sql.Row
}

// Exec, Query, and QueryRow make DB itself a Querier, so a caller outside a
// transaction passes db to the same functions.
func (db *DB) Exec(query string, args ...any) (sql.Result, error) {
	return db.conn.Exec(query, args...)
}

func (db *DB) Query(query string, args ...any) (*sql.Rows, error) {
	return db.conn.Query(query, args...)
}

func (db *DB) QueryRow(query string, args ...any) *sql.Row {
	return db.conn.QueryRow(query, args...)
}

// InTx runs fn in one transaction. An error from fn rolls the transaction
// back, so a state change and the rows that record it commit together.
func (db *DB) InTx(fn func(q Querier) error) error {
	tx, err := db.conn.Begin()
	if err != nil {
		return err
	}
	if err := fn(tx); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}
