package handlers

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tiponero/tiponero-core/internal/database"
	"github.com/tiponero/tiponero-core/internal/services"
)

func normalizeWidget(widget *database.Widget, defaultCurrency string) error {
	widget.Name = strings.TrimSpace(widget.Name)
	if widget.Name == "" {
		return fmt.Errorf("widget name is required")
	}

	widget.ButtonText = strings.TrimSpace(widget.ButtonText)
	if widget.ButtonText == "" {
		if widget.Mode == database.ModePayment {
			widget.ButtonText = "Pay"
		} else {
			widget.ButtonText = "Donate"
		}
	}
	widget.CustomMessage = strings.TrimSpace(widget.CustomMessage)
	if widget.CustomMessage == "" {
		widget.CustomMessage = "Your support is appreciated!"
	}
	widget.ThankYouMessage = strings.TrimSpace(widget.ThankYouMessage)
	if widget.ThankYouMessage == "" {
		if widget.Mode == database.ModePayment {
			widget.ThankYouMessage = "Thank you for your payment!"
		} else {
			widget.ThankYouMessage = "Thank you for your donation!"
		}
	}
	widget.PrimaryColor = strings.TrimSpace(widget.PrimaryColor)
	if widget.PrimaryColor == "" {
		widget.PrimaryColor = "#ff6600"
	} else if !validHexColor.MatchString(widget.PrimaryColor) {
		return fmt.Errorf("invalid color format, expected #RRGGBB")
	}
	widget.RedirectURL = strings.TrimSpace(widget.RedirectURL)
	if widget.RedirectURL != "" {
		if err := validateEndpointURL(widget.RedirectURL); err != nil {
			return fmt.Errorf("redirect URL is not valid: %w", err)
		}
	}
	if widget.Confirmations != nil && (*widget.Confirmations < 0 || *widget.Confirmations > 100) {
		return fmt.Errorf("confirmations must be between 0 and 100")
	}

	if widget.PriceFiat < 0 {
		return fmt.Errorf("fiat price must be positive")
	}
	widget.PriceCurrency = strings.ToUpper(strings.TrimSpace(widget.PriceCurrency))
	if widget.PriceFiat > 0 {
		if widget.PriceCurrency == "" {
			widget.PriceCurrency = defaultCurrency
		}
		if !services.IsSupportedCurrency(widget.PriceCurrency) {
			return fmt.Errorf("unsupported currency")
		}
		widget.PresetAmounts = ""
	} else {
		widget.PriceFiat = 0
		widget.PriceCurrency = ""
	}

	if widget.GoalAmount < 0 {
		return fmt.Errorf("goal must be positive")
	}
	widget.GoalCurrency = strings.ToUpper(strings.TrimSpace(widget.GoalCurrency))
	if widget.GoalAmount > 0 {
		if widget.GoalCurrency == "" {
			widget.GoalCurrency = "XMR"
		}
		if widget.GoalCurrency != "XMR" && !services.IsSupportedCurrency(widget.GoalCurrency) {
			return fmt.Errorf("unsupported goal currency")
		}
		if widget.GoalDeadline < 0 {
			return fmt.Errorf("goal deadline is not valid")
		}
	} else {
		widget.GoalCurrency = "XMR"
		widget.GoalDeadline = 0
	}

	if widget.PresetAmounts != "" {
		var amounts []float64
		if err := json.Unmarshal([]byte(widget.PresetAmounts), &amounts); err != nil {
			return fmt.Errorf("preset amounts must be a JSON array")
		}
		valid := make([]float64, 0, len(amounts))
		for _, a := range amounts {
			if a > 0 {
				valid = append(valid, a)
			}
		}
		if len(valid) == 0 {
			widget.PresetAmounts = ""
		} else {
			b, _ := json.Marshal(valid)
			widget.PresetAmounts = string(b)
		}
	}

	if widget.Mode == database.ModePayment && widget.PriceFiat <= 0 {
		var amounts []float64
		if widget.PresetAmounts != "" {
			_ = json.Unmarshal([]byte(widget.PresetAmounts), &amounts)
		}
		if len(amounts) != 1 || amounts[0] <= 0 {
			return fmt.Errorf("payment mode requires a price")
		}
	}

	return nil
}
