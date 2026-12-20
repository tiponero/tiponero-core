package handlers

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
	"github.com/tiponero/tiponero-core/internal/auth"
	"github.com/tiponero/tiponero-core/internal/crypto"
	"github.com/tiponero/tiponero-core/internal/database"
	"github.com/tiponero/tiponero-core/internal/monero"
)

func createTxThroughAPI(t *testing.T, h *APIHandler, userID, body string) map[string]any {
	t.Helper()
	rec := postTransaction(t, h, userID, body)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/transactions = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	return payload.Data
}

func TestCreateTransactionInheritsWidgetConfirmations(t *testing.T) {
	h, db, user, widget := newAPITestHandler(t)
	zero := 0
	widget.Confirmations = &zero
	if err := db.UpdateWidget(widget); err != nil {
		t.Fatalf("UpdateWidget: %v", err)
	}

	data := createTxThroughAPI(t, h, user.ID, `{"widget_id":"`+widget.ID+`"}`)
	if data["confirmations_required"].(float64) != 0 {
		t.Fatalf("confirmations_required = %v, want 0 from widget", data["confirmations_required"])
	}

	tx, err := db.GetTransaction(data["id"].(string))
	if err != nil {
		t.Fatalf("GetTransaction: %v", err)
	}
	if tx.ConfirmationsRequired == nil || *tx.ConfirmationsRequired != 0 {
		t.Fatalf("stored ConfirmationsRequired = %v, want 0", tx.ConfirmationsRequired)
	}
}

func TestCreateTransactionInheritsWidgetConfirmationsAboveGlobal(t *testing.T) {
	h, db, user, widget := newAPITestHandler(t)
	three := 3
	widget.Confirmations = &three
	if err := db.UpdateWidget(widget); err != nil {
		t.Fatalf("UpdateWidget: %v", err)
	}

	data := createTxThroughAPI(t, h, user.ID, `{"widget_id":"`+widget.ID+`"}`)
	if data["confirmations_required"].(float64) != 3 {
		t.Fatalf("confirmations_required = %v, want 3 from widget", data["confirmations_required"])
	}
}

func TestCreateTransactionExplicitConfirmationsOverrideWidget(t *testing.T) {
	h, db, user, widget := newAPITestHandler(t)
	five := 5
	widget.Confirmations = &five
	if err := db.UpdateWidget(widget); err != nil {
		t.Fatalf("UpdateWidget: %v", err)
	}

	data := createTxThroughAPI(t, h, user.ID, `{"widget_id":"`+widget.ID+`","confirmations":2}`)
	if data["confirmations_required"].(float64) != 2 {
		t.Fatalf("confirmations_required = %v, want 2 from request", data["confirmations_required"])
	}
}

func TestCreateTransactionWidgetPaymentURL(t *testing.T) {
	h, _, user, widget := newAPITestHandler(t)

	data := createTxThroughAPI(t, h, user.ID, `{"widget_id":"`+widget.ID+`"}`)
	wantPath := "/widget/" + widget.ID + "/donation/" + data["id"].(string)
	if data["payment_url"] != "http://example.test"+wantPath {
		t.Fatalf("payment_url = %v, want %s", data["payment_url"], "http://example.test"+wantPath)
	}
}

func TestWidgetTransactionPageRendersLinkedTransaction(t *testing.T) {
	h, db, user, widget := newAPITestHandler(t)
	data := createTxThroughAPI(t, h, user.ID, `{"widget_id":"`+widget.ID+`"}`)
	tx, err := db.GetTransaction(data["id"].(string))
	if err != nil {
		t.Fatalf("GetTransaction: %v", err)
	}

	wh := NewWidgetHandler(Deps{
		DB:                    db,
		Wallet:                monero.NewClientHolder(monero.NewClient("", "", "")),
		Price:                 fakePrice{},
		HostURL:               "http://example.test",
		RequiredConfirmations: 10,
		Log:                   zerolog.Nop(),
	})

	req := httptest.NewRequest(http.MethodGet, "/widget/"+widget.ID+"/donation/"+tx.ID, nil)
	req.SetPathValue("widgetID", widget.ID)
	req.SetPathValue("donationID", tx.ID)
	rec := httptest.NewRecorder()
	wh.TransactionPage(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET payment page = %d, want 200", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), tx.Subaddress) {
		t.Fatalf("payment page does not show the transaction subaddress")
	}

	req = httptest.NewRequest(http.MethodGet, "/widget/wrong/donation/"+tx.ID, nil)
	req.SetPathValue("widgetID", "wrong")
	req.SetPathValue("donationID", tx.ID)
	rec = httptest.NewRecorder()
	wh.TransactionPage(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET payment page with mismatched widget = %d, want 404", rec.Code)
	}
}

func TestMockPayFlagsRowAsTestData(t *testing.T) {
	_, db, user, _ := newAPITestHandler(t)
	now := time.Now().Unix()
	tx := &database.Transaction{
		UserID:          user.ID,
		Subaddress:      "mock-pay-subaddress",
		SubaddressIndex: 1,
		Amount:          100,
		Status:          database.StatusPending,
		CreatedAt:       now,
		UpdatedAt:       now,
		ExpiresAt:       now + 3600,
	}
	if err := db.CreateTransaction(tx); err != nil {
		t.Fatalf("CreateTransaction: %v", err)
	}

	ah := &AdminHandler{db: db, log: zerolog.Nop(), mockPayments: true, requiredConfirmations: 10}
	req := httptest.NewRequest(http.MethodPost, "/admin/transactions/"+tx.ID+"/mock-pay", nil)
	req = req.WithContext(auth.ContextWithUserID(context.Background(), user.ID))
	req.SetPathValue("id", tx.ID)
	rec := httptest.NewRecorder()
	ah.MockPay(rec, req)

	if rec.Code != http.StatusSeeOther {
		t.Fatalf("MockPay = %d, want 303", rec.Code)
	}
	got, err := db.GetTransaction(tx.ID)
	if err != nil {
		t.Fatalf("GetTransaction: %v", err)
	}
	if got.Status != database.StatusConfirmed || !got.IsTest {
		t.Fatalf("tx status=%s is_test=%v, want confirmed and true", got.Status, got.IsTest)
	}
	stats, err := db.GetTransactionStats(user.ID)
	if err != nil {
		t.Fatalf("GetTransactionStats: %v", err)
	}
	if stats.TotalTransactions != 0 {
		t.Fatalf("mock payment counted in stats: %d", stats.TotalTransactions)
	}
}

func TestUpdateChannelKeepsNameWhenFieldIsBlank(t *testing.T) {
	db, user, _ := newWidgetTestDB(t, database.ModeDonation, "")
	key, err := crypto.DeriveKey([]byte(strings.Repeat("k", 32)), "notifications")
	if err != nil {
		t.Fatalf("DeriveKey: %v", err)
	}
	cfgEnc, err := crypto.Encrypt(key, `{"url":"https://hooks.example.test/services/x"}`)
	if err != nil {
		t.Fatalf("Encrypt: %v", err)
	}
	now := time.Now().Unix()
	channel := &database.NotificationChannel{
		UserID:    user.ID,
		Type:      "slack",
		Name:      "Ops alerts",
		ConfigEnc: cfgEnc,
		Events:    database.EventPaymentConfirmed,
		Active:    true,
		CreatedAt: now,
		UpdatedAt: now,
	}
	if err := db.CreateChannel(channel); err != nil {
		t.Fatalf("CreateChannel: %v", err)
	}

	ah := &AdminHandler{db: db, notifyEncKey: key, log: zerolog.Nop(), hostURL: "http://example.test", requiredConfirmations: 10}
	form := url.Values{
		"type":   {"slack"},
		"url":    {"https://hooks.example.test/services/x"},
		"events": {database.EventPaymentConfirmed},
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/notifications/channels/"+channel.ID+"/update", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(auth.ContextWithUserID(context.Background(), user.ID))
	req.SetPathValue("id", channel.ID)
	rec := httptest.NewRecorder()
	ah.UpdateChannel(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("UpdateChannel = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	got, err := db.GetChannel(channel.ID, user.ID)
	if err != nil {
		t.Fatalf("GetChannel: %v", err)
	}
	if got.Name != "Ops alerts" {
		t.Fatalf("channel name = %q, want %q", got.Name, "Ops alerts")
	}
}

func TestWidgetRedirectURLIsValidated(t *testing.T) {
	db, user, widget := newWidgetTestDB(t, database.ModeDonation, "")
	ah := &AdminHandler{db: db, price: fakePrice{}, log: zerolog.Nop(), wallet: monero.NewClientHolder(monero.NewClient("", "", "")), hostURL: "http://example.test"}
	form := url.Values{
		"name":         {widget.Name},
		"mode":         {"donation"},
		"redirect_url": {"javascript:alert(1)"},
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/widgets/"+widget.ID+"/update", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(auth.ContextWithUserID(context.Background(), user.ID))
	req.SetPathValue("id", widget.ID)
	rec := httptest.NewRecorder()
	ah.UpdateWidget(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("UpdateWidget with javascript redirect = %d, want 400", rec.Code)
	}
}

func postAdminWidgetForm(t *testing.T, ah *AdminHandler, userID string, form url.Values) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/admin/widgets", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(auth.ContextWithUserID(context.Background(), userID))
	rec := httptest.NewRecorder()
	ah.CreateWidget(rec, req)
	return rec
}

func TestAdminCreateWidgetPersistsNewFields(t *testing.T) {
	db, user, _ := newWidgetTestDB(t, database.ModeDonation, "")
	ah := &AdminHandler{db: db, price: fakePrice{}, log: zerolog.Nop(), hostURL: "http://example.test"}

	rec := postAdminWidgetForm(t, ah, user.ID, url.Values{
		"name":              {"Goal widget"},
		"mode":              {"donation"},
		"preset_amounts":    {"[0.1, 0.5]"},
		"confirmations":     {"0"},
		"theme":             {"dark"},
		"show_stats":        {"on"},
		"button_text":       {"Donate"},
		"custom_message":    {"Message"},
		"thank_you_message": {"Thanks"},
		"primary_color":     {"#ff6600"},
		"redirect_url":      {"https://example.test/thanks"},
		"goal_amount":       {"1.5"},
		"goal_currency":     {"xmr"},
		"goal_deadline":     {"2030-01-02"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("CreateWidget = %d, want 303; body = %s", rec.Code, rec.Body.String())
	}

	widgets, err := db.ListWidgets(user.ID)
	if err != nil {
		t.Fatalf("ListWidgets: %v", err)
	}
	var created *database.Widget
	for i := range widgets {
		if widgets[i].Name == "Goal widget" {
			created = &widgets[i]
		}
	}
	if created == nil {
		t.Fatal("widget was not created")
	}
	if created.Confirmations == nil || *created.Confirmations != 0 {
		t.Fatalf("Confirmations = %v, want 0", created.Confirmations)
	}
	if created.GoalAmount != 1.5 || created.GoalCurrency != "XMR" {
		t.Fatalf("goal = %v %s", created.GoalAmount, created.GoalCurrency)
	}
	wantDeadline := time.Date(2030, 1, 2, 23, 59, 59, 0, time.UTC).Unix()
	if created.GoalDeadline != wantDeadline {
		t.Fatalf("GoalDeadline = %d, want %d", created.GoalDeadline, wantDeadline)
	}
	if !strings.Contains(created.PresetAmounts, "0.1") || !strings.Contains(created.PresetAmounts, "0.5") {
		t.Fatalf("PresetAmounts = %q", created.PresetAmounts)
	}
	if created.RedirectURL != "https://example.test/thanks" {
		t.Fatalf("RedirectURL = %q", created.RedirectURL)
	}
}

func TestAdminCreatePaymentWidgetWithFiatPrice(t *testing.T) {
	db, user, _ := newWidgetTestDB(t, database.ModeDonation, "")
	ah := &AdminHandler{db: db, price: fakePrice{}, log: zerolog.Nop(), hostURL: "http://example.test"}

	rec := postAdminWidgetForm(t, ah, user.ID, url.Values{
		"name":           {"Fiat widget"},
		"mode":           {"payment"},
		"price_fiat":     {"12"},
		"price_currency": {"eur"},
		"confirmations":  {"3"},
		"primary_color":  {"#ff6600"},
		"theme":          {"system"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("CreateWidget = %d, want 303; body = %s", rec.Code, rec.Body.String())
	}
	widgets, _ := db.ListWidgets(user.ID)
	var created *database.Widget
	for i := range widgets {
		if widgets[i].Name == "Fiat widget" {
			created = &widgets[i]
		}
	}
	if created == nil {
		t.Fatal("widget was not created")
	}
	if created.PriceFiat != 12 || created.PriceCurrency != "EUR" || created.PresetAmounts != "" {
		t.Fatalf("price = %v %s presets=%q", created.PriceFiat, created.PriceCurrency, created.PresetAmounts)
	}
	if created.Confirmations == nil || *created.Confirmations != 3 {
		t.Fatalf("Confirmations = %v, want 3", created.Confirmations)
	}
}

type ratePrice struct {
	rate     float64
	currency string
}

func (p ratePrice) Currency() string { return p.currency }
func (p ratePrice) ConvertXMRToFiat(piconero int64) float64 {
	return float64(piconero) / 1e12 * p.rate
}
func (p ratePrice) ConvertXMRToFiatIn(piconero int64, _ string) (float64, error) {
	return float64(piconero) / 1e12 * p.rate, nil
}
func (p ratePrice) ConvertFiatToPiconero(amount float64, _ string) (int64, float64, error) {
	return int64(amount / p.rate * 1e12), p.rate, nil
}

func TestWidgetGoalShowsRaisedInGoalCurrency(t *testing.T) {
	db, user, widget := newWidgetTestDB(t, database.ModeDonation, "")
	widget.GoalAmount = 100
	widget.GoalCurrency = "USD"
	if err := db.UpdateWidget(widget); err != nil {
		t.Fatalf("UpdateWidget: %v", err)
	}

	now := time.Now().Unix()
	tx := &database.Transaction{
		UserID:          user.ID,
		WidgetID:        sql.NullString{String: widget.ID, Valid: true},
		Subaddress:      "goal-currency-sub",
		SubaddressIndex: 1,
		Amount:          1000000000000,
		ReceivedAmount:  500000000000,
		Status:          database.StatusConfirmed,
		CreatedAt:       now,
		UpdatedAt:       now,
		ConfirmedAt:     now,
		ExpiresAt:       now + 3600,
	}
	if err := db.CreateTransaction(tx); err != nil {
		t.Fatalf("CreateTransaction: %v", err)
	}

	wh := NewWidgetHandler(Deps{
		DB:                    db,
		Wallet:                monero.NewClientHolder(monero.NewClient("", "", "")),
		Price:                 ratePrice{rate: 50, currency: "USD"},
		HostURL:               "http://example.test",
		RequiredConfirmations: 10,
		Log:                   zerolog.Nop(),
	})
	req := httptest.NewRequest(http.MethodGet, "/widget/"+widget.ID, nil)
	req.SetPathValue("widgetID", widget.ID)
	rec := httptest.NewRecorder()
	wh.Home(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("GET widget home = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "25.00 USD of 100 USD raised") {
		t.Fatalf("goal text does not show the raised amount in USD")
	}
	if !strings.Contains(body, "25%") {
		t.Fatalf("goal percent is not 25%%")
	}
}

func TestAPIListTransactionsIncludesTestRows(t *testing.T) {
	h, _, user, _ := newAPITestHandler(t)
	rec := postTransaction(t, h, user.ID, `{"amount_xmr":0.1,"is_test":true}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create test transaction = %d, body = %s", rec.Code, rec.Body.String())
	}
	var created struct {
		Data map[string]any `json:"data"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	txID := created.Data["id"].(string)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/transactions", nil)
	req = req.WithContext(auth.ContextWithUserID(context.Background(), user.ID))
	listRec := httptest.NewRecorder()
	h.ListTransactions(listRec, req)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list transactions = %d", listRec.Code)
	}
	if !strings.Contains(listRec.Body.String(), txID) {
		t.Fatalf("list endpoint hid the test transaction %s", txID)
	}
}

func TestWidgetGoalFreezesAfterDeadline(t *testing.T) {
	db, user, widget := newWidgetTestDB(t, database.ModeDonation, "")
	now := time.Now().Unix()
	deadline := now - 100
	widget.GoalAmount = 1
	widget.GoalCurrency = "XMR"
	widget.GoalDeadline = deadline
	if err := db.UpdateWidget(widget); err != nil {
		t.Fatalf("UpdateWidget: %v", err)
	}

	createConfirmedWidgetTx(t, db, user.ID, widget.ID, 400000000000, deadline-10)
	createConfirmedWidgetTx(t, db, user.ID, widget.ID, 200000000000, deadline+10)

	wh := NewWidgetHandler(Deps{
		DB:                    db,
		Wallet:                monero.NewClientHolder(monero.NewClient("", "", "")),
		Price:                 ratePrice{rate: 50, currency: "USD"},
		HostURL:               "http://example.test",
		RequiredConfirmations: 10,
		Log:                   zerolog.Nop(),
	})
	req := httptest.NewRequest(http.MethodGet, "/widget/"+widget.ID, nil)
	req.SetPathValue("widgetID", widget.ID)
	rec := httptest.NewRecorder()
	wh.Home(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET widget home = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if !strings.Contains(body, "Goal ended") {
		t.Fatalf("ended goal does not show the ended label")
	}
	if !strings.Contains(body, "0.4 XMR of 1 XMR raised") {
		t.Fatalf("goal text does not freeze at the deadline")
	}
	if strings.Contains(body, "0.6 XMR") {
		t.Fatalf("goal counted a confirmation after the deadline")
	}
}

func TestWidgetGoalCountsAllBeforeDeadline(t *testing.T) {
	db, user, widget := newWidgetTestDB(t, database.ModeDonation, "")
	now := time.Now().Unix()
	deadline := now + 3600
	widget.GoalAmount = 1
	widget.GoalCurrency = "XMR"
	widget.GoalDeadline = deadline
	if err := db.UpdateWidget(widget); err != nil {
		t.Fatalf("UpdateWidget: %v", err)
	}

	createConfirmedWidgetTx(t, db, user.ID, widget.ID, 400000000000, now-50)
	createConfirmedWidgetTx(t, db, user.ID, widget.ID, 200000000000, now-10)

	wh := NewWidgetHandler(Deps{
		DB:                    db,
		Wallet:                monero.NewClientHolder(monero.NewClient("", "", "")),
		Price:                 ratePrice{rate: 50, currency: "USD"},
		HostURL:               "http://example.test",
		RequiredConfirmations: 10,
		Log:                   zerolog.Nop(),
	})
	req := httptest.NewRequest(http.MethodGet, "/widget/"+widget.ID, nil)
	req.SetPathValue("widgetID", widget.ID)
	rec := httptest.NewRecorder()
	wh.Home(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET widget home = %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if strings.Contains(body, "Goal ended") {
		t.Fatalf("active goal shows the ended label")
	}
	if !strings.Contains(body, "0.6 XMR of 1 XMR raised") {
		t.Fatalf("goal text does not count both confirmations")
	}
	if !strings.Contains(body, "Ends ") {
		t.Fatalf("active goal does not show its deadline")
	}
}

func createConfirmedWidgetTx(t *testing.T, db *database.DB, userID, widgetID string, received, confirmedAt int64) {
	t.Helper()
	now := time.Now().Unix()
	tx := &database.Transaction{
		UserID:          userID,
		WidgetID:        sql.NullString{String: widgetID, Valid: true},
		Subaddress:      "goal-deadline-" + time.Now().Format("150405.000000000"),
		SubaddressIndex: 1,
		Amount:          received,
		ReceivedAmount:  received,
		Status:          database.StatusConfirmed,
		CreatedAt:       confirmedAt,
		UpdatedAt:       confirmedAt,
		ConfirmedAt:     confirmedAt,
		ExpiresAt:       now + 3600,
	}
	if err := db.CreateTransaction(tx); err != nil {
		t.Fatalf("CreateTransaction: %v", err)
	}
}

func TestParseDateFieldUsesEndOfDayUTC(t *testing.T) {
	got := parseDateField("2030-01-02")
	want := time.Date(2030, 1, 2, 23, 59, 59, 0, time.UTC).Unix()
	if got != want {
		t.Fatalf("parseDateField = %d, want %d", got, want)
	}
}

func TestCreateAPIKeyEscapesNameInResponse(t *testing.T) {
	db, user, _ := newWidgetTestDB(t, database.ModeDonation, "")
	ah := &AdminHandler{db: db, log: zerolog.Nop()}

	form := url.Values{
		"name":        {"<script>alert(1)</script>"},
		"expiry_days": {"30"},
	}
	req := httptest.NewRequest(http.MethodPost, "/admin/settings/api-keys", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req = req.WithContext(auth.ContextWithUserID(context.Background(), user.ID))
	rec := httptest.NewRecorder()
	ah.CreateAPIKey(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("CreateAPIKey = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "<script>") {
		t.Fatalf("response contains raw script tag: %s", body)
	}
	if !strings.Contains(body, "&lt;script&gt;") {
		t.Fatalf("response does not contain escaped name: %s", body)
	}
}
