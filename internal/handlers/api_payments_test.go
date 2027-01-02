package handlers

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/tiponero/tiponero-core/internal/auth"
	"github.com/tiponero/tiponero-core/internal/database"
	"github.com/tiponero/tiponero-core/internal/monero"
)

func newAPITestHandler(t *testing.T) (*APIHandler, *database.DB, *database.User, *database.Widget) {
	t.Helper()
	db, user, widget := newWidgetTestDB(t, database.ModePayment, `[0.1]`)
	srv := newFakeWalletRPC(t)
	return NewAPIHandler(Deps{
		DB:                    db,
		Wallet:                monero.NewClientHolder(monero.NewClient(srv.URL, "", "")),
		Price:                 fakePrice{},
		HostURL:               "http://example.test",
		RequiredConfirmations: 10,
		TransactionExpiry:     time.Hour,
		Log:                   zerolog.Nop(),
	}), db, user, widget
}

func postTransaction(t *testing.T, h *APIHandler, userID, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/transactions", strings.NewReader(body))
	req = req.WithContext(auth.ContextWithUserID(context.Background(), userID))
	rec := httptest.NewRecorder()
	h.CreateTransaction(rec, req)
	return rec
}

func TestCreateTransactionWithoutWidget(t *testing.T) {
	h, _, user, _ := newAPITestHandler(t)

	rec := postTransaction(t, h, user.ID, `{"amount_xmr":0.25,"description":"Order 7"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var payload struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if payload.Data["widget_id"] != "" {
		t.Fatalf("widget_id = %v, want empty", payload.Data["widget_id"])
	}
	if payload.Data["amount"].(float64) != 250000000000 {
		t.Fatalf("amount = %v", payload.Data["amount"])
	}
	if payload.Data["status"] != "pending" {
		t.Fatalf("status = %v", payload.Data["status"])
	}
	if payload.Data["confirmations_required"].(float64) != 10 {
		t.Fatalf("confirmations_required = %v", payload.Data["confirmations_required"])
	}
	if !strings.Contains(payload.Data["payment_url"].(string), "/pay/") {
		t.Fatalf("payment_url = %v", payload.Data["payment_url"])
	}
}

func TestCreateTransactionRejectsBothAmounts(t *testing.T) {
	h, _, user, _ := newAPITestHandler(t)

	rec := postTransaction(t, h, user.ID, `{"amount_xmr":0.1,"amount_fiat":5}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
}

func TestCreateTransactionRejectsUnknownWidget(t *testing.T) {
	h, _, user, _ := newAPITestHandler(t)

	rec := postTransaction(t, h, user.ID, `{"widget_id":"does-not-exist","amount_xmr":0.1}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}

func TestCreateTransactionUsesWidgetPreset(t *testing.T) {
	h, _, user, widget := newAPITestHandler(t)

	rec := postTransaction(t, h, user.ID, `{"widget_id":"`+widget.ID+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var payload struct {
		Data map[string]any `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	if payload.Data["amount"].(float64) != 100000000000 {
		t.Fatalf("amount = %v, want the 0.1 XMR preset", payload.Data["amount"])
	}
	if payload.Data["widget_id"] != widget.ID {
		t.Fatalf("widget_id = %v", payload.Data["widget_id"])
	}
}

func TestCreateTransactionRejectsBadConfirmations(t *testing.T) {
	h, _, user, _ := newAPITestHandler(t)

	rec := postTransaction(t, h, user.ID, `{"amount_xmr":0.1,"confirmations":500}`)
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("status = %d, want 422", rec.Code)
	}
}

func TestCreateTransactionAcceptsZeroConf(t *testing.T) {
	h, db, user, _ := newAPITestHandler(t)

	rec := postTransaction(t, h, user.ID, `{"amount_xmr":0.1,"confirmations":0}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var payload struct {
		Data map[string]any `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &payload)
	tx, err := db.GetTransaction(payload.Data["id"].(string))
	if err != nil {
		t.Fatalf("GetTransaction: %v", err)
	}
	if tx.ConfirmationsRequired == nil || *tx.ConfirmationsRequired != 0 {
		t.Fatalf("ConfirmationsRequired = %v, want 0", tx.ConfirmationsRequired)
	}
}

func postTransactionWithKey(t *testing.T, h *APIHandler, userID, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/transactions", strings.NewReader(body))
	req = req.WithContext(auth.ContextWithUserID(context.Background(), userID))
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	h.CreateTransaction(rec, req)
	return rec
}

func transactionIDFrom(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var payload struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	id, _ := payload.Data["id"].(string)
	if id == "" {
		t.Fatalf("response has no id: %s", rec.Body.String())
	}
	return id
}

func TestCreateTransactionIdempotencyReplaysOriginal(t *testing.T) {
	h, db, user, _ := newAPITestHandler(t)
	body := `{"amount_xmr":0.25,"description":"Order 9","metadata":{"order_id":"9"}}`

	first := postTransactionWithKey(t, h, user.ID, "order-9", body)
	if first.Code != http.StatusCreated {
		t.Fatalf("first status = %d, body = %s", first.Code, first.Body.String())
	}
	if first.Header().Get("Idempotent-Replayed") != "" {
		t.Fatalf("first response marked replayed")
	}

	second := postTransactionWithKey(t, h, user.ID, "order-9", body)
	if second.Code != http.StatusCreated {
		t.Fatalf("second status = %d, body = %s", second.Code, second.Body.String())
	}
	if second.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("second response not marked replayed")
	}
	if transactionIDFrom(t, first) != transactionIDFrom(t, second) {
		t.Fatalf("replay returned a different transaction")
	}

	var payload struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(second.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v", err)
	}
	meta, ok := payload.Data["metadata"].(map[string]any)
	if !ok || meta["order_id"] != "9" {
		t.Fatalf("metadata = %v", payload.Data["metadata"])
	}

	count, err := db.CountTransactions(user.ID, database.TransactionFilter{IncludeTest: true})
	if err != nil {
		t.Fatalf("CountTransactions: %v", err)
	}
	if count != 1 {
		t.Fatalf("transactions = %d, want 1", count)
	}
}

func TestCreateTransactionIdempotencyRejectsDifferentBody(t *testing.T) {
	h, db, user, _ := newAPITestHandler(t)

	first := postTransactionWithKey(t, h, user.ID, "order-10", `{"amount_xmr":0.25}`)
	if first.Code != http.StatusCreated {
		t.Fatalf("first status = %d, body = %s", first.Code, first.Body.String())
	}
	second := postTransactionWithKey(t, h, user.ID, "order-10", `{"amount_xmr":0.5}`)
	if second.Code != http.StatusUnprocessableEntity {
		t.Fatalf("second status = %d, want 422; body = %s", second.Code, second.Body.String())
	}

	count, err := db.CountTransactions(user.ID, database.TransactionFilter{IncludeTest: true})
	if err != nil {
		t.Fatalf("CountTransactions: %v", err)
	}
	if count != 1 {
		t.Fatalf("transactions = %d, want 1", count)
	}
}

func TestCreateTransactionWithoutKeyCreatesEachTime(t *testing.T) {
	h, db, user, _ := newAPITestHandler(t)
	useCountingWallet(t, h)

	first := postTransactionWithKey(t, h, user.ID, "", `{"amount_xmr":0.25}`)
	second := postTransactionWithKey(t, h, user.ID, "", `{"amount_xmr":0.25}`)
	if first.Code != http.StatusCreated || second.Code != http.StatusCreated {
		t.Fatalf("statuses = %d, %d", first.Code, second.Code)
	}
	if transactionIDFrom(t, first) == transactionIDFrom(t, second) {
		t.Fatalf("two unkeyed requests share a transaction")
	}

	count, err := db.CountTransactions(user.ID, database.TransactionFilter{IncludeTest: true})
	if err != nil {
		t.Fatalf("CountTransactions: %v", err)
	}
	if count != 2 {
		t.Fatalf("transactions = %d, want 2", count)
	}
}

func TestCreateTransactionRejectsOversizedIdempotencyKey(t *testing.T) {
	h, _, user, _ := newAPITestHandler(t)

	rec := postTransactionWithKey(t, h, user.ID, strings.Repeat("k", maxIdempotencyKeyLength+1), `{"amount_xmr":0.1}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestIdempotencyKeysAreScopedPerUser(t *testing.T) {
	h, db, user, _ := newAPITestHandler(t)
	useCountingWallet(t, h)

	now := time.Now().Unix()
	other := &database.User{Username: "second", PasswordHash: "hash", CreatedAt: now, UpdatedAt: now}
	if err := db.CreateUser(other); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	first := postTransactionWithKey(t, h, user.ID, "shared-key", `{"amount_xmr":0.25}`)
	second := postTransactionWithKey(t, h, other.ID, "shared-key", `{"amount_xmr":0.25}`)
	if first.Code != http.StatusCreated || second.Code != http.StatusCreated {
		t.Fatalf("statuses = %d, %d", first.Code, second.Code)
	}
	if transactionIDFrom(t, first) == transactionIDFrom(t, second) {
		t.Fatalf("keys leaked between users")
	}
}

func TestToTransactionJSONIncludesMetadata(t *testing.T) {
	out := toTransactionJSON(&database.Transaction{Metadata: `{"order_id":"11"}`})
	if string(out.Metadata) != `{"order_id":"11"}` {
		t.Fatalf("metadata = %s", out.Metadata)
	}
	empty := toTransactionJSON(&database.Transaction{})
	if len(empty.Metadata) != 0 {
		t.Fatalf("empty metadata = %s", empty.Metadata)
	}
}

func newCountingWalletRPC(t *testing.T) *httptest.Server {
	t.Helper()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		n++
		i := n
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"jsonrpc":"2.0","id":"0","result":{"address":"fake-subaddress-%d","address_index":%d}}`, i, i)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func useCountingWallet(t *testing.T, h *APIHandler) {
	t.Helper()
	srv := newCountingWalletRPC(t)
	h.wallet = monero.NewClientHolder(monero.NewClient(srv.URL, "", ""))
}
