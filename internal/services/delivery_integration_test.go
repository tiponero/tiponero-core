package services

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/tiponero/tiponero-core/internal/crypto"
	"github.com/tiponero/tiponero-core/internal/database"
)

func testDeliveryDB(t *testing.T) (*database.DB, *database.User, []byte) {
	t.Helper()
	db, err := database.NewDB(filepath.Join(t.TempDir(), "delivery.db"))
	if err != nil {
		t.Fatalf("NewDB: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	now := time.Now().Unix()
	user := &database.User{Username: "admin", PasswordHash: "hash", CreatedAt: now, UpdatedAt: now}
	if err := db.CreateUser(user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	key, err := crypto.DeriveKey([]byte(strings.Repeat("k", 32)), "notifications")
	if err != nil {
		t.Fatalf("DeriveKey: %v", err)
	}
	return db, user, key
}

func testEventTx(userID string) *database.Transaction {
	now := time.Now().Unix()
	return &database.Transaction{
		ID:         "tx-delivery",
		UserID:     userID,
		Subaddress: "8fake",
		Amount:     100000000000,
		Status:     database.StatusConfirmed,
		IsPayment:  true,
		CreatedAt:  now,
		ExpiresAt:  now + 3600,
	}
}

func TestWebhookDeliverySignsBodyAndHeaders(t *testing.T) {
	db, user, key := testDeliveryDB(t)
	secret := "whsec_delivery_test"
	secretEnc, err := crypto.Encrypt(key, secret)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	now := time.Now().Unix()
	hook := &database.Webhook{
		UserID: user.ID, Name: "Store", URL: "https://unused.test", SecretEnc: secretEnc,
		Events: database.EventPaymentConfirmed, Active: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := db.CreateWebhook(hook); err != nil {
		t.Fatalf("CreateWebhook: %v", err)
	}

	type received struct {
		event, delivery, timestamp, signature string
		body                                  []byte
	}
	var got received
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.event = r.Header.Get("X-Tiponero-Event")
		got.delivery = r.Header.Get("X-Tiponero-Delivery")
		got.timestamp = r.Header.Get("X-Tiponero-Timestamp")
		got.signature = r.Header.Get("X-Tiponero-Signature")
		got.body, _ = io.ReadAll(r.Body)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	hook.URL = srv.URL
	if err := db.UpdateWebhook(hook); err != nil {
		t.Fatalf("UpdateWebhook: %v", err)
	}

	dispatcher := NewDispatcher(db, "https://tiponero.example", zerolog.Nop())
	if err := dispatcher.Emit(testEventTx(user.ID), database.EventPaymentConfirmed, 10); err != nil {
		t.Fatalf("Emit: %v", err)
	}

	worker := NewDeliveryWorker(db, key, zerolog.Nop())
	worker.drain()

	if got.event != database.EventPaymentConfirmed {
		t.Fatalf("X-Tiponero-Event = %q", got.event)
	}
	if got.delivery == "" || got.timestamp == "" {
		t.Fatalf("delivery id or timestamp missing: %q %q", got.delivery, got.timestamp)
	}
	wantSig := signPayload(secret, got.timestamp, got.body)
	if got.signature != wantSig {
		t.Fatalf("signature = %q, want %q", got.signature, wantSig)
	}
	var event Event
	if err := json.Unmarshal(got.body, &event); err != nil {
		t.Fatalf("decode webhook body: %v", err)
	}
	if event.Type != database.EventPaymentConfirmed || event.Data.TransactionID != "tx-delivery" {
		t.Fatalf("event = %+v", event)
	}

	deliveries, err := db.ListDeliveries(user.ID, 10)
	if err != nil {
		t.Fatalf("ListDeliveries: %v", err)
	}
	if len(deliveries) != 1 || deliveries[0].Status != database.DeliveryDelivered || deliveries[0].ResponseCode != 204 {
		t.Fatalf("delivery = %+v", deliveries)
	}
}

func TestWebhookDeliveryRetriesThenFails(t *testing.T) {
	db, user, key := testDeliveryDB(t)
	secretEnc, _ := crypto.Encrypt(key, "secret")
	now := time.Now().Unix()
	hook := &database.Webhook{
		UserID: user.ID, Name: "Store", URL: "https://unused.test", SecretEnc: secretEnc,
		Events: database.EventPaymentConfirmed, Active: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := db.CreateWebhook(hook); err != nil {
		t.Fatalf("CreateWebhook: %v", err)
	}

	var mu sync.Mutex
	status := http.StatusInternalServerError
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		w.WriteHeader(status)
	}))
	defer srv.Close()
	hook.URL = srv.URL
	_ = db.UpdateWebhook(hook)

	dispatcher := NewDispatcher(db, "https://tiponero.example", zerolog.Nop())
	if err := dispatcher.Emit(testEventTx(user.ID), database.EventPaymentConfirmed, 10); err != nil {
		t.Fatalf("Emit: %v", err)
	}

	deliveries, err := db.DueDeliveries(time.Now().Unix(), 10)
	if err != nil || len(deliveries) != 1 {
		t.Fatalf("due deliveries = %d, err=%v", len(deliveries), err)
	}
	d := deliveries[0]

	worker := NewDeliveryWorker(db, key, zerolog.Nop())
	worker.process(d)

	after, _ := db.ListDeliveries(user.ID, 10)
	if len(after) != 1 || after[0].Status != database.DeliveryPending || after[0].Attempts != 1 {
		t.Fatalf("after first failure: %+v", after)
	}
	if after[0].NextRetryAt <= time.Now().Unix() {
		t.Fatalf("next_retry_at was not scheduled in the future")
	}
	if after[0].ResponseCode != http.StatusInternalServerError {
		t.Fatalf("response code = %d", after[0].ResponseCode)
	}

	mu.Lock()
	status = http.StatusOK
	mu.Unlock()
	d = after[0]
	for d.Status == database.DeliveryPending && d.Attempts < maxAttempts {
		worker.process(d)
		rows, _ := db.ListDeliveries(user.ID, 10)
		d = rows[0]
	}
	if d.Status != database.DeliveryDelivered {
		t.Fatalf("delivery status = %s, want delivered", d.Status)
	}
}

func TestDispatcherOnlyQueuesSubscribedEvents(t *testing.T) {
	db, user, key := testDeliveryDB(t)
	secretEnc, _ := crypto.Encrypt(key, "secret")
	now := time.Now().Unix()
	hook := &database.Webhook{
		UserID: user.ID, Name: "Store", URL: "https://example.test/hook", SecretEnc: secretEnc,
		Events: database.EventPaymentConfirmed, Active: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := db.CreateWebhook(hook); err != nil {
		t.Fatalf("CreateWebhook: %v", err)
	}
	cfgEnc, _ := crypto.Encrypt(key, `{"url":"https://example.test/channel"}`)
	channel := &database.NotificationChannel{
		UserID: user.ID, Type: "slack", Name: "Ops", ConfigEnc: cfgEnc,
		Events: database.EventPaymentPartial, Active: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := db.CreateChannel(channel); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	dispatcher := NewDispatcher(db, "https://tiponero.example", zerolog.Nop())
	if err := dispatcher.Emit(testEventTx(user.ID), database.EventPaymentPartial, 10); err != nil {
		t.Fatalf("Emit: %v", err)
	}

	rows, _ := db.ListDeliveries(user.ID, 10)
	if len(rows) != 1 || rows[0].Kind != database.DeliveryKindChannel {
		t.Fatalf("partial event deliveries = %+v", rows)
	}
}

func TestSlackChannelReceivesMessage(t *testing.T) {
	db, user, key := testDeliveryDB(t)
	var gotBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	cfgEnc, _ := crypto.Encrypt(key, `{"url":"`+srv.URL+`"}`)
	now := time.Now().Unix()
	channel := &database.NotificationChannel{
		UserID: user.ID, Type: "slack", Name: "Ops", ConfigEnc: cfgEnc,
		Events: database.EventPaymentConfirmed, Active: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := db.CreateChannel(channel); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	dispatcher := NewDispatcher(db, "https://tiponero.example", zerolog.Nop())
	if err := dispatcher.Emit(testEventTx(user.ID), database.EventPaymentConfirmed, 10); err != nil {
		t.Fatalf("Emit: %v", err)
	}

	worker := NewDeliveryWorker(db, key, zerolog.Nop())
	worker.drain()

	if !strings.Contains(gotBody, "Payment confirmed") || !strings.Contains(gotBody, "0.1 XMR") {
		t.Fatalf("slack body = %q", gotBody)
	}
	rows, _ := db.ListDeliveries(user.ID, 10)
	if len(rows) != 1 || rows[0].Status != database.DeliveryDelivered {
		t.Fatalf("delivery = %+v", rows)
	}
}
