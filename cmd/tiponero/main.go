package main

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/joho/godotenv"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/tiponero/tiponero-core/internal/auth"
	"github.com/tiponero/tiponero-core/internal/config"
	"github.com/tiponero/tiponero-core/internal/crypto"
	"github.com/tiponero/tiponero-core/internal/database"
	"github.com/tiponero/tiponero-core/internal/handlers"
	"github.com/tiponero/tiponero-core/internal/monero"
	"github.com/tiponero/tiponero-core/internal/services"
)

func main() {
	log.Logger = zerolog.New(zerolog.ConsoleWriter{Out: os.Stderr, TimeFormat: time.Kitchen}).
		With().Timestamp().Logger()

	if err := godotenv.Load(); err != nil {
		log.Debug().Err(err).Msg(".env file not loaded (this is normal if using environment variables directly)")
	}
	cfg := config.Load()

	if cfg.EncryptionKey == "change-me-in-production-32-chars" || len(cfg.EncryptionKey) < 32 {
		log.Warn().Msg("ENCRYPTION_KEY is weak or default - set a random 32+ character value in production")
	}

	sessionKey, err := crypto.DeriveKey([]byte(cfg.EncryptionKey), "session")
	if err != nil {
		log.Fatal().Err(err).Msg("failed to derive session key")
	}
	walletEncKey, err := crypto.DeriveKey([]byte(cfg.EncryptionKey), "wallet")
	if err != nil {
		log.Fatal().Err(err).Msg("failed to derive wallet encryption key")
	}
	notifyEncKey, err := crypto.DeriveKey([]byte(cfg.EncryptionKey), "notifications")
	if err != nil {
		log.Fatal().Err(err).Msg("failed to derive notification encryption key")
	}

	db, err := database.NewDB(cfg.DatabasePath)
	if err != nil {
		log.Fatal().Err(err).Msg("failed to initialize database")
	}
	defer func() { _ = db.Close() }()
	log.Info().Msg("database initialized")

	if err := seedUser(db); err != nil {
		log.Fatal().Err(err).Msg("failed to seed admin user")
	}

	user, err := db.GetUser()
	if err != nil {
		log.Fatal().Err(err).Msg("failed to load user")
	}

	walletCfg, err := db.GetWalletConfig(walletEncKey, user.ID)
	if err != nil {
		log.Fatal().Err(err).Msg("failed to load wallet config")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	client := monero.NewClient(walletCfg.RPCURL, walletCfg.RPCUser, walletCfg.RPCPassword)
	if walletCfg.WalletFile != "" {
		if err := client.OpenWallet(walletCfg.WalletFile, walletCfg.WalletPassword); err != nil {
			if isTransportError(err) {
				log.Warn().Err(err).Str("file", walletCfg.WalletFile).Msg("wallet RPC unavailable, retrying wallet open in the background")
				go retryOpenWallet(ctx, client, walletCfg.WalletFile, walletCfg.WalletPassword, 2*time.Second)
			} else {
				log.Warn().Err(err).Str("file", walletCfg.WalletFile).Msg("failed to open wallet")
			}
		}
	}
	wallet := monero.NewClientHolder(client)

	authSvc := auth.NewService(hex.EncodeToString(sessionKey), cfg.SecureCookies)
	priceSvc := services.NewPriceService(cfg.FiatCurrency, cfg.CoinMarketCapAPIKey)
	dispatcher := services.NewDispatcher(db, cfg.BaseURL, log.Logger)

	router := handlers.NewRouter(handlers.Deps{
		DB:                    db,
		Auth:                  authSvc,
		Wallet:                wallet,
		Price:                 priceSvc,
		Dispatcher:            dispatcher,
		HostURL:               cfg.BaseURL,
		WalletEncKey:          walletEncKey,
		NotifyEncKey:          notifyEncKey,
		RequiredConfirmations: cfg.RequiredConfirmations,
		TransactionExpiry:     cfg.TransactionExpiry,
		MockPayments:          cfg.MockPayments,
		TrustProxy:            cfg.TrustProxy,
		Log:                   log.Logger,
	})

	monitor := services.NewPaymentMonitor(db, wallet, cfg.RequiredConfirmations, dispatcher, log.Logger)
	go monitor.Run(ctx)

	worker := services.NewDeliveryWorker(db, notifyEncKey, log.Logger)
	go worker.Run(ctx)

	server := &http.Server{
		Addr:    ":" + cfg.Port,
		Handler: router,
	}

	go func() {
		log.Info().Str("addr", server.Addr).Msg("tiponero started")
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			log.Fatal().Err(err).Msg("server error")
		}
	}()

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, syscall.SIGINT, syscall.SIGTERM)
	<-quit

	log.Info().Msg("shutting down...")
	cancel()

	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer shutdownCancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Error().Err(err).Msg("server shutdown error")
	}
}

func isTransportError(err error) bool {
	var urlErr *url.Error
	return errors.As(err, &urlErr)
}

func retryOpenWallet(ctx context.Context, client *monero.Client, file, password string, delay time.Duration) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}

		err := client.OpenWallet(file, password)
		if err == nil {
			log.Info().Str("file", file).Msg("wallet opened")
			return
		}
		if !isTransportError(err) {
			log.Warn().Err(err).Str("file", file).Msg("failed to open wallet")
			return
		}
		log.Warn().Err(err).Str("file", file).Msg("wallet open failed, still retrying")
		if delay < 30*time.Second {
			delay *= 2
		}
	}
}

func seedUser(db *database.DB) error {
	defaultAdminUsername := "admin"
	defaultAdminPassword := "admin"
	if _, err := db.GetUser(); err == nil {
		return nil
	}

	hash, err := auth.HashPassword(defaultAdminPassword)
	if err != nil {
		return fmt.Errorf("hash password: %w", err)
	}

	now := time.Now().Unix()
	user := &database.User{
		Username:     defaultAdminUsername,
		PasswordHash: hash,
		DisplayName:  defaultAdminUsername,
		CreatedAt:    now,
		UpdatedAt:    now,
	}

	if err := db.CreateUser(user); err != nil {
		return fmt.Errorf("create user: %w", err)
	}

	log.Info().Str("username", defaultAdminUsername).Msg("admin user created")
	return nil
}
