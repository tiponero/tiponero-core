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

	// IdempotencyScope and IdempotencyKey tie one client key to one payment.
	// An empty scope disables the lookup. RequestHash must match on replay.
	IdempotencyScope string
	IdempotencyKey   string
	RequestHash      string
}

var (
	errWalletUnavailable   = errors.New("wallet unavailable")
	errIdempotencyConflict = errors.New("idempotency key was already used with a different request")
)

// maxIdempotencyKeyLength bounds the client-supplied key accepted by the API.
const maxIdempotencyKeyLength = 255

// requestFingerprint hashes the canonical request so a reused idempotency key
// with a different body is rejected instead of replayed.
func requestFingerprint(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// createPayment creates one payment and, when an idempotency key is set,
// returns the original payment on a replay. The transaction row, the
// idempotency record, and the payment.created event commit together.
func createPayment(db *database.DB, wallet *monero.ClientHolder, dispatcher *services.Dispatcher, p paymentRequest) (*database.Transaction, bool, error) {
	idempotent := p.IdempotencyScope != "" && p.IdempotencyKey != ""

	if idempotent {
		existing, replayed, err := replayIdempotentPayment(db, p)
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
		if idempotent {
			record := &database.IdempotencyKey{
				Scope:         p.IdempotencyScope,
				Key:           p.IdempotencyKey,
				RequestHash:   p.RequestHash,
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
		// A concurrent request with the same key committed first. Return the
		// transaction that request created.
		existing, replayed, replayErr := replayIdempotentPayment(db, p)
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

// replayIdempotentPayment returns the transaction a previous request with the
// same key created. It reports a conflict when the key belongs to another
// request, and replayed=false when the key is unknown.
func replayIdempotentPayment(db *database.DB, p paymentRequest) (*database.Transaction, bool, error) {
	record, err := database.GetIdempotencyKey(db, p.IdempotencyScope, p.IdempotencyKey)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("load idempotency key: %w", err)
	}
	if record.RequestHash != p.RequestHash {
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
