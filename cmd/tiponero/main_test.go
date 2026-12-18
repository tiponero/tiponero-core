package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/tiponero/tiponero-core/internal/monero"
)

func TestRetryOpenWalletRetriesTransportErrors(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if calls.Add(1) < 3 {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": "0", "result": map[string]any{}})
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := monero.NewClient(srv.URL, "", "")
	retryOpenWallet(ctx, client, "wallet", "pass", 5*time.Millisecond)

	if got := calls.Load(); got != 3 {
		t.Fatalf("open_wallet calls = %d, want 3", got)
	}
}

func TestRetryOpenWalletStopsOnRPCError(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"jsonrpc": "2.0",
			"id":      "0",
			"error":   map[string]any{"code": -1, "message": "No wallet dir configured"},
		})
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := monero.NewClient(srv.URL, "", "")
	retryOpenWallet(ctx, client, "wallet", "pass", 5*time.Millisecond)

	if got := calls.Load(); got != 1 {
		t.Fatalf("open_wallet calls = %d, want 1", got)
	}
}
