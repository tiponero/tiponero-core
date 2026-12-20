package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tiponero/tiponero-core/internal/auth"
	"github.com/tiponero/tiponero-core/internal/database"
	"github.com/tiponero/tiponero-core/internal/monero"
)

func (h *AdminHandler) UpdateWidget(w http.ResponseWriter, r *http.Request) {
	userID := auth.UserIDFromContext(r.Context())
	id := r.PathValue("id")

	widget, err := h.db.GetWidget(id)
	if err != nil || widget.UserID != userID {
		http.Error(w, "Widget not found", http.StatusNotFound)
		return
	}

	if err := h.populateWidgetFromForm(widget, r); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	if err := h.db.UpdateWidget(widget); err != nil {
		h.log.Error().Err(err).Msg("failed to update widget")
		http.Error(w, "Failed to update widget", http.StatusInternalServerError)
		return
	}

	http.Redirect(w, r, "/admin/widgets?toast=updated", http.StatusSeeOther)
}

func (h *AdminHandler) populateWidgetFromForm(widget *database.Widget, r *http.Request) error {
	widget.Name = strings.TrimSpace(r.FormValue("name"))
	widget.Mode = parseMode(r.FormValue("mode"))
	widget.ButtonText = strings.TrimSpace(r.FormValue("button_text"))
	widget.CustomMessage = strings.TrimSpace(r.FormValue("custom_message"))
	widget.ThankYouMessage = strings.TrimSpace(r.FormValue("thank_you_message"))
	widget.PrimaryColor = strings.TrimSpace(r.FormValue("primary_color"))
	widget.Theme = parseTheme(r.FormValue("theme"))
	widget.ShowStats = r.FormValue("show_stats") == "on"
	widget.RedirectURL = strings.TrimSpace(r.FormValue("redirect_url"))
	widget.Confirmations = parseConfirmations(r.FormValue("confirmations"))

	priceFiat, err := parseFloatField(r.FormValue("price_fiat"))
	if err != nil {
		return fmt.Errorf("fiat price must be a number")
	}
	widget.PriceFiat = priceFiat
	widget.PriceCurrency = strings.ToUpper(strings.TrimSpace(r.FormValue("price_currency")))

	goalAmount, err := parseFloatField(r.FormValue("goal_amount"))
	if err != nil {
		return fmt.Errorf("goal must be a number")
	}
	widget.GoalAmount = goalAmount
	widget.GoalCurrency = strings.ToUpper(strings.TrimSpace(r.FormValue("goal_currency")))
	widget.GoalDeadline = parseDateField(r.FormValue("goal_deadline"))

	if widget.Mode == database.ModePayment {
		if widget.PriceFiat <= 0 {
			price, err := parseFloatField(r.FormValue("payment_price"))
			if err != nil || price <= 0 {
				return fmt.Errorf("payment mode requires a price")
			}
			b, _ := json.Marshal([]float64{price})
			widget.PresetAmounts = string(b)
		} else {
			widget.PresetAmounts = ""
		}
	} else {
		widget.PresetAmounts = strings.TrimSpace(r.FormValue("preset_amounts"))
	}
	return normalizeWidget(widget, h.price.Currency())
}

// CreateViewOnlyWallet turns the settings page into a setup wizard. The
// private view key goes straight to monero-wallet-rpc and is never stored.
func (h *AdminHandler) CreateViewOnlyWallet(w http.ResponseWriter, r *http.Request) {
	userID := auth.UserIDFromContext(r.Context())

	rpcURL := monero.NormalizeRPCURL(r.FormValue("rpc_url"))
	rpcUser := strings.TrimSpace(r.FormValue("rpc_user"))
	rpcPassword := r.FormValue("rpc_password")
	address := strings.TrimSpace(r.FormValue("address"))
	viewKey := strings.TrimSpace(r.FormValue("viewkey"))
	filename := strings.TrimSpace(r.FormValue("filename"))
	walletPassword := r.FormValue("wallet_password")

	if rpcURL == "" {
		triggerToast(w, "error", "Set the wallet RPC URL first.")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if err := monero.ValidateRPCURL(rpcURL); err != nil {
		triggerToast(w, "error", "Wallet RPC URL is not valid.")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if address == "" || viewKey == "" || filename == "" {
		triggerToast(w, "error", "Address, view key, and wallet file name are required.")
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if len(viewKey) != 64 {
		triggerToast(w, "error", "The private view key must be 64 hexadecimal characters.")
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	var restoreHeight uint64
	if v := strings.TrimSpace(r.FormValue("restore_height")); v != "" {
		height, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			triggerToast(w, "error", "Restore height must be a block number.")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		restoreHeight = height
	}

	client := monero.NewClient(rpcURL, rpcUser, rpcPassword)

	// generate_from_keys with no spend key creates a view-only wallet.
	if err := client.GenerateFromKeys(monero.GenerateFromKeysParams{
		Filename:        filename,
		Address:         address,
		ViewKey:         viewKey,
		Password:        walletPassword,
		RestoreHeight:   restoreHeight,
		AutosaveCurrent: true,
	}); err != nil {
		h.log.Error().Err(err).Msg("failed to generate view-only wallet")
		triggerToast(w, "error", "The wallet RPC rejected the request: "+err.Error())
		w.WriteHeader(http.StatusBadGateway)
		return
	}

	if err := client.OpenWallet(filename, walletPassword); err != nil {
		h.log.Error().Err(err).Msg("failed to open generated wallet")
		triggerToast(w, "error", "The wallet was created but could not be opened: "+err.Error())
		w.WriteHeader(http.StatusBadGateway)
		return
	}

	cfg := &database.WalletConfig{
		UserID:         userID,
		RPCURL:         rpcURL,
		RPCUser:        rpcUser,
		RPCPassword:    rpcPassword,
		WalletFile:     filename,
		WalletPassword: walletPassword,
	}
	if err := h.db.SaveWalletConfig(h.walletEncKey, cfg); err != nil {
		h.log.Error().Err(err).Msg("failed to save wallet config after generation")
		triggerToast(w, "error", "The wallet was created but the configuration was not saved.")
		w.WriteHeader(http.StatusInternalServerError)
		return
	}

	h.wallet.Set(client)
	triggerToast(w, "success", "View-only wallet created and connected. Tiponero never stored your view key.")
	w.WriteHeader(http.StatusOK)
}

func (h *AdminHandler) MockPay(w http.ResponseWriter, r *http.Request) {
	if !h.mockPayments {
		http.Error(w, "Mock payments are disabled", http.StatusNotFound)
		return
	}

	userID := auth.UserIDFromContext(r.Context())
	id := r.PathValue("id")

	tx, err := h.db.GetTransaction(id)
	if err != nil || tx.UserID != userID {
		http.Error(w, "Transaction not found", http.StatusNotFound)
		return
	}
	if tx.Status == database.StatusConfirmed {
		http.Redirect(w, r, fmt.Sprintf("/admin/transactions/%s", tx.ID), http.StatusSeeOther)
		return
	}

	required := requiredConfirmationsFor(tx, h.requiredConfirmations)
	received := tx.Amount
	if received == 0 {
		received = 1000000000
	}

	if err := h.db.MarkTransactionTest(tx.ID); err != nil {
		h.log.Error().Err(err).Msg("failed to flag mock payment as test data")
		http.Error(w, "Failed to mock payment", http.StatusInternalServerError)
		return
	}
	if err := h.db.UpdateTransactionStatus(tx.ID, database.StatusConfirmed, required, "mock", received); err != nil {
		h.log.Error().Err(err).Msg("failed to mock a payment")
		http.Error(w, "Failed to mock payment", http.StatusInternalServerError)
		return
	}

	updated, err := h.db.GetTransaction(tx.ID)
	if err == nil {
		h.dispatcher.EmitAsync(updated, database.EventPaymentConfirmed, required)
	}

	http.Redirect(w, r, fmt.Sprintf("/admin/transactions/%s?toast=mock", tx.ID), http.StatusSeeOther)
}

func parseConfirmations(raw string) *int {
	if raw == "" {
		return nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 {
		return nil
	}
	if value > 100 {
		value = 100
	}
	return &value
}

func parseFloatField(raw string) (float64, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil {
		return 0, err
	}
	if value < 0 {
		return 0, fmt.Errorf("negative value")
	}
	return value, nil
}

func parseDateField(raw string) int64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	t, err := time.Parse("2006-01-02", raw)
	if err != nil {
		return 0
	}
	return t.Add(24*time.Hour - time.Second).Unix()
}
