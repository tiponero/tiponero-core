package database

import (
	"testing"
	"time"
)

func seedTransaction(t *testing.T, db *DB, userID string) *Transaction {
	t.Helper()
	now := time.Now().Unix()
	tx := &Transaction{
		UserID:          userID,
		Subaddress:      "status-test-" + time.Now().Format("150405.000000000"),
		SubaddressIndex: 1,
		Amount:          100,
		Status:          StatusPending,
		CreatedAt:       now,
		UpdatedAt:       now,
		ExpiresAt:       now + 3600,
	}
	if err := db.CreateTransaction(tx); err != nil {
		t.Fatalf("CreateTransaction: %v", err)
	}
	return tx
}

func TestConfirmedAtIsPreservedWhenConfirmationsAdvance(t *testing.T) {
	db := newTestDB(t)
	user, _ := seedUserAndWidget(t, db)
	tx := seedTransaction(t, db, user.ID)

	if err := db.UpdateTransactionStatus(tx.ID, StatusConfirmed, 1, "hash", 100); err != nil {
		t.Fatalf("UpdateTransactionStatus: %v", err)
	}
	if _, err := db.conn.Exec(`UPDATE "transaction" SET confirmed_at = 1000 WHERE id = ?`, tx.ID); err != nil {
		t.Fatalf("set confirmed_at: %v", err)
	}

	if err := db.UpdateTransactionStatus(tx.ID, StatusConfirmed, 5, "hash", 100); err != nil {
		t.Fatalf("UpdateTransactionStatus: %v", err)
	}

	got, err := db.GetTransaction(tx.ID)
	if err != nil {
		t.Fatalf("GetTransaction: %v", err)
	}
	if got.ConfirmedAt != 1000 {
		t.Fatalf("ConfirmedAt = %d, want 1000", got.ConfirmedAt)
	}
}

func TestConfirmedAtMovesWhenARevertedRowConfirmsAgain(t *testing.T) {
	db := newTestDB(t)
	user, _ := seedUserAndWidget(t, db)
	tx := seedTransaction(t, db, user.ID)
	before := time.Now().Unix()

	_ = db.UpdateTransactionStatus(tx.ID, StatusConfirmed, 0, "hash", 100)
	_, _ = db.conn.Exec(`UPDATE "transaction" SET confirmed_at = 1000 WHERE id = ?`, tx.ID)
	_ = db.UpdateTransactionStatus(tx.ID, StatusReverted, 0, "hash", 100)
	_ = db.UpdateTransactionStatus(tx.ID, StatusConfirmed, 0, "hash", 100)

	got, err := db.GetTransaction(tx.ID)
	if err != nil {
		t.Fatalf("GetTransaction: %v", err)
	}
	if got.ConfirmedAt < before {
		t.Fatalf("ConfirmedAt = %d, want a fresh timestamp >= %d", got.ConfirmedAt, before)
	}
}

func TestMarkTransactionTestExcludesRowFromStatsAndLists(t *testing.T) {
	db := newTestDB(t)
	user, widget := seedUserAndWidget(t, db)
	tx := seedTransaction(t, db, user.ID)

	if err := db.MarkTransactionTest(tx.ID); err != nil {
		t.Fatalf("MarkTransactionTest: %v", err)
	}
	if err := db.UpdateTransactionStatus(tx.ID, StatusConfirmed, 10, "hash", 100); err != nil {
		t.Fatalf("UpdateTransactionStatus: %v", err)
	}

	stats, err := db.GetTransactionStats(user.ID)
	if err != nil {
		t.Fatalf("GetTransactionStats: %v", err)
	}
	if stats.TotalTransactions != 0 || stats.TotalAmount != 0 {
		t.Fatalf("stats counted test row: count=%d amount=%d", stats.TotalTransactions, stats.TotalAmount)
	}
	rows, err := db.ListTransactions(user.ID, TransactionFilter{})
	if err != nil {
		t.Fatalf("ListTransactions: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("ListTransactions returned %d test rows", len(rows))
	}
	total, err := db.GetWidgetConfirmedTotal(widget.ID)
	if err != nil {
		t.Fatalf("GetWidgetConfirmedTotal: %v", err)
	}
	if total != 0 {
		t.Fatalf("widget goal counted a test row: %d", total)
	}
}
