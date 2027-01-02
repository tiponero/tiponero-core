package database

import (
	"database/sql"
	"errors"
	"time"

	"github.com/mattn/go-sqlite3"
)

// IdempotencyKeyTTL is how long a client-supplied key maps to the transaction
// it created. A replay after this window creates a new transaction.
const IdempotencyKeyTTL = 24 * time.Hour

// ErrIdempotencyKeyExists means another request committed the same scope and
// key first.
var ErrIdempotencyKeyExists = errors.New("idempotency key already exists")

// IdempotencyKey ties a client key to the transaction it created. Scope keeps
// keys apart between callers: "user:<id>" for the API, "widget:<id>" for
// public widget forms.
type IdempotencyKey struct {
	Scope         string
	Key           string
	RequestHash   string
	TransactionID string
	CreatedAt     int64
}

// GetIdempotencyKey returns sql.ErrNoRows when the key is unknown.
func GetIdempotencyKey(q Querier, scope, key string) (*IdempotencyKey, error) {
	k := &IdempotencyKey{}
	err := q.QueryRow(
		`SELECT scope, "key", request_hash, transaction_id, created_at
		 FROM idempotency_key WHERE scope = ? AND "key" = ?`, scope, key,
	).Scan(&k.Scope, &k.Key, &k.RequestHash, &k.TransactionID, &k.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err != nil {
		return nil, err
	}
	return k, nil
}

// InsertIdempotencyKey returns ErrIdempotencyKeyExists when another request
// holds the same scope and key.
func InsertIdempotencyKey(q Querier, k *IdempotencyKey) error {
	_, err := q.Exec(
		`INSERT INTO idempotency_key (scope, "key", request_hash, transaction_id, created_at)
		 VALUES (?, ?, ?, ?, ?)`,
		k.Scope, k.Key, k.RequestHash, k.TransactionID, k.CreatedAt,
	)
	var sqliteErr sqlite3.Error
	if errors.As(err, &sqliteErr) && sqliteErr.Code == sqlite3.ErrConstraint {
		return ErrIdempotencyKeyExists
	}
	return err
}

// PruneIdempotencyKeys removes records older than IdempotencyKeyTTL.
func (db *DB) PruneIdempotencyKeys(now time.Time) (int64, error) {
	result, err := db.conn.Exec(
		`DELETE FROM idempotency_key WHERE created_at < ?`,
		now.Add(-IdempotencyKeyTTL).Unix(),
	)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
