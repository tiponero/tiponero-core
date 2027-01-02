package services

import (
	"errors"
	"testing"
	"time"

	"github.com/tiponero/tiponero-core/internal/database"
	"github.com/tiponero/tiponero-core/internal/monero"
)

func seedConfirmedWebhook(t *testing.T, db *database.DB, userID string) *database.Webhook {
	t.Helper()
	now := time.Now().Unix()
	hook := &database.Webhook{
		UserID:    userID,
		Name:      "receiver",
		URL:       "https://example.test/hook",
		SecretEnc: "encrypted",
		Events:    database.EventPaymentConfirmed,
		Active:    true,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := db.CreateWebhook(hook); err != nil {
		t.Fatalf("CreateWebhook: %v", err)
	}
	return hook
}

func TestMonitorUpdateQueuesEventWithStateChange(t *testing.T) {
	db, user, fake, monitor := newMonitorTestEnv(t)
	seedConfirmedWebhook(t, db, user.ID)
	tx := createMonitorTx(t, db, user.ID, 1000000000, 1)

	fake.set(monero.GetTransfersResult{
		In: []monero.Transfer{{
			Address:       tx.Subaddress,
			Amount:        1000000000,
			Confirmations: 1,
			TxHash:        "tx-hash",
		}},
	})

	monitor.poll()

	got, err := db.GetTransaction(tx.ID)
	if err != nil {
		t.Fatalf("GetTransaction: %v", err)
	}
	if got.Status != database.StatusConfirmed {
		t.Fatalf("status = %s, want confirmed", got.Status)
	}

	deliveries, err := db.ListDeliveries(user.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries: %v", err)
	}
	if len(deliveries) != 1 {
		t.Fatalf("deliveries = %d, want 1", len(deliveries))
	}
	if deliveries[0].Event != database.EventPaymentConfirmed {
		t.Fatalf("event = %s, want %s", deliveries[0].Event, database.EventPaymentConfirmed)
	}
}

func TestRollbackDropsStateChangeAndEvent(t *testing.T) {
	db, user, _, monitor := newMonitorTestEnv(t)
	seedConfirmedWebhook(t, db, user.ID)
	tx := createMonitorTx(t, db, user.ID, 1000000000, 1)

	boom := errors.New("abort")
	err := db.InTx(func(q database.Querier) error {
		if err := database.UpdateTransactionStatus(q, tx.ID, database.StatusConfirmed, 1, "tx-hash", 1000000000); err != nil {
			return err
		}
		updated, err := database.GetTransaction(q, tx.ID)
		if err != nil {
			return err
		}
		if err := monitor.dispatcher.EmitWith(q, updated, database.EventPaymentConfirmed, 1); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("InTx error = %v, want boom", err)
	}

	got, err := db.GetTransaction(tx.ID)
	if err != nil {
		t.Fatalf("GetTransaction: %v", err)
	}
	if got.Status != database.StatusPending {
		t.Fatalf("status = %s, want pending after rollback", got.Status)
	}

	deliveries, err := db.ListDeliveries(user.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries: %v", err)
	}
	if len(deliveries) != 0 {
		t.Fatalf("deliveries = %d, want 0 after rollback", len(deliveries))
	}
}

func TestMonitorExpireQueuesEventWithStateChange(t *testing.T) {
	db, user, _, monitor := newMonitorTestEnv(t)
	now := time.Now().Unix()
	tx := &database.Transaction{
		UserID:          user.ID,
		Subaddress:      "expire-sub",
		SubaddressIndex: 1,
		Amount:          100,
		Status:          database.StatusPending,
		CreatedAt:       now - 7200,
		UpdatedAt:       now - 7200,
		ExpiresAt:       now - 60,
	}
	if err := db.CreateTransaction(tx); err != nil {
		t.Fatalf("CreateTransaction: %v", err)
	}
	now2 := time.Now().Unix()
	hook := &database.Webhook{
		UserID: user.ID, Name: "expiry", URL: "https://example.test/hook", SecretEnc: "x",
		Events: database.EventPaymentExpired, Active: true, CreatedAt: now2, UpdatedAt: now2,
	}
	if err := db.CreateWebhook(hook); err != nil {
		t.Fatalf("CreateWebhook: %v", err)
	}

	monitor.expire()

	got, err := db.GetTransaction(tx.ID)
	if err != nil {
		t.Fatalf("GetTransaction: %v", err)
	}
	if got.Status != database.StatusExpired {
		t.Fatalf("status = %s, want expired", got.Status)
	}
	deliveries, err := db.ListDeliveries(user.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries: %v", err)
	}
	if len(deliveries) != 1 || deliveries[0].Event != database.EventPaymentExpired {
		t.Fatalf("deliveries = %+v", deliveries)
	}
}
