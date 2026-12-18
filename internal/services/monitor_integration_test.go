package services

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/tiponero/tiponero-core/internal/database"
	"github.com/tiponero/tiponero-core/internal/monero"
)

type fakeTransfersRPC struct {
	mu     sync.Mutex
	result monero.GetTransfersResult
}

func newFakeTransfersRPC(t *testing.T) (*httptest.Server, *fakeTransfersRPC) {
	t.Helper()
	fake := &fakeTransfersRPC{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fake.mu.Lock()
		result := fake.result
		fake.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": "0", "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv, fake
}

func (f *fakeTransfersRPC) set(result monero.GetTransfersResult) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.result = result
}

func newMonitorTestEnv(t *testing.T) (*database.DB, *database.User, *fakeTransfersRPC, *PaymentMonitor) {
	t.Helper()
	db, err := database.NewDB(filepath.Join(t.TempDir(), "monitor.db"))
	if err != nil {
		t.Fatalf("NewDB: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	now := time.Now().Unix()
	user := &database.User{Username: "admin", PasswordHash: "hash", CreatedAt: now, UpdatedAt: now}
	if err := db.CreateUser(user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	srv, fake := newFakeTransfersRPC(t)
	holder := monero.NewClientHolder(monero.NewClient(srv.URL, "", ""))
	dispatcher := NewDispatcher(db, "https://tiponero.example", zerolog.Nop())
	monitor := NewPaymentMonitor(db, holder, 10, dispatcher, zerolog.Nop())
	return db, user, fake, monitor
}

func createMonitorTx(t *testing.T, db *database.DB, userID string, amount int64, required int) *database.Transaction {
	t.Helper()
	now := time.Now().Unix()
	tx := &database.Transaction{
		UserID:                userID,
		Subaddress:            "sub-" + time.Now().Format("150405.000000000"),
		SubaddressIndex:       1,
		Amount:                amount,
		Status:                database.StatusPending,
		ConfirmationsRequired: &required,
		CreatedAt:             now,
		UpdatedAt:             now,
		ExpiresAt:             now + 3600,
	}
	if err := db.CreateTransaction(tx); err != nil {
		t.Fatalf("CreateTransaction: %v", err)
	}
	return tx
}

func TestMonitorPartialThenTopUpConfirms(t *testing.T) {
	db, user, fake, monitor := newMonitorTestEnv(t)
	tx := createMonitorTx(t, db, user.ID, 100, 2)

	fake.set(monero.GetTransfersResult{In: []monero.Transfer{
		{Address: tx.Subaddress, Amount: 40, Confirmations: 3, TxHash: "partial-1"},
	}})
	monitor.poll()

	got, _ := db.GetTransaction(tx.ID)
	if got.Status != database.StatusPartial || got.ReceivedAmount != 40 {
		t.Fatalf("after partial poll: status=%s received=%d", got.Status, got.ReceivedAmount)
	}

	fake.set(monero.GetTransfersResult{In: []monero.Transfer{
		{Address: tx.Subaddress, Amount: 40, Confirmations: 4, TxHash: "partial-1"},
		{Address: tx.Subaddress, Amount: 60, Confirmations: 2, TxHash: "topup-1"},
	}})
	monitor.poll()

	got, _ = db.GetTransaction(tx.ID)
	if got.Status != database.StatusConfirmed || got.ReceivedAmount != 100 {
		t.Fatalf("after top-up poll: status=%s received=%d", got.Status, got.ReceivedAmount)
	}
	if got.ConfirmedAt == 0 {
		t.Fatal("confirmed_at was not set")
	}
}

func TestMonitorConfirmationProgressionKeepsConfirmedAt(t *testing.T) {
	db, user, fake, monitor := newMonitorTestEnv(t)
	tx := createMonitorTx(t, db, user.ID, 100, 2)

	fake.set(monero.GetTransfersResult{In: []monero.Transfer{
		{Address: tx.Subaddress, Amount: 100, Confirmations: 1, TxHash: "confirm-1"},
	}})
	monitor.poll()
	got, _ := db.GetTransaction(tx.ID)
	if got.Status != database.StatusConfirming {
		t.Fatalf("status = %s, want confirming", got.Status)
	}

	fake.set(monero.GetTransfersResult{In: []monero.Transfer{
		{Address: tx.Subaddress, Amount: 100, Confirmations: 2, TxHash: "confirm-1"},
	}})
	monitor.poll()
	got, _ = db.GetTransaction(tx.ID)
	if got.Status != database.StatusConfirmed {
		t.Fatalf("status = %s, want confirmed", got.Status)
	}
	confirmedAt := got.ConfirmedAt
	if confirmedAt == 0 {
		t.Fatal("confirmed_at was not set")
	}

	fake.set(monero.GetTransfersResult{In: []monero.Transfer{
		{Address: tx.Subaddress, Amount: 100, Confirmations: 3, TxHash: "confirm-1"},
	}})
	monitor.poll()
	got, _ = db.GetTransaction(tx.ID)
	if got.ConfirmedAt != confirmedAt {
		t.Fatalf("confirmed_at moved from %d to %d on a confirmation-only update", confirmedAt, got.ConfirmedAt)
	}
}

func TestMonitorZeroConfRevertsAndReturns(t *testing.T) {
	db, user, fake, monitor := newMonitorTestEnv(t)
	tx := createMonitorTx(t, db, user.ID, 100, 0)

	mustCreateRevertWebhook(t, db, user.ID)

	fake.set(monero.GetTransfersResult{Pool: []monero.Transfer{
		{Address: tx.Subaddress, Amount: 100, Confirmations: 0, TxHash: "zeroconf-1"},
	}})
	monitor.poll()
	got, _ := db.GetTransaction(tx.ID)
	if got.Status != database.StatusConfirmed {
		t.Fatalf("0-conf status = %s, want confirmed", got.Status)
	}

	fake.set(monero.GetTransfersResult{})
	monitor.poll()
	got, _ = db.GetTransaction(tx.ID)
	if got.Status != database.StatusReverted {
		t.Fatalf("after mempool drop status = %s, want reverted", got.Status)
	}
	if got.RevertedAt == 0 {
		t.Fatal("reverted_at was not set")
	}

	deliveries := waitForDeliveries(t, db, user.ID)
	foundRevert := false
	for _, d := range deliveries {
		if d.Event == database.EventPaymentReverted {
			foundRevert = true
		}
	}
	if !foundRevert {
		t.Fatalf("no payment.reverted delivery was queued: %+v", deliveries)
	}

	fake.set(monero.GetTransfersResult{Pool: []monero.Transfer{
		{Address: tx.Subaddress, Amount: 100, Confirmations: 0, TxHash: "zeroconf-1"},
	}})
	monitor.poll()
	got, _ = db.GetTransaction(tx.ID)
	if got.Status != database.StatusConfirmed {
		t.Fatalf("after transfer returns status = %s, want confirmed", got.Status)
	}
}

func TestMonitorExpiresAndQueuesEvent(t *testing.T) {
	db, user, _, monitor := newMonitorTestEnv(t)
	now := time.Now().Unix()
	tx := &database.Transaction{
		UserID:          user.ID,
		Subaddress:      "expired-sub",
		SubaddressIndex: 1,
		Amount:          100,
		ReceivedAmount:  40,
		Status:          database.StatusPartial,
		CreatedAt:       now - 7200,
		UpdatedAt:       now - 7200,
		ExpiresAt:       now - 60,
	}
	if err := db.CreateTransaction(tx); err != nil {
		t.Fatalf("CreateTransaction: %v", err)
	}
	mustCreateExpiredWebhook(t, db, user.ID)

	monitor.poll()

	got, _ := db.GetTransaction(tx.ID)
	if got.Status != database.StatusExpired {
		t.Fatalf("status = %s, want expired", got.Status)
	}
	if got.ReceivedAmount != 40 {
		t.Fatalf("received_amount = %d, want 40 preserved", got.ReceivedAmount)
	}
	deliveries := waitForDeliveries(t, db, user.ID)
	if len(deliveries) != 1 || deliveries[0].Event != database.EventPaymentExpired {
		t.Fatalf("deliveries = %+v", deliveries)
	}
}

func mustCreateRevertWebhook(t *testing.T, db *database.DB, userID string) {
	t.Helper()
	now := time.Now().Unix()
	if err := db.CreateWebhook(&database.Webhook{
		UserID: userID, Name: "Revert", URL: "https://example.test/revert", SecretEnc: "x",
		Events: database.EventPaymentReverted, Active: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateWebhook: %v", err)
	}
}

func mustCreateExpiredWebhook(t *testing.T, db *database.DB, userID string) {
	t.Helper()
	now := time.Now().Unix()
	if err := db.CreateWebhook(&database.Webhook{
		UserID: userID, Name: "Expired", URL: "https://example.test/expired", SecretEnc: "x",
		Events: database.EventPaymentExpired, Active: true, CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatalf("CreateWebhook: %v", err)
	}
}

func waitForDeliveries(t *testing.T, db *database.DB, userID string) []database.NotificationDelivery {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		rows, err := db.ListDeliveries(userID, 50)
		if err != nil {
			t.Fatalf("ListDeliveries: %v", err)
		}
		if len(rows) > 0 || time.Now().After(deadline) {
			return rows
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestMonitorLeavesMockPaymentsConfirmed(t *testing.T) {
	db, user, fake, monitor := newMonitorTestEnv(t)
	tx := createMonitorTx(t, db, user.ID, 100, 0)
	if err := db.MarkTransactionTest(tx.ID); err != nil {
		t.Fatalf("MarkTransactionTest: %v", err)
	}
	if err := db.UpdateTransactionStatus(tx.ID, database.StatusConfirmed, 0, "mock", 100); err != nil {
		t.Fatalf("UpdateTransactionStatus: %v", err)
	}

	fake.set(monero.GetTransfersResult{})
	monitor.poll()

	got, _ := db.GetTransaction(tx.ID)
	if got.Status != database.StatusConfirmed {
		t.Fatalf("mock 0-conf payment status = %s, want confirmed", got.Status)
	}
}
