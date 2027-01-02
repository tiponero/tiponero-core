package handlers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"golang.org/x/crypto/bcrypt"

	"github.com/tiponero/tiponero-core/internal/auth"
	"github.com/tiponero/tiponero-core/internal/database"
	"github.com/tiponero/tiponero-core/internal/monero"
	"github.com/tiponero/tiponero-core/internal/services"
)

type apiTestEnv struct {
	router http.Handler
	db     *database.DB
	user   *database.User
	rawKey string
}

func newAPITestEnv(t *testing.T) *apiTestEnv {
	t.Helper()

	db, err := database.NewDB(filepath.Join(t.TempDir(), "api.db"))
	if err != nil {
		t.Fatalf("NewDB: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	now := time.Now().Unix()
	user := &database.User{Username: "admin", PasswordHash: "hash", CreatedAt: now, UpdatedAt: now}
	if err := db.CreateUser(user); err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	rawKey := "tip_" + strings.Repeat("a1", 16)
	hash, err := bcrypt.GenerateFromPassword([]byte(rawKey), bcrypt.MinCost)
	if err != nil {
		t.Fatalf("bcrypt: %v", err)
	}
	key := &database.APIKey{
		UserID: user.ID, Name: "agent", KeyHash: string(hash), Prefix: rawKey[4:12],
		CreatedAt: now, ExpiresAt: now + 3600,
	}
	if err := db.CreateAPIKey(key); err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}

	srv := newCountingWalletRPC(t)
	notifyKey := make([]byte, 32)
	router := NewRouter(Deps{
		DB:                    db,
		Auth:                  auth.NewService(strings.Repeat("k", 32), false),
		Wallet:                monero.NewClientHolder(monero.NewClient(srv.URL, "", "")),
		Price:                 fakePrice{},
		Dispatcher:            services.NewDispatcher(db, "http://example.test", zerolog.Nop()),
		HostURL:               "http://example.test",
		WalletEncKey:          make([]byte, 32),
		NotifyEncKey:          notifyKey,
		RequiredConfirmations: 10,
		TransactionExpiry:     time.Hour,
		Log:                   zerolog.Nop(),
	})
	return &apiTestEnv{router: router, db: db, user: user, rawKey: rawKey}
}

func (e *apiTestEnv) request(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Header.Set("Authorization", "Bearer "+e.rawKey)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	return rec
}

func decodeData(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v; body = %s", err, rec.Body.String())
	}
	return payload.Data
}

func TestWebhookLifecycleOverAPI(t *testing.T) {
	env := newAPITestEnv(t)

	created := env.request(t, http.MethodPost, "/api/v1/webhooks", `{"name":"hook","url":"https://example.test/hook"}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("create status = %d, body = %s", created.Code, created.Body.String())
	}
	data := decodeData(t, created)
	id, _ := data["id"].(string)
	oldSecret, _ := data["secret"].(string)
	if id == "" || oldSecret == "" {
		t.Fatalf("create data = %v", data)
	}
	if events, _ := data["events"].([]any); len(events) != len(database.AllEvents) {
		t.Fatalf("default events = %v", data["events"])
	}

	got := env.request(t, http.MethodGet, "/api/v1/webhooks/"+id, "")
	if got.Code != http.StatusOK {
		t.Fatalf("get status = %d, body = %s", got.Code, got.Body.String())
	}
	if strings.Contains(got.Body.String(), `"secret"`) {
		t.Fatalf("get leaked the secret: %s", got.Body.String())
	}

	patched := env.request(t, http.MethodPatch, "/api/v1/webhooks/"+id, `{"name":"renamed","active":false,"events":["payment.confirmed"]}`)
	if patched.Code != http.StatusOK {
		t.Fatalf("patch status = %d, body = %s", patched.Code, patched.Body.String())
	}
	patchedData := decodeData(t, patched)
	if patchedData["name"] != "renamed" || patchedData["active"] != false || patchedData["url"] != "https://example.test/hook" {
		t.Fatalf("patched = %v", patchedData)
	}
	if events, _ := patchedData["events"].([]any); len(events) != 1 || events[0] != "payment.confirmed" {
		t.Fatalf("patched events = %v", patchedData["events"])
	}

	badPatch := env.request(t, http.MethodPatch, "/api/v1/webhooks/"+id, `{"events":["payment.bogus"]}`)
	if badPatch.Code != http.StatusBadRequest {
		t.Fatalf("bad event status = %d", badPatch.Code)
	}
	emptyPatch := env.request(t, http.MethodPatch, "/api/v1/webhooks/"+id, `{"events":[]}`)
	if emptyPatch.Code != http.StatusBadRequest {
		t.Fatalf("empty events status = %d", emptyPatch.Code)
	}

	rotated := env.request(t, http.MethodPost, "/api/v1/webhooks/"+id+"/rotate", "")
	if rotated.Code != http.StatusOK {
		t.Fatalf("rotate status = %d, body = %s", rotated.Code, rotated.Body.String())
	}
	rotateData := decodeData(t, rotated)
	if rotateData["secret"] == "" || rotateData["secret"] == oldSecret {
		t.Fatalf("rotate did not return a new secret")
	}

	tested := env.request(t, http.MethodPost, "/api/v1/webhooks/"+id+"/test", "")
	if tested.Code != http.StatusAccepted {
		t.Fatalf("test status = %d, body = %s", tested.Code, tested.Body.String())
	}
	testData := decodeData(t, tested)
	if testData["delivery_id"] == "" {
		t.Fatalf("test response = %v", testData)
	}

	deliveries := env.request(t, http.MethodGet, "/api/v1/deliveries?target_id="+id, "")
	if deliveries.Code != http.StatusOK {
		t.Fatalf("deliveries status = %d, body = %s", deliveries.Code, deliveries.Body.String())
	}
	var list struct {
		Data []deliveryJSON `json:"data"`
	}
	if err := json.Unmarshal(deliveries.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode deliveries: %v", err)
	}
	if len(list.Data) != 1 || list.Data[0].Event != "webhook.test" || list.Data[0].Status != "pending" {
		t.Fatalf("deliveries = %+v", list.Data)
	}

	deleted := env.request(t, http.MethodDelete, "/api/v1/webhooks/"+id, "")
	if deleted.Code != http.StatusOK {
		t.Fatalf("delete status = %d", deleted.Code)
	}
	if again := env.request(t, http.MethodGet, "/api/v1/webhooks/"+id, ""); again.Code != http.StatusNotFound {
		t.Fatalf("get after delete = %d, want 404", again.Code)
	}
}

func TestDeliveryListRetryOverAPI(t *testing.T) {
	env := newAPITestEnv(t)
	now := time.Now().Unix()

	hook := &database.Webhook{
		UserID: env.user.ID, Name: "hook", URL: "https://example.test/hook", SecretEnc: "x",
		Events: database.JoinEvents(database.AllEvents), Active: true, CreatedAt: now, UpdatedAt: now,
	}
	if err := env.db.CreateWebhook(hook); err != nil {
		t.Fatalf("CreateWebhook: %v", err)
	}

	failed := &database.NotificationDelivery{
		UserID: env.user.ID, Kind: database.DeliveryKindWebhook, TargetID: hook.ID,
		Event: database.EventPaymentConfirmed, EventID: "evt-1", Payload: `{"event":"payment.confirmed"}`,
		Status: database.DeliveryFailed, Attempts: 6, ResponseCode: 500, LastError: "endpoint returned status 500",
		NextRetryAt: now, CreatedAt: now,
	}
	if err := database.EnqueueDelivery(env.db, failed); err != nil {
		t.Fatalf("EnqueueDelivery: %v", err)
	}
	pending := &database.NotificationDelivery{
		UserID: env.user.ID, Kind: database.DeliveryKindWebhook, TargetID: hook.ID,
		Event: database.EventPaymentConfirmed, EventID: "evt-2", Payload: `{}`,
		Status: database.DeliveryPending, NextRetryAt: now, CreatedAt: now + 1,
	}
	if err := database.EnqueueDelivery(env.db, pending); err != nil {
		t.Fatalf("EnqueueDelivery: %v", err)
	}

	filtered := env.request(t, http.MethodGet, "/api/v1/deliveries?status=failed", "")
	if filtered.Code != http.StatusOK {
		t.Fatalf("list status = %d, body = %s", filtered.Code, filtered.Body.String())
	}
	var list struct {
		Data       []deliveryJSON `json:"data"`
		Pagination paginationJSON `json:"pagination"`
	}
	if err := json.Unmarshal(filtered.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(list.Data) != 1 || list.Data[0].ID != failed.ID || list.Pagination.Total != 1 {
		t.Fatalf("filtered list = %+v, pagination = %+v", list.Data, list.Pagination)
	}
	if len(list.Data[0].Payload) == 0 {
		t.Fatalf("payload missing from delivery row")
	}

	if bad := env.request(t, http.MethodGet, "/api/v1/deliveries?status=bogus", ""); bad.Code != http.StatusBadRequest {
		t.Fatalf("bad status query = %d, want 400", bad.Code)
	}
	if bad := env.request(t, http.MethodGet, "/api/v1/deliveries?kind=carrier-pigeon", ""); bad.Code != http.StatusBadRequest {
		t.Fatalf("bad kind query = %d, want 400", bad.Code)
	}

	conflict := env.request(t, http.MethodPost, "/api/v1/deliveries/"+pending.ID+"/retry", "")
	if conflict.Code != http.StatusConflict {
		t.Fatalf("retry pending status = %d, want 409", conflict.Code)
	}

	retried := env.request(t, http.MethodPost, "/api/v1/deliveries/"+failed.ID+"/retry", "")
	if retried.Code != http.StatusOK {
		t.Fatalf("retry status = %d, body = %s", retried.Code, retried.Body.String())
	}
	retriedData := decodeData(t, retried)
	if retriedData["status"] != "pending" || retriedData["attempts"].(float64) != 0 {
		t.Fatalf("retried = %v", retriedData)
	}

	missing := env.request(t, http.MethodPost, "/api/v1/deliveries/missing/retry", "")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("retry missing status = %d, want 404", missing.Code)
	}
}

func TestIdempotentCreateThroughRouter(t *testing.T) {
	env := newAPITestEnv(t)
	body := `{"amount_xmr":0.25,"metadata":{"order_id":"42"}}`

	post := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/transactions", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+env.rawKey)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", "router-key-1")
		rec := httptest.NewRecorder()
		env.router.ServeHTTP(rec, req)
		return rec
	}

	first := post()
	if first.Code != http.StatusCreated {
		t.Fatalf("first status = %d, body = %s", first.Code, first.Body.String())
	}
	second := post()
	if second.Code != http.StatusCreated {
		t.Fatalf("second status = %d, body = %s", second.Code, second.Body.String())
	}
	if second.Header().Get("Idempotent-Replayed") != "true" {
		t.Fatalf("second response not replayed")
	}
	if decodeData(t, first)["id"] != decodeData(t, second)["id"] {
		t.Fatalf("replay returned another transaction")
	}
	if meta, ok := decodeData(t, second)["metadata"].(map[string]any); !ok || meta["order_id"] != "42" {
		t.Fatalf("metadata = %v", decodeData(t, second)["metadata"])
	}
}
