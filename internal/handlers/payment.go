package handlers

import (
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/tiponero/tiponero-core/internal/database"
	"github.com/tiponero/tiponero-core/internal/monero"
	"github.com/tiponero/tiponero-core/internal/services"
)

type paymentIdempotency struct {
	Scope string
	Key   string
	Hash  string
}

type paymentRequest struct {
	UserID                string
	Widget                *database.Widget
	Amount                int64
	FiatAmount            float64
	FiatCurrency          string
	IsPayment             bool
	Description           string
	DonorName             string
	Note                  string
	RedirectURL           string
	CallbackURL           string
	Metadata              string
	ConfirmationsRequired *int
	RequiredConfirmations int
	Expiry                time.Duration
	IsTest                bool
	Idempotency           *paymentIdempotency
}

var (
	errWalletUnavailable   = errors.New("wallet unavailable")
	errIdempotencyConflict = errors.New("idempotency key was already used with a different request")
)

const maxIdempotencyKeyLength = 255

func requestFingerprint(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func createPayment(db *database.DB, wallet *monero.ClientHolder, dispatcher *services.Dispatcher, p paymentRequest) (*database.Transaction, bool, error) {
	if p.Idempotency != nil {
		existing, replayed, err := replayIdempotentPayment(db, *p.Idempotency)
		if err != nil {
			return nil, false, err
		}
		if replayed {
			return existing, true, nil
		}
	}

	labelBytes := make([]byte, 16)
	_, _ = rand.Read(labelBytes)
	label := fmt.Sprintf("tx-%s", hex.EncodeToString(labelBytes))

	address, addrIndex, err := wallet.Get().CreateAddress(label)
	if err != nil {
		if errors.Is(err, monero.ErrNotConfigured) {
			return nil, false, fmt.Errorf("%w: the wallet has not been configured", errWalletUnavailable)
		}
		return nil, false, fmt.Errorf("create subaddress: %w", err)
	}

	if p.Expiry <= 0 {
		p.Expiry = time.Hour
	}
	now := time.Now()
	tx := &database.Transaction{
		UserID:                p.UserID,
		Subaddress:            address,
		SubaddressIndex:       addrIndex,
		Amount:                p.Amount,
		FiatAmount:            p.FiatAmount,
		FiatCurrency:          p.FiatCurrency,
		Status:                database.StatusPending,
		IsPayment:             p.IsPayment,
		DonorName:             p.DonorName,
		Note:                  p.Note,
		Description:           p.Description,
		RedirectURL:           p.RedirectURL,
		CallbackURL:           p.CallbackURL,
		Metadata:              p.Metadata,
		ConfirmationsRequired: p.ConfirmationsRequired,
		IsTest:                p.IsTest,
		CreatedAt:             now.Unix(),
		UpdatedAt:             now.Unix(),
		ExpiresAt:             now.Add(p.Expiry).Unix(),
	}

	if p.Widget != nil {
		tx.WidgetID = sql.NullString{String: p.Widget.ID, Valid: true}
		tx.IsPayment = p.Widget.Mode == database.ModePayment
	}

	err = db.InTx(func(q database.Querier) error {
		if err := database.InsertTransaction(q, tx); err != nil {
			return fmt.Errorf("persist transaction: %w", err)
		}
		if p.Idempotency != nil {
			record := &database.IdempotencyKey{
				Scope:         p.Idempotency.Scope,
				Key:           p.Idempotency.Key,
				RequestHash:   p.Idempotency.Hash,
				TransactionID: tx.ID,
				CreatedAt:     tx.CreatedAt,
			}
			if err := database.InsertIdempotencyKey(q, record); err != nil {
				return err
			}
		}
		return dispatcher.EmitWith(q, tx, database.EventPaymentCreated, p.RequiredConfirmations)
	})
	if errors.Is(err, database.ErrIdempotencyKeyExists) {
		existing, replayed, replayErr := replayIdempotentPayment(db, *p.Idempotency)
		if replayErr != nil {
			return nil, false, replayErr
		}
		if replayed {
			return existing, true, nil
		}
		return nil, false, fmt.Errorf("idempotency key conflict: %w", err)
	}
	if err != nil {
		return nil, false, err
	}

	return tx, false, nil
}

func replayIdempotentPayment(db *database.DB, idem paymentIdempotency) (*database.Transaction, bool, error) {
	record, err := database.GetIdempotencyKey(db, idem.Scope, idem.Key)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("load idempotency key: %w", err)
	}
	if record.RequestHash != idem.Hash {
		return nil, false, errIdempotencyConflict
	}
	tx, err := db.GetTransaction(record.TransactionID)
	if err != nil {
		return nil, false, fmt.Errorf("load transaction for idempotency key: %w", err)
	}
	return tx, true, nil
}

func remainingAmount(tx *database.Transaction) int64 {
	if tx.Amount <= 0 {
		return 0
	}
	remaining := tx.Amount - tx.ReceivedAmount
	if remaining < 0 {
		return 0
	}
	return remaining
}

func requiredConfirmationsFor(tx *database.Transaction, global int) int {
	if tx.ConfirmationsRequired != nil {
		return *tx.ConfirmationsRequired
	}
	return global
}

func widgetRequiredConfirmations(w *database.Widget, global int) int {
	if w != nil && w.Confirmations != nil {
		return *w.Confirmations
	}
	return global
}
