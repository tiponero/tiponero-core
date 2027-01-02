package database

import (
	"database/sql"
	"time"
)

func (db *DB) CreateTransaction(t *Transaction) error {
	return InsertTransaction(db, t)
}

// InsertTransaction writes one transaction row. Pass a *sql.Tx as q to commit
// it with the idempotency record and the event it queues.
func InsertTransaction(q Querier, t *Transaction) error {
	return q.QueryRow(
		`INSERT INTO "transaction" (user_id, widget_id, subaddress, subaddress_index,
		 amount, received_amount, fiat_amount, fiat_currency, status, confirmations,
		 is_payment, donor_name, note, tx_hash, description, redirect_url, callback_url, metadata,
		 confirmations_required, is_test, created_at, updated_at, confirmed_at, expires_at, reverted_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?) RETURNING id`,
		t.UserID, t.WidgetID, t.Subaddress, t.SubaddressIndex,
		t.Amount, t.ReceivedAmount, t.FiatAmount, nullStr(t.FiatCurrency), t.Status, t.Confirmations,
		t.IsPayment, nullStr(t.DonorName), nullStr(t.Note), nullStr(t.TxHash),
		nullStr(t.Description), nullStr(t.RedirectURL), nullStr(t.CallbackURL), nullStr(t.Metadata),
		nullInt(t.ConfirmationsRequired), t.IsTest,
		t.CreatedAt, t.UpdatedAt, t.ConfirmedAt, t.ExpiresAt, t.RevertedAt,
	).Scan(&t.ID)
}

func (db *DB) GetTransaction(id string) (*Transaction, error) {
	return GetTransaction(db, id)
}

// GetTransaction reads one transaction row. Pass a *sql.Tx as q to read the row
// written earlier in the same transaction.
func GetTransaction(q Querier, id string) (*Transaction, error) {
	return scanTransaction(q.QueryRow(
		`SELECT `+transactionColumns+` FROM "transaction" WHERE id = ?`, id,
	))
}

func (db *DB) GetTransactionBySubaddress(subaddress string) (*Transaction, error) {
	return db.scanTransaction(db.conn.QueryRow(
		`SELECT `+transactionColumns+` FROM "transaction" WHERE subaddress = ?`, subaddress,
	))
}

func (db *DB) CountTransactions(userID string, f TransactionFilter) (int, error) {
	query := `SELECT COUNT(*) FROM "transaction" WHERE user_id = ?`
	args := []any{userID}

	if f.Status != "" {
		query += ` AND status = ?`
		args = append(args, f.Status)
	}
	if !f.IncludeTest {
		query += ` AND is_test = 0`
	}

	var count int
	err := db.conn.QueryRow(query, args...).Scan(&count)
	return count, err
}

func (db *DB) ListTransactions(userID string, f TransactionFilter) ([]Transaction, error) {
	query := `SELECT ` + transactionColumns + ` FROM "transaction" WHERE user_id = ?`
	args := []any{userID}

	if f.Status != "" {
		query += ` AND status = ?`
		args = append(args, f.Status)
	}
	if !f.IncludeTest {
		query += ` AND is_test = 0`
	}

	query += ` ORDER BY created_at DESC`

	if f.Take > 0 {
		query += ` LIMIT ?`
		args = append(args, f.Take)
	}
	if f.Skip > 0 {
		query += ` OFFSET ?`
		args = append(args, f.Skip)
	}

	rows, err := db.conn.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var transactions []Transaction
	for rows.Next() {
		t, err := db.scanTransactionRow(rows)
		if err != nil {
			return nil, err
		}
		transactions = append(transactions, *t)
	}
	return transactions, rows.Err()
}

// GetActiveTransactions returns every transaction that can still change.
// A reverted transaction stays active because a dropped transfer can return.
func (db *DB) GetActiveTransactions() ([]Transaction, error) {
	rows, err := db.conn.Query(
		`SELECT `+transactionColumns+` FROM "transaction" WHERE status IN (?, ?, ?, ?, ?)`,
		StatusPending, StatusMempool, StatusConfirming, StatusPartial, StatusReverted,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var transactions []Transaction
	for rows.Next() {
		t, err := db.scanTransactionRow(rows)
		if err != nil {
			return nil, err
		}
		transactions = append(transactions, *t)
	}
	return transactions, rows.Err()
}

func (db *DB) UpdateTransactionStatus(id string, status TransactionStatus, confirmations int, txHash string, receivedAmount int64) error {
	return db.InTx(func(q Querier) error {
		return UpdateTransactionStatus(q, id, status, confirmations, txHash, receivedAmount)
	})
}

// UpdateTransactionStatus writes the new state. Pass a *sql.Tx as q so the
// queued event commits with it.
func UpdateTransactionStatus(q Querier, id string, status TransactionStatus, confirmations int, txHash string, receivedAmount int64) error {
	var previous TransactionStatus
	if err := q.QueryRow(`SELECT status FROM "transaction" WHERE id = ?`, id).Scan(&previous); err != nil {
		return err
	}

	now := time.Now().Unix()
	var confirmedAt, revertedAt any
	if status == StatusConfirmed && previous != StatusConfirmed {
		confirmedAt = now
	}
	if status == StatusReverted && previous != StatusReverted {
		revertedAt = now
	}

	_, err := q.Exec(
		`UPDATE "transaction" SET status = ?, confirmations = ?, tx_hash = ?, received_amount = ?, updated_at = ?,
		 confirmed_at = COALESCE(?, confirmed_at), reverted_at = COALESCE(?, reverted_at)
		 WHERE id = ?`,
		status, confirmations, nullStr(txHash), receivedAmount, now, confirmedAt, revertedAt, id,
	)
	return err
}

func (db *DB) MarkTransactionTest(id string) error {
	return MarkTransactionTest(db, id)
}

// MarkTransactionTest flags a row as test data. Pass a *sql.Tx as q so the flag
// commits with the status change.
func MarkTransactionTest(q Querier, id string) error {
	_, err := q.Exec(`UPDATE "transaction" SET is_test = 1 WHERE id = ?`, id)
	return err
}

// ExpireTransaction closes one unpaid request if it is still open. It reports
// false when another path already changed the row.
func ExpireTransaction(q Querier, id string, now int64) (bool, error) {
	result, err := q.Exec(
		`UPDATE "transaction" SET status = ?, updated_at = ?
		 WHERE id = ? AND status IN (?, ?) AND expires_at < ?`,
		StatusExpired, now, id, StatusPending, StatusPartial, now,
	)
	if err != nil {
		return false, err
	}
	n, err := result.RowsAffected()
	return n > 0, err
}

func (db *DB) GetTransactionStats(userID string) (*TransactionStats, error) {
	todayStart := time.Now().Truncate(24 * time.Hour).Unix()
	stats := &TransactionStats{}

	err := db.conn.QueryRow(
		`SELECT COUNT(*), COALESCE(SUM(received_amount), 0)
		 FROM "transaction" WHERE user_id = ? AND status = ? AND is_test = 0`,
		userID, StatusConfirmed,
	).Scan(&stats.TotalTransactions, &stats.TotalAmount)
	if err != nil {
		return nil, err
	}

	err = db.conn.QueryRow(
		`SELECT COUNT(*) FROM "transaction" WHERE user_id = ? AND status IN (?, ?, ?, ?, ?) AND is_test = 0`,
		userID, StatusPending, StatusMempool, StatusConfirming, StatusPartial, StatusReverted,
	).Scan(&stats.PendingCount)
	if err != nil {
		return nil, err
	}

	err = db.conn.QueryRow(
		`SELECT COUNT(*), COALESCE(SUM(received_amount), 0)
		 FROM "transaction" WHERE user_id = ? AND status = ? AND confirmed_at >= ? AND is_test = 0`,
		userID, StatusConfirmed, todayStart,
	).Scan(&stats.TodayCount, &stats.TodayAmount)
	if err != nil {
		return nil, err
	}

	return stats, nil
}

func (db *DB) GetWidgetStats(widgetID string) (*WidgetStats, error) {
	stats := &WidgetStats{}
	err := db.conn.QueryRow(
		`SELECT COUNT(*), COALESCE(SUM(received_amount), 0)
		 FROM "transaction" WHERE widget_id = ? AND status = ? AND is_test = 0`,
		widgetID, StatusConfirmed,
	).Scan(&stats.TotalTransactions, &stats.TotalAmount)
	if err != nil {
		return nil, err
	}
	return stats, nil
}

func (db *DB) GetWidgetConfirmedTotal(widgetID string) (int64, error) {
	var total int64
	err := db.conn.QueryRow(
		`SELECT COALESCE(SUM(received_amount), 0)
		 FROM "transaction" WHERE widget_id = ? AND status = ? AND is_test = 0`,
		widgetID, StatusConfirmed,
	).Scan(&total)
	return total, err
}

func (db *DB) GetWidgetConfirmedTotalUntil(widgetID string, until int64) (int64, error) {
	var total int64
	err := db.conn.QueryRow(
		`SELECT COALESCE(SUM(received_amount), 0)
		 FROM "transaction" WHERE widget_id = ? AND status = ? AND is_test = 0 AND confirmed_at <= ?`,
		widgetID, StatusConfirmed, until,
	).Scan(&total)
	return total, err
}

const transactionColumns = `id, user_id, widget_id, subaddress, subaddress_index,
	amount, received_amount, fiat_amount, fiat_currency, status, confirmations,
	is_payment, donor_name, note, tx_hash, description, redirect_url, callback_url, metadata,
	confirmations_required, is_test, created_at, updated_at, confirmed_at, expires_at, reverted_at`

type scannable interface {
	Scan(dest ...any) error
}

func (db *DB) scanTransaction(row *sql.Row) (*Transaction, error) {
	return scanTransaction(row)
}

func (db *DB) scanTransactionRow(row scannable) (*Transaction, error) {
	return scanTransaction(row)
}

func scanTransaction(row scannable) (*Transaction, error) {
	t := &Transaction{}
	var fiatCurrency, donorName, note, txHash sql.NullString
	var description, redirectURL, callbackURL, metadata sql.NullString
	var confirmationsRequired sql.NullInt64
	err := row.Scan(
		&t.ID, &t.UserID, &t.WidgetID, &t.Subaddress, &t.SubaddressIndex,
		&t.Amount, &t.ReceivedAmount, &t.FiatAmount, &fiatCurrency,
		&t.Status, &t.Confirmations,
		&t.IsPayment, &donorName, &note, &txHash,
		&description, &redirectURL, &callbackURL, &metadata,
		&confirmationsRequired, &t.IsTest,
		&t.CreatedAt, &t.UpdatedAt, &t.ConfirmedAt, &t.ExpiresAt, &t.RevertedAt,
	)
	if err != nil {
		return nil, err
	}
	t.ConfirmationsRequired = intPtr(confirmationsRequired)
	t.FiatCurrency = fiatCurrency.String
	t.DonorName = donorName.String
	t.Note = note.String
	t.TxHash = txHash.String
	t.Description = description.String
	t.RedirectURL = redirectURL.String
	t.CallbackURL = callbackURL.String
	t.Metadata = metadata.String
	return t, nil
}

// GetExpiringTransactions returns the rows that ExpireOldTransactions will
// close, so the caller can emit one event per row.
func (db *DB) GetExpiringTransactions(now int64) ([]Transaction, error) {
	rows, err := db.conn.Query(
		`SELECT `+transactionColumns+` FROM "transaction"
		 WHERE status IN (?, ?) AND expires_at < ?`,
		StatusPending, StatusPartial, now,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var transactions []Transaction
	for rows.Next() {
		t, err := db.scanTransactionRow(rows)
		if err != nil {
			return nil, err
		}
		transactions = append(transactions, *t)
	}
	return transactions, rows.Err()
}

// GetRevertCandidates returns 0-conf confirmations recent enough that a
// mempool drop is still a real possibility.
func (db *DB) GetRevertCandidates(since int64) ([]Transaction, error) {
	rows, err := db.conn.Query(
		`SELECT `+transactionColumns+` FROM "transaction"
		 WHERE status = ? AND confirmations_required = 0 AND confirmed_at >= ?`,
		StatusConfirmed, since,
	)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()

	var transactions []Transaction
	for rows.Next() {
		t, err := db.scanTransactionRow(rows)
		if err != nil {
			return nil, err
		}
		transactions = append(transactions, *t)
	}
	return transactions, rows.Err()
}
